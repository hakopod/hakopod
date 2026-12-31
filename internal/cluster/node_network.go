package cluster

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const isolationGateName = "wait-for-isolation"

// externalEgressExceptions are never reachable through the external egress rule.
var externalEgressExceptions = []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4"}

// interfaceAddresses is replaced in tests, which must not depend on their machine.
var interfaceAddresses = func() ([]string, error) {
	// The installed service may not open the netlink socket net.InterfaceAddrs
	// needs, so read the kernel's own table where there is one.
	table, err := os.ReadFile("/proc/net/fib_trie")
	if err == nil {
		return routedAddresses(string(table)), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	addresses, err := net.InterfaceAddrs()
	var found []string
	for _, address := range addresses {
		if network, ok := address.(*net.IPNet); ok {
			found = append(found, network.IP.String())
		}
	}
	return found, err
}

// routedAddresses returns the machine's own addresses from /proc/net/fib_trie,
// where each address stands on the line before its "/32 host LOCAL".
func routedAddresses(table string) []string {
	var found []string
	address := ""
	for line := range strings.Lines(table) {
		line = strings.TrimSpace(line)
		if leaf, ok := strings.CutPrefix(line, "|-- "); ok {
			address = leaf
		} else if line == "/32 host LOCAL" {
			found = append(found, address)
		}
	}
	return found
}

// resolveNodeNetwork reads what a workload's isolation depends on: the public
// addresses of the nodes, and the cluster DNS service that tells whether a
// pod's network rules are in force. A shared workload runtime brings its own
// denied networks and is left alone.
func (c *Client) resolveNodeNetwork(ctx context.Context, t *Target) error {
	t.nodeAddresses, t.clusterDNS, t.clusterAPI = nil, "", ""
	if t.policy != nil {
		return nil
	}
	var err error
	if t.nodeAddresses, err = c.publicNodeAddresses(ctx); err != nil {
		return err
	}
	dns, err := c.kube.CoreV1().Services("kube-system").Get(ctx, "kube-dns", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the cluster DNS service: %w", err)
	}
	ports := map[int32]bool{}
	for _, port := range dns.Spec.Ports {
		if port.Protocol == corev1.ProtocolTCP || port.Protocol == "" {
			ports[port.Port] = true
		}
	}
	// Without the metrics port there is nothing that the rules visibly block.
	if address, err := netip.ParseAddr(dns.Spec.ClusterIP); err == nil && address.Is4() && ports[53] && ports[9153] {
		t.clusterDNS = address.String()
	}
	// A pod's own environment may name another service of this name.
	api, err := c.kube.CoreV1().Services("default").Get(ctx, "kubernetes", metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("read the Kubernetes API service: %w", err)
	}
	if err == nil {
		t.clusterAPI = api.Spec.ClusterIP
	}
	return nil
}

// publicNodeAddresses returns the nodes' own public IPv4 addresses, sorted. The
// external egress rule already leaves out every private one. A server often has
// a private node address and a public one Kubernetes does not know, so the
// interfaces of the machine this process runs on count too.
func (c *Client) publicNodeAddresses(ctx context.Context) ([]string, error) {
	nodes, err := c.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 201})
	if err != nil {
		return nil, fmt.Errorf("read node addresses: %w", err)
	}
	if nodes.Continue != "" || len(nodes.Items) > 200 {
		return nil, fmt.Errorf("network isolation supports at most 200 nodes")
	}
	var found []string
	for _, node := range nodes.Items {
		for _, address := range node.Status.Addresses {
			if address.Type == corev1.NodeInternalIP || address.Type == corev1.NodeExternalIP {
				found = append(found, address.Address)
			}
		}
	}
	local, err := interfaceAddresses()
	if err != nil {
		return nil, fmt.Errorf("read the server's own addresses: %w", err)
	}
	return publicAddresses(append(found, local...)), nil
}

func publicAddresses(found []string) []string {
	var public []string
	for _, raw := range found {
		address, err := netip.ParseAddr(raw)
		if err != nil || !address.Unmap().Is4() {
			continue
		}
		address = address.Unmap()
		if !slices.ContainsFunc(externalEgressExceptions, func(raw string) bool { return netip.MustParsePrefix(raw).Contains(address) }) {
			public = append(public, address.String())
		}
	}
	slices.Sort(public)
	return slices.Compact(public)
}

// nodePorts are the ports of a node that workloads with external egress may
// use: all except the ones that control the cluster. Those are etcd, the
// Kubernetes API, the kubelet and its neighbours, and the unauthenticated
// Flannel tunnel, which would lead around every rule.
func nodePorts() []networkingv1.NetworkPolicyPort {
	var ports []networkingv1.NetworkPolicyPort
	add := func(protocol corev1.Protocol, first, last int32) {
		ports = append(ports, networkingv1.NetworkPolicyPort{Protocol: &protocol, Port: ptr(intstr.FromInt32(first)), EndPort: &last})
	}
	add(corev1.ProtocolTCP, 1, 2378) // 2379-2381 etcd
	add(corev1.ProtocolTCP, 2382, 6442)
	add(corev1.ProtocolTCP, 6445, 10247) // 6443-6444 API, 10248-10260 kubelet and controllers
	add(corev1.ProtocolTCP, 10261, 65535)
	add(corev1.ProtocolUDP, 1, 8471) // 8472 Flannel
	add(corev1.ProtocolUDP, 8473, 65535)
	return ports
}

// limitNodeEgress takes the nodes' public addresses out of the external egress
// rule and gives them a rule of their own without the ports in nodePorts. It
// replaces what an earlier call added, so it also follows changed addresses.
func limitNodeEgress(policy *networkingv1.NetworkPolicySpec, addresses []string) {
	ports, previous := nodePorts(), map[string]bool{}
	external := false
	for _, rule := range policy.Egress {
		if reflect.DeepEqual(rule.Ports, ports) {
			for _, peer := range rule.To {
				if peer.IPBlock != nil {
					previous[peer.IPBlock.CIDR] = true
				}
			}
		}
	}
	policy.Egress = slices.DeleteFunc(policy.Egress, func(rule networkingv1.NetworkPolicyEgressRule) bool { return reflect.DeepEqual(rule.Ports, ports) })
	var peers []networkingv1.NetworkPolicyPeer
	for _, rule := range policy.Egress {
		for _, peer := range rule.To {
			if peer.IPBlock == nil || peer.IPBlock.CIDR != "0.0.0.0/0" || len(rule.Ports) != 0 {
				continue
			}
			external = true
			except := slices.DeleteFunc(slices.Clone(peer.IPBlock.Except), func(cidr string) bool { return previous[cidr] })
			for _, address := range addresses {
				if cidr := address + "/32"; !slices.Contains(except, cidr) {
					except = append(except, cidr)
					if !slices.ContainsFunc(peers, func(p networkingv1.NetworkPolicyPeer) bool { return p.IPBlock.CIDR == cidr }) {
						peers = append(peers, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: cidr}})
					}
				}
			}
			peer.IPBlock.Except = except
		}
	}
	if external && len(peers) > 0 {
		policy.Egress = append(policy.Egress, networkingv1.NetworkPolicyEgressRule{To: peers, Ports: ports})
	}
}

// RefreshNodeEgress brings the policies of running services up to date with the
// nodes' addresses. Without it a new node address would count as external until
// the next deployment of each application.
func (c *Client) RefreshNodeEgress(ctx context.Context) error {
	if c == nil || c.CloudMode() || c.options.WorkloadPolicy != nil {
		return nil
	}
	addresses, err := c.publicNodeAddresses(ctx)
	if err != nil {
		return err
	}
	var failed error
	options := metav1.ListOptions{LabelSelector: managedBy + "=hakopod," + ownerKey + "," + serviceKey + ",!" + gitlabActionsSlotLabel, Limit: 200}
	for {
		list, err := c.kube.NetworkingV1().NetworkPolicies("").List(ctx, options)
		if err != nil {
			return fmt.Errorf("read network policies: %w", err)
		}
		for i := range list.Items {
			current := &list.Items[i]
			if current.DeletionTimestamp != nil || current.Name != "hakopod-service-"+current.Labels[serviceKey] {
				continue
			}
			wanted := current.DeepCopy()
			limitNodeEgress(&wanted.Spec, addresses)
			if reflect.DeepEqual(wanted.Spec, current.Spec) {
				continue
			}
			// A conflict means that a deployment just wrote the policy itself.
			if _, err := c.kube.NetworkingV1().NetworkPolicies(current.Namespace).Update(ctx, wanted, metav1.UpdateOptions{}); err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
				failed = fmt.Errorf("limit access to nodes in %s: %w", current.Namespace, err)
			}
		}
		if options.Continue = list.Continue; options.Continue == "" {
			return failed
		}
	}
}

// configureIsolationGate holds a pod's own containers, sidecars included, back
// until its network rules are in force. K3s adds them only after the pod starts.
func configureIsolationGate(t Target, template *corev1.PodTemplateSpec) {
	if t.clusterDNS == "" {
		return
	}
	// With a second container, kubectl exec and logs would otherwise print which
	// one they chose, into the output that scripts read.
	if template.Annotations == nil {
		template.Annotations = map[string]string{}
	}
	template.Annotations["kubectl.kubernetes.io/default-container"] = "app"
	pod := &template.Spec
	pod.InitContainers = append([]corev1.Container{{
		Name: isolationGateName, Image: hostTerminalImage, ImagePullPolicy: corev1.PullIfNotPresent,
		Command: []string{"/bin/sh", "-ec", actionsIsolation, isolationGateName, t.clusterDNS, t.clusterAPI},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi"), corev1.ResourceEphemeralStorage: resource.MustParse("1Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("32Mi"), corev1.ResourceEphemeralStorage: resource.MustParse("16Mi")},
		},
		SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptr(false), ReadOnlyRootFilesystem: ptr(true), RunAsNonRoot: ptr(true), RunAsUser: ptr(int64(65534)),
			Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}, SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
	}}, pod.InitContainers...)
}
