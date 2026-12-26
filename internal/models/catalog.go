package models

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"sync"
)

// Catalog ships in the binary. It is never fetched at runtime.
type Catalog struct {
	Version string  `json:"version"`
	Items   []Entry `json:"items"`
}

type Entry struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Family         string  `json:"family"`
	Kind           string  `json:"kind"` // chat or embedding
	Description    string  `json:"description"`
	Parameters     string  `json:"parameters"`
	License        string  `json:"license"`
	LicenseURL     string  `json:"license_url"`
	ContextLength  int64   `json:"context_length"`
	DefaultContext int64   `json:"default_context"`
	Contexts       []int64 `json:"contexts"`
	BytesPerToken  int64   `json:"-"` // context memory; in the catalog file, not in the API
	ActivePercent  int64   `json:"-"` // share of the weights read per token; 0 means all of them
	GPURecommended bool    `json:"gpu_recommended"`
	DefaultQuant   string  `json:"default_quant"`
	Quants         []Quant `json:"quants"`
}

type Quant struct {
	Name          string `json:"name"`
	Reference     string `json:"reference"`
	Digest        string `json:"digest"`
	DownloadBytes int64  `json:"download_bytes"`
	MinimumRAM    int64  `json:"minimum_ram_bytes"`
	MinimumVRAM   int64  `json:"minimum_vram_bytes"`
}

const (
	kindChat      = "chat"
	kindEmbedding = "embedding"
)

// catalogEntry is an entry as catalog.json stores it, with the values the API
// leaves out.
type catalogEntry struct {
	Entry
	BytesPerToken int64 `json:"bytes_per_token"`
	ActivePercent int64 `json:"active_percent"`
}

//go:embed catalog.json
var catalogJSON []byte

var defaultCatalog = sync.OnceValue(func() *Catalog {
	c, err := parseCatalog(catalogJSON)
	if err != nil {
		// A test parses the same embedded bytes, so a build that passed cannot reach this.
		panic("embedded model catalog: " + err.Error())
	}
	return c
})

// Default returns the embedded, validated catalog. Callers must not change it.
func Default() *Catalog { return defaultCatalog() }

func (c *Catalog) Find(id, quant string) (Entry, Quant, bool) {
	entry, ok := c.entry(id)
	if !ok {
		return Entry{}, Quant{}, false
	}
	q, ok := entry.quant(quant)
	if !ok {
		return Entry{}, Quant{}, false
	}
	return entry, q, true
}

func (c *Catalog) entry(id string) (Entry, bool) {
	i := slices.IndexFunc(c.Items, func(e Entry) bool { return e.ID == id })
	if i < 0 {
		return Entry{}, false
	}
	return c.Items[i], true
}

func (e Entry) quant(name string) (Quant, bool) {
	i := slices.IndexFunc(e.Quants, func(q Quant) bool { return q.Name == name })
	if i < 0 {
		return Quant{}, false
	}
	return e.Quants[i], true
}

func parseCatalog(data []byte) (*Catalog, error) {
	var file struct {
		Version string         `json:"version"`
		Items   []catalogEntry `json:"items"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the catalog")
	}
	c := &Catalog{Version: file.Version, Items: make([]Entry, 0, len(file.Items))}
	for _, item := range file.Items {
		entry := item.Entry
		entry.BytesPerToken, entry.ActivePercent = item.BytesPerToken, item.ActivePercent
		c.Items = append(c.Items, entry)
	}
	return c, c.validate()
}

var (
	catalogVersion   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	catalogID        = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)
	catalogQuant     = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_]{0,15}$`)
	catalogReference = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}:[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	catalogDigest    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Far above any model a single server can hold, and low enough that sizes can
// be added and multiplied without overflow.
const (
	maxCatalogBytes   = 1 << 45
	maxBytesPerToken  = 1 << 30
	maxCatalogContext = 1 << 24
)

func (c *Catalog) validate() error {
	if !catalogVersion.MatchString(c.Version) {
		return errors.New("version must be a date")
	}
	if len(c.Items) == 0 {
		return errors.New("the catalog has no models")
	}
	ids, references := map[string]bool{}, map[string]bool{}
	for _, e := range c.Items {
		if !catalogID.MatchString(e.ID) || ids[e.ID] {
			return fmt.Errorf("%q: the id is invalid or repeated", e.ID)
		}
		ids[e.ID] = true
		if err := e.validate(references); err != nil {
			return fmt.Errorf("%s: %w", e.ID, err)
		}
	}
	return nil
}

func (e Entry) validate(references map[string]bool) error {
	for field, value := range map[string]string{"name": e.Name, "family": e.Family, "description": e.Description, "parameters": e.Parameters, "license": e.License} {
		if value == "" {
			return fmt.Errorf("%s is missing", field)
		}
	}
	if e.Kind != kindChat && e.Kind != kindEmbedding {
		return errors.New("kind must be chat or embedding")
	}
	if u, err := url.Parse(e.LicenseURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("license_url must be an https address")
	}
	if e.BytesPerToken <= 0 || e.BytesPerToken > maxBytesPerToken {
		return errors.New("bytes_per_token is out of range")
	}
	if e.ActivePercent < 0 || e.ActivePercent > 100 {
		return errors.New("active_percent is out of range")
	}
	if e.ContextLength <= 0 || e.ContextLength > maxCatalogContext {
		return errors.New("context_length is out of range")
	}
	previous := int64(0)
	for _, size := range e.Contexts {
		if size <= previous || size%1024 != 0 || size > e.ContextLength {
			return errors.New("contexts must ascend in multiples of 1024 up to context_length")
		}
		previous = size
	}
	if !slices.Contains(e.Contexts, e.DefaultContext) {
		return errors.New("default_context must be one of contexts")
	}
	names := map[string]bool{}
	for _, q := range e.Quants {
		if !catalogQuant.MatchString(q.Name) || names[q.Name] {
			return fmt.Errorf("quant %q is invalid or repeated", q.Name)
		}
		names[q.Name] = true
		if !catalogReference.MatchString(q.Reference) || references[q.Reference] {
			return fmt.Errorf("reference %q is invalid or repeated", q.Reference)
		}
		references[q.Reference] = true
		if !catalogDigest.MatchString(q.Digest) {
			return fmt.Errorf("%s: digest must be 64 hexadecimal characters", q.Name)
		}
		if q.DownloadBytes <= 0 || q.DownloadBytes > maxCatalogBytes {
			return fmt.Errorf("%s: download_bytes is out of range", q.Name)
		}
		if need := neededMemory(q.DownloadBytes, e.DefaultContext, e.BytesPerToken); q.MinimumRAM != need || q.MinimumVRAM != need {
			return fmt.Errorf("%s: minimum memory must be %d; run scripts/update-model-catalog.py", q.Name, need)
		}
	}
	if !names[e.DefaultQuant] {
		return errors.New("default_quant must be one of quants")
	}
	return nil
}
