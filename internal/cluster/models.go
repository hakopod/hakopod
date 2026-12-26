package cluster

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Namespace labels that open the paths between consumers, the gateway and
// engines. Deployments set them only from ModelRuntime and remove them when it
// no longer applies. No application field can write a namespace label.
const (
	modelEngineLabel  = "hakopod.io/model-engine"
	modelGatewayLabel = "hakopod.io/model-gateway"
	modelAccessLabel  = "hakopod.io/model-gateway-access"
)

var modelLabels = []string{modelEngineLabel, modelGatewayLabel, modelAccessLabel}

// ModelRuntime is trusted state about an application's part in Models. It comes
// from Hakopod's database, never from application TOML.
type ModelRuntime struct {
	Role string // "", ModelRoleEngine or ModelRoleGateway
	URL  string // gateway base URL, for applications with a model_gateway binding
	Key  string // this application's gateway key, only when it has a key binding
}

const (
	ModelRoleEngine  = "engine"
	ModelRoleGateway = "gateway"
)

type ModelRuntimeResolver func(ctx context.Context, applicationID string, app spec.Application) (ModelRuntime, error)

// SetModelRuntimeResolver is called once before starting the workers.
func (c *Client) SetModelRuntimeResolver(resolve ModelRuntimeResolver) {
	c.options.ModelRuntime = resolve
}

// value returns what a model_gateway binding puts in its variable.
func (r ModelRuntime) value(b spec.Binding) (string, error) {
	value := r.URL
	if b.ModelGateway == spec.ModelGatewayKey {
		value = r.Key
	}
	if value == "" {
		return "", errors.New("the model gateway connection was not resolved; deploy the application again")
	}
	return value, nil
}

// snapshotModelRuntime asks Hakopod's database what this application is to
// Models. Pass the whole application, because its key covers every service.
// Errors never contain the resolved address or key.
func (c *Client) snapshotModelRuntime(ctx context.Context, t *Target) error {
	t.modelRuntime = ModelRuntime{}
	needsURL, needsKey := false, false
	for _, svc := range t.Spec.Services {
		for _, b := range svc.Bindings {
			needsURL = needsURL || b.ModelGateway != ""
			needsKey = needsKey || b.ModelGateway == spec.ModelGatewayKey
		}
	}
	if c.options.ModelRuntime == nil {
		if needsURL {
			return errors.New("this application has a model_gateway binding, but Models is not available on this installation; remove the binding or ask an administrator to deploy a model")
		}
		return nil
	}
	if c.background {
		ctx = context.WithValue(ctx, backgroundContext{}, true)
	}
	runtime, err := c.options.ModelRuntime(ctx, t.ApplicationID, t.Spec)
	if err != nil {
		return fmt.Errorf("resolve the model gateway connection: %w", err)
	}
	if runtime.Role != "" && runtime.Role != ModelRoleEngine && runtime.Role != ModelRoleGateway {
		return errors.New("the application's role in Models is not supported")
	}
	if needsURL {
		u, err := url.Parse(runtime.URL)
		if err != nil || u.Scheme != "http" || u.User != nil || u.Port() != strconv.Itoa(models.GatewayPort) || u.Hostname() == "" {
			return errors.New("the model gateway has no address yet; deploy a model, wait until it is ready, then deploy this application again")
		}
	} else {
		runtime.URL = ""
	}
	if !needsKey {
		runtime.Key = ""
	} else if runtime.Key == "" || len(runtime.Key) > 4096 || strings.ContainsAny(runtime.Key, "\x00\r\n") {
		return errors.New("this application has no model gateway key; connect it to the model again, then deploy")
	}
	t.modelRuntime = runtime
	return nil
}

func modelNamespaceLabels(t Target) map[string]string {
	labels := map[string]string{}
	switch t.modelRuntime.Role {
	case ModelRoleEngine:
		labels[modelEngineLabel] = "true"
	case ModelRoleGateway:
		labels[modelGatewayLabel] = "true"
	}
	if t.modelRuntime.URL != "" {
		for _, svc := range t.Spec.Services {
			if spec.UsesModelGateway(svc) {
				labels[modelAccessLabel] = "true"
			}
		}
	}
	return labels
}

func modelPolicyPeer(label string, port int32) ([]networkingv1.NetworkPolicyPeer, []networkingv1.NetworkPolicyPort) {
	return []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{label: "true"}}}},
		[]networkingv1.NetworkPolicyPort{{Protocol: ptr(corev1.ProtocolTCP), Port: ptr(intstr.FromInt32(port))}}
}

func modelIngressRule(label string, port int32) networkingv1.NetworkPolicyIngressRule {
	from, ports := modelPolicyPeer(label, port)
	return networkingv1.NetworkPolicyIngressRule{From: from, Ports: ports}
}

func modelEgressRule(label string, port int32) networkingv1.NetworkPolicyEgressRule {
	to, ports := modelPolicyPeer(label, port)
	return networkingv1.NetworkPolicyEgressRule{To: to, Ports: ports}
}

// ModelServiceHost is a service's cluster DNS name.
func ModelServiceHost(applicationID, service string) string {
	return service + "." + Namespace(applicationID) + ".svc.cluster.local"
}

const gpuResource = corev1.ResourceName("nvidia.com/gpu")

// ModelNodes returns the inventory for the fit check, leaving out the resource
// requests and measured use of excludeApplicationID's own pods. reserved is what
// running models were promised; what their engines do not use yet stays counted.
func (c *Client) ModelNodes(ctx context.Context, excludeApplicationID string, reserved []models.Reservation) ([]models.Node, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	nodes, index := []models.Node{}, map[string]int{}
	for next := ""; ; {
		page, err := c.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 100, Continue: next})
		if err != nil {
			return nil, fmt.Errorf("list Kubernetes nodes: %w", err)
		}
		for _, node := range page.Items {
			if len(nodes) >= 200 {
				return nil, errors.New("cluster exceeds the 200-node observation limit")
			}
			index[node.Name] = len(nodes)
			nodes = append(nodes, modelNode(node))
		}
		if next = page.Continue; next == "" {
			break
		}
	}
	own, enginePods, count := "", map[string][]corev1.Pod{}, 0
	for _, r := range reserved {
		enginePods[Namespace(r.ApplicationID)] = nil
	}
	if excludeApplicationID != "" {
		own = Namespace(excludeApplicationID)
		enginePods[own] = nil
	}
	for next := ""; ; {
		page, err := c.kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{Limit: 200, Continue: next, FieldSelector: "status.phase!=Succeeded,status.phase!=Failed"})
		if err != nil {
			return nil, fmt.Errorf("list active Kubernetes pods: %w", err)
		}
		if count += len(page.Items); count > 10000 {
			return nil, errors.New("cluster exceeds the 10000-active-pod observation limit")
		}
		for _, pod := range page.Items {
			i, scheduled := index[pod.Spec.NodeName]
			if !scheduled || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
				continue
			}
			if pods, found := enginePods[pod.Namespace]; found {
				enginePods[pod.Namespace] = append(pods, pod)
			}
			if own != "" && pod.Namespace == own {
				continue
			}
			cpu, memory := podRequests(pod.Spec)
			nodes[i].CPURequested += cpu + pod.Spec.Overhead.Cpu().MilliValue()
			nodes[i].MemoryRequested += memory + pod.Spec.Overhead.Memory().Value()
			nodes[i].GPUsRequested += podGPURequests(pod.Spec)
		}
		if next = page.Continue; next == "" {
			break
		}
	}
	use := c.modelNodeMemory(ctx, nodes, own, enginePods)
	for _, r := range reserved {
		namespace := Namespace(r.ApplicationID)
		i, found := index[r.Node]
		if !found || namespace == own {
			continue
		}
		// The requests of a scheduled engine are counted above.
		cpu, memory, gpus, used := r.CPUMillis, r.MemoryBytes, r.GPUs, int64(0)
		for _, pod := range enginePods[namespace] {
			if pod.Spec.NodeName == r.Node {
				podCPU, podMemory := podRequests(pod.Spec)
				cpu, memory, gpus = cpu-podCPU, memory-podMemory, gpus-podGPURequests(pod.Spec)
				used += max(0, use[pod.UID])
			}
		}
		nodes[i].CPURequested += max(0, cpu)
		nodes[i].MemoryRequested += max(0, memory)
		nodes[i].GPUsRequested += max(0, gpus)
		nodes[i].MemoryPromised += max(0, r.MemoryBytes-used)
	}
	var wait sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range nodes {
		if !nodes[i].Ready {
			continue
		}
		wait.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			nodes[i].DiskFreeBytes, _ = c.ModelNodeDiskFree(ctx, nodes[i].Name)
		})
	}
	wait.Wait()
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	return nodes, nil
}

func modelNode(node corev1.Node) models.Node {
	gpus := node.Status.Allocatable[gpuResource]
	out := models.Node{
		Name: node.Name, MemoryUsed: -1, DiskFreeBytes: -1,
		MemoryBytes: node.Status.Allocatable.Memory().Value(), CPUMillis: node.Status.Allocatable.Cpu().MilliValue(),
		GPUs: gpus.Value(), GPUProduct: node.Labels["nvidia.com/gpu.product"],
	}
	// The kubelet lists only some images. A missing one costs a stricter disk check.
	for _, image := range node.Status.Images {
		out.EngineImagePresent = out.EngineImagePresent || models.EngineImageOn(image.Names)
	}
	// Only services with gpu set tolerate the NVIDIA taint.
	out.Ready = nodeUnavailable(node, nil, out.GPUs > 0) == ""
	out.GPUOnly = out.Ready && nodeUnavailable(node, nil, false) != ""
	for _, condition := range node.Status.Conditions {
		if (condition.Type == corev1.NodeMemoryPressure || condition.Type == corev1.NodeDiskPressure) && condition.Status == corev1.ConditionTrue {
			out.Ready = false
		}
	}
	if mib, err := strconv.ParseInt(node.Labels["nvidia.com/gpu.memory"], 10, 64); err == nil && mib > 0 && mib < 1<<30 {
		out.GPUMemoryBytes = mib << 20
	}
	replicas, _ := strconv.Atoi(node.Labels["nvidia.com/gpu.replicas"])
	sharing := node.Labels["nvidia.com/gpu.sharing-strategy"]
	out.GPUShared = replicas > 1 || sharing != "" && sharing != "none"
	return out
}

func podGPURequests(pod corev1.PodSpec) int64 {
	var total, initial int64
	for _, c := range pod.Containers {
		gpus := c.Resources.Requests[gpuResource]
		total += gpus.Value()
	}
	for _, c := range pod.InitContainers {
		gpus := c.Resources.Requests[gpuResource]
		initial = max(initial, gpus.Value())
	}
	return max(total, initial)
}

// modelNodeMemory fills each node's measured memory use, leaving out the pods in
// the namespace own. It returns what each engine pod uses, or -1 without a
// current sample. A container that is not running uses nothing. A node stays
// unknown when it, or one of its own pods, was not measured.
func (c *Client) modelNodeMemory(ctx context.Context, nodes []models.Node, own string, enginePods map[string][]corev1.Pod) map[types.UID]int64 {
	observed := make([]Node, len(nodes))
	for i := range nodes {
		observed[i].Name = nodes[i].Name
	}
	c.nodeMetrics(ctx, observed)
	byNode, use := map[string][]corev1.Pod{}, map[types.UID]int64{}
	for _, pods := range enginePods {
		for _, pod := range pods {
			use[pod.UID] = 0
			if len(runningContainers(pod)) > 0 {
				use[pod.UID] = -1
				byNode[pod.Spec.NodeName] = append(byNode[pod.Spec.NodeName], pod)
			}
		}
	}
	if c.restClient() != nil {
		var wait sync.WaitGroup
		var mu sync.Mutex
		slots := make(chan struct{}, 8)
		for _, pods := range byNode {
			wait.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				samples := c.kubeletRuntimeMetrics(ctx, pods)
				mu.Lock()
				defer mu.Unlock()
				for _, pod := range pods {
					use[pod.UID] = podMemoryUse(pod, samples)
				}
			})
		}
		wait.Wait()
	}
	for i := range nodes {
		if observed[i].Metrics.Memory == nil {
			continue
		}
		used, known := *observed[i].Metrics.Memory, true
		for _, pod := range enginePods[own] {
			if pod.Spec.NodeName == nodes[i].Name {
				known = known && use[pod.UID] >= 0
				used -= max(0, use[pod.UID])
			}
		}
		if known {
			nodes[i].MemoryUsed = max(0, used)
		}
	}
	return use
}

func runningContainers(pod corev1.Pod) map[string]bool {
	running := map[string]bool{}
	for _, status := range pod.Status.ContainerStatuses {
		if status.State.Running != nil {
			running[status.Name] = true
		}
	}
	return running
}

// podMemoryUse is what the running containers use, or -1 when one of them has
// no current sample.
func podMemoryUse(pod corev1.Pod, samples []podMetrics) int64 {
	running, used := runningContainers(pod), int64(0)
	for _, sample := range samples {
		if sample.Metadata.UID != pod.UID {
			continue
		}
		for _, container := range sample.Containers {
			if running[container.Name] {
				used += container.Usage.Memory().Value()
				delete(running, container.Name)
			}
		}
	}
	if len(running) > 0 {
		return -1
	}
	return used
}

// ModelPod is what Kubernetes reports about an engine or gateway pod.
type ModelPod struct {
	Exists     bool
	Ready      bool
	UID        string
	Node       string
	Restarts   int32
	LastReason string // for example OOMKilled or Error; "" when it never restarted
	LastExit   int32
	Waiting    string // for example CrashLoopBackOff, ImagePullBackOff, Unschedulable
	Message    string
	ObservedAt time.Time
}

// modelPods lists a service's pods after checking who owns the namespace. A
// namespace that does not exist yet has no pods.
func (c *Client) modelPods(ctx context.Context, applicationID, service string) ([]corev1.Pod, error) {
	if applicationID == "" || len(validation.IsDNS1123Label(service)) > 0 {
		return nil, errors.New("an application ID and a service name are required")
	}
	t := Target{ApplicationID: applicationID}
	ns, err := c.kube.CoreV1().Namespaces().Get(ctx, Namespace(applicationID), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = owned(ns, t); err != nil {
		return nil, err
	}
	pods, err := c.kube.CoreV1().Pods(ns.Name).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(ptr(selectorFor(t, service))), Limit: 64})
	if err != nil {
		return nil, err
	}
	return pods.Items, nil
}

// ModelPod reports a service's newest pod, preferring one that is not being
// deleted. Exists is false when there is none.
func (c *Client) ModelPod(ctx context.Context, applicationID, service string) (ModelPod, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pods, err := c.modelPods(ctx, applicationID, service)
	if err != nil {
		return ModelPod{}, fmt.Errorf("read the %s pod: %w", service, err)
	}
	out := ModelPod{ObservedAt: time.Now().UTC()}
	if len(pods) == 0 {
		return out, nil
	}
	sort.Slice(pods, func(i, j int) bool {
		if a, b := pods[i].DeletionTimestamp == nil, pods[j].DeletionTimestamp == nil; a != b {
			return a
		}
		return pods[j].CreationTimestamp.Before(&pods[i].CreationTimestamp)
	})
	pod := pods[0]
	out.Exists, out.UID, out.Node = true, string(pod.UID), pod.Spec.NodeName
	out.Ready = podReady(pod) && pod.DeletionTimestamp == nil
	out.LastReason, out.Message = pod.Status.Reason, pod.Status.Message
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
			out.Waiting, out.Message = condition.Reason, condition.Message
		}
	}
	for _, status := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		if waiting := status.State.Waiting; waiting != nil && waiting.Reason != "PodInitializing" && waiting.Reason != "ContainerCreating" {
			out.Waiting, out.Message = waiting.Reason, waiting.Message
		}
		if status.Name != "app" {
			continue
		}
		out.Restarts = status.RestartCount
		ended := status.State.Terminated
		if ended == nil {
			ended = status.LastTerminationState.Terminated
		}
		if ended != nil {
			out.LastReason, out.LastExit = ended.Reason, ended.ExitCode
			if out.Message == "" {
				out.Message = ended.Message
			}
		}
	}
	out.Message = boundedMessage(out.Message)
	return out, nil
}

// ModelNodeDiskFree returns the free bytes on a node's local storage, or -1
// with the reason when the node does not report it.
func (c *Client) ModelNodeDiskFree(ctx context.Context, node string) (int64, error) {
	if len(validation.IsDNS1123Subdomain(node)) > 0 {
		return -1, errors.New("a valid node name is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	free, err := c.nodeDiskAvailable(ctx, node)
	if err != nil {
		return -1, fmt.Errorf("read free disk space on %s: %w", node, err)
	}
	return int64(min(free, 1<<62)), nil
}
