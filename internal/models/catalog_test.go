package models

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestCatalogEmbeddedIsValid(t *testing.T) {
	c, err := parseCatalog(catalogJSON)
	if err != nil {
		t.Fatal(err)
	}
	if Default() != Default() || len(Default().Items) != len(c.Items) {
		t.Fatal("Default must return the one embedded catalog")
	}
	entry, quant, ok := c.Find("qwen3-0.6b", "Q4_K_M")
	// The digest a real Ollama server reports for this model.
	if !ok || entry.Name != "Qwen3 0.6B" || quant.Digest != "7df6b6e09427a769808717c0a93cadc4ae99ed4eb8bf5ca557c90846becea435" {
		t.Fatalf("Find = %+v %+v %v", entry, quant, ok)
	}
	for _, missing := range [][2]string{{"qwen3-0.6b", "Q2"}, {"nothing", "Q4_K_M"}, {"", ""}} {
		if _, _, ok := c.Find(missing[0], missing[1]); ok {
			t.Fatalf("Find%v must fail", missing)
		}
	}
	// Known architectures, worked out from the published model configurations.
	for id, want := range map[string]int64{"deepseek-r1-8b": 147456, "llama3.1-8b": 131072, "llama3.2-3b": 114688} {
		if entry, _ := c.entry(id); entry.BytesPerToken != want {
			t.Errorf("%s uses %d bytes per token, want %d", id, entry.BytesPerToken, want)
		}
	}
}

func TestCatalogEntryMatchesAPISchema(t *testing.T) {
	keys := func(value any) []string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var object map[string]any
		if err := json.Unmarshal(data, &object); err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(maps.Keys(object))
	}
	check := func(name string, got []string, want string) {
		fields := strings.Fields(want)
		slices.Sort(fields)
		if !slices.Equal(got, fields) {
			t.Errorf("%s has %v, want %v", name, got, fields)
		}
	}
	entry := Default().Items[0]
	check("entry", keys(entry), "id name family kind description parameters license license_url context_length default_context contexts gpu_recommended default_quant quants")
	check("quant", keys(entry.Quants[0]), "name reference digest download_bytes minimum_ram_bytes minimum_vram_bytes")
	check("fit", keys(FitResult{}), "verdict accelerator node reasons warnings required_memory_bytes available_memory_bytes required_vram_bytes available_vram_bytes required_disk_bytes available_disk_bytes weights_cached performance")
}

func TestCatalogRejectsInvalidData(t *testing.T) {
	type object = map[string]any
	entry := func(c object) object { return c["items"].([]any)[1].(object) }
	quant := func(c object) object { return entry(c)["quants"].([]any)[0].(object) }
	tests := map[string]func(object){
		"unknown top field":   func(c object) { c["extra"] = 1 },
		"unknown entry field": func(c object) { entry(c)["extra"] = 1 },
		"unknown quant field": func(c object) { quant(c)["extra"] = 1 },
		"version":             func(c object) { c["version"] = "latest" },
		"no models":           func(c object) { c["items"] = []any{} },
		"repeated id":         func(c object) { entry(c)["id"] = "qwen3-0.6b" },
		"id characters":       func(c object) { entry(c)["id"] = "Qwen 4B" },
		"empty description":   func(c object) { entry(c)["description"] = "" },
		"kind":                func(c object) { entry(c)["kind"] = "image" },
		"license over http":   func(c object) { entry(c)["license_url"] = "http://example.com/license" },
		"license script":      func(c object) { entry(c)["license_url"] = "javascript:alert(1)" },
		"default quant":       func(c object) { entry(c)["default_quant"] = "F16" },
		"no quants":           func(c object) { entry(c)["quants"] = []any{} },
		"repeated quant":      func(c object) { q := entry(c)["quants"].([]any); entry(c)["quants"] = append(q, q[0]) },
		"quant characters":    func(c object) { quant(c)["name"] = "q4;rm" },
		"reference host":      func(c object) { quant(c)["reference"] = "evil.example/qwen:4b" },
		"reference no tag":    func(c object) { quant(c)["reference"] = "qwen3.5" },
		"repeated reference":  func(c object) { quant(c)["reference"] = "qwen3:0.6b" },
		"digest prefix":       func(c object) { quant(c)["digest"] = "sha256:" + strings.Repeat("a", 57) },
		"digest length":       func(c object) { quant(c)["digest"] = strings.Repeat("a", 63) },
		"zero download":       func(c object) { quant(c)["download_bytes"] = 0 },
		"absurd download":     func(c object) { quant(c)["download_bytes"] = int64(1) << 62 },
		"minimum RAM":         func(c object) { quant(c)["minimum_ram_bytes"] = 1 },
		"minimum VRAM":        func(c object) { quant(c)["minimum_vram_bytes"] = 1 },
		"bytes per token":     func(c object) { entry(c)["bytes_per_token"] = 0 },
		"active percent":      func(c object) { entry(c)["active_percent"] = 101 },
		"context order":       func(c object) { entry(c)["contexts"] = []int{8192, 4096} },
		"context multiple":    func(c object) { entry(c)["contexts"] = []int{5000, 8192} },
		"context too long":    func(c object) { entry(c)["contexts"] = []int{8192, 1 << 20} },
		"default context":     func(c object) { entry(c)["default_context"] = 9216 },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			var c object
			decoder := json.NewDecoder(strings.NewReader(string(catalogJSON)))
			decoder.UseNumber()
			if err := decoder.Decode(&c); err != nil {
				t.Fatal(err)
			}
			change(c)
			data, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseCatalog(data); err == nil {
				t.Fatal("invalid catalog was accepted")
			}
		})
	}
	if _, err := parseCatalog(append(slices.Clone(catalogJSON), "{}"...)); err == nil {
		t.Fatal("trailing data was accepted")
	}
}
