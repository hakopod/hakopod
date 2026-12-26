package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

type modelGatewayView struct {
	models.Gateway
	Version     string `json:"version"`
	Hostname    string `json:"hostname,omitempty"`
	InternalURL string `json:"internal_url"`
	PublicURL   string `json:"public_url,omitempty"`
}

// imageVersion is the tag of an image pinned as name:tag@digest.
func imageVersion(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[i+1:]
	}
	return ""
}

func (s *Server) modelGatewayView(ctx context.Context, g models.Gateway) (modelGatewayView, error) {
	out := modelGatewayView{Gateway: g, Hostname: s.modelHostname(), InternalURL: modelInternalURL(g), PublicURL: s.modelPublicURL(ctx, g)}
	if g.ApplicationID != "" {
		app, err := s.Store.Application(ctx, g.ApplicationID)
		if err != nil {
			return out, err
		}
		out.Version = imageVersion(app.Spec.Services[models.GatewayService].Image)
		return out, nil
	}
	config, err := models.GatewayConfig(nil, nil)
	if err != nil {
		return out, err
	}
	app, err := models.GatewayApplicationSpec(config, false, "")
	out.Version = imageVersion(app.Services[models.GatewayService].Image)
	return out, err
}

func (s *Server) modelGateway(w http.ResponseWriter, r *http.Request) {
	g, err := s.Store.ModelGateway(r.Context())
	if err != nil {
		failure(w, err)
		return
	}
	s.writeModelGateway(w, r, 200, g)
}

func (s *Server) writeModelGateway(w http.ResponseWriter, r *http.Request, status int, g models.Gateway) {
	view, err := s.modelGatewayView(r.Context(), g)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, status, view)
}

// modelGatewayConfig renders the routes and keys saved now.
func (s *Server) modelGatewayConfig(ctx context.Context) ([]byte, error) {
	published, keys, err := s.Store.ModelGatewayInputs(ctx)
	if err != nil {
		return nil, err
	}
	routes := make([]models.Route, 0, len(published))
	for _, m := range published {
		routes = append(routes, modelRoute(m))
	}
	return models.GatewayConfig(routes, keys)
}

func modelRoute(m models.Model) models.Route {
	return models.Route{Name: m.Name, Host: cluster.ModelServiceHost(m.ApplicationID, models.EngineService), Port: models.EnginePort, Model: models.Ollama{}.Served(m.Selection)}
}

type modelGatewayPlan struct {
	app      store.Application
	spec     spec.Application
	public   bool
	warnings []string
	effects  []models.Effect
	digest   string
}

func (s *Server) buildModelGatewayPlan(ctx context.Context, public bool) (modelGatewayPlan, error) {
	plan := modelGatewayPlan{public: public}
	if err := s.modelsAvailable(); err != nil {
		return plan, err
	}
	host := s.modelHostname()
	if public && host == "" {
		return plan, modelProblem{409, "app_domain_missing", "This installation has no application domain. Set HAKOPOD_APP_DOMAIN, restart Hakopod, then turn on the public address."}
	}
	g, err := s.Store.ModelGateway(ctx)
	if err != nil {
		return plan, err
	}
	if g.ApplicationID == "" {
		return plan, modelProblem{409, "gateway_absent", "There is no model gateway yet. Deploying the first model creates it."}
	}
	if plan.app, err = s.Store.Application(ctx, g.ApplicationID); err != nil {
		return plan, err
	}
	config, err := s.modelGatewayConfig(ctx)
	if err != nil {
		return plan, err
	}
	if plan.spec, err = models.GatewayApplicationSpec(config, public, host); err != nil {
		return plan, modelProblem{400, "invalid_spec", err.Error()}
	}
	rt := s.modelRuntime()
	if rt == nil {
		return plan, modelProblem{503, "cluster_unavailable", "Kubernetes is not configured, so the gateway cannot be checked."}
	}
	report, err := rt.ValidateDeliveryWithReport(ctx, cluster.Target{ApplicationID: plan.app.ID, Project: plan.app.Project, Environment: plan.app.Environment, Spec: plan.spec})
	if err != nil {
		return plan, modelProblem{409, "delivery_unavailable", err.Error()}
	}
	plan.warnings = spec.Warnings(plan.spec)
	for _, check := range report.Checks {
		if check.Status == "unknown" {
			plan.warnings = append(plan.warnings, check.Message)
		}
	}
	version, current := imageVersion(plan.spec.Services[models.GatewayService].Image), imageVersion(plan.app.Spec.Services[models.GatewayService].Image)
	detail := "agentgateway " + version
	if version != current {
		detail = "agentgateway " + current + " is replaced by " + version
	}
	plan.effects = []models.Effect{{Kind: "gateway", Action: "update", Name: models.GatewayApplication, Detail: detail}}
	switch {
	case public && !g.Public:
		paths := strings.Join(plan.spec.Services[models.GatewayService].PublicPaths, ", ")
		plan.effects = append(plan.effects, models.Effect{Kind: "domain", Action: "create", Name: host,
			Detail: "Anyone on the internet can reach " + paths + " on " + host + ". Every request still needs a gateway key, and a key works for all the models it lists."})
		plan.warnings = append(plan.warnings, "Every published model in every project becomes reachable on "+host+" with a valid key. Point its DNS record at this installation if a wildcard record does not already cover it.")
	case public:
		plan.effects = append(plan.effects, models.Effect{Kind: "domain", Action: "keep", Name: host, Detail: "The public address stays on."})
	case g.Public:
		plan.effects = append(plan.effects, models.Effect{Kind: "domain", Action: "delete", Name: host, Detail: "Clients outside this installation lose access. Connected applications use the private address and are not affected."})
	}
	plan.digest = modelDigest(struct {
		Public   bool
		Revision int64
		Spec     spec.Application
	}{public, plan.app.Revision, plan.spec})
	return plan, nil
}

func (s *Server) planModelGateway(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	var in struct {
		Public bool `json:"public"`
	}
	if !decode(w, r, &in) {
		return
	}
	plan, err := s.buildModelGatewayPlan(r.Context(), in.Public)
	if err != nil {
		modelFailure(w, err)
		return
	}
	write(w, 200, map[string]any{
		"application_id": plan.app.ID, "expected_revision": plan.app.Revision, "spec": plan.spec, "changes": spec.Diff(&plan.app.Spec, plan.spec), "warnings": plan.warnings,
		"resource_profiles": spec.Profiles, "provenance": map[string]store.SourceBuild{},
		"last_release_failed": plan.app.Status == "failed" || plan.app.Status == "recovered", "required_secrets": []string{}, "missing_secrets": []string{},
		"public": plan.public, "effects": plan.effects, "plan_digest": plan.digest,
	})
}

func (s *Server) deployModelGateway(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	var in struct {
		Public     bool   `json:"public"`
		PlanDigest string `json:"plan_digest"`
	}
	if !decode(w, r, &in) {
		return
	}
	idem, ok := backupIdempotency(w, r)
	if !ok {
		return
	}
	earlier, err := s.replayedDeployment(r.Context(), who(r), idem)
	if err != nil {
		failure(w, err)
		return
	}
	if earlier != nil {
		g, err := s.Store.ModelGateway(r.Context())
		if err == nil && (g.ApplicationID != earlier.ApplicationID || earlier.Spec.Services[models.GatewayService].Public != in.Public) {
			err = errModelKeyReused
		}
		if err != nil {
			failure(w, err)
			return
		}
		s.writeModelGateway(w, r, 202, g)
		return
	}
	plan, err := s.buildModelGatewayPlan(r.Context(), in.Public)
	if err == nil && plan.digest != in.PlanDigest {
		err = modelProblem{409, "plan_changed", "The gateway changed after you reviewed it. Review the new plan, then deploy again."}
	}
	if err != nil {
		modelFailure(w, err)
		return
	}
	g, err := s.Store.AcceptModelGateway(r.Context(), who(r), in.Public, plan.spec, plan.app.Revision, idem)
	if err != nil {
		modelAcceptFailure(w, err)
		return
	}
	s.writeModelGateway(w, r, 202, g)
}
