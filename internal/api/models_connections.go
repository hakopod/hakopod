package api

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

const (
	defaultModelURLVariable  = "OPENAI_BASE_URL"
	defaultModelKeyVariable  = "OPENAI_API_KEY"
	defaultModelNameVariable = "OPENAI_MODEL"
)

var modelVariablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s *Server) modelConnections(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.ModelConnections(r.Context(), who(r), r.PathValue("id"))
	if err != nil {
		failure(w, err)
		return
	}
	if items == nil {
		items = []store.ModelConnection{}
	}
	write(w, 200, map[string]any{"items": items})
}

type modelConnectionRequest struct {
	ApplicationID string `json:"application_id"`
	Service       string `json:"service"`
	Disconnect    bool   `json:"disconnect"`
	URLVariable   string `json:"url_variable"`
	KeyVariable   string `json:"key_variable"`
	ModelVariable string `json:"model_variable"`
}

type modelConnectionPlan struct {
	ModelID          string           `json:"model_id"`
	ModelName        string           `json:"model_name"`
	ApplicationID    string           `json:"application_id"`
	ApplicationName  string           `json:"application_name"`
	ExpectedRevision int64            `json:"expected_revision"`
	Service          string           `json:"service"`
	Spec             spec.Application `json:"spec"`
	Changes          []spec.Change    `json:"changes"`
	Warnings         []string         `json:"warnings"`
	Effects          []models.Effect  `json:"effects"`
	PlanDigest       string           `json:"plan_digest"`
}

// connectionTargets loads both ends; the caller must be able to deploy both.
func (s *Server) connectionTargets(r *http.Request, in modelConnectionRequest) (models.Model, store.Application, error) {
	m, err := s.writableModel(r)
	if err != nil {
		return m, store.Application{}, err
	}
	a, err := s.Store.Application(r.Context(), in.ApplicationID)
	if err != nil {
		return m, a, err
	}
	if !who(r).Allows("deployments:write", a.Project, a.Environment, a.Name) {
		return m, a, store.ErrForbidden
	}
	if a.Project != m.Project {
		return m, a, modelProblem{400, "invalid_connection", "An application can only use models in its own project."}
	}
	role, _, err := s.Store.ModelApplication(r.Context(), a.ID, spec.Application{})
	if err != nil {
		return m, a, err
	}
	if role != "" {
		return m, a, modelProblem{400, "invalid_connection", "Hakopod Models manages this application. Choose an application that you deployed."}
	}
	return m, a, nil
}

func (s *Server) buildModelConnection(ctx context.Context, m models.Model, a store.Application, in modelConnectionRequest) (modelConnectionPlan, error) {
	plan := modelConnectionPlan{ModelID: m.ID, ModelName: m.Name, ApplicationID: a.ID, ApplicationName: a.Name, ExpectedRevision: a.Revision, Service: in.Service}
	if err := s.modelsAvailable(); err != nil {
		return plan, err
	}
	var next spec.Application
	if err := json.Unmarshal(store.JSON(a.Spec), &next); err != nil {
		return plan, err
	}
	svc, ok := next.Services[in.Service]
	if !ok {
		return plan, modelProblem{400, "invalid_service", "Select a service in the current application."}
	}
	for _, name := range []string{in.URLVariable, in.KeyVariable, in.ModelVariable} {
		if name != "" && (len(name) > 128 || !modelVariablePattern.MatchString(name)) {
			return plan, modelProblem{400, "invalid_variable", "Variable names use up to 128 letters, digits and underscores, and do not start with a digit."}
		}
	}
	var err error
	if in.Disconnect {
		err = plan.disconnect(&next, &svc, m, in)
	} else {
		if m.Desired != "running" {
			return plan, modelProblem{409, "model_not_running", "This model is stopped or being deleted. Start it before you connect an application."}
		}
		err = plan.connect(&next, &svc, m, in)
	}
	if err != nil {
		return plan, err
	}
	next.Services[in.Service] = svc
	plan.keyEffect(a.Spec, next, m)
	if next, err = spec.Normalize(next); err != nil {
		return plan, modelProblem{400, "invalid_spec", err.Error()}
	}
	if _, err = s.Store.ResolveVirtualNetworks(ctx, a.Project, a.Environment, next); err != nil {
		return plan, modelProblem{400, "invalid_network", err.Error()}
	}
	if rt := s.modelRuntime(); rt != nil {
		report, err := rt.ValidateDeliveryWithReport(ctx, cluster.Target{ApplicationID: a.ID, Project: a.Project, Environment: a.Environment, Spec: next})
		if err != nil {
			return plan, modelProblem{409, "delivery_unavailable", err.Error()}
		}
		for _, check := range report.Checks {
			if check.Status == "unknown" {
				plan.Warnings = append(plan.Warnings, check.Message)
			}
		}
	} else if spec.HasDeliveryCapabilities(next) {
		return plan, modelProblem{503, "unavailable", "Kubernetes is not configured, so this application cannot be checked."}
	}
	if s.Cluster != nil {
		missing, err := s.missingSecrets(ctx, a.Project, a.Environment, next)
		if err != nil {
			return plan, modelProblem{503, "secret_storage_unavailable", err.Error()}
		}
		if len(missing) > 0 {
			plan.Warnings = append(plan.Warnings, "The application needs these secrets before it can deploy: "+strings.Join(missing, ", ")+".")
		}
	}
	plan.Spec, plan.Changes = next, spec.Diff(&a.Spec, next)
	plan.Warnings = append(spec.Warnings(next), plan.Warnings...)
	if len(plan.Changes) == 0 {
		plan.Warnings = append(plan.Warnings, "Nothing would change; the application already has this connection.")
	}
	plan.PlanDigest = modelDigest(struct {
		Connection modelConnectionRequest
		ModelID    string
		Revision   int64
		Spec       spec.Application
	}{in, m.ID, a.Revision, next})
	return plan, nil
}

// connect fills in the variables of svc. Values the user set under the same
// names are replaced, and each replacement is a warning.
func (plan *modelConnectionPlan) connect(app *spec.Application, svc *spec.Service, m models.Model, in modelConnectionRequest) error {
	urlVariable, keyVariable := in.URLVariable, in.KeyVariable
	for _, name := range sortedBindings(*svc) {
		b := svc.Bindings[name]
		if b.ModelGateway == spec.ModelGatewayURL && urlVariable == "" {
			urlVariable = name
		}
		if b.ModelGateway == spec.ModelGatewayKey && keyVariable == "" {
			keyVariable = name
		}
	}
	if urlVariable == "" {
		urlVariable = defaultModelURLVariable
	}
	if keyVariable == "" {
		keyVariable = defaultModelKeyVariable
	}
	if urlVariable == keyVariable || in.ModelVariable == urlVariable || in.ModelVariable == keyVariable {
		return modelProblem{400, "invalid_variable", "Use a different variable for the address, the key and the model name."}
	}
	previous := svc.Bindings[keyVariable]
	plan.clear(*app, svc, urlVariable, spec.ModelGatewayURL)
	plan.clear(*app, svc, keyVariable, spec.ModelGatewayKey)
	if svc.Bindings == nil {
		svc.Bindings = map[string]spec.Binding{}
	}
	allowed := []string{m.Name}
	if previous.ModelGateway == spec.ModelGatewayKey {
		allowed = append(allowed, previous.Models...)
	}
	slices.Sort(allowed)
	svc.Bindings[urlVariable] = spec.Binding{ModelGateway: spec.ModelGatewayURL}
	svc.Bindings[keyVariable] = spec.Binding{ModelGateway: spec.ModelGatewayKey, Models: slices.Compact(allowed)}
	plan.environment("update", urlVariable, "The gateway's private address")
	plan.environment("update", keyVariable, "This application's own gateway key. Its value is never shown.")
	if in.ModelVariable != "" {
		if old, ok := svc.Env[in.ModelVariable]; ok && old != m.Name {
			plan.warn(in.ModelVariable + " is already set on this service; its value is replaced with the model name.")
		} else if !ok {
			plan.clear(*app, svc, in.ModelVariable, "")
		}
		if svc.Env == nil {
			svc.Env = map[string]string{}
		}
		svc.Env[in.ModelVariable] = m.Name
		plan.environment("update", in.ModelVariable, "The model name "+m.Name)
	}
	plan.Effects = append(plan.Effects, models.Effect{Kind: "route", Action: "keep", Name: m.Name, Detail: "Clients must send this model name in every request."})
	if m.Status != models.StatusReady {
		plan.warn("The model is not ready yet; its status is " + string(m.Status) + ". Requests fail until it is ready.")
	}
	plan.warn("The key can start working a few seconds after the application starts. Until then the gateway answers 401.")
	return nil
}

// clear removes whatever defines variable now, unless it is already the wanted
// kind of gateway binding.
func (plan *modelConnectionPlan) clear(app spec.Application, svc *spec.Service, variable, kind string) {
	effective := spec.EffectiveService(app, *svc)
	if _, ok := svc.Env[variable]; ok {
		plan.warn(variable + " is already set on this service; its value is replaced.")
		delete(svc.Env, variable)
	} else if _, ok := svc.Secrets[variable]; ok {
		plan.warn(variable + " already reads a secret on this service; that reference is replaced. The stored secret is kept.")
		delete(svc.Secrets, variable)
	} else if b, ok := svc.Bindings[variable]; ok {
		if b.ModelGateway != kind || kind == "" {
			plan.warn(variable + " is already a binding on this service; it is replaced.")
			delete(svc.Bindings, variable)
		}
	} else if _, ok := effective.Secrets[variable]; ok {
		plan.warn("This service stops using the application-wide secret " + variable + ".")
	} else if _, ok := effective.Env[variable]; ok {
		plan.warn("This service stops using the application-wide value of " + variable + ".")
	}
}

func (plan *modelConnectionPlan) disconnect(app *spec.Application, svc *spec.Service, m models.Model, in modelConnectionRequest) error {
	found, remaining := false, false
	for _, name := range sortedBindings(*svc) {
		b := svc.Bindings[name]
		if b.ModelGateway != spec.ModelGatewayKey {
			continue
		}
		if !slices.Contains(b.Models, m.Name) {
			remaining = true
			continue
		}
		found = true
		b.Models = slices.DeleteFunc(slices.Clone(b.Models), func(name string) bool { return name == m.Name })
		if len(b.Models) == 0 {
			delete(svc.Bindings, name)
			plan.environment("delete", name, "The gateway key")
			continue
		}
		remaining = true
		svc.Bindings[name] = b
		plan.environment("update", name, "The key stays for "+strings.Join(b.Models, ", "))
	}
	if !found {
		return modelProblem{400, "not_connected", "This service is not connected to " + m.Name + "."}
	}
	variable := in.ModelVariable
	if variable == "" {
		variable = defaultModelNameVariable
	}
	if remaining {
		if svc.Env[variable] == m.Name {
			plan.warn(variable + " still names " + m.Name + ". Change it to a model this service can use.")
		}
		return nil
	}
	for _, name := range sortedBindings(*svc) {
		if svc.Bindings[name].ModelGateway == spec.ModelGatewayURL {
			delete(svc.Bindings, name)
			plan.environment("delete", name, "The gateway's private address")
		}
	}
	if svc.Env[variable] == m.Name {
		delete(svc.Env, variable)
		plan.environment("delete", variable, "The model name "+m.Name)
	}
	return nil
}

// keyEffect compares the whole application, because it has one key.
func (plan *modelConnectionPlan) keyEffect(before, after spec.Application, m models.Model) {
	had, has := usesModelKey(before), usesModelKey(after)
	action, detail := "update", "The application's key is limited to the models that its services list."
	switch {
	case !had && has:
		action, detail = "create", "A new key that can only call "+m.Name+"."
	case had && !has:
		action, detail = "delete", "The key stops working once no running revision uses it."
	case !had && !has:
		return
	}
	plan.Effects = append(plan.Effects, models.Effect{Kind: "key", Action: action, Name: plan.ApplicationName, Detail: detail})
}

func usesModelKey(app spec.Application) bool {
	for _, svc := range app.Services {
		for _, b := range svc.Bindings {
			if b.ModelGateway == spec.ModelGatewayKey {
				return true
			}
		}
	}
	return false
}

func sortedBindings(svc spec.Service) []string {
	names := make([]string, 0, len(svc.Bindings))
	for name := range svc.Bindings {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (plan *modelConnectionPlan) warn(message string) { plan.Warnings = append(plan.Warnings, message) }
func (plan *modelConnectionPlan) environment(action, name, detail string) {
	plan.Effects = append(plan.Effects, models.Effect{Kind: "environment", Action: action, Name: name, Detail: detail})
}

func (s *Server) modelConnectionPlan(w http.ResponseWriter, r *http.Request) {
	var in modelConnectionRequest
	if !decode(w, r, &in) {
		return
	}
	m, a, err := s.connectionTargets(r, in)
	if err != nil {
		modelFailure(w, err)
		return
	}
	plan, err := s.buildModelConnection(r.Context(), m, a, in)
	if err != nil {
		modelFailure(w, err)
		return
	}
	write(w, 200, plan)
}

func (s *Server) connectModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Connection         modelConnectionRequest `json:"connection"`
		PlanDigest         string                 `json:"plan_digest"`
		ConfirmApplication string                 `json:"confirm_application"`
	}
	if !decode(w, r, &in) {
		return
	}
	idem, ok := backupIdempotency(w, r)
	if !ok {
		return
	}
	m, a, err := s.connectionTargets(r, in.Connection)
	if err != nil {
		modelFailure(w, err)
		return
	}
	if in.ConfirmApplication != a.Name {
		problem(w, 400, "invalid_request", "Enter the application's name to confirm: "+a.Name)
		return
	}
	earlier, err := s.replayedDeployment(r.Context(), who(r), idem)
	if err != nil {
		failure(w, err)
		return
	}
	if earlier != nil {
		if earlier.ApplicationID != a.ID || serviceUsesModel(earlier.Spec.Services[in.Connection.Service], m.Name) == in.Connection.Disconnect {
			failure(w, errModelKeyReused)
			return
		}
		write(w, 202, earlier)
		return
	}
	plan, err := s.buildModelConnection(r.Context(), m, a, in.Connection)
	if err == nil && plan.PlanDigest != in.PlanDigest {
		err = modelProblem{409, "plan_changed", "The application changed after you reviewed this connection. Review it again."}
	}
	if err != nil {
		modelFailure(w, err)
		return
	}
	d, err := s.Store.Accept(r.Context(), who(r), a.Project, a.Environment, plan.Spec, plan.ExpectedRevision, idem)
	if err != nil {
		modelAcceptFailure(w, err)
		return
	}
	write(w, 202, d)
}

func serviceUsesModel(svc spec.Service, name string) bool {
	for _, b := range svc.Bindings {
		if b.ModelGateway == spec.ModelGatewayKey && slices.Contains(b.Models, name) {
			return true
		}
	}
	return false
}

func (s *Server) modelKeys(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.ModelKeys(r.Context(), who(r), r.PathValue("id"))
	if err != nil {
		failure(w, err)
		return
	}
	if items == nil {
		items = []models.Key{}
	}
	write(w, 200, map[string]any{"items": items})
}

func (s *Server) createModelKey(w http.ResponseWriter, r *http.Request) {
	m, err := s.writableModel(r)
	if err != nil {
		failure(w, err)
		return
	}
	if !agentScopedCredentials(w, r, m.Project, m.Environment) {
		return
	}
	var in struct {
		Name              string `json:"name"`
		RequestsPerMinute int64  `json:"requests_per_minute"`
	}
	if !decode(w, r, &in) {
		return
	}
	key, value, err := s.Store.CreateModelKey(r.Context(), who(r), m.ID, in.Name, in.RequestsPerMinute)
	if err != nil {
		failure(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	write(w, 201, map[string]any{"key": key, "value": value})
}

func (s *Server) deleteModelKey(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteModelKey(r.Context(), who(r), r.PathValue("id"), r.PathValue("key_id")); err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]bool{"deleted": true})
}
