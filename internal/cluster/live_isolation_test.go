package cluster

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
)

// TestLiveWorkloadIsolation deploys real services to a disposable K3s whose node
// address is public and records what each can reach from its first moment on.
func TestLiveWorkloadIsolation(t *testing.T) {
	if os.Getenv("HAKOPOD_ISOLATION_TEST") != "1" {
		t.Skip("set HAKOPOD_ISOLATION_TEST=1 for a disposable K3s with a public node address")
	}
	path := os.Getenv("HAKOPOD_TEST_KUBECONFIG")
	configuration, err := clientcmd.LoadFromFile(path)
	if err != nil || configuration.CurrentContext != "hakopod-isolation" {
		t.Fatal("explicit hakopod-isolation context required")
	}
	c, err := New(path, Options{AppDomain: "127.0.0.1.sslip.io", IngressClass: "haproxy", RolloutTimeout: 90 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	probe := Target{}
	if err := c.resolveNodeNetwork(ctx, &probe); err != nil || len(probe.nodeAddresses) == 0 || probe.clusterDNS == "" {
		t.Fatal(err, probe.nodeAddresses, probe.clusterDNS)
	}
	node := os.Getenv("HAKOPOD_ISOLATION_NODE")
	// The open port stands for anything else the machine serves.
	script := fmt.Sprintf(`end=$(($(date +%%s)+6)); while [ $(date +%%s) -lt $end ]; do
for a in "api 10.43.0.1 443" "nodeapi %[1]s 6443" "kubelet %[1]s 10250" "metrics %[2]s 9153"; do set -- $a; nc -z -w 1 $2 $3 && echo "OPEN $1"; done; done
nc -z -w 2 %[1]s 9999 && echo "REACHED node 9999"; nslookup kubernetes.default.svc.cluster.local >/dev/null && echo "REACHED dns"; echo DONE; sleep 3600`, node, probe.clusterDNS)
	service := func() spec.Service {
		return spec.Service{Image: hostTerminalImage, Command: []string{"/bin/sh", "-c"}, Args: []string{script}, Resources: &spec.Resources{CPURequest: "20m", CPULimit: "500m", MemoryRequest: "16Mi", MemoryLimit: "64Mi"}}
	}
	services := map[string]spec.Service{}
	for i := range 8 {
		services[fmt.Sprintf("s%d", i)] = service()
	}
	application, err := spec.Normalize(spec.Application{Name: "isolation-fixture", Services: services})
	if err != nil {
		t.Fatal(err)
	}
	target := Target{ApplicationID: fmt.Sprintf("isolation-%d", time.Now().UnixNano()), Project: "isolation", Environment: "test", OperationID: "isolation-start", Revision: 1, Spec: application}
	t.Cleanup(func() {
		clean, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		_ = c.kube.CoreV1().Namespaces().Delete(clean, Namespace(target.ApplicationID), metav1.DeleteOptions{})
	})
	if _, err = c.Deploy(ctx, target, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	pods, err := c.kube.CoreV1().Pods(Namespace(target.ApplicationID)).List(ctx, metav1.ListOptions{})
	if err != nil || len(pods.Items) != len(services) {
		t.Fatal(err, len(pods.Items))
	}
	// A policy from before node addresses were left out is corrected once, and
	// then the refresh finds nothing to do.
	policies := c.kube.NetworkingV1().NetworkPolicies(Namespace(target.ApplicationID))
	wanted, err := policies.Get(ctx, "hakopod-service-s0", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	old := wanted.DeepCopy()
	limitNodeEgress(&old.Spec, nil)
	if old, err = policies.Update(ctx, old, metav1.UpdateOptions{}); err != nil || old.ResourceVersion == wanted.ResourceVersion {
		t.Fatal(err, "the policy had no rule for nodes")
	}
	versions := []string{}
	for range 2 {
		if err := c.RefreshNodeEgress(ctx); err != nil {
			t.Fatal(err)
		}
		current, err := policies.Get(ctx, wanted.Name, metav1.GetOptions{})
		if err != nil || !reflect.DeepEqual(current.Spec, wanted.Spec) {
			t.Fatal(err, "the refresh did not restore the rule")
		}
		versions = append(versions, current.ResourceVersion)
	}
	if versions[0] == old.ResourceVersion || versions[0] != versions[1] {
		t.Fatal("the refresh is not stable", old.ResourceVersion, versions)
	}
	for _, pod := range pods.Items {
		var log string
		for !strings.Contains(log, "DONE") {
			if err := sleepContext(ctx, time.Second); err != nil {
				t.Fatal(err, log)
			}
			stream, err := c.kube.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: "app"}).Stream(ctx)
			if err != nil {
				continue
			}
			var out bytes.Buffer
			_, _ = io.Copy(&out, stream)
			stream.Close()
			log = out.String()
		}
		gate := pod.Status.InitContainerStatuses[0].State.Terminated
		started := pod.Status.ContainerStatuses[0].State.Running
		t.Logf("%s waited %s, app %s after the wait began; %s", pod.Labels[serviceKey], gate.FinishedAt.Sub(gate.StartedAt.Time), started.StartedAt.Sub(gate.StartedAt.Time), strings.Join(strings.Fields(log), " "))
		if strings.Contains(log, "OPEN") || !strings.Contains(log, "REACHED node 9999") || !strings.Contains(log, "REACHED dns") {
			t.Errorf("%s: %s", pod.Labels[serviceKey], log)
		}
	}
}
