package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
)

const (
	fakeModelURL = "http://gateway.fixture.svc.cluster.local:4000"
	fakeModelKey = "sk-fixture-not-a-real-key"
)

func modelTarget(t *testing.T) Target {
	t.Helper()
	target := testTarget(t)
	api := target.Spec.Services["api"]
	api.Bindings = map[string]spec.Binding{"LLM_URL": {ModelGateway: "url"}, "LLM_KEY": {ModelGateway: "key", Models: []string{"qwen-small"}}}
	target.Spec.Services["api"] = api
	app, err := spec.Normalize(target.Spec)
	if err != nil {
		t.Fatal(err)
	}
	target.Spec = app
	return target
}

func modelRuntime(r ModelRuntime) ModelRuntimeResolver {
	return func(context.Context, string, spec.Application) (ModelRuntime, error) { return r, nil }
}

func TestModelBindingMustResolveBeforeAnyChange(t *testing.T) {
	for name, resolve := range map[string]ModelRuntimeResolver{
		"no resolver": nil,
		"no url":      modelRuntime(ModelRuntime{Key: fakeModelKey}),
		"no key":      modelRuntime(ModelRuntime{URL: fakeModelURL}),
		"credentials": modelRuntime(ModelRuntime{URL: "http://user:" + fakeModelKey + "@gateway:4000", Key: fakeModelKey}),
		"other port":  modelRuntime(ModelRuntime{URL: "http://gateway:80", Key: fakeModelKey}),
		"bad role":    modelRuntime(ModelRuntime{Role: "admin", URL: fakeModelURL, Key: fakeModelKey}),
		"line break":  modelRuntime(ModelRuntime{URL: fakeModelURL, Key: fakeModelKey + "\n"}),
		"failure": func(context.Context, string, spec.Application) (ModelRuntime, error) {
			return ModelRuntime{}, errors.New("database unavailable")
		},
	} {
		t.Run(name, func(t *testing.T) {
			kube := fake.NewClientset()
			c := &Client{kube: kube, options: Options{AppDomain: "apps.example.test"}}
			c.SetModelRuntimeResolver(resolve)
			_, err := c.Deploy(context.Background(), modelTarget(t), func(e Event) {
				if strings.Contains(e.Message, fakeModelKey) {
					t.Error("event contains the key")
				}
			})
			if err == nil || strings.Contains(err.Error(), fakeModelKey) {
				t.Fatal("deployment continued or exposed the key", err != nil)
			}
			if name != "failure" && !strings.Contains(err.Error(), "model") && !strings.Contains(err.Error(), "Models") {
				t.Fatal("deployment stopped for another reason", err)
			}
			for _, action := range kube.Actions() {
				if verb := action.GetVerb(); verb != "get" && verb != "list" {
					t.Fatalf("deployment ran %s %s before it failed", verb, action.GetResource().Resource)
				}
			}
		})
	}
}

func TestModelRuntimeIgnoredWithoutBinding(t *testing.T) {
	target := testTarget(t)
	c := &Client{kube: fake.NewClientset()}
	if err := c.snapshotModelRuntime(context.Background(), &target); err != nil {
		t.Fatal("installations without Models must keep working", err)
	}
	c.SetModelRuntimeResolver(modelRuntime(ModelRuntime{URL: fakeModelURL, Key: fakeModelKey}))
	if err := c.snapshotModelRuntime(context.Background(), &target); err != nil || target.modelRuntime != (ModelRuntime{}) {
		t.Fatal("an application without a binding received a connection", err)
	}
	if len(modelNamespaceLabels(target)) != 0 {
		t.Fatal("an application without a binding received access")
	}
}

func TestModelValuesStayInTheWorkloadSecret(t *testing.T) {
	ctx := context.Background()
	target := modelTarget(t)
	c := &Client{kube: fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace(target.ApplicationID), Labels: labelsFor(target, "")}})}
	c.SetModelRuntimeResolver(modelRuntime(ModelRuntime{URL: fakeModelURL, Key: fakeModelKey}))
	if err := c.snapshotModelRuntime(ctx, &target); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"api", "web"} {
		if err := c.prepareWorkloadSecrets(ctx, target, name, target.Spec.Services[name]); err != nil {
			t.Fatal(err)
		}
	}
	d := deployment(target, "api", target.Spec.Services["api"], time.Minute)
	if _, err := c.pinWorkloadEnvironment(ctx, target, "api", &d.Spec.Template); err != nil {
		t.Fatal(err)
	}
	if encoded, _ := json.Marshal(d); strings.Contains(string(encoded), fakeModelKey) || strings.Contains(string(encoded), fakeModelURL) {
		t.Fatal("deployment contains a gateway value")
	}
	if encoded, _ := json.Marshal(target); strings.Contains(string(encoded), fakeModelKey) {
		t.Fatal("target serializes the key")
	}
	secrets, err := c.kube.CoreV1().Secrets(Namespace(target.ApplicationID)).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, secret := range secrets.Items {
		key, url := string(secret.Data["LLM_KEY"]), string(secret.Data["LLM_URL"])
		if key == "" && url == "" {
			continue
		}
		found++
		if secret.Labels[serviceKey] != "api" || key != fakeModelKey || url != fakeModelURL {
			t.Fatal("gateway values are wrong or in another service's Secret", secret.Name)
		}
	}
	if found == 0 {
		t.Fatal("no Secret holds the gateway values")
	}
	for name, reports := range map[string]bool{"api": true, "web": false} {
		env := deployment(target, name, target.Spec.Services[name], time.Minute).Spec.Template.Spec.Containers[0].Env
		has := false
		for _, variable := range env {
			has = has || variable.Name == "LLM_KEY" && variable.ValueFrom != nil && variable.ValueFrom.SecretKeyRef != nil && variable.Value == ""
		}
		if has != reports {
			t.Fatalf("%s secret reference = %v", name, has)
		}
	}
}

func TestModelKeyRotationReachesPods(t *testing.T) {
	ctx := context.Background()
	target := modelTarget(t)
	key := fakeModelKey
	c := &Client{kube: fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace(target.ApplicationID), Labels: labelsFor(target, "")}})}
	c.SetModelRuntimeResolver(func(_ context.Context, id string, app spec.Application) (ModelRuntime, error) {
		if id != target.ApplicationID || len(app.Services) != len(target.Spec.Services) {
			t.Error("the resolver must see the whole application")
		}
		return ModelRuntime{URL: fakeModelURL, Key: key}, nil
	})
	if err := c.snapshotModelRuntime(ctx, &target); err != nil {
		t.Fatal(err)
	}
	svc := target.Spec.Services["api"]
	if err := c.prepareWorkloadSecrets(ctx, target, "api", svc); err != nil {
		t.Fatal(err)
	}
	d := deployment(target, "api", svc, time.Minute)
	if _, err := c.pinWorkloadEnvironment(ctx, target, "api", &d.Spec.Template); err != nil {
		t.Fatal(err)
	}
	first := d.Spec.Template.Annotations[environmentSnapshotLabel]
	d.Annotations[bindingVerifiedSnapshot] = first
	ns := Namespace(target.ApplicationID)
	if _, err := c.kube.AppsV1().Deployments(ns).Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	target.modelRuntime = ModelRuntime{}
	key = "sk-fixture-rotated"
	if err := c.RefreshDatabaseBindings(ctx, target, func(e Event) {
		if strings.Contains(e.Message, key) {
			t.Error("event contains the key")
		}
	}, "api"); err != nil {
		t.Fatal(err)
	}
	current, err := c.kube.AppsV1().Deployments(ns).Get(ctx, "api", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := current.Spec.Template.Annotations[environmentSnapshotLabel]
	secret, err := c.kube.CoreV1().Secrets(ns).Get(ctx, snapshot, metav1.GetOptions{})
	if err != nil || snapshot == first || string(secret.Data["LLM_KEY"]) != key {
		t.Fatal("pods kept the old key", err)
	}
}

func TestModelNamespaceLabelsFollowTheTrustedRole(t *testing.T) {
	ctx := context.Background()
	target := modelTarget(t)
	c := &Client{kube: fake.NewClientset()}
	check := func(runtime ModelRuntime, want ...string) {
		t.Helper()
		target.modelRuntime = runtime
		if err := c.bootstrap(ctx, target); err != nil {
			t.Fatal(err)
		}
		ns, err := c.kube.CoreV1().Namespaces().Get(ctx, Namespace(target.ApplicationID), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, label := range modelLabels {
			if ns.Labels[label] != "" {
				got = append(got, label)
			}
		}
		if !reflect.DeepEqual(got, append([]string{}, want...)) {
			t.Fatalf("labels %v, want %v", got, want)
		}
	}
	check(ModelRuntime{Role: ModelRoleEngine}, modelEngineLabel)
	check(ModelRuntime{Role: ModelRoleGateway}, modelGatewayLabel)
	check(ModelRuntime{URL: fakeModelURL, Key: fakeModelKey}, modelAccessLabel)
	target.Spec = testTarget(t).Spec
	check(ModelRuntime{URL: fakeModelURL})
	check(ModelRuntime{})
}

// policyAllows evaluates the generated policies the way Kubernetes does, for
// peers described only by labels.
func policyAllows(t *testing.T, target Target, service string, ingress bool, namespace, pod labels.Set, port int32) bool {
	t.Helper()
	matches := func(selector *metav1.LabelSelector, set labels.Set) bool {
		s, err := metav1.LabelSelectorAsSelector(selector)
		if err != nil {
			t.Fatal(err)
		}
		return s.Matches(set)
	}
	allowed := func(peers []networkingv1.NetworkPolicyPeer, ports []networkingv1.NetworkPolicyPort) bool {
		peerOK, portOK := len(peers) == 0, len(ports) == 0
		for _, peer := range peers {
			if peer.IPBlock != nil {
				continue
			}
			inNamespace := namespace["kubernetes.io/metadata.name"] == Namespace(target.ApplicationID)
			if peer.NamespaceSelector != nil {
				inNamespace = matches(peer.NamespaceSelector, namespace)
			}
			peerOK = peerOK || inNamespace && (peer.PodSelector == nil || matches(peer.PodSelector, pod))
		}
		for _, p := range ports {
			portOK = portOK || p.Port == nil || p.Port.IntVal == port
		}
		return peerOK && portOK
	}
	for _, policy := range policies(target) {
		if policy.Labels[serviceKey] != service {
			continue
		}
		if ingress {
			for _, rule := range policy.Spec.Ingress {
				if allowed(rule.From, rule.Ports) {
					return true
				}
			}
			continue
		}
		for _, rule := range policy.Spec.Egress {
			if allowed(rule.To, rule.Ports) {
				return true
			}
		}
	}
	return false
}

func TestModelNetworkIsolation(t *testing.T) {
	image := "docker.io/library/python@sha256:" + strings.Repeat("a", 64)
	target := func(id string, runtime ModelRuntime, services map[string]spec.Service) Target {
		app, err := spec.Normalize(spec.Application{Name: "models", Services: services})
		if err != nil {
			t.Fatal(err)
		}
		return Target{ApplicationID: id, Project: "demo", Environment: "test", Revision: 1, Spec: app, modelRuntime: runtime}
	}
	namespaceOf := func(target Target) labels.Set {
		set := labels.Set{"kubernetes.io/metadata.name": Namespace(target.ApplicationID)}
		for key, value := range modelNamespaceLabels(target) {
			set[key] = value
		}
		return set
	}
	engine := target("engine", ModelRuntime{Role: ModelRoleEngine}, map[string]spec.Service{"engine": {Image: image, Port: 11434}, "helper": {Image: image, Port: 8080}})
	gateway := target("gateway", ModelRuntime{Role: ModelRoleGateway}, map[string]spec.Service{"gateway": {Image: image, Port: 4000}, "helper": {Image: image, Port: 8080}})
	consumer := target("consumer", ModelRuntime{URL: fakeModelURL}, map[string]spec.Service{
		"api":   {Image: image, Port: 8080, Bindings: map[string]spec.Binding{"LLM_URL": {ModelGateway: "url"}}},
		"other": {Image: image, Port: 8080},
	})
	stranger := target("stranger", ModelRuntime{}, map[string]spec.Service{"api": {Image: image, Port: 8080}})
	public := func(from Target, service string) Target {
		svc := from.Spec.Services[service]
		svc.Public = true
		out := from
		out.Spec.Services = map[string]spec.Service{service: svc}
		return out
	}
	controller := labels.Set{"kubernetes.io/metadata.name": "haproxy-controller"}
	controllerPod := labels.Set{"app.kubernetes.io/name": "kubernetes-ingress", "app.kubernetes.io/instance": "hakopod-ingress"}
	dns, dnsPod := labels.Set{"kubernetes.io/metadata.name": "kube-system"}, labels.Set{"k8s-app": "kube-dns"}
	pod := func(from Target, service string) labels.Set { return labels.Set(labelsFor(from, service)) }
	// Pod labels are easy to imagine a tenant setting; they must not help.
	forged := pod(stranger, "api")
	for _, label := range modelLabels {
		forged[label] = "true"
	}
	for _, test := range []struct {
		name           string
		target         Target
		service        string
		ingress        bool
		namespace, pod labels.Set
		port           int32
		want           bool
	}{
		{"engine accepts the gateway", engine, "engine", true, namespaceOf(gateway), pod(gateway, "gateway"), 11434, true},
		{"engine refuses the gateway on another port", engine, "engine", true, namespaceOf(gateway), pod(gateway, "gateway"), 8080, false},
		{"engine refuses consumers", engine, "engine", true, namespaceOf(consumer), pod(consumer, "api"), 11434, false},
		{"engine refuses its own services", engine, "engine", true, namespaceOf(engine), pod(engine, "helper"), 11434, false},
		{"engine refuses other applications", engine, "engine", true, namespaceOf(stranger), forged, 11434, false},
		{"engine refuses the public proxy", public(engine, "engine"), "engine", true, controller, controllerPod, 11434, false},
		{"another service in the engine application accepts nothing", engine, "helper", true, namespaceOf(gateway), pod(gateway, "gateway"), 11434, false},

		{"gateway accepts consumers", gateway, "gateway", true, namespaceOf(consumer), pod(consumer, "api"), 4000, true},
		{"gateway refuses consumers on another port", gateway, "gateway", true, namespaceOf(consumer), pod(consumer, "api"), 8080, false},
		{"gateway refuses other applications", gateway, "gateway", true, namespaceOf(stranger), forged, 4000, false},
		{"gateway refuses engines", gateway, "gateway", true, namespaceOf(engine), pod(engine, "engine"), 4000, false},
		{"private gateway refuses the public proxy", gateway, "gateway", true, controller, controllerPod, 4000, false},
		{"public gateway accepts the public proxy", public(gateway, "gateway"), "gateway", true, controller, controllerPod, 4000, true},
		{"public gateway still accepts consumers", public(gateway, "gateway"), "gateway", true, namespaceOf(consumer), pod(consumer, "api"), 4000, true},
		{"gateway reaches engines", gateway, "gateway", false, namespaceOf(engine), pod(engine, "engine"), 11434, true},
		{"gateway reaches DNS", gateway, "gateway", false, dns, dnsPod, 53, true},
		{"gateway cannot reach engines on another port", gateway, "gateway", false, namespaceOf(engine), pod(engine, "engine"), 22, false},
		{"gateway cannot reach other applications", gateway, "gateway", false, namespaceOf(stranger), forged, 11434, false},
		{"gateway cannot reach its own services", gateway, "gateway", false, namespaceOf(gateway), pod(gateway, "helper"), 8080, false},

		{"consumer reaches the gateway", consumer, "api", false, namespaceOf(gateway), pod(gateway, "gateway"), 4000, true},
		{"consumer cannot reach the gateway on another port", consumer, "api", false, namespaceOf(gateway), pod(gateway, "gateway"), 8080, false},
		{"consumer cannot reach engines", consumer, "api", false, namespaceOf(engine), pod(engine, "engine"), 11434, false},
		{"a service without the binding cannot reach the gateway", consumer, "other", false, namespaceOf(gateway), pod(gateway, "gateway"), 4000, false},
		{"other applications cannot reach the gateway", stranger, "api", false, namespaceOf(gateway), pod(gateway, "gateway"), 4000, false},
	} {
		if got := policyAllows(t, test.target, test.service, test.ingress, test.namespace, test.pod, test.port); got != test.want {
			t.Errorf("%s: allowed = %v", test.name, got)
		}
	}
	// The gateway has no address-based egress, so it cannot reach the internet.
	for _, policy := range policies(gateway) {
		for _, rule := range policy.Spec.Egress {
			if len(rule.To) == 0 {
				t.Fatal("gateway egress is unrestricted")
			}
			for _, peer := range rule.To {
				if peer.IPBlock != nil {
					t.Fatal("gateway reaches addresses outside the cluster", peer.IPBlock.CIDR)
				}
			}
		}
	}
}

func TestPublicPathsPublishOnlyThosePaths(t *testing.T) {
	ctx := context.Background()
	c, target := customHostnameClient(t)
	svc := target.Spec.Services["web"]
	svc.Ports = []spec.Port{{Name: "admin", Port: 9000, TargetPort: 9001, Protocol: "TCP"}}
	svc.HTTP = map[string]spec.HTTPEndpoint{"admin": {Port: 9000}}
	target.Spec.Services["web"] = svc
	before, err := c.ingressObject(ctx, target, "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range before.Spec.Rules {
		if len(rule.HTTP.Paths) != 1 || rule.HTTP.Paths[0].Path != "/" || *rule.HTTP.Paths[0].PathType != networkingv1.PathTypePrefix {
			t.Fatal("a service without public_paths changed", rule)
		}
	}
	svc.PublicPaths = []string{"/v1/chat/completions", "/v1/models"}
	target.Spec.Services["web"] = svc
	if err = c.applyIngress(ctx, target, "web", svc); err != nil {
		t.Fatal(err)
	}
	if err = c.ReconcileCustomHostnames(ctx, target, "web", []string{"shop.customer.com"}); err != nil {
		t.Fatal(err)
	}
	list, err := c.kube.NetworkingV1().Ingresses(Namespace(target.ApplicationID)).List(ctx, metav1.ListOptions{})
	if err != nil || len(list.Items) != 2 {
		t.Fatal("expected the main ingress and one custom hostname ingress", len(list.Items), err)
	}
	hosts := 0
	for _, ingress := range list.Items {
		if ingress.Spec.DefaultBackend != nil {
			t.Fatal("a default backend publishes every path")
		}
		for _, rule := range ingress.Spec.Rules {
			hosts++
			got := []string{}
			for _, path := range rule.HTTP.Paths {
				if path.PathType == nil || *path.PathType != networkingv1.PathTypeExact || path.Backend.Service == nil || path.Backend.Service.Name != "web" {
					t.Fatal("path is not exact or has no backend", path)
				}
				got = append(got, path.Path)
			}
			if !reflect.DeepEqual(got, svc.PublicPaths) {
				t.Fatal(rule.Host, got)
			}
		}
	}
	if hosts != len(before.Spec.Rules)+1 {
		t.Fatal("hosts changed", hosts)
	}
}

func TestGPURuntimeClass(t *testing.T) {
	ctx := context.Background()
	class := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "nvidia"}, Handler: "nvidia"}
	target := testTarget(t)
	target.modelRuntime.Role = ModelRoleEngine
	svc := target.Spec.Services["api"]
	svc.GPU = &spec.GPU{Count: 1}
	target.Spec.Services["api"] = svc
	for name, test := range map[string]struct {
		kube      *fake.Clientset
		err       error
		wantClass bool
		wantErr   bool
	}{
		"installed": {fake.NewClientset(class), nil, true, false},
		"missing":   {fake.NewClientset(), nil, false, false},
		"forbidden": {fake.NewClientset(class), apierrors.NewForbidden(schema.GroupResource{Group: "node.k8s.io", Resource: "runtimeclasses"}, "nvidia", errors.New("denied")), false, false},
		"failing":   {fake.NewClientset(class), errors.New("connection reset"), false, true},
	} {
		if test.err != nil {
			test.kube.PrependReactor("get", "runtimeclasses", func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, test.err })
		}
		copied := target
		if err := (&Client{kube: test.kube}).resolveGPURuntimeClass(ctx, &copied); (err != nil) != test.wantErr {
			t.Fatal(name, err)
		}
		got := deployment(copied, "api", svc, time.Minute).Spec.Template.Spec.RuntimeClassName
		if (got != nil) != test.wantClass || got != nil && *got != "nvidia" {
			t.Fatal(name, got)
		}
		if other := deployment(copied, "web", copied.Spec.Services["web"], time.Minute).Spec.Template.Spec.RuntimeClassName; other != nil {
			t.Fatal(name, "service without a GPU received", *other)
		}
	}
	kube := fake.NewClientset(class)
	plain := testTarget(t)
	plain.modelRuntime.Role = ModelRoleEngine
	if err := (&Client{kube: kube}).resolveGPURuntimeClass(ctx, &plain); err != nil || len(kube.Actions()) != 0 {
		t.Fatal("applications without a GPU read runtime classes", err)
	}
	// K3s ships the class even where its handler is missing, so services that
	// already use a GPU keep the runtime they have.
	for _, role := range []string{"", ModelRoleGateway} {
		other := target
		other.modelRuntime.Role = role
		if err := (&Client{kube: kube}).resolveGPURuntimeClass(ctx, &other); err != nil || other.gpuRuntimeClass != "" || len(kube.Actions()) != 0 {
			t.Fatalf("role %q received %q: %v", role, other.gpuRuntimeClass, err)
		}
	}
	for role, want := range map[string]bool{ModelRoleEngine: true, "": false} {
		c := &Client{kube: fake.NewClientset(class), options: Options{ModelRuntime: func(_ context.Context, id string, app spec.Application) (ModelRuntime, error) {
			if id != target.ApplicationID || len(app.Services) != 0 {
				t.Errorf("asked for more than the role: %s %+v", id, app)
			}
			return ModelRuntime{Role: role}, nil
		}}}
		other := target
		other.modelRuntime = ModelRuntime{}
		if out, err := c.RenderManifests(ctx, other, "api"); err != nil || strings.Contains(string(out), "runtimeClassName: nvidia") != want {
			t.Fatalf("manifests for role %q: %v\n%s", role, err, out)
		}
	}
	target.gpuRuntimeClass = "nvidia"
	svc.RuntimeProfile = "sandboxed"
	pod := corev1.PodSpec{RuntimeClassName: ptr("operator-class")}
	if configureGPURuntime(target, svc, &pod); *pod.RuntimeClassName != "operator-class" {
		t.Fatal("the GPU class replaced the operator's runtime profile")
	}
}

func TestModelNodesInventory(t *testing.T) {
	ctx := context.Background()
	ready := []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	node := func(name string, change func(*corev1.Node)) *corev1.Node {
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{}}, Status: corev1.NodeStatus{Conditions: ready, Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("16Gi")}}}
		if change != nil {
			change(n)
		}
		return n
	}
	pod := func(name, namespace, node string, phase corev1.PodPhase) *corev1.Pod {
		requests := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("1Gi"), gpuResource: resource.MustParse("1")}
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{Requests: requests}}}}, Status: corev1.PodStatus{Phase: phase}}
	}
	condition := func(kind corev1.NodeConditionType) func(*corev1.Node) {
		return func(n *corev1.Node) {
			n.Status.Conditions = append([]corev1.NodeCondition{{Type: kind, Status: corev1.ConditionTrue}}, ready...)
		}
	}
	gpu := func(labels map[string]string) func(*corev1.Node) {
		return func(n *corev1.Node) {
			n.Labels = labels
			n.Status.Allocatable[gpuResource] = resource.MustParse("2")
			n.Spec.Taints = []corev1.Taint{{Key: "nvidia.com/gpu", Effect: corev1.TaintEffectNoSchedule}}
		}
	}
	_, engineDigest, _ := strings.Cut((models.Ollama{}).Service(models.Selection{}).Image, "@")
	c := &Client{kube: fake.NewClientset(
		node("plain", func(n *corev1.Node) {
			n.Status.Images = []corev1.ContainerImage{{Names: []string{"docker.io/library/busybox:1"}}, {Names: []string{"docker.io/ollama/ollama@" + engineDigest, "docker.io/ollama/ollama:0.40.26"}}}
		}),
		node("gpu", gpu(map[string]string{"nvidia.com/gpu.memory": "24576", "nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.replicas": "1", "nvidia.com/gpu.sharing-strategy": "none"})),
		node("sliced", gpu(map[string]string{"nvidia.com/gpu.memory": "junk", "nvidia.com/gpu.replicas": "4"})),
		node("shared", gpu(map[string]string{"nvidia.com/gpu.sharing-strategy": "mps"})),
		node("cordoned", func(n *corev1.Node) { n.Spec.Unschedulable = true }),
		node("down", func(n *corev1.Node) { n.Status.Conditions = nil }),
		node("memory", condition(corev1.NodeMemoryPressure)),
		node("disk", condition(corev1.NodeDiskPressure)),
		node("tainted", func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}
		}),
		pod("one", "other", "gpu", corev1.PodRunning),
		pod("two", "other", "gpu", corev1.PodPending),
		pod("done", "other", "gpu", corev1.PodSucceeded),
		pod("own", Namespace("engine-app"), "gpu", corev1.PodRunning),
		pod("waiting", "other", "", corev1.PodPending),
	)}
	nodes, err := c.ModelNodes(ctx, "engine-app", nil)
	if err != nil {
		t.Fatal(err)
	}
	byName, order := map[string]models.Node{}, []string{}
	for _, n := range nodes {
		byName[n.Name] = n
		order = append(order, n.Name)
		if n.MemoryUsed != -1 || n.DiskFreeBytes != -1 {
			t.Fatal("missing metrics must stay unknown", n)
		}
	}
	if !reflect.DeepEqual(order, []string{"cordoned", "disk", "down", "gpu", "memory", "plain", "shared", "sliced", "tainted"}) {
		t.Fatal(order)
	}
	for name, want := range map[string]bool{"plain": true, "gpu": true, "sliced": true, "shared": true, "cordoned": false, "down": false, "memory": false, "disk": false, "tainted": false} {
		if byName[name].Ready != want {
			t.Errorf("%s ready = %v", name, byName[name].Ready)
		}
	}
	want := models.Node{Name: "gpu", Ready: true, MemoryBytes: 16 << 30, MemoryRequested: 2 << 30, MemoryUsed: -1, CPUMillis: 4000, CPURequested: 1000, DiskFreeBytes: -1, GPUs: 2, GPUsRequested: 2, GPUMemoryBytes: 24 << 30, GPUProduct: "NVIDIA-L4", GPUOnly: true}
	if byName["gpu"] != want {
		t.Errorf("got %+v\nwant %+v", byName["gpu"], want)
	}
	if !byName["plain"].EngineImagePresent || byName["shared"].EngineImagePresent {
		t.Error("the engine image is not reported where it is")
	}
	if !byName["sliced"].GPUShared || !byName["shared"].GPUShared || byName["sliced"].GPUMemoryBytes != 0 {
		t.Error("shared GPUs not reported", byName["sliced"], byName["shared"])
	}
	nodes, err = c.ModelNodes(ctx, "", nil)
	if err != nil || nodes[3].MemoryRequested != 3<<30 || nodes[3].GPUsRequested != 3 {
		t.Fatal("without an exclusion every active pod counts", err)
	}
}

// The measured numbers come from metrics-server and the kubelet, which the fake
// clientset cannot serve.
func TestModelNodesMeasuredUse(t *testing.T) {
	const gib = int64(1) << 30
	own := enginePod("engine-1")
	own.UID, own.Spec.NodeName = "pod-uid", "node-a"
	missing, stopped := false, false
	loading := enginePod("engine-2")
	loading.Namespace, loading.UID = Namespace("loading-app"), "loading-uid"
	loading.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("6Gi"), corev1.ResourceCPU: resource.MustParse("1")}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		now := metav1.Now()
		switch r.URL.Path {
		case "/api/v1/nodes":
			_ = json.NewEncoder(w).Encode(corev1.NodeList{Items: []corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}}})
		case "/api/v1/pods":
			pods := []corev1.Pod{own, loading}
			if stopped {
				pods[0].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}
			}
			_ = json.NewEncoder(w).Encode(corev1.PodList{Items: pods})
		case "/apis/metrics.k8s.io/v1beta1/nodes":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": "node-a"}, "timestamp": now, "usage": map[string]string{"cpu": "1", "memory": "8Gi"}}}})
		case "/api/v1/nodes/node-a/proxy/stats/summary":
			pods := []any{map[string]any{"podRef": map[string]any{"name": loading.Name, "namespace": loading.Namespace, "uid": "loading-uid"}, "containers": []any{map[string]any{"name": "app", "cpu": map[string]any{"time": now, "usageNanoCores": 1}, "memory": map[string]any{"time": now, "workingSetBytes": gib}}}}}
			if !missing && !stopped {
				pods = append(pods, map[string]any{"podRef": map[string]any{"name": own.Name, "namespace": own.Namespace, "uid": "pod-uid"}, "containers": []any{map[string]any{"name": "app", "cpu": map[string]any{"time": now, "usageNanoCores": 1}, "memory": map[string]any{"time": now, "workingSetBytes": 5 * gib}}}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"node": map[string]any{"nodeName": "node-a", "fs": map[string]any{"availableBytes": 90 * gib}, "runtime": map[string]any{"imageFs": map[string]any{"availableBytes": 40 * gib}}}, "pods": pods})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	kube, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{kube: kube}
	read := func(exclude string, reserved ...models.Reservation) models.Node {
		t.Helper()
		nodes, err := c.ModelNodes(context.Background(), exclude, reserved)
		if err != nil || len(nodes) != 1 {
			t.Fatal(nodes, err)
		}
		return nodes[0]
	}
	if n := read(""); n.MemoryUsed != 8*gib || n.DiskFreeBytes != 40*gib {
		t.Fatal("measured use", n)
	}
	if n := read("engine-app"); n.MemoryUsed != 3*gib {
		t.Fatal("the application's own use was not left out", n)
	}
	// Three running models: this one, one that is loading, and one without a pod.
	reserved := []models.Reservation{
		{ApplicationID: "engine-app", Node: "node-a", MemoryBytes: 7 * gib, CPUMillis: 1000, GPUs: 1},
		{ApplicationID: "loading-app", Node: "node-a", MemoryBytes: 6 * gib, CPUMillis: 1000},
		{ApplicationID: "waiting-app", Node: "node-a", MemoryBytes: 2 * gib, CPUMillis: 500, GPUs: 1},
		{ApplicationID: "elsewhere", Node: "node-z", MemoryBytes: 64 * gib},
	}
	if n := read("engine-app", reserved...); n.MemoryUsed != 3*gib || n.MemoryPromised != (6-1+2)*gib || n.MemoryRequested != (6+2)*gib || n.CPURequested != 1500 || n.GPUsRequested != 1 {
		t.Fatalf("other models' promises: %+v", n)
	}
	if n := read("", reserved...); n.MemoryUsed != 8*gib || n.MemoryPromised != (7-5+6-1+2)*gib || n.MemoryRequested != (7+6+2)*gib || n.GPUsRequested != 2 {
		t.Fatalf("every model's promise: %+v", n)
	}
	missing = true
	if n := read("engine-app"); n.MemoryUsed != -1 {
		t.Fatal("a missing sample was treated as zero use", n)
	}
	if n := read("", reserved[0]); n.MemoryUsed != 8*gib || n.MemoryPromised != 7*gib {
		t.Fatalf("an engine without a sample keeps its whole promise: %+v", n)
	}
	// After an out-of-memory kill nothing is running, so nothing is in use and
	// the model can be planned again.
	stopped = true
	if n := read("engine-app"); n.MemoryUsed != 8*gib {
		t.Fatal("a stopped container blocked the measurement", n)
	}
	missing, stopped = false, false
	if free, err := c.ModelNodeDiskFree(context.Background(), "node-a"); err != nil || free != 40*gib {
		t.Fatal(free, err)
	}
	for _, name := range []string{"", "node-b", "../../secrets"} {
		if free, err := c.ModelNodeDiskFree(context.Background(), name); err == nil || free != -1 {
			t.Fatal(name, free, err)
		}
	}
}

// A deleted key works until the gateway is replaced, so a full server may not
// stop that. Anything else still needs the capacity.
func TestPreflightNeverHoldsUpAGatewayReplacement(t *testing.T) {
	config, err := models.GatewayConfig(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	app, err := models.GatewayApplicationSpec(config, false, "")
	if err != nil {
		t.Fatal(err)
	}
	target := Target{Project: models.GatewayProject, Environment: models.GatewayEnvironment, ApplicationID: "gateway-app", Spec: app}
	pod := func(name, namespace string, labels map[string]string, cpu, memory string) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels}, Status: corev1.PodStatus{Phase: corev1.PodRunning},
			Spec: corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory)}}}}}}
	}
	gateway := pod("gateway", Namespace(target.ApplicationID), labelsFor(target, models.GatewayService), "1", "1Gi")
	pods := []corev1.Pod{pod("busy", "other", nil, "4", "16Gi")}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/nodes":
			_ = json.NewEncoder(w).Encode(corev1.NodeList{Items: []corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}, Status: corev1.NodeStatus{
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}, Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("16Gi")}}}}})
		case "/api/v1/pods":
			_ = json.NewEncoder(w).Encode(corev1.PodList{Items: pods})
		case "/api/v1/nodes/node-a/proxy/stats/summary":
			_ = json.NewEncoder(w).Encode(map[string]any{"node": map[string]any{"fs": map[string]any{"availableBytes": 1 << 30}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	kube, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{kube: kube}
	blocked := func(target Target) []string {
		t.Helper()
		report, err := c.Preflight(context.Background(), target)
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, check := range report.Checks {
			if check.Status == "blocked" {
				codes = append(codes, check.Code)
			}
		}
		return codes
	}
	if got := blocked(target); !reflect.DeepEqual(got, []string{"resources", "disk"}) {
		t.Fatal("a first gateway needs capacity", got)
	}
	pods = append(pods, gateway)
	if got := blocked(target); got != nil {
		t.Fatal("a full server blocks the replacement", got)
	}
	target.Project = "production"
	if got := blocked(target); !reflect.DeepEqual(got, []string{"resources", "disk"}) {
		t.Fatal("another application skips the check", got)
	}
}

func TestModelPodReportsWhyItFails(t *testing.T) {
	ctx := context.Background()
	owner := Target{ApplicationID: "engine-app"}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace("engine-app"), Labels: labelsFor(owner, "")}}
	read := func(objects ...runtime.Object) ModelPod {
		t.Helper()
		got, err := (&Client{kube: fake.NewClientset(objects...)}).ModelPod(ctx, "engine-app", models.EngineService)
		if err != nil || got.ObservedAt.IsZero() {
			t.Fatal(got, err)
		}
		return got
	}
	if read().Exists || read(ns).Exists {
		t.Fatal("a missing pod exists")
	}
	killed := enginePod("killed")
	killed.UID = "uid-1"
	killed.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	killed.Status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", RestartCount: 3, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: strings.Repeat("x", 5000)}}, LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}}
	got := read(ns, &killed)
	if !got.Exists || got.Ready || got.UID != "uid-1" || got.Node != "node-a" || got.Restarts != 3 || got.LastReason != "OOMKilled" || got.LastExit != 137 || got.Waiting != "CrashLoopBackOff" || len(got.Message) > 1100 {
		t.Fatalf("%+v", got)
	}
	newer := enginePod("newer")
	newer.UID, newer.CreationTimestamp = "uid-2", metav1.Now()
	newer.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if got = read(ns, &killed, &newer); !got.Ready || got.UID != "uid-2" || got.LastReason != "" || got.Waiting != "" {
		t.Fatalf("%+v", got)
	}
	newer.DeletionTimestamp, newer.Finalizers = ptr(metav1.Now()), []string{"test/hold"}
	if got = read(ns, &killed, &newer); got.UID != "uid-1" {
		t.Fatal("a terminating pod hid the current one")
	}
	pending := enginePod("pending")
	pending.Status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/1 nodes are available"}}}
	if got = read(ns, &pending); got.Waiting != "Unschedulable" || got.Message == "" {
		t.Fatalf("%+v", got)
	}
	foreign := ns.DeepCopy()
	foreign.Labels = nil
	if _, err := (&Client{kube: fake.NewClientset(foreign, &killed)}).ModelPod(ctx, "engine-app", models.EngineService); err == nil {
		t.Fatal("read a pod in a namespace Hakopod does not own")
	}
}
