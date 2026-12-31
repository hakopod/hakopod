package cluster

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/apimachinery/pkg/util/remotecommand"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
)

// execAPI is an API server that runs every command as a program that copies its
// input to its output, or fails with the given message.
func execAPI(t *testing.T, failure string, commands *[][]string, pods ...corev1.Pod) *Client {
	t.Helper()
	target := Target{ApplicationID: "engine-app"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encode := scheme.Codecs.LegacyCodec(corev1.SchemeGroupVersion)
		switch {
		case strings.HasSuffix(r.URL.Path, "/exec"):
			*commands = append(*commands, r.URL.Query()["command"])
			execPod(w, r, failure)
		case strings.HasSuffix(r.URL.Path, "/pods"):
			_ = encode.Encode(&corev1.PodList{Items: pods}, jsonResponse(w))
		default:
			_ = encode.Encode(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace(target.ApplicationID), Labels: labelsFor(target, "")}}, jsonResponse(w))
		}
	}))
	t.Cleanup(server.Close)
	config := &rest.Config{Host: server.URL, QPS: 1000, Burst: 1000, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	kube, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{kube: kube, execConfig: config}
}

func execPod(w http.ResponseWriter, r *http.Request, failure string) {
	if _, err := httpstream.Handshake(r, w, []string{remotecommand.StreamProtocolV4Name}); err != nil {
		return
	}
	streams := make(chan httpstream.Stream, 4)
	conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(s httpstream.Stream, _ <-chan struct{}) error { streams <- s; return nil })
	if conn == nil {
		return
	}
	defer conn.Close()
	want := 1
	for _, name := range []string{"stdin", "stdout", "stderr"} {
		if r.URL.Query().Get(name) == "true" {
			want++
		}
	}
	open := map[string]httpstream.Stream{}
	for len(open) < want {
		select {
		case s := <-streams:
			open[s.Headers().Get(corev1.StreamType)] = s
		case <-conn.CloseChan():
			return
		}
	}
	status := metav1.Status{Status: metav1.StatusSuccess}
	if in, out := open[corev1.StreamTypeStdin], open[corev1.StreamTypeStdout]; in != nil && out != nil {
		_, _ = io.Copy(out, in)
	}
	if failure != "" {
		_, _ = io.WriteString(open[corev1.StreamTypeStderr], failure)
		status = metav1.Status{Status: metav1.StatusFailure, Reason: remotecommand.NonZeroExitCodeReason, Message: "command terminated with exit code 1",
			Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: remotecommand.ExitCodeCauseType, Message: "1"}}}}
	}
	_ = json.NewEncoder(open[corev1.StreamTypeError]).Encode(status)
	for _, s := range open {
		_ = s.Close()
	}
	<-conn.CloseChan()
}

func TestModelExecStreamsIntoTheEnginePod(t *testing.T) {
	var commands [][]string
	run := execAPI(t, "", &commands, enginePod("engine-1")).ModelExec("engine-app", models.EngineService)
	sent := bytes.Repeat([]byte{0, 1, 2, 255}, 300_000)
	var got bytes.Buffer
	if err := run(t.Context(), []string{"sh", "-c", "cat"}, bytes.NewReader(sent), &got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), sent) {
		t.Fatalf("%d bytes became %d", len(sent), got.Len())
	}
	if len(commands) != 1 || !slices.Equal(commands[0], []string{"sh", "-c", "cat"}) {
		t.Fatal(commands)
	}
}

func TestModelExecReportsWhatFailed(t *testing.T) {
	var commands [][]string
	run := execAPI(t, "sh: write error: No space left on device\n"+strings.Repeat("x", 5000), &commands, enginePod("engine-1")).ModelExec("engine-app", models.EngineService)
	err := run(t.Context(), []string{"sh"}, strings.NewReader("x"), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "No space left on device") || len(err.Error()) > 1200 {
		t.Fatal(err)
	}
	// Two engines at once must never both receive the weights.
	for _, pods := range [][]corev1.Pod{nil, {enginePod("engine-1"), enginePod("engine-2")}} {
		commands = nil
		if err := execAPI(t, "", &commands, pods...).ModelExec("engine-app", models.EngineService)(t.Context(), []string{"sh"}, nil, nil); err == nil || len(commands) != 0 {
			t.Fatalf("%d pods: %v, %v", len(pods), err, commands)
		}
	}
}

// An engine for a Hugging Face model runs in an internal network, because
// Hakopod streams its weights into the pod.
func TestModelEngineReachesTheInternetOnlyToDownload(t *testing.T) {
	selection := models.Selection{Kind: "chat", Context: 8192, Accelerator: "cpu", Node: "node-a", VolumeGiB: 7, MemoryMiB: 7000, CPURequest: "2", CPULimit: "4", Reference: "qwen3:8b", Digest: strings.Repeat("a", 64)}
	for internal, want := range map[bool]bool{false: true, true: false} {
		app, err := spec.Normalize(spec.Application{SchemaVersion: 1, Name: "engine", Networks: map[string]spec.Network{"default": {Internal: internal}}, Services: map[string]spec.Service{models.EngineService: models.Ollama{}.Service(selection)}})
		if err != nil {
			t.Fatal(err)
		}
		internet, found := false, 0
		for _, policy := range policies(Target{ApplicationID: "engine", Project: "demo", Environment: "test", Revision: 1, Spec: app, modelRuntime: ModelRuntime{Role: ModelRoleEngine}}) {
			found++
			for _, rule := range policy.Spec.Egress {
				internet = internet || len(rule.To) == 0
				for _, peer := range rule.To {
					internet = internet || peer.IPBlock != nil
				}
			}
		}
		if found == 0 || internet != want {
			t.Errorf("internal network %v: %d policies, internet = %v", internal, found, internet)
		}
	}
}
