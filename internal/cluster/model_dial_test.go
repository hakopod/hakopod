package cluster

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/models"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
)

func enginePod(name string) corev1.Pod {
	t := Target{ApplicationID: "engine-app"}
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: Namespace(t.ApplicationID), Labels: labelsFor(t, models.EngineService)},
		Spec:       corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{Name: "app"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}},
	}
}

// forwardingAPI is an API server that forwards pod ports to a local address the
// way the kubelet does.
func forwardingAPI(t *testing.T, backend string, pods ...corev1.Pod) *Client {
	t.Helper()
	target := Target{ApplicationID: "engine-app"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/portforward"):
			if backend == "" { // accepts the request, then never answers
				<-r.Context().Done()
				return
			}
			forwardPod(w, r, backend)
		case strings.HasSuffix(r.URL.Path, "/pods"):
			_ = scheme.Codecs.LegacyCodec(corev1.SchemeGroupVersion).Encode(&corev1.PodList{Items: pods}, jsonResponse(w))
		default:
			_ = scheme.Codecs.LegacyCodec(corev1.SchemeGroupVersion).Encode(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace(target.ApplicationID), Labels: labelsFor(target, "")}}, jsonResponse(w))
		}
	}))
	t.Cleanup(server.Close)
	config := &rest.Config{Host: server.URL, BearerToken: "fixture", QPS: 1000, Burst: 1000, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	kube, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{kube: kube, execConfig: config}
}

func jsonResponse(w http.ResponseWriter) io.Writer {
	w.Header().Set("Content-Type", "application/json")
	return w
}

func forwardPod(w http.ResponseWriter, r *http.Request, backend string) {
	if _, err := httpstream.Handshake(r, w, []string{portforward.PortForwardProtocolV1Name}); err != nil {
		return
	}
	streams := make(chan httpstream.Stream, 2)
	conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(s httpstream.Stream, _ <-chan struct{}) error { streams <- s; return nil })
	if conn == nil {
		return
	}
	defer conn.Close()
	var data, failure httpstream.Stream
	for data == nil || failure == nil {
		select {
		case s := <-streams:
			if s.Headers().Get(corev1.PortHeader) != "11434" {
				return
			}
			if s.Headers().Get(corev1.StreamType) == corev1.StreamTypeError {
				failure = s
			} else {
				data = s
			}
		case <-conn.CloseChan():
			return
		}
	}
	upstream, err := net.Dial("tcp", backend)
	if err != nil {
		fmt.Fprint(failure, "error forwarding port 11434: connection refused")
		_ = failure.Close()
		_ = data.Close()
		<-conn.CloseChan()
		return
	}
	defer upstream.Close()
	_ = failure.Close()
	go func() { _, _ = io.Copy(upstream, data); _ = upstream.Close() }()
	_, _ = io.Copy(data, upstream)
	_ = data.Close()
	<-conn.CloseChan()
}

func TestModelDialServesConcurrentRequestsWithoutLeaks(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	}))
	defer backend.Close()
	// The pod is running but not ready, as an engine is while it loads.
	c := forwardingAPI(t, backend.Listener.Addr().String(), enginePod("engine-1"))
	dial := c.ModelDial("engine-app", models.EngineService, models.EnginePort)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }}}
	run := func(round int) {
		var wait sync.WaitGroup
		for i := range 8 {
			wait.Go(func() {
				sent := strings.Repeat(fmt.Sprint(round, i, " "), 20000)
				response, err := client.Post("http://engine/", "text/plain", strings.NewReader(sent))
				if err != nil {
					t.Error(err)
					return
				}
				defer response.Body.Close()
				if got, err := io.ReadAll(response.Body); err != nil || string(got) != sent {
					t.Errorf("round trip changed %d bytes into %d: %v", len(sent), len(got), err)
				}
			})
		}
		wait.Wait()
	}
	run(0)
	settled := func(limit int) int {
		count := 0
		for range 100 {
			if count = runtime.NumGoroutine(); count <= limit {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		return count
	}
	time.Sleep(500 * time.Millisecond) // let the first round's connections end
	before := runtime.NumGoroutine()
	for round := range 4 {
		run(round + 1)
	}
	if after := settled(before + 4); after > before+4 {
		t.Fatalf("goroutines grew from %d to %d", before, after)
	}
}

func TestModelDialConnectionOutlivesTheDialContext(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	closed := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		_, _ = io.Copy(conn, conn)
		close(closed)
	}()
	c := forwardingAPI(t, listener.Addr().String(), enginePod("engine-1"))
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := c.ModelDial("engine-app", models.EngineService, models.EnginePort)(ctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	for range 2 {
		if _, err = fmt.Fprintln(conn, "still here"); err != nil {
			t.Fatal(err)
		}
		if line, err := reader.ReadString('\n'); err != nil || line != "still here\n" {
			t.Fatal(line, err)
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	var timeout net.Error
	if _, err = conn.Read(make([]byte, 1)); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatal("read deadline ignored", err)
	}
	if conn.Close() != nil || conn.Close() != nil {
		t.Fatal("close must be repeatable")
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the connection left the forward open")
	}
}

func TestModelDialReportsFailures(t *testing.T) {
	unused, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := unused.Addr().String()
	unused.Close()
	conn, err := forwardingAPI(t, refused, enginePod("engine-1")).ModelDial("engine-app", models.EngineService, models.EnginePort)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatal("the pod's refusal was hidden", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err = forwardingAPI(t, "", enginePod("engine-1")).ModelDial("engine-app", models.EngineService, models.EnginePort)(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 5*time.Second {
		t.Fatal("a silent API server ignored the context", err)
	}

	pending, deleting, sandboxed, crashed := enginePod("p"), enginePod("d"), enginePod("s"), enginePod("c")
	pending.Status.Phase = corev1.PodPending
	deleting.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	sandboxed.Spec.RuntimeClassName = ptr("runsc")
	crashed.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	for name, test := range map[string]struct {
		pods []corev1.Pod
		want string
	}{
		"none":      {nil, "no running pod"},
		"stopped":   {[]corev1.Pod{pending, deleting, crashed}, "no running pod"},
		"two":       {[]corev1.Pod{enginePod("a"), enginePod("b")}, "more than one running pod"},
		"sandboxed": {[]corev1.Pod{sandboxed}, "gVisor"},
	} {
		if _, err := forwardingAPI(t, refused, test.pods...).ModelDial("engine-app", models.EngineService, models.EnginePort)(context.Background()); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := forwardingAPI(t, refused).ModelDial("engine-app", models.EngineService, 0)(context.Background()); err == nil {
		t.Fatal("port 0 accepted")
	}
}
