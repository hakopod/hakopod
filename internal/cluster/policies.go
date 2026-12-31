package cluster

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"
)

func labelsFor(t Target, service string) map[string]string {
	labels := map[string]string{managedBy: "hakopod", ownerKey: ownerID(t.ApplicationID)}
	if service != "" {
		labels[serviceKey] = service
	}
	return labels
}

func selectorFor(t Target, service string) metav1.LabelSelector {
	return metav1.LabelSelector{MatchLabels: labelsFor(t, service)}
}

func owned(meta metav1.Object, t Target) error {
	if meta.GetLabels()[managedBy] != "hakopod" || meta.GetLabels()[ownerKey] != ownerID(t.ApplicationID) {
		return fmt.Errorf("refusing to mutate unowned %s/%s", meta.GetNamespace(), meta.GetName())
	}
	return nil
}

func networkKey(name string) string { return "hakopod.io/net-" + name }

// policies allows only declared service ports between members of a shared
// network. Both source egress and destination ingress must permit the flow.
func policies(t Target) []*networkingv1.NetworkPolicy {
	ns := Namespace(t.ApplicationID)
	policies := []*networkingv1.NetworkPolicy{{
		ObjectMeta: metav1.ObjectMeta{Name: "hakopod-default-deny", Namespace: ns, Labels: labelsFor(t, "")},
		Spec:       networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{}, PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}},
	}}
	for _, name := range spec.Names(t.Spec) {
		svc := t.Spec.Services[name]
		policy := &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "hakopod-service-" + name, Namespace: ns, Labels: labelsFor(t, name)},
			Spec:       networkingv1.NetworkPolicySpec{PodSelector: selectorFor(t, name), PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}},
		}
		// GitLab slots use their original per-slot policy. Service rotation must
		// never grant a draining GitLab manager the new service's network access.
		// Other providers retain the ordinary service policy until they have
		// their own qualified slot policy and lifecycle.
		policy.Spec.PodSelector.MatchExpressions = []metav1.LabelSelectorRequirement{{Key: gitlabActionsProviderLabel, Operator: metav1.LabelSelectorOpNotIn, Values: []string{"gitlab"}}}
		// DNS is scoped to kube-dns pods, never all kube-system addresses.
		udp, tcp := corev1.ProtocolUDP, corev1.ProtocolTCP
		dnsPort := intstr.FromInt32(53)
		for variable, b := range svc.Bindings {
			if b.ManagedDatabase == "" {
				continue
			}
			connection, ok := t.databaseConnections[name][variable]
			if !ok {
				continue
			}
			ports := []networkingv1.NetworkPolicyPort{}
			for _, number := range append([]int32{connection.Port}, connection.ProtocolPorts...) {
				port := intstr.FromInt32(number)
				ports = append(ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &port})
			}
			policy.Spec.Egress = append(policy.Spec.Egress, networkingv1.NetworkPolicyEgressRule{To: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": DatabaseNamespace(b.ManagedDatabase)}}}}, Ports: ports})
		}
		dns := networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}}, PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}}}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp, Port: &dnsPort}, {Protocol: &tcp, Port: &dnsPort}},
		}
		if t.modelRuntime.URL != "" && spec.UsesModelGateway(svc) {
			policy.Spec.Egress = append(policy.Spec.Egress, modelEgressRule(modelGatewayLabel, models.GatewayPort))
		}
		policy.Spec.Egress = append(policy.Spec.Egress, dns)
		external := false
		for _, network := range svc.Networks {
			if !t.Spec.Networks[network].Internal {
				external = true
			}
		}
		for _, source := range spec.Names(t.Spec) {
			if !spec.AllowsPeer(t.Spec, source, name) {
				continue
			}
			ports := networkPorts(svc)
			if len(ports) == 0 {
				continue
			}
			selector := selectorFor(t, source)
			policy.Spec.Ingress = append(policy.Spec.Ingress, networkingv1.NetworkPolicyIngressRule{From: []networkingv1.NetworkPolicyPeer{{PodSelector: &selector}}, Ports: ports})
		}
		for _, destName := range spec.Names(t.Spec) {
			dest := t.Spec.Services[destName]
			ports := networkPorts(dest)
			if len(ports) == 0 || !spec.AllowsPeer(t.Spec, name, destName) {
				continue
			}
			selector := selectorFor(t, destName)
			policy.Spec.Egress = append(policy.Spec.Egress, networkingv1.NetworkPolicyEgressRule{
				To:    []networkingv1.NetworkPolicyPeer{{PodSelector: &selector}},
				Ports: ports,
			})
		}
		if external {
			// IPv4-only K3s is the supported installation profile. RFC1918,
			// CGNAT, metadata/link-local, loopback, multicast and reserved ranges
			// cannot be reached via the external egress exception. In particular
			// it cannot bypass per-service rules for pod or Service CIDRs.
			policy.Spec.Egress = append(policy.Spec.Egress, networkingv1.NetworkPolicyEgressRule{To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{
				CIDR: "0.0.0.0/0", Except: slices.Clone(externalEgressExceptions),
			}}}})
			// Only runners that can already reach the internet may use the mirror.
			if svc.Actions != nil {
				policy.Spec.Egress = append(policy.Spec.Egress, actionsMirrorEgress())
			}
		}
		if t.policy != nil {
			for i := range policy.Spec.Egress {
				rule := &policy.Spec.Egress[i]
				for j := range rule.To {
					if block := rule.To[j].IPBlock; block != nil {
						block.Except = append(block.Except, t.policy.DeniedEgressCIDRs...)
						for _, port := range t.policy.EgressPorts {
							rule.Ports = append(rule.Ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: ptr(intstr.FromInt32(port))})
						}
					}
				}
			}
		}
		policy.Spec.Egress = append(policy.Spec.Egress, externalDatabaseEgressRules(t, name)...)
		// These grants are resolved from trusted self-hosted configuration only.
		// They never participate in (or broaden) a Cloud workload policy.
		if t.policy == nil {
			policy.Spec.Egress = append(policy.Spec.Egress, privateEgressRules(t.privateEgress[name])...)
			if binding, granted := t.containerDaemon[name]; granted {
				policy.Spec.Egress = append(policy.Spec.Egress, containerDaemonEgressRule(binding)...)
			}
		}
		if svc.Serverless != nil && len(t.serverlessGatewayIPs) > 0 {
			peers := []networkingv1.NetworkPolicyPeer{}
			for _, ip := range t.serverlessGatewayIPs {
				peers = append(peers, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: ip + "/32"}})
			}
			policy.Spec.Ingress = append(policy.Spec.Ingress, networkingv1.NetworkPolicyIngressRule{From: peers, Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: ptr(intstr.FromInt32(svc.Port))}}})
		}
		// The ingress controller is the only public HTTP client of a service.
		publicRules := []networkingv1.NetworkPolicyIngressRule{}
		if svc.Public {
			ports := []networkingv1.NetworkPolicyPort{}
			for _, p := range spec.ServicePorts(svc) {
				public := p.Port == svc.Port
				for _, e := range svc.HTTP {
					public = public || e.Port == p.Port && p.Protocol == "TCP"
				}
				if public {
					port := intstr.FromInt32(p.TargetPort)
					ports = append(ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &port})
				}
			}
			publicRules = append(publicRules, networkingv1.NetworkPolicyIngressRule{
				From:  []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "haproxy-controller"}}, PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "kubernetes-ingress", "app.kubernetes.io/instance": "hakopod-ingress"}}}},
				Ports: ports,
			})
		}
		policy.Spec.Ingress = append(policy.Spec.Ingress, publicRules...)
		// Session namespaces of this application that name this service as
		// their egress_proxy may reach it on its port.
		for _, source := range spec.Names(t.Spec) {
			if session := t.Spec.Services[source].Session; session != nil && session.EgressProxy == name && svc.Port != 0 {
				port := intstr.FromInt32(svc.Port)
				policy.Spec.Ingress = append(policy.Spec.Ingress, networkingv1.NetworkPolicyIngressRule{
					From:  []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: labelsFor(t, source), MatchExpressions: []metav1.LabelSelectorRequirement{{Key: sandboxSessionLabel, Operator: metav1.LabelSelectorOpExists}}}, PodSelector: ptr(selectorFor(t, source))}},
					Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &port}},
				})
			}
		}
		publicTCPPolicy(svc, policy)
		virtualNetworkRules(t, svc, policy)
		// Engines and the gateway accept nothing the general rules allow, so an
		// edited specification cannot open them to another application.
		switch t.modelRuntime.Role {
		case ModelRoleEngine:
			policy.Spec.Ingress = nil
			if name == models.EngineService {
				policy.Spec.Ingress = []networkingv1.NetworkPolicyIngressRule{modelIngressRule(modelGatewayLabel, models.EnginePort)}
			}
		case ModelRoleGateway:
			policy.Spec.Ingress = nil
			policy.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{dns, modelEgressRule(modelEngineLabel, models.EnginePort)}
			if name == models.GatewayService {
				policy.Spec.Ingress = append(publicRules, modelIngressRule(modelAccessLabel, models.GatewayPort))
			}
		}
		limitNodeEgress(&policy.Spec, t.nodeAddresses)
		policies = append(policies, policy)
	}
	return policies
}

func networkPorts(service spec.Service) []networkingv1.NetworkPolicyPort {
	ports := make([]networkingv1.NetworkPolicyPort, 0, len(service.Ports)+1)
	for _, p := range spec.ServicePorts(service) {
		port := intstr.FromInt32(p.TargetPort)
		protocol := corev1.Protocol(p.Protocol)
		ports = append(ports, networkingv1.NetworkPolicyPort{Protocol: &protocol, Port: &port})
	}
	return ports
}

func shareNetwork(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func (c *Client) applyPolicies(ctx context.Context, t Target) error {
	api := c.kube.NetworkingV1().NetworkPolicies(Namespace(t.ApplicationID))
	for _, wanted := range policies(t) {
		if err := beforeStep(ctx, t); err != nil {
			return err
		}
		// RefreshNodeEgress may write the same policy at any moment.
		if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current, err := api.Get(ctx, wanted.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				_, err = api.Create(ctx, wanted, metav1.CreateOptions{})
			} else if err == nil {
				if err = owned(current, t); err != nil {
					return err
				}
				current.Spec, current.Labels = wanted.Spec, wanted.Labels
				_, err = api.Update(ctx, current, metav1.UpdateOptions{})
			}
			return err
		}); err != nil {
			return fmt.Errorf("apply network policy %s: %w", wanted.Name, err)
		}
	}
	// Remove policies belonging to removed services before any pod changes.
	items, err := api.List(ctx, metav1.ListOptions{LabelSelector: managedBy + "=hakopod," + ownerKey + "=" + ownerID(t.ApplicationID), Limit: 100})
	if err != nil {
		return err
	}
	if items.Continue != "" {
		return fmt.Errorf("too many owned network policies; manual diagnosis required")
	}
	sort.Slice(items.Items, func(i, j int) bool { return items.Items[i].Name < items.Items[j].Name })
	for _, item := range items.Items {
		if item.Labels[gitlabActionsProviderLabel] == "gitlab" && gitlabActionsSlotID.MatchString(item.Labels[gitlabActionsSlotLabel]) {
			continue
		}
		if service := item.Labels[serviceKey]; service != "" {
			if _, ok := t.Spec.Services[service]; !ok {
				if err := beforeStep(ctx, t); err != nil {
					return err
				}
				uid, version := item.UID, item.ResourceVersion
				if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
					err := api.Delete(ctx, item.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version}})
					if !apierrors.IsConflict(err) {
						return err
					}
					current, readErr := api.Get(ctx, item.Name, metav1.GetOptions{})
					if readErr != nil {
						return readErr
					}
					// Try again only for the same policy with new content.
					if current.UID != uid || owned(current, t) != nil || current.Labels[serviceKey] != service {
						return fmt.Errorf("network policy %s was replaced while removing it", item.Name)
					}
					version = current.ResourceVersion
					return err
				}); err != nil && !apierrors.IsNotFound(err) {
					return err
				}
			}
		}
	}
	return nil
}
