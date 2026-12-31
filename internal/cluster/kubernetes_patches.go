package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/hakopod/hakopod/internal/spec"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"sigs.k8s.io/yaml"
)

// A user's Kubernetes patch is applied to the object Hakopod generated, and the
// result is compared with that object. Anything the guards below do not allow
// is refused, so a field Kubernetes adds later is protected until reviewed.
// See docs/kubernetes-patches.md for the rules in prose.

// patchedAnnotationsKey lists the annotation keys a patch added or changed, so
// the next reconcile can drop them once the patch stops setting them.
const patchedAnnotationsKey = "hakopod.io/patched-annotations"

// KubernetesPatchError names the service, object and field of a refused patch.
type KubernetesPatchError struct{ Service, Object, Reason string }

func (e *KubernetesPatchError) Error() string {
	return fmt.Sprintf("%s: kubernetes.%s patch refused: %s", e.Service, e.Object, e.Reason)
}

func strategicPatch[T any](generated *T, text string) (*T, error) {
	patch, err := spec.ParseKubernetesPatch(text)
	if err != nil {
		return nil, err
	}
	patchJSON, err := json.Marshal(patch)
	if err != nil {
		return nil, err
	}
	original, err := json.Marshal(generated)
	if err != nil {
		return nil, err
	}
	var zero T
	merged, err := strategicpatch.StrategicMergePatch(original, patchJSON, zero)
	if err != nil {
		return nil, fmt.Errorf("cannot merge: %v", err)
	}
	// A misspelt field would otherwise vanish silently.
	decoder := json.NewDecoder(bytes.NewReader(merged))
	decoder.DisallowUnknownFields()
	out := new(T)
	if err := decoder.Decode(out); err != nil {
		return nil, fmt.Errorf("the patched object is invalid: %v", err)
	}
	return out, nil
}

func patchDeployment(name string, svc spec.Service, generated *appsv1.Deployment) (*appsv1.Deployment, error) {
	if svc.Kubernetes == nil || svc.Kubernetes.Deployment == "" {
		return generated, nil
	}
	patched, err := strategicPatch(generated, svc.Kubernetes.Deployment)
	if err == nil {
		err = guardDeployment(generated, patched)
	}
	if err != nil {
		return nil, &KubernetesPatchError{name, "deployment", err.Error()}
	}
	recordPatchedAnnotations(generated.Annotations, &patched.Annotations)
	recordPatchedAnnotations(generated.Spec.Template.Annotations, &patched.Spec.Template.Annotations)
	return patched, nil
}

func patchService(name string, svc spec.Service, generated *corev1.Service) (*corev1.Service, error) {
	if svc.Kubernetes == nil || svc.Kubernetes.Service == "" {
		return generated, nil
	}
	patched, err := strategicPatch(generated, svc.Kubernetes.Service)
	if err == nil {
		err = guardService(generated, patched)
	}
	if err != nil {
		return nil, &KubernetesPatchError{name, "service", err.Error()}
	}
	recordPatchedAnnotations(generated.Annotations, &patched.Annotations)
	return patched, nil
}

func patchIngress(name string, svc spec.Service, generated *networkingv1.Ingress) (*networkingv1.Ingress, error) {
	if svc.Kubernetes == nil || svc.Kubernetes.Ingress == "" {
		return generated, nil
	}
	patched, err := strategicPatch(generated, svc.Kubernetes.Ingress)
	if err == nil {
		err = guardIngress(generated, patched)
	}
	if err != nil {
		return nil, &KubernetesPatchError{name, "ingress", err.Error()}
	}
	recordPatchedAnnotations(generated.Annotations, &patched.Annotations)
	return patched, nil
}

func recordPatchedAnnotations(generated map[string]string, patched *map[string]string) {
	keys := []string{}
	for key, value := range *patched {
		if previous, ok := generated[key]; !ok || previous != value {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return
	}
	sort.Strings(keys)
	(*patched)[patchedAnnotationsKey] = strings.Join(keys, ",")
}

// patchedAnnotations returns the keys a previous patch set on an object,
// including the record itself.
func patchedAnnotations(annotations map[string]string) map[string]bool {
	keys := map[string]bool{}
	if record, ok := annotations[patchedAnnotationsKey]; ok {
		keys[patchedAnnotationsKey] = true
		for _, key := range strings.Split(record, ",") {
			keys[key] = true
		}
	}
	return keys
}

func dropPatchedAnnotations(annotations map[string]string) {
	for key := range patchedAnnotations(annotations) {
		delete(annotations, key)
	}
}

// sameExcept compares two objects field by field by their JSON names and
// names the first protected field that differs.
func sameExcept(path string, generated, patched any, allowed ...string) error {
	a, b := map[string]any{}, map[string]any{}
	for _, item := range []struct {
		from any
		to   *map[string]any
	}{{generated, &a}, {patched, &b}} {
		data, err := json.Marshal(item.from)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, item.to); err != nil {
			return err
		}
	}
	keys := []string{}
	for key := range a {
		keys = append(keys, key)
	}
	for key := range b {
		if _, ok := a[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !slices.Contains(allowed, key) && !reflect.DeepEqual(a[key], b[key]) {
			if path != "" {
				key = path + "." + key
			}
			return fmt.Errorf("%s is protected and cannot be changed", key)
		}
	}
	return nil
}

// reservedKey covers Hakopod's own labels and annotations (network membership,
// ownership, runtime state) and Kubernetes-reserved domains, some of which
// change pod security, such as AppArmor profiles.
func reservedKey(key, _ string) string {
	prefix, _, found := strings.Cut(key, "/")
	if !found {
		prefix = ""
	}
	switch {
	case strings.Contains(key, "hakopod"):
		return "is reserved for Hakopod"
	case prefix == "app.kubernetes.io":
		// The recommended application labels are meant for users.
		return ""
	case prefix == "kubernetes.io" || prefix == "k8s.io" || strings.HasSuffix(prefix, ".kubernetes.io") || strings.HasSuffix(prefix, ".k8s.io"):
		return "uses a Kubernetes-reserved prefix"
	}
	return ""
}

// guardKeys allows new entries that refuse accepts and keeps every generated
// key unless override accepts changing or removing it.
func guardKeys(path string, generated, patched map[string]string, refuse func(key, value string) string, override func(string) bool) error {
	keys := []string{}
	for key := range generated {
		keys = append(keys, key)
	}
	for key := range patched {
		if _, ok := generated[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		before, generatedKey := generated[key]
		after, patchedKey := patched[key]
		if generatedKey && patchedKey && before == after {
			continue
		}
		if generatedKey && !override(key) {
			return fmt.Errorf("%s[%q] is set by Hakopod and cannot be changed or removed", path, key)
		}
		if patchedKey {
			if reason := refuse(key, after); reason != "" {
				return fmt.Errorf("%s[%q] %s", path, key, reason)
			}
		}
	}
	return nil
}

func never(string) bool { return false }

// guardMetadata protects everything but labels and annotations, which may
// gain keys outside the reserved prefixes.
func guardMetadata(path string, generated, patched metav1.ObjectMeta, refuseAnnotation func(key, value string) string, overrideAnnotation func(string) bool) error {
	a, b := generated.DeepCopy(), patched.DeepCopy()
	a.Labels, a.Annotations, b.Labels, b.Annotations = nil, nil, nil, nil
	if err := sameExcept(path, a, b); err != nil {
		return err
	}
	if err := guardKeys(path+".labels", generated.Labels, patched.Labels, reservedKey, never); err != nil {
		return err
	}
	return guardKeys(path+".annotations", generated.Annotations, patched.Annotations, refuseAnnotation, overrideAnnotation)
}

// Pod fields a patch may change. Every other pod field, including
// serviceAccountName, automountServiceAccountToken, hostNetwork, hostPID,
// hostIPC, hostUsers, securityContext, nodeName, runtimeClassName,
// imagePullSecrets, schedulerName, resourceClaims and ephemeralContainers,
// must stay as generated.
var patchablePodFields = []string{"containers", "initContainers", "volumes", "tolerations", "nodeSelector", "affinity", "topologySpreadConstraints", "priorityClassName", "terminationGracePeriodSeconds", "dnsPolicy", "dnsConfig", "hostAliases", "enableServiceLinks", "readinessGates"}

// Container fields a patch may change. image, imagePullPolicy, command, args,
// workingDir, securityContext, envFrom and the rest stay as generated.
var patchableContainerFields = []string{"env", "resources", "livenessProbe", "readinessProbe", "startupProbe", "lifecycle", "ports", "volumeMounts", "terminationMessagePath", "terminationMessagePolicy"}

func guardDeployment(generated, patched *appsv1.Deployment) error {
	if err := sameExcept("", generated, patched, "metadata", "spec"); err != nil {
		return err
	}
	if err := guardMetadata("metadata", generated.ObjectMeta, patched.ObjectMeta, reservedKey, never); err != nil {
		return err
	}
	// Replicas, selector and update strategy have their own TOML fields.
	if err := sameExcept("spec", generated.Spec, patched.Spec, "template"); err != nil {
		return err
	}
	if err := guardMetadata("spec.template.metadata", generated.Spec.Template.ObjectMeta, patched.Spec.Template.ObjectMeta, reservedKey, never); err != nil {
		return err
	}
	return guardPod("spec.template.spec", &generated.Spec.Template.Spec, &patched.Spec.Template.Spec)
}

func guardPod(path string, generated, patched *corev1.PodSpec) error {
	if err := sameExcept(path, generated, patched, patchablePodFields...); err != nil {
		return err
	}
	if strings.HasPrefix(patched.PriorityClassName, "system-") && patched.PriorityClassName != generated.PriorityClassName {
		return fmt.Errorf("%s.priorityClassName cannot use a system priority class", path)
	}
	if generated.Affinity != nil && !reflect.DeepEqual(generated.Affinity, patched.Affinity) {
		return fmt.Errorf("%s.affinity is set by Hakopod for this service and cannot be changed", path)
	}
	if err := guardKeys(path+".nodeSelector", generated.NodeSelector, patched.NodeSelector, func(string, string) string { return "" }, never); err != nil {
		return err
	}
	for _, toleration := range generated.Tolerations {
		if !slices.ContainsFunc(patched.Tolerations, func(t corev1.Toleration) bool { return reflect.DeepEqual(t, toleration) }) {
			return fmt.Errorf("%s.tolerations: the toleration for %q is set by Hakopod and cannot be changed or removed", path, toleration.Key)
		}
	}
	for _, toleration := range patched.Tolerations {
		if slices.ContainsFunc(generated.Tolerations, func(t corev1.Toleration) bool { return reflect.DeepEqual(t, toleration) }) {
			continue
		}
		if toleration.Key == "" {
			return fmt.Errorf("%s.tolerations: a toleration must name a taint key; an empty key tolerates every taint", path)
		}
		if strings.Contains(toleration.Key, "hakopod") {
			return fmt.Errorf("%s.tolerations: %q is a Hakopod taint reserved for its own placement", path, toleration.Key)
		}
	}
	added := map[string]bool{}
	for _, volume := range patched.Volumes {
		i := slices.IndexFunc(generated.Volumes, func(v corev1.Volume) bool { return v.Name == volume.Name })
		if i >= 0 {
			if !reflect.DeepEqual(generated.Volumes[i], volume) {
				return fmt.Errorf("%s.volumes[%q] is set by Hakopod and cannot be changed", path, volume.Name)
			}
			continue
		}
		// Secret, ConfigMap and projected volumes could read Hakopod's own
		// credentials or a service account token in the namespace.
		rest := volume.DeepCopy()
		rest.EmptyDir, rest.DownwardAPI = nil, nil
		if !reflect.DeepEqual(*rest, corev1.Volume{Name: volume.Name}) {
			return fmt.Errorf("%s.volumes[%q]: a patch may add only emptyDir and downwardAPI volumes", path, volume.Name)
		}
		added[volume.Name] = true
	}
	if err := guardContainers(path+".initContainers", generated.InitContainers, patched.InitContainers, added); err != nil {
		return err
	}
	return guardContainers(path+".containers", generated.Containers, patched.Containers, added)
}

func guardContainers(path string, generated, patched []corev1.Container, addedVolumes map[string]bool) error {
	if len(generated) != len(patched) {
		return fmt.Errorf("%s: a patch cannot add or remove containers", path)
	}
	for i := range patched {
		g, p := generated[i], patched[i]
		at := fmt.Sprintf("%s[%q]", path, p.Name)
		if g.Name != p.Name {
			return fmt.Errorf("%s: a patch cannot add, remove or reorder containers", path)
		}
		// Its environment or mounts could replace the commands it checks with.
		if g.Name == isolationGateName && !reflect.DeepEqual(g, p) {
			return fmt.Errorf("%s is set by Hakopod and cannot be changed", at)
		}
		if err := sameExcept(at, g, p, patchableContainerFields...); err != nil {
			return err
		}
		for _, env := range g.Env {
			if env.ValueFrom != nil && !slices.ContainsFunc(p.Env, func(e corev1.EnvVar) bool { return reflect.DeepEqual(e, env) }) {
				return fmt.Errorf("%s.env[%q] comes from a secret or binding and cannot be changed or removed", at, env.Name)
			}
		}
		for _, env := range p.Env {
			if env.ValueFrom != nil && (env.ValueFrom.SecretKeyRef != nil || env.ValueFrom.ConfigMapKeyRef != nil) && !slices.ContainsFunc(g.Env, func(e corev1.EnvVar) bool { return reflect.DeepEqual(e, env) }) {
				return fmt.Errorf("%s.env[%q] cannot read a Secret or ConfigMap; use a secret reference in the specification", at, env.Name)
			}
		}
		if !reflect.DeepEqual(g.Resources.Claims, p.Resources.Claims) {
			return fmt.Errorf("%s.resources.claims is protected and cannot be changed", at)
		}
		for _, list := range []struct {
			name      string
			from, too corev1.ResourceList
		}{{"requests", g.Resources.Requests, p.Resources.Requests}, {"limits", g.Resources.Limits, p.Resources.Limits}} {
			for _, name := range slices.Concat(slices.Collect(maps.Keys(list.from)), slices.Collect(maps.Keys(list.too))) {
				if name == corev1.ResourceCPU || name == corev1.ResourceMemory || name == corev1.ResourceEphemeralStorage {
					continue
				}
				before, a := list.from[name]
				after, b := list.too[name]
				if a != b || a && before.Cmp(after) != 0 {
					return fmt.Errorf("%s.resources.%s[%q]: a patch may change only cpu, memory and ephemeral-storage", at, list.name, name)
				}
			}
		}
		for _, mount := range p.VolumeMounts {
			if !addedVolumes[mount.Name] && !slices.ContainsFunc(g.VolumeMounts, func(m corev1.VolumeMount) bool { return reflect.DeepEqual(m, mount) }) {
				return fmt.Errorf("%s.volumeMounts[%q]: a patch may mount only the volumes it adds", at, mount.MountPath)
			}
		}
		// A host port binds the node's address directly, outside network policy.
		for _, port := range p.Ports {
			if (port.HostPort != 0 || port.HostIP != "") && !slices.ContainsFunc(g.Ports, func(q corev1.ContainerPort) bool { return reflect.DeepEqual(q, port) }) {
				return fmt.Errorf("%s.ports[%d]: a patch cannot set hostPort or hostIP", at, port.ContainerPort)
			}
		}
		// The kubelet runs these requests from the node, outside network policy.
		for _, handler := range []*corev1.ProbeHandler{probeHandler(p.LivenessProbe), probeHandler(p.ReadinessProbe), probeHandler(p.StartupProbe)} {
			if handler != nil && (handler.HTTPGet != nil && handler.HTTPGet.Host != "" || handler.TCPSocket != nil && handler.TCPSocket.Host != "") {
				return fmt.Errorf("%s: probes cannot name a host; the kubelet would connect from the node", at)
			}
		}
		if l := p.Lifecycle; l != nil {
			for _, handler := range []*corev1.LifecycleHandler{l.PostStart, l.PreStop} {
				if handler != nil && (handler.HTTPGet != nil && handler.HTTPGet.Host != "" || handler.TCPSocket != nil && handler.TCPSocket.Host != "") {
					return fmt.Errorf("%s.lifecycle cannot name a host; the kubelet would connect from the node", at)
				}
			}
		}
	}
	return nil
}

func probeHandler(p *corev1.Probe) *corev1.ProbeHandler {
	if p == nil {
		return nil
	}
	return &p.ProbeHandler
}

func guardService(generated, patched *corev1.Service) error {
	if err := sameExcept("", generated, patched, "metadata", "spec"); err != nil {
		return err
	}
	if err := guardMetadata("metadata", generated.ObjectMeta, patched.ObjectMeta, serviceAnnotation, never); err != nil {
		return err
	}
	// type, selector, clusterIP, externalIPs, loadBalancerIP and every other
	// field that could expose the service outside the cluster stay generated.
	if err := sameExcept("spec", generated.Spec, patched.Spec, serviceSpecPatchable...); err != nil {
		return err
	}
	for _, port := range generated.Spec.Ports {
		if !slices.ContainsFunc(patched.Spec.Ports, func(p corev1.ServicePort) bool { return reflect.DeepEqual(p, port) }) {
			return fmt.Errorf("spec.ports[%q] is set by Hakopod and cannot be changed or removed", port.Name)
		}
	}
	return nil
}

var serviceSpecPatchable = []string{"ports", "sessionAffinity", "sessionAffinityConfig", "publishNotReadyAddresses", "internalTrafficPolicy", "trafficDistribution"}

// HAProxy annotations a patch may set, on the Ingress or on the Service: every
// one the pinned controller documents that does not inject configuration, read
// a Secret or custom resource, or change what Hakopod Edge sees before its
// policy runs. Names it knows only from its own ConfigMap have no effect here;
// they are listed so that patches carrying them keep working. A name the
// controller adds in an upgrade is refused until it is reviewed.
var allowedHAProxyAnnotations = []string{
	"abortonclose", "allow-list", "blacklist", "check", "check-http", "check-interval", "cookie-persistence", "cookie-persistence-no-dynamic",
	"cors-allow-credentials", "cors-allow-headers", "cors-allow-methods", "cors-allow-origin", "cors-enable", "cors-max-age", "cors-respond-to-options",
	"deny-list", "forwarded-for", "load-balance", "pod-maxconn",
	"rate-limit-period", "rate-limit-requests", "rate-limit-size", "rate-limit-status-code", "rate-limit-whitelist",
	"request-capture", "request-capture-len", "request-redirect", "request-redirect-code", "request-set-header", "response-set-header",
	"scale-server-slots", "send-proxy-protocol", "server-proto", "server-ssl", "ssl-redirect", "ssl-redirect-code", "ssl-redirect-port",
	"timeout-check", "timeout-server", "whitelist",
	// ConfigMap only.
	"clean-certs", "client-strict-sni", "dontlognull", "hard-stop-after", "http-connection-mode", "http-keep-alive", "http-server-close",
	"log-format", "log-format-tcp", "logasap", "maxconn", "nbthread", "proxy-protocol", "quic-alt-svc-max-age", "syslog-server",
	"timeout-client", "timeout-client-fin", "timeout-connect", "timeout-http-keep-alive", "timeout-http-request", "timeout-queue", "timeout-server-fin", "timeout-tunnel", "tls-alpn",
}

// The other names the controller reads. The allow list already refuses them;
// they are named here to recognise them on a Service without a prefix.
var refusedHAProxyAnnotations = []string{"auth-type", "auth-secret", "auth-realm", "server-ca", "server-crt", "client-ca", "client-crt-optional", "ssl-certificate", "ssl-passthrough", "src-ip-header", "route-acl", "path-rewrite", "set-host", "standalone-backend", "generate-certificates-signer", "prometheus-endpoint-auth-secret", "default-backend-service", "servers-increment", "server-slots", "ingress.class"}

func injectsHAProxyConfig(name string) bool {
	return strings.Contains(name, "snippet") || strings.HasPrefix(name, "cr-") || slices.Contains(refusedHAProxyAnnotations, name)
}

// haproxyAnnotation says why a patch may not set one HAProxy annotation, named
// without its prefix, or returns "".
func haproxyAnnotation(name, value string) string {
	switch {
	case injectsHAProxyConfig(name):
		return "is not available to patches; it injects HAProxy configuration, reads a Secret or bypasses Hakopod Edge"
	case !slices.Contains(allowedHAProxyAnnotations, name):
		return "is not an HAProxy annotation available to patches"
	}
	return haproxyValue(name, value)
}

var (
	haproxyListEntry  = regexp.MustCompile(`^[0-9A-Za-z:._/-]+$`)
	haproxyHeaderName = regexp.MustCompile(`^[0-9A-Za-z_-]+$`)
	haproxyMethods    = []string{"HEAD", "PUT", "POST", "GET", "TRACE", "PATCH", "DELETE", "CONNECT", "OPTIONS"}
)

// haproxyValue refuses a value that would not stay inside its own directive.
// The controller copies several values unescaped into frontends that every
// application shares, where a line break starts a new directive, a comment
// drops the condition that limits a rule to one service, and an unbalanced
// quote or a value HAProxy rejects blocks later updates for everyone.
func haproxyValue(name, value string) string {
	const escapes = "has a value that could change other HAProxy configuration: "
	lines := []string{value}
	switch name {
	case "request-set-header", "response-set-header", "request-capture":
		lines = strings.Split(value, "\n") // One header or sample per line.
	}
	for _, line := range lines {
		if strings.ContainsFunc(line, unicode.IsControl) {
			return escapes + "line breaks and control characters are not allowed"
		}
		if strings.HasSuffix(line, `\`) {
			return escapes + "a line cannot end with a backslash"
		}
		if name == "request-set-header" || name == "response-set-header" {
			if line == "" {
				continue
			}
			header, text, found := strings.Cut(line, " ")
			// The controller quotes the text unless it already is.
			if inner, ok := strings.CutPrefix(text, `"`); ok && strings.HasSuffix(inner, `"`) {
				text = strings.TrimSuffix(inner, `"`)
			}
			if !found || !haproxyHeaderName.MatchString(header) || strings.ContainsAny(text, `"\`) {
				return escapes + `write each line as a header name, a space and the text, without " or \ inside the text`
			}
			continue
		}
		if strings.ContainsAny(line, `#"'`) {
			return escapes + `#, " and ' are not allowed`
		}
		switch name {
		case "request-capture", "cors-allow-origin", "request-redirect":
			if strings.Contains(line, " ") {
				return escapes + "spaces are not allowed"
			}
		case "allow-list", "whitelist", "deny-list", "blacklist", "rate-limit-whitelist":
			for _, entry := range strings.Split(line, ",") {
				if entry = strings.TrimSpace(entry); entry != "" && (!haproxyListEntry.MatchString(entry) || strings.Contains(entry, "..")) {
					return escapes + "list IP addresses, CIDR ranges or patterns/ files, separated by commas"
				}
			}
		case "check-http":
			if fields := strings.Fields(line); len(fields) > 1 && !slices.Contains(haproxyMethods, fields[0]) {
				return escapes + "use a path, or an HTTP method and a path"
			}
		case "scale-server-slots":
			// Every slot takes memory in the shared proxy.
			if n, err := strconv.Atoi(line); err != nil || n < 1 || n > 1000 {
				return "must be between 1 and 1000"
			}
		}
	}
	return ""
}

func ingressAnnotation(key, value string) string {
	name, ok := strings.CutPrefix(key, "haproxy.org/")
	if !ok {
		return "is outside haproxy.org/; an ingress patch may set only HAProxy annotations"
	}
	return haproxyAnnotation(name, value)
}

// serviceAnnotation holds a Service to the same HAProxy rules as the Ingress,
// because the controller reads both and prefers the Service. It takes the names
// with haproxy.org/, haproxy.com/ or ingress.kubernetes.io/ (reserved below) in
// front, and also without any prefix.
func serviceAnnotation(key, value string) string {
	if reason := reservedKey(key, value); reason != "" {
		return reason
	}
	prefix, name, found := strings.Cut(key, "/")
	switch {
	case !found && (injectsHAProxyConfig(key) || slices.Contains(allowedHAProxyAnnotations, key)):
		return haproxyAnnotation(key, value)
	case found && (prefix == "haproxy.org" || prefix == "haproxy.com"):
		return haproxyAnnotation(name, value)
	case found && strings.Contains(prefix, "haproxy"):
		return "is reserved for the ingress controller"
	}
	return ""
}

func guardIngress(generated, patched *networkingv1.Ingress) error {
	if err := sameExcept("", generated, patched, "metadata", "spec"); err != nil {
		return err
	}
	override := func(key string) bool {
		name, ok := strings.CutPrefix(key, "haproxy.org/")
		return ok && slices.Contains(allowedHAProxyAnnotations, name)
	}
	if err := guardMetadata("metadata", generated.ObjectMeta, patched.ObjectMeta, ingressAnnotation, override); err != nil {
		return err
	}
	// ingressClassName, hosts, backends and TLS stay as generated.
	return sameExcept("spec", generated.Spec, patched.Spec)
}

// RenderManifests returns, as YAML, the Deployment, Service and Ingress Hakopod
// generates for one long-running service, with its Kubernetes patches applied.
// It reads cluster state where generation does but writes nothing. Secrets are
// separate objects and are never rendered. Bindings resolved while deploying
// (environment snapshots, workload identity, container daemon, runtime and node
// profiles, registry credentials and reserved capacity) are not shown; the
// deployment applies the same patches and guards on top of them.
func (c *Client) RenderManifests(ctx context.Context, t Target, name string) ([]byte, error) {
	t.Spec = spec.RuntimeEnvironment(t.Spec)
	svc, ok := t.Spec.Services[name]
	if !ok {
		return nil, fmt.Errorf("unknown service %q", name)
	}
	if svc.Job != nil || svc.Session != nil || svc.Actions != nil {
		return nil, fmt.Errorf("%s: manifests are rendered only for long-running services", name)
	}
	if svc.GPU != nil && c.options.ModelRuntime != nil {
		// Only the role matters here, so no gateway key is read.
		runtime, err := c.options.ModelRuntime(ctx, t.ApplicationID, spec.Application{})
		if err != nil {
			return nil, fmt.Errorf("read the application's role in Models: %w", err)
		}
		t.modelRuntime.Role = runtime.Role
	}
	if err := c.resolveGPURuntimeClass(ctx, &t); err != nil {
		return nil, err
	}
	if err := c.resolveNodeNetwork(ctx, &t); err != nil {
		return nil, err
	}
	d, err := patchDeployment(name, svc, deployment(t, name, svc, c.options.RolloutTimeout, c.options.ReadinessProbeImage))
	if err != nil {
		return nil, err
	}
	d.TypeMeta = metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}
	objects := []any{d}
	if len(spec.ServicePorts(svc)) > 0 {
		s, err := patchService(name, svc, serviceObject(t, name, svc))
		if err != nil {
			return nil, err
		}
		s.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}
		objects = append(objects, s)
	}
	if svc.Public || certificateOnlyIngress(svc) {
		i, err := c.ingressObject(ctx, t, name, svc)
		if err != nil {
			return nil, err
		}
		if i, err = patchIngress(name, svc, i); err != nil {
			return nil, err
		}
		i.TypeMeta = metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"}
		objects = append(objects, i)
	}
	var out bytes.Buffer
	for i, object := range objects {
		data, err := yaml.Marshal(object)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out.WriteString("---\n")
		}
		out.Write(data)
	}
	return out.Bytes(), nil
}

// validateKubernetesPatches refuses a release whose patches change a protected
// field before anything is applied. Other rendering failures are left to the
// deployment, which reports them where they occur.
func (c *Client) validateKubernetesPatches(ctx context.Context, t Target) error {
	for _, name := range spec.Names(t.Spec) {
		if t.Spec.Services[name].Kubernetes == nil {
			continue
		}
		var refused *KubernetesPatchError
		if _, err := c.RenderManifests(ctx, t, name); errors.As(err, &refused) {
			return err
		}
	}
	return nil
}
