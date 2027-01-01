package models

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Node is one server as the fit check sees it. Unknown measurements are -1.
type Node struct {
	Name            string
	Ready           bool // ready and schedulable
	MemoryBytes     int64
	MemoryRequested int64 // by pods other than the model being changed, and by models without a pod yet
	MemoryUsed      int64 // measured; -1 when metrics are unavailable
	MemoryPromised  int64 // to other running models, beyond what their engines use now
	CPUMillis       int64
	CPURequested    int64
	DiskFreeBytes   int64 // -1 when unavailable
	GPUs            int64
	GPUsRequested   int64
	GPUMemoryBytes  int64 // per GPU; 0 when the labels are missing
	GPUProduct      string
	GPUShared       bool // time-slicing or MPS; free VRAM is then unknowable
	GPUOnly         bool // tainted so that only services with a GPU may run here
	// EngineImagePresent means the pinned engine image needs no download here.
	EngineImagePresent bool
}

// Current is the model that a request changes or retries.
type Current struct {
	Selection
	WeightsCached   bool
	DownloadedBytes int64 // of an unfinished download, which stays on the disk
}

type Performance struct {
	Class string `json:"class"`
	Low   int    `json:"low_tokens_per_second"`
	High  int    `json:"high_tokens_per_second"`
	Note  string `json:"note"`
}

type Suggestion struct {
	CatalogID   string `json:"catalog_id,omitempty"`
	Quant       string `json:"quant,omitempty"`
	Context     int64  `json:"context,omitempty"`
	Accelerator string `json:"accelerator,omitempty"`
	// ParallelRequests is set when the request asked for more than one.
	ParallelRequests int64  `json:"parallel_requests,omitempty"`
	Message          string `json:"message"`
}

const (
	Fits       = "fits"
	DoesNotFit = "does_not_fit"
	UnknownFit = "unknown"
)

// FitResult matches the ModelFit API schema. AvailableVRAM and AvailableDisk
// are -1 when they could not be measured.
type FitResult struct {
	Verdict         string      `json:"verdict"`
	Accelerator     string      `json:"accelerator"`
	Node            string      `json:"node"`
	Reasons         []string    `json:"reasons"`
	Warnings        []string    `json:"warnings"`
	RequiredMemory  int64       `json:"required_memory_bytes"`
	AvailableMemory int64       `json:"available_memory_bytes"`
	RequiredVRAM    int64       `json:"required_vram_bytes"`
	AvailableVRAM   int64       `json:"available_vram_bytes"`
	RequiredDisk    int64       `json:"required_disk_bytes"`
	AvailableDisk   int64       `json:"available_disk_bytes"`
	GPUProduct      string      `json:"gpu_product,omitempty"`
	WeightsCached   bool        `json:"weights_cached"`
	Performance     Performance `json:"performance"`
	Suggestion      *Suggestion `json:"suggestion,omitempty"`
	// CapacityHidden says that the available values are left out, not unknown.
	CapacityHidden bool `json:"capacity_hidden,omitempty"`
}

const notReady = " is not ready or does not accept new workloads."

// WithoutCapacity is the result for people who cannot read the installation's
// servers. It keeps the server the model would run on, which its settings show
// anyway, and what the model needs. It leaves out free capacity, what other
// projects use and the other servers.
func (f FitResult) WithoutCapacity() FitResult {
	f.AvailableMemory, f.AvailableVRAM, f.AvailableDisk, f.CapacityHidden = -1, -1, -1, true
	reasons := []string{}
	switch f.Verdict {
	case DoesNotFit:
		reasons = append(reasons, "No server has enough free capacity for this model. Choose a smaller model or context, or ask an administrator what is free.")
		for _, reason := range f.Reasons {
			if strings.HasPrefix(reason, volumeReason) { // about the model itself
				reasons = append(reasons, reason)
			}
		}
	case UnknownFit:
		reasons = append(reasons, "Hakopod cannot confirm that this model fits, because a server does not report all its measurements. Ask an administrator to check it.")
	}
	f.Reasons = reasons
	warnings := []string{}
	for _, warning := range f.Warnings {
		if !strings.HasSuffix(warning, notReady) {
			warnings = append(warnings, warning)
		}
	}
	f.Warnings = warnings
	if f.Suggestion != nil {
		suggestion := *f.Suggestion
		suggestion.Message = "Another model or setting would fit."
		f.Suggestion = &suggestion
	}
	return f
}

// volumeReason starts the reason that names only the model's own volume.
const volumeReason = "Volume: "

const (
	mib = int64(1) << 20
	gib = int64(1) << 30

	// engineOverhead covers the engine process and its work buffers. Ollama
	// 0.40.26 with qwen3:0.6b on a CPU reported 27 MiB of buffers beyond the
	// weights and context; the rest is room for the process and larger models.
	// scripts/update-model-catalog.py uses the same value.
	engineOverhead = 512 * mib
	minimumReserve = 512 * mib
	diskReserve    = 5 * gib
	// engineImageDisk is what the pinned Ollama image takes on a server without
	// it. containerd keeps the compressed layers beside the unpacked files. On
	// amd64 that is 3.51 + 5.12 GB; on arm64 it is 2.64 + 3.74 GB. The unpacked
	// sizes come from the gzip trailers of the pinned layers, and the arm64 one
	// matches what a server reported. Measure again when ollamaImage changes.
	engineImageDisk = 8300 * mib

	// saturation caps every size and count so that no sum here can overflow.
	saturation = int64(1) << 58
)

var modelName = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)

// Resolve checks a request against the catalog and nodes. It returns an error
// only for invalid input; a model that does not fit is a FitResult. When
// current is set, its files are on current.Node and it stays there.
func (c *Catalog) Resolve(r Request, nodes []Node, current *Current) (Selection, FitResult, error) {
	return c.resolve(r, nodes, current, true)
}

// Fit is Resolve without an alternative for a model that does not fit. Working
// that out tries every other version, which is too much for a list of them.
func (c *Catalog) Fit(r Request, nodes []Node) (FitResult, error) {
	_, fit, err := c.resolve(r, nodes, nil, false)
	return fit, err
}

func (c *Catalog) resolve(r Request, nodes []Node, current *Current, suggest bool) (Selection, FitResult, error) {
	fail := func(format string, values ...any) (Selection, FitResult, error) {
		return Selection{}, FitResult{}, fmt.Errorf(format, values...)
	}
	if !modelName.MatchString(r.Name) {
		return fail("name: use 1 to 40 lowercase letters, digits or hyphens, starting with a letter and not ending with a hyphen")
	}
	entry, ok := c.entry(r.CatalogID)
	if !ok {
		return fail("catalog_id: %q is not in the model catalog; choose a listed model", r.CatalogID)
	}
	quant, ok := entry.quant(r.Quant)
	if !ok {
		return fail("quant: %s has no quant %q; choose %s", entry.Name, r.Quant, listQuants(entry))
	}
	context := r.Context
	if context == 0 {
		context = entry.DefaultContext
	}
	if !slices.Contains(entry.Contexts, context) {
		return fail("context: %s cannot be served with %d tokens; choose %s", entry.Name, r.Context, listContexts(entry))
	}
	accelerator := r.Accelerator
	if accelerator == "" && current != nil {
		accelerator = current.Accelerator // a change of context keeps the processor
	}
	switch accelerator {
	case "":
		accelerator = AcceleratorAuto
	case AcceleratorAuto, AcceleratorCPU, AcceleratorGPU:
	default:
		return fail("accelerator: %q is not supported; choose auto, cpu or gpu", accelerator)
	}
	parallel := r.ParallelRequests
	if parallel == 0 && current != nil {
		parallel = current.Parallel()
	}
	switch {
	case parallel != 0 && !slices.Contains(parallelChoices, parallel):
		return fail("parallel_requests: %d is not supported; choose 1, 2 or 4, or leave it out", parallel)
	case parallel > 1 && entry.Kind == kindEmbedding:
		return fail("parallel_requests: %s is an embedding model, and the engine answers one embedding request at a time", entry.Name)
	}
	pinned := r.Node
	if current != nil && current.Node != "" {
		if r.Node != "" && r.Node != current.Node {
			return fail("node: this model stays on %s, which holds its files; deploy another model to use %s", current.Node, r.Node)
		}
		pinned = current.Node
	} else if pinned != "" && !slices.ContainsFunc(nodes, func(n Node) bool { return n.Name == pinned }) {
		return fail("node: %q is not a server in this cluster; choose a listed server or leave it empty", pinned)
	}

	var ready []Node
	var skipped []string
	for _, node := range nodes {
		if pinned != "" && node.Name != pinned {
			continue
		}
		if node.Ready {
			ready = append(ready, node)
		} else {
			skipped = append(skipped, node.Name+notReady)
		}
	}
	slices.Sort(skipped)

	want := workload{entry: entry, quant: quant, context: context, parallel: max(1, parallel)}
	if current != nil && current.CatalogID == entry.ID && current.Quant == quant.Name {
		// The approved download stays approved after an upstream change or a
		// Hakopod update; only a new approval replaces it.
		want.current, want.cached = &current.Selection, current.WeightsCached
		if current.DownloadBytes > 0 {
			want.quant.DownloadBytes = current.DownloadBytes
		}
		want.downloaded = min(saturate(current.DownloadedBytes), saturate(want.quant.DownloadBytes))
	}
	selection, fit := want.choose(accelerator, ready)
	if parallel == 0 && entry.Kind == kindChat {
		selection, fit = want.widen(selection, fit, ready)
	}
	switch {
	case len(ready) == 0:
		// The check above ran against an empty server, only to fill in what is needed.
		fit.Verdict, fit.Node, fit.Reasons, fit.Warnings = DoesNotFit, pinned, skipped, []string{}
		selection.Node = pinned
		if len(skipped) == 0 && pinned != "" {
			fit.Reasons = []string{pinned + " holds this model's files and is no longer in the cluster."}
		} else if len(skipped) == 0 {
			fit.Reasons = []string{"The cluster has no server."}
		}
	case fit.Verdict == DoesNotFit:
		fit.Reasons = append(fit.Reasons, skipped...)
	default:
		fit.Warnings = append(fit.Warnings, skipped...)
	}
	if fit.Verdict == DoesNotFit && suggest {
		fit.Suggestion = c.suggest(want, accelerator, ready, fit, current != nil)
	}
	return selection, fit, nil
}

// workload is one catalog model as it would be served.
type workload struct {
	entry   Entry
	quant   Quant
	context int64
	// parallel requests each get a whole context; 0 means one.
	parallel int64
	current  *Selection // the same model as already deployed, if any
	cached   bool
	// downloaded is how much of the weights an unfinished download left on disk.
	downloaded int64
}

func (w workload) needed() int64 {
	return neededMemory(w.quant.DownloadBytes, w.context*max(1, w.parallel), w.entry.BytesPerToken)
}

// parallelChoices is every accepted number of parallel requests. On a CPU, four
// answered requests share the same memory reads and finish almost twice as many
// tokens per second as one after the other; more would mostly reserve memory.
var parallelChoices = []int64{1, 2, 4}

// widen lets a model that fits answer more requests at once, when the memory is
// there. On a CPU server the additional contexts take at most half of what would
// otherwise stay free, because other applications need memory too. A GPU belongs
// to the model alone, so there they may take all of it.
func (w workload) widen(selection Selection, fit FitResult, nodes []Node) (Selection, FitResult) {
	i := slices.IndexFunc(nodes, func(n Node) bool { return n.Name == fit.Node })
	if fit.Verdict != Fits || i < 0 {
		return selection, fit
	}
	for _, parallel := range slices.Backward(parallelChoices) {
		wider := w
		wider.parallel = parallel
		s, f := wider.on(nodes[i], fit.Accelerator)
		if f.Verdict == Fits && f.RequiredMemory-fit.RequiredMemory <= (fit.AvailableMemory-fit.RequiredMemory)/2 {
			return s, f
		}
	}
	return selection, fit
}

// choose checks every node and returns the best result: one that fits, then one
// that might, then the most available memory, then the name. auto prefers a GPU
// between equal verdicts.
func (w workload) choose(accelerator string, nodes []Node) (Selection, FitResult) {
	var selection Selection
	var best FitResult
	for _, node := range nodes {
		modes := []string{accelerator}
		if accelerator == AcceleratorAuto {
			modes = []string{AcceleratorCPU}
			if w.entry.GPURecommended && node.freeGPU() && !node.GPUShared && saturate(node.GPUMemoryBytes) >= w.needed() {
				modes = append(modes, AcceleratorGPU)
			}
		}
		for _, mode := range modes {
			s, fit := w.on(node, mode)
			if best.Verdict == "" || betterFit(fit, best) {
				selection, best = s, fit
			}
		}
	}
	if best.Verdict == "" {
		if accelerator == AcceleratorAuto {
			accelerator = AcceleratorCPU
		}
		return w.on(Node{}, accelerator)
	}
	return selection, best
}

func betterFit(a, b FitResult) bool {
	rank := map[string]int{Fits: 2, UnknownFit: 1, DoesNotFit: 0}
	if rank[a.Verdict] != rank[b.Verdict] {
		return rank[a.Verdict] > rank[b.Verdict]
	}
	if a.Accelerator != b.Accelerator {
		return a.Accelerator == AcceleratorGPU
	}
	// When nothing fits, explain the server with the largest free GPU rather than one without any.
	if a.Verdict == DoesNotFit && a.AvailableVRAM != b.AvailableVRAM {
		return a.AvailableVRAM > b.AvailableVRAM
	}
	if a.AvailableMemory != b.AvailableMemory {
		return a.AvailableMemory > b.AvailableMemory
	}
	return a.Node < b.Node
}

// on checks one node with a definite accelerator, cpu or gpu.
func (w workload) on(node Node, accelerator string) (Selection, FitResult) {
	name, need := w.entry.Name, w.needed()
	fit := FitResult{
		Accelerator: accelerator, Node: node.Name, Reasons: []string{}, Warnings: []string{},
		RequiredMemory: need, AvailableMemory: node.availableMemory(),
		RequiredDisk: diskReserve, AvailableDisk: max(-1, node.DiskFreeBytes),
		WeightsCached: w.cached, Performance: w.performance(accelerator),
	}
	if !w.cached {
		fit.RequiredDisk += saturate(w.quant.DownloadBytes) - w.downloaded
	}
	if !node.EngineImagePresent {
		fit.RequiredDisk += engineImageDisk
	}
	short, unknown := false, false
	lacks := func(format string, values ...any) {
		short, fit.Reasons = true, append(fit.Reasons, fmt.Sprintf(format, values...))
	}
	if accelerator == AcceleratorCPU && node.GPUOnly {
		lacks("%s accepts only workloads that use its GPU.", node.Name)
	}

	if accelerator == AcceleratorGPU {
		fit.RequiredVRAM, fit.GPUProduct = need, node.GPUProduct
		fit.RequiredMemory = w.gpuHostMemory()
		vram := saturate(node.GPUMemoryBytes)
		if node.freeGPU() {
			fit.AvailableVRAM = vram
			if vram == 0 || node.GPUShared {
				fit.AvailableVRAM = -1
			}
		}
		switch {
		case node.GPUs <= 0:
			lacks("%s has no NVIDIA GPU that Kubernetes can use.", node.Name)
		case !node.freeGPU():
			lacks("Every GPU on %s is already in use.", node.Name)
		case vram > 0 && vram < need:
			lacks("GPU memory: %s needs %s, %s is available on %s.", name, atLeast(need), atMost(vram), node.Name)
		case vram == 0 || node.GPUShared:
			// The model may spill into system memory, so that must be able to
			// hold all of it. The worst case is then slow rather than killed.
			unknown, fit.RequiredMemory = true, max(need, fit.RequiredMemory)
			cause := node.Name + " does not report how much memory its GPU has. GPU feature discovery in the NVIDIA device plugin reports it."
			if node.GPUShared {
				cause = "The GPU on " + node.Name + " is shared, so its free memory is unknown."
			}
			fit.Reasons = append(fit.Reasons, cause+" System memory must be able to hold the whole model, which may then run slowly.")
		}
	}

	if fit.AvailableMemory < fit.RequiredMemory {
		lacks("Memory: %s needs %s, %s is available on %s.", name, atLeast(fit.RequiredMemory), atMost(fit.AvailableMemory), node.Name)
		if node.MemoryPromised > 0 {
			fit.Reasons = append(fit.Reasons, fmt.Sprintf("Other models on %s are still promised %s that they do not use yet.", node.Name, atLeast(saturate(node.MemoryPromised))))
		}
	} else if node.MemoryUsed < 0 {
		// K3s reports nearly all memory as free to reserve, although it and
		// Hakopod use some of it, so reservations alone cannot show a fit.
		unknown = true
		fit.Reasons = append(fit.Reasons, "Memory use on "+node.Name+" could not be measured, so Hakopod knows only what other workloads reserved. Less may be free, and the model may then be stopped for using too much. The Kubernetes metrics server reports it.")
	}
	image := ""
	if !node.EngineImagePresent {
		image = " That includes " + atLeast(engineImageDisk) + " for the model engine's image, which is not on this server yet."
	}
	if fit.AvailableDisk < 0 {
		unknown = true
		fit.Reasons = append(fit.Reasons, fmt.Sprintf("Free disk space on %s is unknown. The model needs %s.%s", node.Name, atLeast(fit.RequiredDisk), image))
	} else if fit.AvailableDisk < fit.RequiredDisk {
		lacks("Disk: %s needs %s free, %s is available on %s.%s", name, atLeast(fit.RequiredDisk), atMost(fit.AvailableDisk), node.Name, image)
	}
	if w.volumeTooSmall() {
		lacks(volumeReason+"the download is %s, and this model's volume holds %d GiB. Deploy it as a new model instead.", atLeast(w.quant.DownloadBytes), w.current.VolumeGiB)
	}
	request, limit, free := node.cpuShare()
	if free < minimumCPU {
		lacks("CPU: %s needs %s cores, %s are available on %s.", name, cores(minimumCPU), cores(free), node.Name)
	} else if free < request {
		request = free
		fit.Warnings = append(fit.Warnings, fmt.Sprintf("Other workloads reserved most of the CPU on %s, so the model reserves only %s cores. It may answer slowly when the server is busy.", node.Name, cores(request)))
	}
	if node.CPUMillis > 0 && node.CPUMillis < spareCoreFrom {
		fit.Warnings = append(fit.Warnings, node.Name+" has one CPU core. The model may use most of it, so everything else on the server can slow down while it answers.")
	}

	switch {
	case short:
		fit.Verdict = DoesNotFit
	case unknown:
		fit.Verdict = UnknownFit
	default:
		fit.Verdict = Fits
	}
	selection := Selection{
		CatalogID: w.entry.ID, Quant: w.quant.Name, Reference: w.quant.Reference, Digest: w.quant.Digest,
		DownloadBytes: w.quant.DownloadBytes,
		Kind:          w.entry.Kind, Context: w.context, ParallelRequests: max(1, w.parallel), Accelerator: accelerator, Node: node.Name,
		VolumeGiB: volumeGiB(w.quant.DownloadBytes), MemoryMiB: ceilDiv(fit.RequiredMemory, mib),
		CPURequest: quantity(request), CPULimit: quantity(limit),
	}
	if w.current != nil {
		if w.current.Reference != "" && w.current.Digest != "" {
			selection.Reference, selection.Digest = w.current.Reference, w.current.Digest
		}
		if w.current.VolumeGiB > 0 {
			selection.VolumeGiB = w.current.VolumeGiB // an existing volume keeps its size
		}
	}
	return selection, fit
}

// suggest names the closest alternative that really fits. A deployed model can
// only change its context, so only that is offered for one.
func (c *Catalog) suggest(want workload, accelerator string, nodes []Node, fit FitResult, deployed bool) *Suggestion {
	modes := []string{accelerator}
	if accelerator == AcceleratorGPU && !deployed {
		modes = append(modes, AcceleratorCPU)
	}
	try := func(w workload) *Suggestion {
		for _, mode := range modes {
			s, fit := w.choose(mode, nodes)
			if len(nodes) == 0 || fit.Verdict != Fits {
				continue
			}
			slots, requests := int64(0), ""
			if want.parallel > 1 {
				slots, requests = s.Parallel(), fmt.Sprintf(" and %d requests at once", s.Parallel())
				if slots == 1 {
					requests = " and one request at a time"
				}
			}
			message := fmt.Sprintf("%s %s with a context of %d tokens%s fits on %s.", w.entry.Name, s.Quant, s.Context, requests, s.Node)
			if accelerator == AcceleratorGPU && s.Accelerator == AcceleratorCPU {
				message = strings.TrimSuffix(message, ".") + " in CPU mode, which is slower than a GPU."
			}
			return &Suggestion{CatalogID: s.CatalogID, Quant: s.Quant, Context: s.Context, Accelerator: s.Accelerator, ParallelRequests: slots, Message: message}
		}
		return nil
	}

	var options []workload
	if !deployed {
		// The same choice again, which can now fit in CPU mode, then other quants.
		options = append(options, want)
	}
	for _, parallel := range slices.Backward(parallelChoices) {
		if parallel < want.parallel {
			fewer := want
			fewer.parallel = parallel
			options = append(options, fewer)
		}
	}
	if !deployed {
		start := len(options)
		for _, q := range want.entry.Quants {
			if q.Name != want.quant.Name {
				options = append(options, workload{entry: want.entry, quant: q, context: want.context})
			}
		}
		slices.SortStableFunc(options[start:], largestFirst)
	}
	for _, size := range slices.Backward(want.entry.Contexts) {
		if size < want.context {
			smaller := want
			smaller.context = size
			options = append(options, smaller)
		}
	}
	if !deployed {
		start := len(options)
		for _, e := range c.Items {
			for _, q := range e.Quants {
				if e.Kind == want.entry.Kind {
					options = append(options, workload{entry: e, quant: q, context: e.DefaultContext})
				}
			}
		}
		slices.SortStableFunc(options[start:], largestFirst)
	}
	for _, option := range options {
		if s := try(option); s != nil {
			return s
		}
	}

	message := "No model of this kind in the catalog is known to fit. "
	if strings.HasPrefix(want.entry.ID, HuggingFacePrefix) {
		message = "No version of this model is known to fit, and no model of this kind in the catalog either. "
	}
	if deployed {
		message = "No smaller context or number of requests at once is known to fit. "
	}
	message += want.entry.Name + " needs a server with "
	if fit.Accelerator == AcceleratorGPU {
		message += "a free GPU of at least " + atLeast(fit.RequiredVRAM) + ", "
	}
	return &Suggestion{Message: message + fmt.Sprintf("%s of available memory, %s of free disk space and %s free CPU cores.",
		atLeast(fit.RequiredMemory), atLeast(fit.RequiredDisk), cores(minimumCPU))}
}

func largestFirst(a, b workload) int {
	switch {
	case a.quant.DownloadBytes > b.quant.DownloadBytes:
		return -1
	case a.quant.DownloadBytes < b.quant.DownloadBytes:
		return 1
	}
	return 0
}

// neededMemory is (weights + context memory + engine overhead) × 1.10. The same
// amount is needed in system memory for CPU mode and in VRAM for GPU mode.
func neededMemory(weights, context, bytesPerToken int64) int64 {
	tokens := saturate(context)
	if bytesPerToken = saturate(bytesPerToken); bytesPerToken > 0 && tokens > saturation/bytesPerToken {
		tokens = saturation
	} else {
		tokens *= bytesPerToken
	}
	total := saturate(weights) + tokens + engineOverhead
	return total + ceilDiv(total, 10)
}

// gpuHostMemory is the system memory for a model held in VRAM. It covers the
// engine overhead, 1.5 GiB for the CUDA runtime and transfer buffers, and an
// eighth of the weights as room to load. Ollama maps the file into memory and
// those pages count toward the container limit, but the kernel can drop them, so
// the limit does not need to hold the file. Not yet measured on a GPU server.
func (w workload) gpuHostMemory() int64 {
	return engineOverhead + 1536*mib + ceilDiv(saturate(w.quant.DownloadBytes), 8)
}

func volumeGiB(download int64) int64 {
	download = saturate(download)
	return ceilDiv(download+ceilDiv(download, 10), gib) + 1
}

func (w workload) volumeTooSmall() bool {
	return w.current != nil && w.current.VolumeGiB > 0 && ceilDiv(saturate(w.quant.DownloadBytes), gib) > w.current.VolumeGiB
}

func (n Node) freeGPU() bool { return n.GPUs > 0 && n.GPUsRequested < n.GPUs }

func (n Node) availableMemory() int64 {
	total := saturate(n.MemoryBytes)
	// Unknown use counts as 0 here; the verdict is then never better than unknown.
	taken := max(saturate(n.MemoryRequested), saturate(n.MemoryUsed)+saturate(n.MemoryPromised))
	return max(0, total-taken-max(minimumReserve, total/20))
}

const (
	// minimumCPU is the smallest reservation a model runs with. A server with
	// less than the usual share free gets what is left, down to this.
	minimumCPU = 250
	// gatewayCPU stays unreserved for the model gateway and the pod that replaces
	// it. Without it a model could take the last CPU, and no later key change,
	// including a deleted key, could reach the gateway.
	gatewayCPU = 100
	// spareCoreFrom is where the model leaves a whole core to the control plane.
	// Under it, that would leave the model nothing, so it leaves a quarter.
	spareCoreFrom = 1250
)

// cpuShare returns the usual request and limit, and the CPU a model may still
// reserve, in thousandths of a core.
func (n Node) cpuShare() (request, limit, free int64) {
	total := saturate(n.CPUMillis)
	limit = total - 1000
	if total < spareCoreFrom {
		limit = total * 3 / 4
	}
	limit = max(limit, minimumCPU)
	request = max(minimumCPU, min(2000, total/2, limit))
	return request, limit, max(0, total-saturate(n.CPURequested)-gatewayCPU)
}

// performance estimates speed from memory bandwidth, because generating one
// token reads every active weight once. The ranges are useful throughput: about
// 12 to 48 GB/s on servers and 150 to 700 GB/s on GPUs from an older 12 GB card
// to a current large one. Small models stop being limited by bandwidth, hence
// the caps.
func (w workload) performance(accelerator string) Performance {
	p := Performance{Class: accelerator}
	if w.entry.Kind == kindEmbedding {
		p.Note = "Estimate not available. Speed is not estimated for embedding models."
		return p
	}
	low, high := 12e9, 48e9
	p.Note = "Estimate from typical server memory speed and the size of the model, not a measurement."
	if accelerator == AcceleratorGPU {
		low, high = 150e9, 700e9
		p.Note = "Estimate from typical GPU memory speed and the size of the model, not a measurement. It assumes the whole model is in GPU memory."
	}
	active := float64(max(1, saturate(w.quant.DownloadBytes)))
	if w.entry.ActivePercent > 0 {
		active *= float64(w.entry.ActivePercent) / 100
	}
	p.Low = int(min(150, max(1, low/active)))
	p.High = int(min(300, max(1, high/active)))
	return p
}

func saturate(n int64) int64 { return min(max(n, 0), saturation) }

// ceilDiv rounds up. n is never negative and d is always positive here.
func ceilDiv(n, d int64) int64 {
	if n%d == 0 {
		return n / d
	}
	return n/d + 1
}

// atLeast and atMost round against the reader, so a shortage never reads as two
// equal numbers.
func atLeast(bytes int64) string {
	return fmt.Sprintf("%.1f GiB", math.Ceil(float64(bytes)/float64(gib)*10)/10)
}
func atMost(bytes int64) string {
	return fmt.Sprintf("%.1f GiB", math.Floor(float64(bytes)/float64(gib)*10)/10)
}

func cores(millis int64) string { return strconv.FormatFloat(float64(millis)/1000, 'f', -1, 64) }

func quantity(millis int64) string {
	if millis%1000 == 0 {
		return strconv.FormatInt(millis/1000, 10)
	}
	return strconv.FormatInt(millis, 10) + "m"
}

func listQuants(e Entry) string {
	names := make([]string, len(e.Quants))
	for i, q := range e.Quants {
		names[i] = q.Name
	}
	return strings.Join(names, " or ")
}

func listContexts(e Entry) string {
	sizes := make([]string, len(e.Contexts))
	for i, size := range e.Contexts {
		sizes[i] = strconv.FormatInt(size, 10)
	}
	return strings.Join(sizes, ", ")
}
