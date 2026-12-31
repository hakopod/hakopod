package cluster

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func init() { interfaceAddresses = func() ([]string, error) { return nil, nil } }

// reaches answers for the policy's address rules only.
func reaches(policy *networkingv1.NetworkPolicy, address string, protocol corev1.Protocol, port int32) bool {
	for _, rule := range policy.Spec.Egress {
		to := slices.ContainsFunc(rule.To, func(p networkingv1.NetworkPolicyPeer) bool {
			return p.IPBlock != nil && (p.IPBlock.CIDR == address+"/32" || p.IPBlock.CIDR == "0.0.0.0/0" && !slices.Contains(p.IPBlock.Except, address+"/32"))
		})
		if to && (len(rule.Ports) == 0 || slices.ContainsFunc(rule.Ports, func(p networkingv1.NetworkPolicyPort) bool {
			last := p.Port.IntVal
			if p.EndPort != nil {
				last = *p.EndPort
			}
			return *p.Protocol == protocol && p.Port.IntVal <= port && port <= last
		})) {
			return true
		}
	}
	return false
}

func servicePolicy(t *testing.T, target Target, name string) *networkingv1.NetworkPolicy {
	t.Helper()
	for _, policy := range policies(target) {
		if policy.Labels[serviceKey] == name {
			return policy
		}
	}
	t.Fatal("no policy for", name)
	return nil
}

func TestExternalEgressLeavesOutClusterPortsOfNodes(t *testing.T) {
	target := testTarget(t)
	before := servicePolicy(t, target, "web")
	target.nodeAddresses = []string{"198.51.100.7", "203.0.113.10"}
	policy := servicePolicy(t, target, "web")
	for _, node := range target.nodeAddresses {
		if !reaches(before, node, corev1.ProtocolTCP, 6443) {
			t.Fatal("the fixture has no external egress")
		}
		for _, port := range []int32{2379, 2380, 2381, 6443, 6444, 10248, 10250, 10257, 10260} {
			if reaches(policy, node, corev1.ProtocolTCP, port) {
				t.Fatal("reaches", node, port)
			}
		}
		if reaches(policy, node, corev1.ProtocolUDP, 8472) {
			t.Fatal("reaches the Flannel tunnel of", node)
		}
		// An application may use anything else on the machine, such as its own public domain.
		for _, port := range []int32{1, 80, 443, 2378, 2382, 6442, 6445, 8443, 10247, 10261, 65535} {
			if !reaches(policy, node, corev1.ProtocolTCP, port) {
				t.Fatal("lost", node, port)
			}
		}
		if !reaches(policy, node, corev1.ProtocolUDP, 51820) {
			t.Fatal("lost UDP to", node)
		}
	}
	if !reaches(policy, "198.51.100.99", corev1.ProtocolTCP, 6443) {
		t.Fatal("another cluster's API must stay reachable")
	}
	// Following changed addresses gives the same policy as a new deployment.
	limitNodeEgress(&policy.Spec, []string{"203.0.113.10", "203.0.113.11"})
	target.nodeAddresses = []string{"203.0.113.10", "203.0.113.11"}
	if !reflect.DeepEqual(policy.Spec, servicePolicy(t, target, "web").Spec) {
		t.Fatalf("%+v", policy.Spec.Egress)
	}
	limitNodeEgress(&policy.Spec, nil)
	if !reflect.DeepEqual(policy.Spec, before.Spec) {
		t.Fatal("removed addresses left something behind")
	}
}

func TestInternalServiceGetsNoRuleForNodes(t *testing.T) {
	target := testTarget(t)
	target.Spec.Networks = map[string]spec.Network{"private": {Internal: true}}
	web := target.Spec.Services["web"]
	web.Networks = []string{"private"}
	target.Spec.Services["web"] = web
	target.nodeAddresses = []string{"203.0.113.10"}
	if reaches(servicePolicy(t, target, "web"), "203.0.113.10", corev1.ProtocolTCP, 443) {
		t.Fatal("an internal service reaches a node")
	}
}

func TestPublicAddresses(t *testing.T) {
	got := publicAddresses([]string{"10.0.0.4", "203.0.113.10", "127.0.0.1", "172.20.0.2", "100.64.1.1", "2001:db8::1", "::ffff:198.51.100.7", "203.0.113.10", "host", "169.254.1.1"})
	if !reflect.DeepEqual(got, []string{"198.51.100.7", "203.0.113.10"}) {
		t.Fatal(got)
	}
}

// The server's public address is often one that Kubernetes does not list.
func TestNodeAddressesIncludeTheServersOwnInterfaces(t *testing.T) {
	restore := interfaceAddresses
	t.Cleanup(func() { interfaceAddresses = restore })
	interfaceAddresses = func() ([]string, error) { return []string{"10.0.0.4", "198.51.100.7"}, nil }
	node, _ := isolationObjects()
	got, err := (&Client{kube: fake.NewClientset(node)}).publicNodeAddresses(t.Context())
	if err != nil || !reflect.DeepEqual(got, []string{"198.51.100.7", "203.0.113.10"}) {
		t.Fatal(err, got)
	}
	// Leaving them out would open the ports again until the next refresh.
	interfaceAddresses = func() ([]string, error) { return nil, errors.New("not readable") }
	if got, err := (&Client{kube: fake.NewClientset(node)}).publicNodeAddresses(t.Context()); err == nil {
		t.Fatal("an unreadable interface list passed as", got)
	}
}

func TestRoutedAddresses(t *testing.T) {
	got := routedAddresses(`Main:
  +-- 0.0.0.0/0 3 0 5
     |-- 0.0.0.0
        /0 universe UNICAST
     |-- 198.51.100.0
        /24 link UNICAST
Local:
  +-- 0.0.0.0/0 2 0 2
     +-- 127.0.0.0/8 2 0 2
        |-- 127.0.0.0
           /8 host LOCAL
        |-- 127.0.0.1
           /32 host LOCAL
     |-- 198.51.100.7
        /32 host LOCAL
     |-- 198.51.100.255
        /32 link BROADCAST
`)
	if !reflect.DeepEqual(got, []string{"127.0.0.1", "198.51.100.7"}) {
		t.Fatal(got)
	}
}

func isolationObjects() (*corev1.Node, *corev1.Service) {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: "198.51.100.1"}, {Type: corev1.NodeInternalIP, Address: "203.0.113.10"}}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kube-dns", Namespace: "kube-system"}, Spec: corev1.ServiceSpec{ClusterIP: "10.43.0.10", Ports: []corev1.ServicePort{{Port: 53, Protocol: corev1.ProtocolUDP}, {Port: 53, Protocol: corev1.ProtocolTCP}, {Port: 9153, Protocol: corev1.ProtocolTCP}}}}
}

// Running services follow a changed node address without a new deployment.
func TestRefreshNodeEgressUpdatesRunningServices(t *testing.T) {
	node, _ := isolationObjects()
	target := testTarget(t)
	old, foreign := servicePolicy(t, target, "web"), servicePolicy(t, target, "web")
	foreign.Name = "someone-elses"
	kube := fake.NewClientset(node, old, foreign)
	c := &Client{kube: kube}
	read := func(name string) *networkingv1.NetworkPolicy {
		policy, err := kube.NetworkingV1().NetworkPolicies(old.Namespace).Get(t.Context(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return policy
	}
	for range 2 {
		if err := c.RefreshNodeEgress(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if policy := read(old.Name); reaches(policy, "203.0.113.10", corev1.ProtocolTCP, 6443) || !reaches(policy, "203.0.113.10", corev1.ProtocolTCP, 443) {
		t.Fatalf("%+v", policy.Spec.Egress)
	}
	if !reflect.DeepEqual(read(foreign.Name).Spec, foreign.Spec) {
		t.Fatal("changed a policy that is not Hakopod's")
	}
	updates := 0
	for _, action := range kube.Actions() {
		if action.GetVerb() == "update" {
			updates++
		}
	}
	if updates != 1 {
		t.Fatal(updates, "updates")
	}
	// A shared workload runtime owns its policies.
	c.options.WorkloadPolicy = func(context.Context, string, string, spec.Application) (WorkloadPolicy, error) {
		return WorkloadPolicy{}, nil
	}
	kube.ClearActions()
	if err := c.RefreshNodeEgress(t.Context()); err != nil || len(kube.Actions()) != 0 {
		t.Fatal(err, kube.Actions())
	}
}

func TestWorkloadsWaitForIsolation(t *testing.T) {
	node, dns := isolationObjects()
	target := testTarget(t)
	web := target.Spec.Services["web"]
	web.Sidecars = []spec.Sidecar{{Name: "side", Image: hostTerminalImage, CPU: "10m", Memory: "16Mi"}}
	target.Spec.Services["web"] = web
	api := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"}, Spec: corev1.ServiceSpec{ClusterIP: "10.43.0.1"}}
	c := &Client{kube: fake.NewClientset(node, dns, api)}
	if err := c.resolveNodeNetwork(t.Context(), &target); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(target.nodeAddresses, []string{"203.0.113.10"}) {
		t.Fatal(target.nodeAddresses)
	}
	template := deployment(target, "web", web, time.Minute).Spec.Template
	if template.Annotations["kubectl.kubernetes.io/default-container"] != "app" {
		t.Fatal(template.Annotations)
	}
	pod := template.Spec
	if len(pod.InitContainers) != 2 || pod.InitContainers[1].Name != "side" {
		t.Fatalf("%+v", pod.InitContainers)
	}
	gate := pod.InitContainers[0]
	if gate.Name != isolationGateName || gate.RestartPolicy != nil || !reflect.DeepEqual(gate.Command, []string{"/bin/sh", "-ec", actionsIsolation, isolationGateName, "10.43.0.10", "10.43.0.1"}) || len(gate.Env) != 0 || len(gate.VolumeMounts) != 0 || !*gate.SecurityContext.RunAsNonRoot {
		t.Fatalf("%+v", gate)
	}
	for name, change := range map[string]func(*Target){
		"without a DNS metrics port": func(*Target) { dns.Spec.Ports = dns.Spec.Ports[:2] },
		"with a workload policy":     func(t *Target) { t.policy = &WorkloadPolicy{} },
	} {
		t.Run(name, func(t *testing.T) {
			target := target
			change(&target)
			c := &Client{kube: fake.NewClientset(node, dns)}
			if err := c.resolveNodeNetwork(t.Context(), &target); err != nil || target.clusterDNS != "" {
				t.Fatal(err, target.clusterDNS)
			}
			if pod := deployment(target, "web", web, time.Minute).Spec.Template.Spec; len(pod.InitContainers) != 1 {
				t.Fatalf("%+v", pod.InitContainers)
			}
		})
	}
}

// reachesNode tells whether any of the application's policies in the cluster
// opens the Kubernetes API on the node of isolationObjects.
func reachesNode(t *testing.T, c *Client, target Target, name string) bool {
	t.Helper()
	policy, err := c.kube.NetworkingV1().NetworkPolicies(Namespace(target.ApplicationID)).Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reaches(policy, "203.0.113.10", corev1.ProtocolTCP, 443) {
		t.Fatal("no external egress to test")
	}
	return reaches(policy, "203.0.113.10", corev1.ProtocolTCP, 6443)
}

// conflictOnce makes the first write of each kind collide with another writer.
func conflictOnce(kube *fake.Clientset) map[string]int {
	calls := map[string]int{}
	for _, verb := range []string{"update", "delete"} {
		kube.PrependReactor(verb, "networkpolicies", func(ktesting.Action) (bool, runtime.Object, error) {
			calls[verb]++
			if calls[verb] == 1 {
				return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "networkpolicies"}, "policy", errors.New("changed"))
			}
			return false, nil, nil
		})
	}
	return calls
}

func TestDeployAppliesIsolationAndSurvivesTheRefresh(t *testing.T) {
	node, dns := isolationObjects()
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	node.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("16Gi")}
	target := testTarget(t)
	removed := servicePolicy(t, target, "web")
	removed.Name, removed.UID, removed.Labels = "hakopod-service-gone", "gone", labelsFor(target, "gone")
	kube := fake.NewClientset(node, dns, servicePolicy(t, target, "web"), removed)
	calls := conflictOnce(kube)
	c := &Client{kube: kube, options: Options{AppDomain: "apps.example.com", IngressClass: "haproxy", RolloutTimeout: time.Second}}
	// Nothing runs the pods here, so the rollout itself does not finish.
	_, _ = c.Deploy(t.Context(), target, nil)
	if reachesNode(t, c, target, "hakopod-service-web") {
		t.Fatal("the deployed policy opens the Kubernetes API of a node")
	}
	if _, err := kube.NetworkingV1().NetworkPolicies(removed.Namespace).Get(t.Context(), removed.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("the policy of a removed service stayed", err)
	}
	if calls["update"] < 2 || calls["delete"] != 2 {
		t.Fatal(calls)
	}
	deployments, err := kube.AppsV1().Deployments(Namespace(target.ApplicationID)).List(t.Context(), metav1.ListOptions{})
	if err != nil || len(deployments.Items) == 0 {
		t.Fatal(err, "nothing deployed")
	}
	for _, d := range deployments.Items {
		if pod := d.Spec.Template.Spec; len(pod.InitContainers) == 0 || pod.InitContainers[0].Name != isolationGateName {
			t.Fatal(d.Name, "does not wait for isolation")
		}
	}
}

func TestInvocationsWaitForIsolation(t *testing.T) {
	c, r, input := invocationTest(t)
	node, dns := isolationObjects()
	for _, object := range []runtime.Object{node, dns} {
		if err := c.kube.(*fake.Clientset).Tracker().Add(object); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.StartInvocation(t.Context(), r, input, nil); err != nil {
		t.Fatal(err)
	}
	job, err := c.kube.BatchV1().Jobs(Namespace(r.ApplicationID)).Get(t.Context(), invocationJobName(r.ID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pod := job.Spec.Template.Spec; len(pod.InitContainers) == 0 || pod.InitContainers[0].Name != isolationGateName {
		t.Fatalf("%+v", pod.InitContainers)
	}
}

func TestExternalDatabaseRefreshKeepsNodesClosed(t *testing.T) {
	node, _ := isolationObjects()
	target, _, connection := externalPolicyFixture(t)
	target.policy = nil
	kube := fake.NewClientset(node, servicePolicy(t, target, "api"))
	calls := conflictOnce(kube)
	c := &Client{kube: kube}
	c.SetDatabaseBindingResolver(func(context.Context, string, string, spec.Application) (map[string]map[string]DatabaseConnection, error) {
		return map[string]map[string]DatabaseConnection{"api": {"DATABASE_URL": connection}}, nil
	})
	if err := c.RefreshExternalDatabaseEgress(t.Context(), target, nil, "api"); err != nil {
		t.Fatal(err)
	}
	if reachesNode(t, c, target, "hakopod-service-api") || calls["update"] != 2 {
		t.Fatal("the refreshed policy opens the Kubernetes API of a node, or was not retried", calls)
	}
}

// Runners start only if their stored policies match, node addresses included.
func TestActionsPoliciesFollowNodeAddresses(t *testing.T) {
	give := func(t *testing.T, c *Client) {
		t.Helper()
		node, err := c.kube.CoreV1().Nodes().Get(t.Context(), "development-node", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		node.Status.Addresses = append(node.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: "203.0.113.10"})
		if _, err := c.kube.CoreV1().Nodes().Update(t.Context(), node, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("gitlab", func(t *testing.T) {
		target, service, registration, native := gitlabActionsDevelopmentFixture(t)
		stored := target
		stored.nodeAddresses = []string{"203.0.113.10"}
		c, _ := gitlabActionsDevelopmentClient(t, stored)
		give(t, c)
		if err := c.SaveGitLabActionsConfig(t.Context(), target, "runner", gitlabActionsFixtureSlot, service, registration, native); err != nil {
			t.Fatal(err)
		}
		if err := c.StartGitLabActionsPod(t.Context(), target, "runner", gitlabActionsFixtureSlot, service, registration, native); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("bitbucket", func(t *testing.T) {
		target, service, registration, native := bitbucketActionsDevelopmentFixture(t)
		stored := target
		stored.nodeAddresses = []string{"203.0.113.10"}
		c, _ := gitlabActionsDevelopmentClient(t, stored)
		give(t, c)
		if err := c.SaveBitbucketActionsConfig(t.Context(), target, "runner", bitbucketActionsFixtureSlot, service, registration, native); err != nil {
			t.Fatal(err)
		}
		if err := c.StartBitbucketActionsPod(t.Context(), target, "runner", bitbucketActionsFixtureSlot, service, registration, native); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("gitlab slot", func(t *testing.T) {
		c, target, native := managedActionsNetworkFixture(t)
		native.ControlPlaneTrust = nil // with it, all of a node is closed already
		give(t, c)
		if err := c.RefreshGitLabActionsNetwork(t.Context(), target, "runner", gitlabActionsFixtureSlot, native); err != nil {
			t.Fatal(err)
		}
		if reachesNode(t, c, target, "actions-"+gitlabActionsFixtureSlot) {
			t.Fatal("the slot policy opens the Kubernetes API of a node")
		}
	})
}
