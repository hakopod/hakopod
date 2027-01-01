package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
)

// Every value the guard accepts must be one the installed controller and its
// HAProxy accept, because one refused value stops later changes for everyone.
// This gives each sample to them through the real guard, one service each.
func TestLiveHAProxyAnnotations(t *testing.T) {
	if os.Getenv("HAKOPOD_PROXY_TEST") != "1" {
		t.Skip("requires explicit named-development-cluster proxy test")
	}
	path := os.Getenv("HAKOPOD_TEST_KUBECONFIG")
	configuration, err := clientcmd.LoadFromFile(path)
	if err != nil || configuration.CurrentContext != "k3d-hakopod-dev" {
		t.Fatal("refusing proxy test outside named development cluster")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	c, err := New(path, Options{AppDomain: "apps.example.test", IngressClass: "haproxy"})
	if err != nil {
		t.Fatal(err)
	}
	target := Target{ApplicationID: fmt.Sprintf("annotations-%d", time.Now().UnixNano()), Project: "annotations", Environment: "test", OperationID: "initial", Revision: 1}
	namespace := Namespace(target.ApplicationID)
	kubectl := func(ctx context.Context, input []byte, args ...string) (string, error) {
		command := exec.CommandContext(ctx, "kubectl", append([]string{"--kubeconfig", path, "--context", "k3d-hakopod-dev"}, args...)...)
		command.Stdin = bytes.NewReader(input)
		out, err := command.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("kubectl %s: %w: %.2000s", args[0], err, out)
		}
		return string(out), nil
	}
	controller := []string{"-n", "haproxy-controller", "deployment/hakopod-ingress-kubernetes-ingress"}
	routed := func(ctx context.Context) ([]string, error) {
		out, err := kubectl(ctx, nil, "exec", controller[0], controller[1], controller[2], "--", "sed", "-n", "/^backend "+namespace+"_svc_/p", "/etc/haproxy/haproxy.cfg")
		return strings.Fields(out), err
	}
	started := time.Now()
	problems := func() string {
		out, err := kubectl(ctx, nil, "logs", controller[0], controller[1], controller[2], "--since-time="+started.UTC().Format(time.RFC3339))
		if err != nil {
			t.Fatal(err)
		}
		lines := slices.DeleteFunc(strings.Split(out, "\n"), func(line string) bool {
			// An empty rate-limit-requests is no limit, which the controller mentions.
			return !strings.Contains(line, "ERROR") && !strings.Contains(line, `msg="config`) || strings.Contains(line, "requires rate-limit-requests to be set")
		})
		return strings.Join(lines[:min(len(lines), 20)], "\n")
	}
	waitRouted := func(ctx context.Context, names []string) error {
		for {
			lines, err := routed(ctx)
			missing := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
				return slices.Contains(lines, namespace+"_svc_"+name+"_service")
			})
			if err == nil && len(missing) == 0 && (len(names) > 0 || len(lines) == 0) {
				return nil
			}
			if len(names) > 0 && strings.Contains(problems(), "unable to Sync") {
				return fmt.Errorf("the controller refused the configuration")
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("%d of %d services are not routed (%v)", len(missing), len(names), err)
			case <-time.After(3 * time.Second):
			}
		}
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 2*time.Minute)
		defer done()
		if err := c.kube.CoreV1().Namespaces().Delete(cleanup, namespace, metav1.DeleteOptions{}); err != nil {
			t.Error(err)
		} else if err = waitRouted(cleanup, nil); err != nil {
			t.Error("the samples were not removed from HAProxy", err)
		}
	})
	if _, err := c.kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	apply := func(names []string, annotations []map[string]string) {
		t.Helper()
		target.Spec = spec.Application{Name: "annotations", Services: map[string]spec.Service{}}
		objects := []any{}
		for i, name := range names {
			patch := map[string]string{"haproxy.org/scale-server-slots": "1"}
			for annotation, value := range annotations[i] {
				patch["haproxy.org/"+annotation] = value
			}
			svc := spec.Service{Image: "example.test/unused", Port: 8080, Public: true, Kubernetes: &spec.KubernetesPatches{Ingress: annotationPatch(t, patch), Service: annotationPatch(t, patch)}}
			target.Spec.Services[name] = svc
			service, err := patchService(name, svc, serviceObject(target, name, svc))
			if err != nil {
				t.Fatal(err)
			}
			ingress, err := c.ingressObject(ctx, target, name, svc)
			if err != nil {
				t.Fatal(err)
			}
			if ingress, err = patchIngress(name, svc, ingress); err != nil {
				t.Fatal(err)
			}
			service.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}
			ingress.TypeMeta = metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"}
			objects = append(objects, service, ingress)
		}
		input, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": objects})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kubectl(ctx, input, "create", "-f", "-"); err != nil {
			t.Fatal(err)
		}
	}

	names, samples := []string{}, []map[string]string{}
	add := func(annotations map[string]string) {
		names, samples = append(names, fmt.Sprintf("s%d", len(names))), append(samples, annotations)
	}
	ignored := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(haproxyAnnotations)) {
		sample, ok := haproxySamples[name]
		if !ok {
			ignored[name] = `unused } # " value`
			continue
		}
		values := slices.Clone(sample.accept)
		if !sample.emptyIsRefused {
			values = append(values, "")
		}
		for _, value := range values {
			annotations := maps.Clone(sample.with)
			if annotations == nil {
				annotations = map[string]string{}
			}
			annotations[name] = value
			add(annotations)
		}
	}
	add(ignored)
	apply(names, samples)
	wait, stop := context.WithTimeout(ctx, 3*time.Minute)
	defer stop()
	if err := waitRouted(wait, names); err != nil {
		t.Fatalf("%v\n%s", err, problems())
	}
	// A change after them all still gets through, and the whole file is valid.
	apply([]string{"canary"}, []map[string]string{{}})
	wait, stop = context.WithTimeout(ctx, time.Minute)
	defer stop()
	if err := waitRouted(wait, []string{"canary"}); err != nil {
		t.Fatalf("%v\n%s", err, problems())
	}
	if err := validateGeneratedProxy(ctx, path); err != nil {
		t.Fatal("generated HAProxy configuration did not validate", err)
	}
	// The controller logs an annotation it drops, and a configuration it refuses.
	if found := problems(); found != "" {
		t.Fatalf("the controller reported errors:\n%s", found)
	}
	t.Logf("the controller accepted %d annotation values", len(samples))
}
