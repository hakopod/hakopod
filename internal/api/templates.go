package api

import (
	"encoding/json"
	"fmt"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/pelletier/go-toml/v2"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (s *Server) registerTemplateRoutes(routes *http.ServeMux) {
	s.registerShowcaseRoutes(routes)
	s.registerServiceTransferRoutes(routes)
	s.registerVolumeResizeRoutes(routes)
	routes.HandleFunc("GET /api/v1/templates", func(w http.ResponseWriter, r *http.Request) { write(w, 200, map[string]any{"items": spec.Templates()}) })
	routes.HandleFunc("POST /api/v1/templates/{id}/plan", s.planTemplate)
	routes.HandleFunc("POST /api/v1/templates/{id}/deploy", s.deployTemplate)
	routes.HandleFunc("PUT /api/v1/templates/{id}/secrets/{name}", s.putTemplateSecret)
}

type templateConfiguration struct {
	TOML             string `json:"toml,omitempty"`
	ServiceName      string `json:"service_name,omitempty"`
	ApplicationID    string `json:"application_id,omitempty"`
	ExpectedRevision *int64 `json:"expected_revision,omitempty"`
	Project          string `json:"project"`
	Environment      string `json:"environment"`
	spec.TemplateOptions
}

// resolveTemplateModel reads the served context of the Hakopod model that a
// template names, so that an agent never sends more than the model accepts. Plan
// and deploy both read it, and a change in between needs a new review.
func (s *Server) resolveTemplateModel(w http.ResponseWriter, r *http.Request, in *templateConfiguration) bool {
	in.ModelContext = 0
	name := in.Values["model-name"]
	if r.PathValue("id") != "rakazo" || in.Values["model-source"] != "hakopod" || name == "" {
		return true
	}
	items, err := s.Store.Models(r.Context(), who(r), in.Project, "")
	if err != nil {
		failure(w, err)
		return false
	}
	for _, m := range items {
		if m.Name != name || m.Desired != "running" {
			continue
		}
		if m.Selection.Kind != "chat" {
			problem(w, 400, "invalid_template", "model-name: "+name+" is an embedding model; choose a chat model")
			return false
		}
		in.ModelContext = m.Selection.Context
		return true
	}
	problem(w, 400, "invalid_template", "model-name: no running model called "+name+" in this project; deploy one under Models, or choose another source")
	return false
}

func (s *Server) planTemplate(w http.ResponseWriter, r *http.Request) {
	var in templateConfiguration
	if !decode(w, r, &in) {
		return
	}
	if !validScope(in.Project, in.Environment) || !slug.MatchString(in.Name) {
		problem(w, 400, "invalid_scope", "valid project, environment and application name are required")
		return
	}
	if !who(r).Allows("deployments:write", in.Project, in.Environment, in.Name) {
		problem(w, 403, "forbidden", "deployment scope is not permitted")
		return
	}
	if r.PathValue("id") == "vllm" && in.ModelRevision == "" && in.TOML == "" {
		if in.UseModelToken {
			problem(w, 400, "model_revision_required", "provide the immutable model revision for a private or gated model, then save its Hugging Face token during review")
			return
		}
		// Resolve public model metadata only; never execute repository code or load
		// model weights in the management process. No trust_remote_code option.
		if !repositoryPattern.MatchString(in.Model) {
			problem(w, 400, "invalid_model", "use a Hugging Face owner/model identifier")
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), "GET", "https://huggingface.co/api/models/"+in.Model, nil)
		if err != nil {
			failure(w, err)
			return
		}
		client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		response, err := client.Do(req)
		if err != nil {
			problem(w, 400, "model_unavailable", "Hugging Face metadata is unavailable; provide an immutable revision or retry")
			return
		}
		defer response.Body.Close()
		var model struct {
			SHA     string `json:"sha"`
			Private bool   `json:"private"`
			Gated   any    `json:"gated"`
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 256<<10+1))
		if response.StatusCode != 200 || readErr != nil || len(body) > 256<<10 || json.Unmarshal(body, &model) != nil || model.Private {
			problem(w, 400, "model_unavailable", "choose a public model with available metadata")
			return
		}
		if gated, ok := model.Gated.(bool); (!ok && model.Gated != nil) || (ok && gated) {
			problem(w, 400, "model_gated", "obtain model access upstream, enable a model access token and provide its immutable revision")
			return
		}
		in.ModelRevision = model.SHA
	}
	if !s.resolveTemplateModel(w, r, &in) {
		return
	}
	next, err := spec.PlanTemplate(r.PathValue("id"), in.TemplateOptions)
	if err != nil {
		problem(w, 400, "invalid_template", err.Error())
		return
	}
	if in.ServiceName != "" {
		next, err = spec.NameTemplateService(next, in.ServiceName)
		if err != nil {
			problem(w, 400, "invalid_service_name", err.Error())
			return
		}
	}
	if in.TOML != "" {
		next, err = spec.Parse([]byte(in.TOML))
		if err != nil {
			problem(w, 400, "invalid_spec", err.Error())
			return
		}
		if next.Name != in.Name {
			problem(w, 400, "template_scope", "The edited TOML must keep the selected application name.")
			return
		}
	}
	if in.ApplicationID != "" {
		base, ok := s.authorizedApp(w, r, in.ApplicationID, "deployments:write")
		if !ok {
			return
		}
		if base.Project != in.Project || base.Environment != in.Environment || base.Name != in.Name {
			problem(w, 403, "forbidden", "Application scope does not match")
			return
		}
		if in.ExpectedRevision == nil || *in.ExpectedRevision != base.Revision {
			problem(w, 409, "stale_revision", "The application changed. Reload and review the template again.")
			return
		}
		baseSpec, pinErr := s.pinnedApplication(r.Context(), base)
		if pinErr != nil {
			problem(w, 409, "application_busy", pinErr.Error())
			return
		}
		if in.TOML == "" {
			next, err = spec.AddServices(baseSpec, next)
			if err != nil {
				problem(w, 400, "template_conflict", err.Error())
				return
			}
		}
	}
	next, previous, ok := s.prepare(w, r, input{Project: in.Project, Environment: in.Environment, Spec: &next}, "deployments:write")
	if !ok {
		return
	}
	var before *spec.Application
	var revision int64
	id := ""
	if previous != nil {
		before = &previous.Spec
		revision = previous.Revision
		id = previous.ID
	}
	warnings := deliveryWarnings(r, next)
	templateSpec, _ := spec.PlanTemplate(r.PathValue("id"), in.TemplateOptions)
	required := spec.TemplateSecretNames(templateSpec)
	if in.TOML != "" {
		required = spec.LocalSecretNames(next)
	}
	if in.TOML == "" {
		for _, t := range spec.Templates() {
			if t.ID == r.PathValue("id") {
				warnings = append(warnings, t.Verification, t.ResourceSummary)
				warnings = append(warnings, t.Requirements...)
			}
		}
	} else {
		warnings = append(warnings, "This edited application uses the configuration shown in the review. Catalog verification applies to the original template.")
	}
	if len(required) > 0 {
		warnings = append(warnings, fmt.Sprintf("Before deployment, save these secret references for %s/%s/%s: %s", in.Project, in.Environment, in.Name, strings.Join(required, ", ")))
	}
	canonical, err := toml.Marshal(next)
	if err != nil {
		failure(w, err)
		return
	}
	if in.TOML != "" {
		in.TOML = string(canonical)
	}
	s.writeDeploymentPlan(w, r, in.Project, in.Environment, next, map[string]any{"application_id": id, "expected_revision": revision, "spec": next, "toml": string(canonical), "configuration": in, "changes": spec.Diff(before, next), "warnings": warnings, "resource_profiles": spec.Profiles, "required_secrets": required, "model_source": func() string {
		if in.TOML != "" || in.Model == "" || r.PathValue("id") != "vllm" {
			return ""
		}
		return "https://huggingface.co/" + in.Model + "/tree/" + url.PathEscape(in.ModelRevision)
	}()})
}
