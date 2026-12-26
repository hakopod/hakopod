package models

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
)

// fitServer is a mostly idle server with the engine image: 0.5 GiB of memory and
// a quarter core reserved.
func fitServer(name string, memoryGiB, cpu int64) Node {
	return Node{Name: name, Ready: true, MemoryBytes: memoryGiB * gib, MemoryRequested: gib / 2, MemoryUsed: gib / 2,
		CPUMillis: cpu * 1000, CPURequested: 250, DiskFreeBytes: 200 * gib, EngineImagePresent: true}
}

func fitGPU(name string, memoryGiB, vramGiB int64) Node {
	n := fitServer(name, memoryGiB, 8)
	n.GPUs, n.GPUMemoryBytes, n.GPUProduct = 1, vramGiB*gib, "NVIDIA-Test"
	return n
}

func fitWith(n Node, change func(*Node)) Node { change(&n); return n }

func fitRequest(id, quant string) Request {
	return Request{Name: "test", CatalogID: id, Quant: quant}
}

func fitResolve(t *testing.T, r Request, nodes ...Node) (Selection, FitResult) {
	t.Helper()
	s, fit, err := Default().Resolve(r, nodes, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, fit
}

// TestFitEveryModel checks each entry, quant, context and accelerator on each
// server shape against the documented rules, worked out separately here.
func TestFitEveryModel(t *testing.T) {
	shapes := map[string]Node{
		"cpu 1 core":   fitServer("a", 4, 1),
		"cpu 2 GiB":    fitServer("a", 2, 2),
		"cpu 4 GiB":    fitServer("a", 4, 2),
		"cpu 8 GiB":    fitServer("a", 8, 4),
		"cpu 16 GiB":   fitServer("a", 16, 8),
		"cpu 64 GiB":   fitServer("a", 64, 16),
		"gpu 12 GiB":   fitGPU("a", 32, 12),
		"gpu 24 GiB":   fitGPU("a", 64, 24),
		"gpu, low RAM": fitGPU("a", 4, 24),
		"no labels":    fitGPU("a", 32, 0),
		"shared":       fitWith(fitGPU("a", 32, 24), func(n *Node) { n.GPUShared, n.GPUs = true, 4 }),
		"gpu busy":     fitWith(fitGPU("a", 32, 24), func(n *Node) { n.GPUsRequested = 1 }),
		"no metrics":   fitWith(fitServer("a", 16, 8), func(n *Node) { n.MemoryUsed = -1 }),
		"no disk":      fitWith(fitServer("a", 16, 8), func(n *Node) { n.DiskFreeBytes = -1 }),
		"small disk":   fitWith(fitServer("a", 64, 8), func(n *Node) { n.DiskFreeBytes = 10 * gib }),
		"promised":     fitWith(fitServer("a", 16, 8), func(n *Node) { n.MemoryPromised = 6 * gib }),
		"no image":     fitWith(fitServer("a", 16, 8), func(n *Node) { n.DiskFreeBytes, n.EngineImagePresent = 16*gib, false }),
		"cpu reserved": fitWith(fitServer("a", 64, 8), func(n *Node) { n.CPURequested = 7900 }),
		"empty":        {Name: "a", Ready: true},
	}
	shortage := regexp.MustCompile(`needs [0-9.]+ (GiB|cores)`)
	for shape, node := range shapes {
		for _, entry := range Default().Items {
			for _, quant := range entry.Quants {
				for _, context := range entry.Contexts {
					for _, accelerator := range []string{"auto", "cpu", "gpu"} {
						name := fmt.Sprintf("%s/%s/%s/%d/%s", shape, entry.ID, quant.Name, context, accelerator)
						r := fitRequest(entry.ID, quant.Name)
						r.Context, r.Accelerator, r.ParallelRequests = context, accelerator, 1
						s, fit := fitResolve(t, r, node)

						need := int64(math.Ceil(float64(quant.DownloadBytes+context*entry.BytesPerToken+512*mib) * 1.1))
						knownVRAM := node.GPUs > node.GPUsRequested && node.GPUMemoryBytes > 0 && !node.GPUShared
						gpuFits := knownVRAM && node.GPUMemoryBytes >= need
						if accelerator == "auto" && (s.Accelerator == "gpu") != (gpuFits && entry.GPURecommended) {
							t.Fatalf("%s: auto chose %s", name, s.Accelerator)
						}
						used := max(node.MemoryRequested, max(0, node.MemoryUsed)+node.MemoryPromised)
						available := max(0, node.MemoryBytes-used-max(512*mib, node.MemoryBytes/20))
						disk := quant.DownloadBytes + 5*gib
						if !node.EngineImagePresent {
							disk += 8300 * mib
						}
						want := Fits
						memory := need
						if s.Accelerator == "gpu" {
							if fit.RequiredVRAM < need-1 || fit.RequiredVRAM > need+1 {
								t.Fatalf("%s: needs %d of VRAM, want %d", name, fit.RequiredVRAM, need)
							}
							memory = 2*gib + quant.DownloadBytes/8
							switch {
							case gpuFits:
							case node.GPUs <= node.GPUsRequested, node.GPUMemoryBytes > 0 && node.GPUMemoryBytes < need:
								want = DoesNotFit
							default:
								want, memory = UnknownFit, max(memory, need)
							}
						}
						if (node.DiskFreeBytes < 0 || node.MemoryUsed < 0) && want == Fits {
							want = UnknownFit
						}
						if available < memory || (node.DiskFreeBytes >= 0 && node.DiskFreeBytes < disk) || node.CPUMillis-node.CPURequested < 350 {
							want = DoesNotFit
						}
						if fit.Verdict != want {
							t.Fatalf("%s: verdict %s, want %s: %v", name, fit.Verdict, want, fit.Reasons)
						}
						fitCheckResult(t, name, s, fit, node)
						if want == DoesNotFit && node.CPUMillis > 0 && (accelerator != "gpu" || node.GPUs > 0 && node.GPUsRequested == 0) &&
							!slices.ContainsFunc(fit.Reasons, shortage.MatchString) {
							t.Fatalf("%s: no amount in %v", name, fit.Reasons)
						}
						if fit.Suggestion != nil && fit.Suggestion.CatalogID != "" {
							suggested := fitRequest(fit.Suggestion.CatalogID, fit.Suggestion.Quant)
							suggested.Context, suggested.Accelerator = fit.Suggestion.Context, fit.Suggestion.Accelerator
							if _, again := fitResolve(t, suggested, node); again.Verdict != Fits {
								t.Fatalf("%s: suggestion %+v is %s: %v", name, fit.Suggestion, again.Verdict, again.Reasons)
							}
						}
					}
				}
			}
		}
	}
}

// fitCheckResult holds the properties every result must have.
func fitCheckResult(t *testing.T, name string, s Selection, fit FitResult, node Node) {
	t.Helper()
	if fit.Reasons == nil || fit.Warnings == nil || s.Accelerator != fit.Accelerator || s.Node != fit.Node {
		t.Fatalf("%s: inconsistent result %+v %+v", name, s, fit)
	}
	if fit.Verdict == Fits && (fit.RequiredMemory > fit.AvailableMemory || fit.RequiredVRAM > max(0, fit.AvailableVRAM) || fit.RequiredDisk > fit.AvailableDisk || len(fit.Reasons) != 0) {
		t.Fatalf("%s: fits without room: %+v", name, fit)
	}
	if fit.Verdict != Fits && len(fit.Reasons) == 0 {
		t.Fatalf("%s: no reason for %s", name, fit.Verdict)
	}
	if (fit.Verdict == DoesNotFit) != (fit.Suggestion != nil) || fit.Suggestion != nil && fit.Suggestion.Message == "" {
		t.Fatalf("%s: verdict %s has suggestion %+v", name, fit.Verdict, fit.Suggestion)
	}
	if s.MemoryMiB*mib < fit.RequiredMemory || s.MemoryMiB*mib-fit.RequiredMemory >= mib {
		t.Fatalf("%s: reserves %d MiB for %d bytes", name, s.MemoryMiB, fit.RequiredMemory)
	}
	request, limit := resource.MustParse(s.CPURequest), resource.MustParse(s.CPULimit)
	if request.MilliValue() <= 0 || request.Cmp(limit) > 0 {
		t.Fatalf("%s: CPU request %s, limit %s", name, s.CPURequest, s.CPULimit)
	}
	if fit.Verdict != DoesNotFit && (limit.MilliValue() >= node.CPUMillis || node.CPUMillis >= 2000 && limit.MilliValue() > node.CPUMillis-1000) {
		t.Fatalf("%s: CPU limit %s starves a server with %dm", name, s.CPULimit, node.CPUMillis)
	}
	if p := fit.Performance; !strings.HasPrefix(p.Note, "Estimate") || p.Low > p.High || p.Class != fit.Accelerator || (s.Kind == kindEmbedding) != (p.High == 0) {
		t.Fatalf("%s: performance %+v", name, p)
	}
}

// TestFitParallelRequests checks the automatic number of requests on every model
// and several servers: it never changes whether or where a model fits, it leaves
// half of the spare memory on a CPU server, and naming it gives the same plan.
func TestFitParallelRequests(t *testing.T) {
	widened := map[int64]int{}
	for _, node := range []Node{fitServer("a", 4, 2), fitServer("a", 8, 4), fitServer("a", 16, 8), fitServer("a", 64, 16), fitGPU("a", 32, 12), fitGPU("a", 64, 24),
		fitGPU("a", 32, 0), fitWith(fitServer("a", 16, 8), func(n *Node) { n.MemoryUsed = -1 })} {
		for _, entry := range Default().Items {
			for _, context := range entry.Contexts {
				r := fitRequest(entry.ID, entry.DefaultQuant)
				r.Context = context
				auto, fit := fitResolve(t, r, node)
				r.ParallelRequests = 1
				_, one := fitResolve(t, r, node)
				name := fmt.Sprintf("%s/%d on %d GiB, %d requests", entry.ID, context, node.MemoryBytes/gib, auto.ParallelRequests)
				widened[auto.ParallelRequests]++
				if fit.Verdict != one.Verdict || fit.Node != one.Node || fit.Accelerator != one.Accelerator {
					t.Fatalf("%s: %+v, with one request: %+v", name, fit, one)
				}
				if auto.ParallelRequests > 1 && (entry.Kind == kindEmbedding || fit.Verdict != Fits || fit.RequiredMemory-one.RequiredMemory > (one.AvailableMemory-one.RequiredMemory)/2) {
					t.Fatalf("%s takes %d instead of %d, %d available", name, fit.RequiredMemory, one.RequiredMemory, one.AvailableMemory)
				}
				r.ParallelRequests = auto.ParallelRequests
				named, again := fitResolve(t, r, node)
				if named != auto || again.RequiredMemory != fit.RequiredMemory || again.Verdict != fit.Verdict {
					t.Fatalf("%s: %+v, when named %+v", name, auto, named)
				}
			}
		}
	}
	if widened[1] == 0 || widened[2] == 0 || widened[4] == 0 {
		t.Fatalf("not every number was chosen: %v", widened)
	}
}

func TestFitParallelRequestsAreReservedAndKept(t *testing.T) {
	r := fitRequest("llama3.2-3b", "Q4_K_M")
	r.ParallelRequests = 1
	one, single := fitResolve(t, r, fitServer("a", 16, 8))
	r.ParallelRequests = 4
	four, fit := fitResolve(t, r, fitServer("a", 16, 8))
	context := one.Context * 114688 * 3
	if extra := fit.RequiredMemory - single.RequiredMemory; extra < context || extra > context*12/10 {
		t.Fatalf("three more contexts of %d bytes reserve %d", context, extra)
	}
	if got := (Ollama{}).Service(four).Env["OLLAMA_NUM_PARALLEL"]; got != "4" {
		t.Fatalf("engine gets %q", got)
	}
	// A model saved before the setting existed keeps answering one at a time.
	old := one
	old.ParallelRequests = 0
	if got := (Ollama{}).Service(old).Env["OLLAMA_NUM_PARALLEL"]; got != "1" {
		t.Fatalf("saved model gets %q", got)
	}
	for _, current := range []Selection{old, four} {
		r.ParallelRequests = 0
		s, _, err := Default().Resolve(r, []Node{fitServer("a", 64, 16)}, &Current{Selection: current, WeightsCached: true})
		if err != nil || s.Parallel() != current.Parallel() {
			t.Fatalf("%d requests became %d: %v", current.Parallel(), s.Parallel(), err)
		}
	}
	// Too many requests are refused with a smaller number, not reduced silently.
	r.ParallelRequests, r.Context = 4, 32768
	_, fit = fitResolve(t, r, fitServer("a", 16, 8))
	if fit.Verdict != DoesNotFit || fit.Suggestion.ParallelRequests != 2 || fit.Suggestion.Context != 32768 || !strings.Contains(fit.Suggestion.Message, "2 requests at once") {
		t.Fatalf("%s %+v", fit.Verdict, fit.Suggestion)
	}
}

func TestFitRejectsInvalidInput(t *testing.T) {
	nodes := []Node{fitServer("worker-1", 64, 8), fitServer("worker-2", 64, 8)}
	current := &Current{Selection: Selection{CatalogID: "llama3.1-8b", Quant: "Q4_K_M", Node: "worker-1"}}
	tests := []struct {
		name    string
		change  func(*Request)
		current *Current
		want    string
	}{
		{"unknown model", func(r *Request) { r.CatalogID = "gpt" }, nil, "catalog_id"},
		{"unknown quant", func(r *Request) { r.Quant = "Q2_K" }, nil, "quant"},
		{"empty quant", func(r *Request) { r.Quant = "" }, nil, "quant"},
		{"unlisted context", func(r *Request) { r.Context = 8193 }, nil, "context"},
		{"negative context", func(r *Request) { r.Context = -1 }, nil, "context"},
		{"accelerator", func(r *Request) { r.Accelerator = "tpu" }, nil, "accelerator"},
		{"unknown node", func(r *Request) { r.Node = "worker-9" }, nil, "node"},
		{"other node than current", func(r *Request) { r.Node = "worker-2" }, current, "node"},
		{"empty name", func(r *Request) { r.Name = "" }, nil, "name"},
		{"name starts with digit", func(r *Request) { r.Name = "3b" }, nil, "name"},
		{"name ends with hyphen", func(r *Request) { r.Name = "a-" }, nil, "name"},
		{"name uppercase", func(r *Request) { r.Name = "Qwen" }, nil, "name"},
		{"name newline", func(r *Request) { r.Name = "qwen\n" }, nil, "name"},
		{"name too long", func(r *Request) { r.Name = strings.Repeat("a", 41) }, nil, "name"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := fitRequest("llama3.1-8b", "Q4_K_M")
			test.change(&r)
			if _, _, err := Default().Resolve(r, nodes, test.current); err == nil || !strings.HasPrefix(err.Error(), test.want+":") {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}
	for _, name := range []string{"a", "qwen3-8b", strings.Repeat("a", 40)} {
		r := fitRequest("llama3.1-8b", "Q4_K_M")
		r.Name = name
		if _, _, err := Default().Resolve(r, nodes, nil); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestFitChoosesNode(t *testing.T) {
	notReady := fitWith(fitServer("big", 128, 32), func(n *Node) { n.Ready = false })
	noDisk := fitWith(fitServer("nodisk", 64, 8), func(n *Node) { n.DiskFreeBytes = -1 })
	tests := []struct {
		name, id, accelerator, pin string
		nodes                      []Node
		node, mode, verdict        string
	}{
		{"most memory", "llama3.1-8b", "", "", []Node{fitServer("a", 16, 8), fitServer("b", 32, 8)}, "b", "cpu", Fits},
		{"name breaks a tie", "llama3.1-8b", "", "", []Node{fitServer("b", 16, 8), fitServer("a", 16, 8)}, "a", "cpu", Fits},
		{"not ready is skipped", "llama3.1-8b", "", "", []Node{notReady, fitServer("a", 16, 8)}, "a", "cpu", Fits},
		{"fits before unknown", "llama3.1-8b", "", "", []Node{noDisk, fitServer("a", 16, 8)}, "a", "cpu", Fits},
		{"unknown before short", "llama3.1-8b", "", "", []Node{noDisk, fitServer("a", 2, 8)}, "nodisk", "cpu", UnknownFit},
		{"chosen by the user", "llama3.1-8b", "", "a", []Node{fitServer("a", 16, 8), fitServer("b", 32, 8)}, "a", "cpu", Fits},
		{"chosen but not ready", "llama3.1-8b", "", "big", []Node{notReady, fitServer("a", 16, 8)}, "big", "cpu", DoesNotFit},
		{"auto takes the GPU", "llama3.1-8b", "", "", []Node{fitServer("a", 64, 16), fitGPU("g", 8, 12)}, "g", "gpu", Fits},
		{"auto leaves the GPU to models that need it", "bge-m3", "", "", []Node{fitGPU("g", 16, 12)}, "g", "cpu", Fits},
		{"auto falls back when VRAM is short", "mistral-small3.2-24b", "", "", []Node{fitGPU("g", 64, 12)}, "g", "cpu", Fits},
		{"auto ignores a GPU without labels", "llama3.1-8b", "auto", "", []Node{fitGPU("g", 32, 0)}, "g", "cpu", Fits},
		{"the largest GPU explains a shortage", "mistral-small3.2-24b", "gpu", "", []Node{fitServer("a", 64, 8), fitGPU("g", 8, 12)}, "g", "gpu", DoesNotFit},
		{"no servers", "llama3.1-8b", "", "", nil, "", "cpu", DoesNotFit},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := fitRequest(test.id, "Q4_K_M")
			if test.id == "bge-m3" {
				r.Quant = "F16"
			}
			r.Accelerator, r.Node = test.accelerator, test.pin
			s, fit := fitResolve(t, r, test.nodes...)
			if s.Node != test.node || s.Accelerator != test.mode || fit.Verdict != test.verdict {
				t.Fatalf("got %s %s %s: %v", s.Node, s.Accelerator, fit.Verdict, fit.Reasons)
			}
			slices.Reverse(test.nodes)
			if again, _ := fitResolve(t, r, test.nodes...); again != s {
				t.Fatalf("order of servers changed the answer: %+v, %+v", s, again)
			}
			if slices.ContainsFunc(test.nodes, func(n Node) bool { return !n.Ready }) &&
				!strings.Contains(strings.Join(append(fit.Warnings, fit.Reasons...), " "), "big is not ready") {
				t.Fatalf("the skipped server is not explained: %+v", fit)
			}
		})
	}
}

func TestFitExplainsShortages(t *testing.T) {
	gpu := fitGPU("worker-1", 32, 12)
	tests := []struct {
		name, id, quant, accelerator string
		context                      int64
		node                         Node
		reason                       string
		suggestion                   Suggestion
	}{
		{"larger quant to smaller quant", "llama3.1-8b", "Q8_0", "", 0, fitServer("worker-1", 8, 4),
			"Memory: Llama 3.1 8B needs 10.4 GiB, 7.0 GiB is available on worker-1.",
			Suggestion{CatalogID: "llama3.1-8b", Quant: "Q4_K_M", Context: 8192, Accelerator: "cpu"}},
		{"smaller context", "llama3.1-8b", "Q4_K_M", "", 131072, fitServer("worker-1", 8, 4),
			"needs 23.2 GiB, 7.0 GiB is available on worker-1",
			Suggestion{CatalogID: "llama3.1-8b", Quant: "Q4_K_M", Context: 8192, Accelerator: "cpu"}},
		{"another model", "mistral-small3.2-24b", "Q4_K_M", "", 4096, fitServer("worker-1", 4, 2),
			"3.0 GiB is available on worker-1",
			Suggestion{CatalogID: "qwen3-0.6b", Quant: "Q4_K_M", Context: 4096, Accelerator: "cpu"}},
		{"VRAM short, CPU mode fits", "mistral-small3.2-24b", "Q4_K_M", "gpu", 0, gpu,
			"GPU memory: Mistral Small 3.2 24B needs 17.5 GiB, 12.0 GiB is available on worker-1.",
			Suggestion{CatalogID: "mistral-small3.2-24b", Quant: "Q4_K_M", Context: 8192, Accelerator: "cpu"}},
		{"GPU in use", "llama3.1-8b", "Q4_K_M", "gpu", 0, fitWith(gpu, func(n *Node) { n.GPUsRequested = 1 }),
			"Every GPU on worker-1 is already in use.",
			Suggestion{CatalogID: "llama3.1-8b", Quant: "Q4_K_M", Context: 8192, Accelerator: "cpu"}},
		{"disk", "llama3.1-8b", "Q8_0", "", 0, fitWith(fitServer("worker-1", 64, 8), func(n *Node) { n.DiskFreeBytes = 10 * gib }),
			"Disk: Llama 3.1 8B needs 13.0 GiB free, 10.0 GiB is available on worker-1.",
			Suggestion{CatalogID: "llama3.1-8b", Quant: "Q4_K_M", Context: 8192, Accelerator: "cpu"}},
		{"another embedding model", "bge-m3", "F16", "", 0, fitServer("worker-1", 2, 2),
			"needs 2.6 GiB, 1.0 GiB is available on worker-1",
			Suggestion{CatalogID: "nomic-embed-text-v1.5", Quant: "F16", Context: 2048, Accelerator: "cpu"}},
		{"nothing fits", "llama3.1-8b", "Q4_K_M", "", 0, fitWith(fitServer("worker-1", 2, 2), func(n *Node) { n.MemoryUsed = 2 * gib }),
			"needs 6.7 GiB, 0.0 GiB is available on worker-1", Suggestion{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := fitRequest(test.id, test.quant)
			r.Accelerator, r.Context = test.accelerator, test.context
			_, fit := fitResolve(t, r, test.node)
			if fit.Verdict != DoesNotFit || !strings.Contains(strings.Join(fit.Reasons, " "), test.reason) {
				t.Fatalf("%s: %v", fit.Verdict, fit.Reasons)
			}
			got := *fit.Suggestion
			t.Log(got.Message)
			if test.suggestion.CatalogID == "" && !strings.Contains(got.Message, "6.7 GiB of available memory") {
				t.Fatalf("message %q does not say what is needed", got.Message)
			}
			got.Message = ""
			if got != test.suggestion {
				t.Fatalf("suggestion %+v, want %+v", got, test.suggestion)
			}
		})
	}
}

func TestFitGPUOnlyServer(t *testing.T) {
	node := fitWith(fitGPU("g", 64, 24), func(n *Node) { n.GPUOnly = true })
	for accelerator, want := range map[string]string{AcceleratorCPU: DoesNotFit, AcceleratorGPU: Fits} {
		_, fit, err := Default().Resolve(Request{Name: "m", CatalogID: "llama3.1-8b", Quant: "Q4_K_M", Accelerator: accelerator}, []Node{node}, nil)
		if err != nil || fit.Verdict != want {
			t.Fatalf("%s: %+v %v", accelerator, fit, err)
		}
	}
}

func TestFitUnknownGPUMemory(t *testing.T) {
	shared := func(ram int64) Node {
		return fitWith(fitGPU("g", ram, 24), func(n *Node) { n.GPUShared, n.GPUs = true, 4 })
	}
	for name, test := range map[string]struct {
		node    Node
		verdict string
	}{
		"no labels, enough RAM":     {fitGPU("g", 32, 0), UnknownFit},
		"no labels, little RAM":     {fitGPU("g", 6, 0), DoesNotFit},
		"shared, enough RAM":        {shared(32), UnknownFit},
		"shared, little RAM":        {shared(6), DoesNotFit},
		"exclusive GPU, little RAM": {fitGPU("g", 6, 24), Fits},
	} {
		r := fitRequest("llama3.1-8b", "Q4_K_M")
		r.Accelerator = "gpu"
		s, fit := fitResolve(t, r, test.node)
		if fit.Verdict != test.verdict {
			t.Errorf("%s: %s %v", name, fit.Verdict, fit.Reasons)
		}
		if whole := s.MemoryMiB*mib >= fit.RequiredVRAM; whole != (fit.AvailableVRAM == -1) {
			t.Errorf("%s: %d MiB of system memory with VRAM %d", name, s.MemoryMiB, fit.AvailableVRAM)
		}
	}
}

func TestFitKeepsCurrentModel(t *testing.T) {
	approved := strings.Repeat("ab", 32)
	selection := Selection{CatalogID: "llama3.1-8b", Quant: "Q4_K_M", Reference: "llama3.1:8b", Digest: approved, Accelerator: "cpu", Node: "a", VolumeGiB: 20}
	current := &Current{Selection: selection, WeightsCached: true}
	nodes := []Node{fitWith(fitServer("a", 16, 8), func(n *Node) { n.DiskFreeBytes = 6 * gib }), fitServer("b", 64, 16)}
	r := fitRequest("llama3.1-8b", "Q4_K_M")
	r.Context = 16384
	s, fit, err := Default().Resolve(r, nodes, current)
	if err != nil || fit.Verdict != Fits || s.Node != "a" || s.Digest != approved || s.VolumeGiB != 20 || !fit.WeightsCached || fit.RequiredDisk != 5*gib {
		t.Fatalf("%+v %+v %v", s, fit, err)
	}
	// Without the files on disk, the same server is short of space, and only a
	// smaller context may be offered for a deployed model.
	if _, fit, _ = Default().Resolve(r, nodes, &Current{Selection: selection}); fit.Verdict != DoesNotFit || fit.Suggestion.CatalogID != "" {
		t.Fatalf("%+v", fit)
	}
	r.Context = 131072
	if _, fit, _ = Default().Resolve(r, nodes, current); fit.Verdict != DoesNotFit || fit.Suggestion.Context != 65536 && fit.Suggestion.Context != 32768 {
		t.Fatalf("%+v", fit.Suggestion)
	}
	// A change that names no accelerator keeps the current one.
	nodes[0].GPUs, nodes[0].GPUMemoryBytes = 1, 24*gib
	r.Context = 0
	if s, _, _ = Default().Resolve(r, nodes, current); s.Accelerator != "cpu" {
		t.Fatalf("changed to %s", s.Accelerator)
	}
	if _, fit, err = Default().Resolve(r, nodes[1:], current); err != nil || fit.Verdict != DoesNotFit || fit.Node != "a" || !strings.Contains(fit.Reasons[0], "no longer in the cluster") {
		t.Fatalf("lost server: %+v %v", fit, err)
	}
}

// The first model's engine has a pod but has not loaded its weights: its request
// is far below the memory it was promised.
func TestFitCountsMemoryPromisedToOtherModels(t *testing.T) {
	r := fitRequest("llama3.1-8b", "Q4_K_M")
	r.ParallelRequests = 1
	node := fitWith(fitServer("a", 16, 8), func(n *Node) { n.MemoryUsed = 5 * gib })
	first, fit := fitResolve(t, r, node)
	if fit.Verdict != Fits {
		t.Fatalf("first model: %+v", fit)
	}
	node.MemoryRequested += first.MemoryMiB * mib
	node.MemoryPromised = first.MemoryMiB * mib
	_, fit = fitResolve(t, r, node)
	if fit.Verdict != DoesNotFit || !strings.Contains(strings.Join(fit.Reasons, " "), "Other models on a are still promised 6.7 GiB that they do not use yet.") {
		t.Fatalf("second model while the first loads: %s %v", fit.Verdict, fit.Reasons)
	}
	// Once loaded, the promise has become measured use and the answer is the same.
	loaded := fitWith(node, func(n *Node) { n.MemoryUsed, n.MemoryPromised = n.MemoryUsed+n.MemoryPromised, 0 })
	if _, again := fitResolve(t, r, loaded); again.AvailableMemory != fit.AvailableMemory || again.Verdict != DoesNotFit {
		t.Fatalf("after loading: %+v, while loading: %+v", again, fit)
	}
}

func TestFitWithoutMemoryMetrics(t *testing.T) {
	r := fitRequest("llama3.1-8b", "Q4_K_M")
	node := fitWith(fitServer("a", 8, 4), func(n *Node) { n.MemoryUsed = -1 })
	_, fit := fitResolve(t, r, node)
	if fit.Verdict != UnknownFit || !strings.HasPrefix(fit.Reasons[0], "Memory use on a could not be measured") {
		t.Fatalf("%s: %v", fit.Verdict, fit.Reasons)
	}
	// The same server with most of its memory in use does not fit, which is why
	// the missing measurement may not read as a fit.
	node.MemoryUsed = 5 * gib
	if _, fit = fitResolve(t, r, node); fit.Verdict != DoesNotFit {
		t.Fatalf("measured: %+v", fit)
	}
	node.MemoryUsed, node.MemoryRequested = -1, 7*gib
	if _, fit = fitResolve(t, r, node); fit.Verdict != DoesNotFit {
		t.Fatalf("already short: %+v", fit)
	}
}

func TestFitDisk(t *testing.T) {
	r := fitRequest("llama3.2-3b", "Q4_K_M")
	entry, _ := Default().entry(r.CatalogID)
	quant, _ := entry.quant(r.Quant)
	node := fitWith(fitServer("a", 16, 8), func(n *Node) { n.DiskFreeBytes = 8 * gib })
	if _, fit := fitResolve(t, r, node); fit.Verdict != Fits || fit.RequiredDisk != quant.DownloadBytes+5*gib {
		t.Fatalf("with the engine image: %+v", fit)
	}
	node.EngineImagePresent = false
	_, fit := fitResolve(t, r, node)
	if fit.Verdict != DoesNotFit || fit.RequiredDisk != quant.DownloadBytes+5*gib+engineImageDisk || !strings.Contains(fit.Reasons[0], "8.2 GiB for the model engine's image") {
		t.Fatalf("without the engine image: %+v", fit)
	}
	node.EngineImagePresent = true

	selection := Selection{CatalogID: r.CatalogID, Quant: r.Quant, Reference: "llama3.2:3b", Digest: strings.Repeat("ab", 32), Node: "a", VolumeGiB: 4}
	resolve := func(current Current) (Selection, FitResult) {
		s, fit, err := Default().Resolve(r, []Node{node}, &current)
		if err != nil {
			t.Fatal(err)
		}
		return s, fit
	}
	if _, fit = resolve(Current{Selection: selection, DownloadedBytes: gib}); fit.RequiredDisk != quant.DownloadBytes+4*gib {
		t.Fatalf("unfinished download: %+v", fit)
	}
	selection.DownloadBytes = 3 * gib
	s, fit := resolve(Current{Selection: selection})
	if fit.Verdict != Fits || fit.RequiredDisk != 8*gib || s.DownloadBytes != 3*gib || s.MemoryMiB*mib < neededMemory(3*gib, s.Context, entry.BytesPerToken) {
		t.Fatalf("an approved download with another size: %+v %+v", s, fit)
	}
	node.DiskFreeBytes, selection.DownloadBytes = 200*gib, 5*gib
	if _, fit = resolve(Current{Selection: selection}); fit.Verdict != DoesNotFit || fit.Reasons[0] != "Volume: the download is 5.0 GiB, and this model's volume holds 4 GiB. Deploy it as a new model instead." {
		t.Fatalf("a download larger than the volume: %+v", fit)
	}
}

func TestFitWarnings(t *testing.T) {
	tests := []struct {
		name          string
		node          Node
		want          string
		request, most string
	}{
		{"one core", fitServer("a", 16, 1), "has one CPU core", "500m", "750m"},
		{"two cores", fitServer("a", 16, 2), "", "1", "1"},
		{"four cores", fitServer("a", 16, 4), "", "2", "3"},
		{"reserved CPU", fitWith(fitServer("a", 16, 4), func(n *Node) { n.CPURequested = 3400 }), "reserves only 0.5 cores", "500m", "3"},
	}
	for _, test := range tests {
		s, fit := fitResolve(t, fitRequest("qwen3-0.6b", "Q4_K_M"), test.node)
		if fit.Verdict != Fits || s.CPURequest != test.request || s.CPULimit != test.most {
			t.Errorf("%s: %s, CPU %s to %s", test.name, fit.Verdict, s.CPURequest, s.CPULimit)
		}
		if got := strings.Join(fit.Warnings, " "); !strings.Contains(got, test.want) || test.want == "" && got != "" {
			t.Errorf("%s: warnings %q", test.name, got)
		}
	}
}

func TestFitEstimatesSpeed(t *testing.T) {
	speed := func(id, quant, accelerator string) Performance {
		r := fitRequest(id, quant)
		r.Accelerator = accelerator
		_, fit := fitResolve(t, r, fitGPU("a", 64, 24))
		return fit.Performance
	}
	if p := speed("deepseek-r1-8b", "Q4_K_M", "cpu"); p.Low != 2 || p.High != 9 {
		t.Errorf("8B on a CPU: %+v", p)
	}
	// A mixture of experts is larger but reads less per token.
	if moe, dense := speed("qwen3-30b", "Q4_K_M", "cpu"), speed("mistral-small3.2-24b", "Q4_K_M", "cpu"); moe.Low <= dense.Low || moe.High <= dense.High {
		t.Errorf("mixture of experts %+v, dense %+v", moe, dense)
	}
	if cpu, gpu := speed("llama3.1-8b", "Q4_K_M", "cpu"), speed("llama3.1-8b", "Q4_K_M", "gpu"); gpu.Low <= cpu.High {
		t.Errorf("GPU %+v, CPU %+v", gpu, cpu)
	}
}

func TestFitSurvivesAbsurdValues(t *testing.T) {
	extremes := []int64{math.MinInt64, -1, 0, 1, math.MaxInt64}
	for _, big := range extremes {
		for _, small := range extremes {
			node := Node{Name: "a", Ready: true, MemoryBytes: big, MemoryRequested: small, MemoryUsed: small, MemoryPromised: big, CPUMillis: big, CPURequested: small,
				DiskFreeBytes: big, GPUs: big, GPUsRequested: small, GPUMemoryBytes: big}
			for _, accelerator := range []string{"cpu", "gpu"} {
				r := fitRequest("qwen3-30b", "Q4_K_M")
				r.Accelerator = accelerator
				s, fit := fitResolve(t, r, node)
				fitCheckResult(t, fmt.Sprint(big, small, accelerator), s, fit, node)
				if fit.AvailableMemory < 0 || fit.Verdict != DoesNotFit && big != math.MaxInt64 {
					t.Errorf("%d/%d %s: %+v", big, small, accelerator, fit)
				}
			}
		}
	}
	if got := neededMemory(math.MaxInt64, math.MaxInt64, math.MaxInt64); got <= 0 {
		t.Errorf("neededMemory overflowed to %d", got)
	}
	if got := volumeGiB(math.MaxInt64); got <= 0 {
		t.Errorf("volumeGiB overflowed to %d", got)
	}
}
