package models

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/spec"
)

func gatewayRoute(name string) Route {
	return Route{Name: name, Host: "engine.hp-0123456789abcdef.svc.cluster.local", Port: EnginePort, Model: "qwen3:0.6b"}
}

func gatewayKey(n int, rpm int64, models ...string) GatewayKey {
	return GatewayKey{ID: fmt.Sprintf("%032x", n), Hash: fmt.Sprintf("%064x", n), Models: models, RequestsPerMinute: rpm}
}

func TestGatewayConfigExactShape(t *testing.T) {
	got, err := GatewayConfig(
		[]Route{gatewayRoute("small"), gatewayRoute("large")},
		[]GatewayKey{gatewayKey(3, 5, "small", "large", "small", "deleted"), gatewayKey(1, 0), gatewayKey(2, 3, "large"), gatewayKey(4, 5, "large")})
	if err != nil {
		t.Fatal(err)
	}
	h := func(n int) string { return fmt.Sprintf("%064x", n) }
	id := func(n int) string { return fmt.Sprintf("%032x", n) }
	model := func(name string) string {
		return `{"name":"` + name + `","provider":"openAI","params":{"model":"qwen3:0.6b","baseUrl":"http://engine.hp-0123456789abcdef.svc.cluster.local:11434/v1","apiKey":"unused"}}`
	}
	want := `{"config":{"adminAddr":"127.0.0.1:15000","statsAddr":"0.0.0.0:15020","readinessAddr":"0.0.0.0:15021","connectionTerminationDeadline":"120s"},` +
		`"llm":{"port":4000,"policies":{"apiKey":{"mode":"strict","keys":[` +
		`{"keyHash":"sha256:` + h(1) + `","metadata":{"id":"` + id(1) + `","rpm":0},"allowedModels":[]},` +
		`{"keyHash":"sha256:` + h(2) + `","metadata":{"id":"` + id(2) + `","rpm":3},"allowedModels":["large"]},` +
		`{"keyHash":"sha256:` + h(3) + `","metadata":{"id":"` + id(3) + `","rpm":5},"allowedModels":["large","small"]},` +
		`{"keyHash":"sha256:` + h(4) + `","metadata":{"id":"` + id(4) + `","rpm":5},"allowedModels":["large"]}]}},` +
		`"models":[` + model("large") + `,` + model("small") + `]},` +
		`"policies":[{"name":{"name":"key-rate-limits","namespace":"default"},"target":{"gateway":{"gatewayName":"default","gatewayNamespace":"default","listenerName":"llm"}},"phase":"route",` +
		`"policy":{"localRateLimit":{"conditional":[` +
		`{"condition":"apiKey.rpm == 3","type":"requests","maxTokens":3,"tokensPerFill":3,"fillInterval":"60s","key":"apiKey.id"},` +
		`{"condition":"apiKey.rpm == 5","type":"requests","maxTokens":5,"tokensPerFill":5,"fillInterval":"60s","key":"apiKey.id"}]}}}]}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestGatewayConfigIgnoresInputOrder(t *testing.T) {
	routes := []Route{gatewayRoute("a"), gatewayRoute("b"), gatewayRoute("c")}
	keys := []GatewayKey{gatewayKey(1, 60, "c", "a"), gatewayKey(2, 0, "b"), gatewayKey(3, 10, "a")}
	first, err := GatewayConfig(routes, keys)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(routes)
	slices.Reverse(keys)
	keys[2].Models = []string{"a", "c", "a"}
	second, err := GatewayConfig(routes, keys)
	if err != nil || !bytes.Equal(first, second) || ConfigDigest(first) != ConfigDigest(second) {
		t.Fatalf("%v\n%s\n%s", err, first, second)
	}
	if !slices.Equal(keys[2].Models, []string{"a", "c", "a"}) || routes[0].Name != "c" {
		t.Fatal("the caller's values were changed")
	}
}

func TestGatewayConfigIsAlwaysStrict(t *testing.T) {
	for _, keys := range [][]GatewayKey{nil, {gatewayKey(1, 0)}} {
		config, err := GatewayConfig(nil, keys)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(config, []byte(`"mode":"strict"`)) || bytes.Contains(config, []byte("null")) || bytes.Contains(config, []byte(`"policies":[`)) {
			t.Fatalf("unsafe or invalid empty configuration %s", config)
		}
		if len(keys) > 0 && !bytes.Contains(config, []byte(`"allowedModels":[]`)) {
			t.Fatalf("a key without models must be denied: %s", config)
		}
	}
}

func TestGatewayConfigRejects(t *testing.T) {
	route := func(change func(*Route)) []Route { r := gatewayRoute("a"); change(&r); return []Route{r} }
	key := func(change func(*GatewayKey)) []GatewayKey {
		k := gatewayKey(1, 0, "a")
		change(&k)
		return []GatewayKey{k}
	}
	for name, test := range map[string]struct {
		routes []Route
		keys   []GatewayKey
	}{
		"name":           {route(func(r *Route) { r.Name = "Bad_Name" }), nil},
		"long name":      {route(func(r *Route) { r.Name = strings.Repeat("a", 41) }), nil},
		"newline":        {route(func(r *Route) { r.Name = "a\n" }), nil},
		"host":           {route(func(r *Route) { r.Host = "169.254.169.254" }), nil},
		"external host":  {route(func(r *Route) { r.Host = "api.example.com" }), nil},
		"host path":      {route(func(r *Route) { r.Host += "/x" }), nil},
		"port":           {route(func(r *Route) { r.Port = 0 }), nil},
		"large port":     {route(func(r *Route) { r.Port = 65536 }), nil},
		"model":          {route(func(r *Route) { r.Model = `x","y` }), nil},
		"twice":          {[]Route{gatewayRoute("a"), gatewayRoute("a")}, nil},
		"key id":         {nil, key(func(k *GatewayKey) { k.ID = "1" })},
		"key hash":       {nil, key(func(k *GatewayKey) { k.Hash = "sha256:" + k.Hash })},
		"negative rpm":   {nil, key(func(k *GatewayKey) { k.RequestsPerMinute = -1 })},
		"rpm":            {nil, key(func(k *GatewayKey) { k.RequestsPerMinute = maxRequestsPerMinute + 1 })},
		"key twice":      {nil, []GatewayKey{gatewayKey(1, 0), gatewayKey(1, 0)}},
		"hash twice":     {nil, []GatewayKey{gatewayKey(1, 0), {ID: fmt.Sprintf("%032x", 2), Hash: fmt.Sprintf("%064x", 1)}}},
		"uppercase hash": {nil, key(func(k *GatewayKey) { k.Hash = strings.Repeat("A", 64) })},
	} {
		if config, err := GatewayConfig(test.routes, test.keys); err == nil {
			t.Errorf("%s: accepted %s", name, config)
		}
	}
	var many []GatewayKey
	for i := range 1000 {
		many = append(many, gatewayKey(i, 0, "a"))
	}
	if _, err := GatewayConfig([]Route{gatewayRoute("a")}, many); err == nil || !strings.Contains(err.Error(), "1 models and 1000 keys") {
		t.Fatalf("size limit: %v", err)
	}
}

// Every configuration within the budget must be deployable, with real hosts and
// with as many keys as fit.
func TestGatewayBudgetIsDeployable(t *testing.T) {
	var names []string
	var routes []Route
	for i := range 8 {
		names = append(names, fmt.Sprintf("%s-%d", strings.Repeat("m", 38), i))
		routes = append(routes, gatewayRoute(names[i]))
	}
	var applications, access []GatewayKey
	fits := func(applications, access []GatewayKey) bool {
		total, share, err := GatewaySize(names, applications, access)
		if err != nil {
			t.Fatal(err)
		}
		return total <= GatewayBudget && share <= GatewayAccessBudget
	}
	for i := 1; ; i++ {
		next := append(access, gatewayKey(i, int64(i), names[i%8]))
		if !fits(nil, next) {
			break
		}
		access = next
	}
	for i := 1000; ; i++ {
		next := append(applications, gatewayKey(i, 0, names...))
		if !fits(next, access) {
			break
		}
		applications = next
	}
	t.Logf("8 models with the longest names: %d access keys with their own limits and %d applications using every model", len(access), len(applications))
	if len(access) < 50 || len(applications) < 30 {
		t.Fatal("the budget holds too few keys")
	}
	config, err := GatewayConfig(routes, slices.Concat(applications, access))
	if err != nil {
		t.Fatal(err)
	}
	if total, _, _ := GatewaySize(names, applications, access); len(config) > total {
		t.Fatalf("%d bytes, estimated %d", len(config), total)
	}
	app, err := GatewayApplicationSpec(config, true, "models.apps.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spec.Normalize(app); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayApplicationSpec(t *testing.T) {
	config, err := GatewayConfig([]Route{gatewayRoute("a")}, []GatewayKey{gatewayKey(1, 5, "a")})
	if err != nil {
		t.Fatal(err)
	}
	for _, public := range []bool{false, true} {
		app, err := GatewayApplicationSpec(config, public, "models.apps.example.com")
		if err != nil {
			t.Fatal(err)
		}
		normalized, err := spec.Normalize(app)
		if err != nil || !reflect.DeepEqual(app, normalized) {
			t.Fatalf("changed when normalized: %v\n%+v\n%+v", err, app, normalized)
		}
		svc := app.Services[GatewayService]
		if app.Name != GatewayApplication || len(app.Services) != 1 || !app.Networks["default"].Internal || svc.Port != GatewayPort || svc.Public != public || !svc.ReadOnlyRootFilesystem {
			t.Fatalf("unexpected application %+v", app)
		}
		if got, ok := GatewayConfigOf(app); !ok || !bytes.Equal(got, config) {
			t.Fatalf("configuration not found: %s", got)
		}
		if public {
			if app.Domains["models.apps.example.com"] != GatewayService || !slices.Equal(svc.PublicPaths, []string{"/v1/chat/completions", "/v1/completions", "/v1/embeddings", "/v1/models"}) {
				t.Fatalf("unexpected public route %+v %v", app.Domains, svc.PublicPaths)
			}
		} else if len(app.Domains) != 0 || len(svc.PublicPaths) != 0 {
			t.Fatalf("a private gateway has a public route: %+v", app)
		}
	}
	if _, err := GatewayApplicationSpec(config, true, ""); err == nil {
		t.Fatal("accepted a public gateway without a hostname")
	}
	for _, unsafe := range []string{"", "{}", strings.Replace(string(config), `"mode":"strict",`, "", 1), strings.Replace(string(config), "strict", "optional", 1)} {
		if _, err := GatewayApplicationSpec([]byte(unsafe), false, ""); err == nil {
			t.Fatalf("accepted a gateway that lets anonymous requests through: %s", unsafe)
		}
	}
	if _, ok := GatewayConfigOf(spec.Application{}); ok {
		t.Fatal("found a configuration in an empty application")
	}
}

func TestGatewayKeys(t *testing.T) {
	value, hash, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := NewKey()
	if !strings.HasPrefix(value, "sk-hakopod-") || len(value) != 54 || value == other || hash != ConfigDigest([]byte(value)) {
		t.Fatalf("unexpected key of %d characters with hash %s", len(value), hash)
	}
	secret, id := bytes.Repeat([]byte{7}, 32), fmt.Sprintf("%032x", 1)
	sealed, err := SealKey(secret, id, value)
	if err != nil || bytes.Contains(sealed, []byte(value)) {
		t.Fatal(err)
	}
	if got, err := OpenKey(secret, id, sealed); err != nil || got != value {
		t.Fatal(err)
	}
	if again, _ := SealKey(secret, id, value); bytes.Equal(again, sealed) {
		t.Fatal("the nonce was reused")
	}
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	for name, open := range map[string]func() (string, error){
		"other id":     func() (string, error) { return OpenKey(secret, fmt.Sprintf("%032x", 2), sealed) },
		"other secret": func() (string, error) { return OpenKey(bytes.Repeat([]byte{8}, 32), id, sealed) },
		"short secret": func() (string, error) { return OpenKey(secret[:16], id, sealed) },
		"tampered":     func() (string, error) { return OpenKey(secret, id, tampered) },
		"truncated":    func() (string, error) { return OpenKey(secret, id, sealed[:4]) },
	} {
		if got, err := open(); err == nil || got != "" {
			t.Errorf("%s: opened", name)
		}
	}
	for name, seal := range map[string]func() ([]byte, error){
		"short secret": func() ([]byte, error) { return SealKey(secret[:16], id, value) },
		"bad id":       func() ([]byte, error) { return SealKey(secret, "x", value) },
		"empty":        func() ([]byte, error) { return SealKey(secret, id, "") },
	} {
		if _, err := seal(); err == nil {
			t.Errorf("%s: sealed", name)
		}
	}
}

// The codes come from the source, so a new one cannot be added without words.
func TestExplainCoversEveryErrorCode(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "types.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	unknownMessage, _ := Explain("something_new")
	seen := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		value, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if kind, ok := value.Type.(*ast.Ident); !ok || kind.Name != "ErrorCode" {
			return true
		}
		code, err := strconv.Unquote(value.Values[0].(*ast.BasicLit).Value)
		if err != nil {
			t.Fatal(err)
		}
		message, next := Explain(ErrorCode(code))
		if message == "" || next == "" || message == unknownMessage || seen[message] {
			t.Errorf("%s has no explanation of its own: %q, %q", code, message, next)
		}
		seen[message] = true
		return true
	})
	if len(seen) == 0 {
		t.Fatal("found no error codes")
	}
	if message, next := Explain(""); message != "" || next != "" {
		t.Fatal("no failure needs no explanation")
	}
	if unknownMessage == "" {
		t.Fatal("an unknown code needs an explanation")
	}
}
