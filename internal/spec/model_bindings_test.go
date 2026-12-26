package spec

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func modelBindingApp(b Binding) Application {
	return Application{Name: "assistant", Services: map[string]Service{"web": {Image: "nginx:alpine", Bindings: map[string]Binding{"OPENAI_API_KEY": b}}}}
}

func TestModelBindingsRoundTripSortedAndDiff(t *testing.T) {
	app, err := Parse([]byte(`schema_version = 1
name = "assistant"
[services.web]
image = "nginx:alpine"
[services.web.bindings.OPENAI_BASE_URL]
model_gateway = "url"
[services.web.bindings.OPENAI_API_KEY]
model_gateway = "key"
models = ["qwen3-8b", "bge-m3"]
`))
	if err != nil {
		t.Fatal(err)
	}
	bindings := app.Services["web"].Bindings
	if !reflect.DeepEqual(bindings["OPENAI_API_KEY"], Binding{ModelGateway: "key", Models: []string{"bge-m3", "qwen3-8b"}}) || !reflect.DeepEqual(bindings["OPENAI_BASE_URL"], Binding{ModelGateway: "url"}) {
		t.Fatalf("bindings %+v", bindings)
	}
	encoded, err := toml.Marshal(app)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(encoded)
	if err != nil || !reflect.DeepEqual(app, again) {
		t.Fatal("TOML did not preserve the model bindings", err)
	}
	reordered, err := Normalize(modelBindingApp(Binding{ModelGateway: "key", Models: []string{"a", "b"}}))
	if err != nil {
		t.Fatal(err)
	}
	same, err := Normalize(modelBindingApp(Binding{ModelGateway: "key", Models: []string{"b", "a"}}))
	if err != nil || len(Diff(&reordered, same)) != 0 {
		t.Fatal("model order is reported as a change", err)
	}
	more, err := Normalize(modelBindingApp(Binding{ModelGateway: "key", Models: []string{"a", "b", "c"}}))
	if err != nil {
		t.Fatal(err)
	}
	if changes := Diff(&same, more); len(changes) != 1 || changes[0].Field != "bindings" {
		t.Fatalf("changes %+v", changes)
	}
	if len(LocalSecretNames(app)) != 0 {
		t.Fatal("a model binding asks for a user secret")
	}
	if _, err := Order(app); err != nil {
		t.Fatal(err)
	}
}

func TestModelBindingValidation(t *testing.T) {
	many := []string{}
	for i := range 33 {
		many = append(many, fmt.Sprintf("model-%d", i))
	}
	key := func(models ...string) Binding { return Binding{ModelGateway: "key", Models: models} }
	mixed := func(change func(*Binding)) Binding { b := key("a"); change(&b); return b }
	for name, tc := range map[string]struct {
		binding Binding
		want    string
	}{
		"url":               {Binding{ModelGateway: "url"}, ""},
		"key":               {key("a", "qwen3-8b", strings.Repeat("a", 40)), ""},
		"32 models":         {key(many[:32]...), ""},
		"url with models":   {Binding{ModelGateway: "url", Models: []string{"a"}}, "remove it"},
		"key without":       {key(), "1 to 32"},
		"33 models":         {key(many...), "1 to 32"},
		"duplicate":         {key("a", "a"), "listed twice"},
		"uppercase":         {key("Qwen"), "lowercase"},
		"leading digit":     {key("3b"), "lowercase"},
		"trailing hyphen":   {key("qwen-"), "lowercase"},
		"newline":           {key("qwen\n"), "lowercase"},
		"too long":          {key(strings.Repeat("a", 41)), "lowercase"},
		"wildcard":          {key("*"), "lowercase"},
		"unknown value":     {Binding{ModelGateway: "admin"}, "choose"},
		"models alone":      {Binding{Models: []string{"a"}}, "choose"},
		"service":           {mixed(func(b *Binding) { b.Service = "web" }), "cannot be combined"},
		"protocol":          {mixed(func(b *Binding) { b.Protocol = "http" }), "cannot be combined"},
		"managed database":  {mixed(func(b *Binding) { b.ManagedDatabase = strings.Repeat("a", 32) }), "cannot be combined"},
		"external database": {mixed(func(b *Binding) { b.ExternalDatabase = strings.Repeat("a", 32) }), "cannot be combined"},
		"revision":          {mixed(func(b *Binding) { b.ExternalDatabaseRevision = 1 }), "cannot be combined"},
		"endpoint":          {mixed(func(b *Binding) { b.Endpoint = "read_write" }), "cannot be combined"},
		"cluster aware":     {mixed(func(b *Binding) { b.ClusterAware = true }), "cannot be combined"},
		"database":          {mixed(func(b *Binding) { b.Database = "app" }), "cannot be combined"},
		"username":          {mixed(func(b *Binding) { b.Username = "app" }), "cannot be combined"},
		"password":          {mixed(func(b *Binding) { b.Password = &SecretRef{Ref: "password"} }), "cannot be combined"},
		"ssl mode":          {mixed(func(b *Binding) { b.SSLMode = "require" }), "cannot be combined"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Normalize(modelBindingApp(tc.binding))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
	app := modelBindingApp(key("a"))
	svc := app.Services["web"]
	svc.Secrets = map[string]SecretRef{"OPENAI_API_KEY": {Ref: "openai"}}
	app.Services["web"] = svc
	if _, err := Normalize(app); err == nil {
		t.Fatal("a binding and a secret may not share a variable")
	}
	// Leaving out the protocol of other bindings must stay an error.
	if _, err := Normalize(modelBindingApp(Binding{ManagedDatabase: strings.Repeat("a", 32), Endpoint: "read_write"})); err == nil {
		t.Fatal("managed database binding without a protocol accepted")
	}
}

func TestPublicPathsValidationAndDiff(t *testing.T) {
	many := []string{}
	for i := range 17 {
		many = append(many, fmt.Sprintf("/p%d", i))
	}
	app := func(public bool, paths []string) Application {
		return Application{Name: "gateway", Services: map[string]Service{"web": {Image: "nginx:alpine", Port: 80, Public: public, PublicPaths: paths}}}
	}
	for _, tc := range []struct {
		public bool
		paths  []string
		valid  bool
	}{
		{true, nil, true},
		{false, nil, true},
		{true, []string{"/v1/models", "/v1/chat/completions", "/", "/a.b_c~d-e/"}, true},
		{true, many[:16], true},
		{true, many, false},
		{false, []string{"/v1/models"}, false},
		{true, []string{"/a", "/a"}, false},
		{true, []string{""}, false},
		{true, []string{"v1/models"}, false},
		{true, []string{"/v1//models"}, false},
		{true, []string{"/v1/../admin"}, false},
		{true, []string{"/v1/./models"}, false},
		{true, []string{"/v1/."}, false},
		{true, []string{"/v1/*"}, false},
		{true, []string{"/v1/%2e"}, false},
		{true, []string{"/v1?x=1"}, false},
		{true, []string{"/v1\n"}, false},
		{true, []string{"/" + strings.Repeat("a", 256)}, false},
	} {
		if _, err := Normalize(app(tc.public, tc.paths)); (err == nil) != tc.valid {
			t.Fatalf("public=%v %q: valid=%v, error=%v", tc.public, tc.paths, tc.valid, err)
		}
	}
	before, err := Normalize(app(true, []string{"/b", "/a"}))
	if err != nil || !reflect.DeepEqual(before.Services["web"].PublicPaths, []string{"/a", "/b"}) {
		t.Fatal("paths are not sorted", err)
	}
	encoded, err := toml.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Parse(encoded); err != nil || !reflect.DeepEqual(before, again) {
		t.Fatal("TOML did not preserve public paths", err)
	}
	after, err := Normalize(app(true, []string{"/a"}))
	if err != nil {
		t.Fatal(err)
	}
	if changes := Diff(&before, after); len(changes) != 1 || changes[0].Field != "public_paths" {
		t.Fatalf("changes %+v", changes)
	}
}
