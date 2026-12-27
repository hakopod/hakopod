package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

func TestRakazoUsesTheContextOfTheChosenModel(t *testing.T) {
	f := newModelsFixture(t)
	request := func(model string) map[string]any {
		return map[string]any{"project": "demo", "environment": "development", "name": "agents", "public": true, "site_url": "https://agents.example.com",
			"values": map[string]string{"owner-email": "owner@example.com", "model-source": "hakopod", "model-name": model}}
	}
	refused := func(model, want string) {
		t.Helper()
		if body := string(store.JSON(f.call("POST", "/templates/rakazo/plan", "", request(model), 400))); !strings.Contains(body, want) {
			t.Fatalf("refusal of %s = %s, want %q", model, body, want)
		}
	}
	refused("missing", "no running model called missing")
	f.deploy("small")
	refused("small", "context of at least")

	large := modelRequest("brain")
	large["context"] = spec.RakazoMinimumContext
	plan := f.call("POST", "/models/plan", "", large, 200)
	f.call("POST", "/models", "deploy-brain", map[string]any{"request": large, "plan_digest": plan["plan_digest"]}, 202)
	in := templateConfiguration{Project: "demo", TemplateOptions: spec.TemplateOptions{Values: map[string]string{"model-source": "hakopod", "model-name": "brain"}, ModelContext: 1}}
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("id", "rakazo")
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, f.admin))
	if !f.s.resolveTemplateModel(httptest.NewRecorder(), r, &in) || in.ModelContext != spec.RakazoMinimumContext {
		t.Fatalf("context = %d", in.ModelContext)
	}
	// The context is Hakopod's own reading, so no request or response carries it.
	if strings.Contains(string(store.JSON(in)), "ontext") {
		t.Fatal("the configuration exposes the model's context")
	}
	embedding := modelRequest("vectors")
	embedding["catalog_id"], embedding["quant"] = "nomic-embed-text-v1.5", "F16"
	plan = f.call("POST", "/models/plan", "", embedding, 200)
	f.call("POST", "/models", "deploy-vectors", map[string]any{"request": embedding, "plan_digest": plan["plan_digest"]}, 202)
	refused("vectors", "embedding model")
}
