package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/store"
)

// modelTools never offers key creation: a key value must not reach an agent.
func (s *Server) modelTools() []any {
	str := map[string]any{"type": "string"}
	hub := func(field map[string]any) map[string]any { // fields that only a Hugging Face model has
		field["revision"] = map[string]any{"type": "string", "description": "Hugging Face only: branch or tag. Omit for main."}
		field["commit"] = map[string]any{"type": "string", "description": "Hugging Face only: a full commit, to look at exactly those files."}
		return field
	}
	out := []any{
		projectTool("list_models", "List the catalog of open models this installation can run, each with a fit verdict for its servers, and the models already deployed in the configured project/environment.", map[string]any{}, []string{}, true),
		projectTool("inspect_hugging_face_model", "Read what a Hugging Face repository offers: publisher, commit, license, gated status, its GGUF versions with a fit verdict each, or why it cannot run here and which GGUF conversions of it other publishers offer. Show the user the publisher and license; never choose another publisher's conversion for them. A private or gated model needs a token that a person saves with hakopod model token set or in the dashboard. Never ask for the token.", hub(map[string]any{
			"model": map[string]any{"type": "string", "maxLength": 600, "description": "hf.co/owner/name, owner/name or the model's huggingface.co address."},
		}), []string{"model"}, true),
		projectTool("model_status", "Read one deployed model (ID or name): status, download progress, failure cause and next step, and its OpenAI-compatible endpoint. Clients send the model's name. A person creates access keys with hakopod model key create or in the dashboard.", map[string]any{"id": str}, []string{"id"}, true),
		projectTool("plan_model", "Check whether a model from the catalog or from Hugging Face fits and return what deploying it would create, with a ten-minute plan_id. This does not deploy. A model that does not fit gets no plan_id; read fit.reasons and fit.suggestion. Speeds are estimates. The plan of a Hugging Face model names its exact commit and files.", hub(map[string]any{
			"name":              map[string]any{"type": "string", "description": "Name clients send, unique in the installation. Lowercase letters, digits and hyphens.", "maxLength": 40},
			"catalog_id":        map[string]any{"type": "string", "description": "An id from list_models, or hf.co/owner/name for a Hugging Face model."},
			"quant":             map[string]any{"type": "string", "description": "Required for a catalog model. For Hugging Face, a version from inspect_hugging_face_model; omit it for the suggested one."},
			"context":           map[string]any{"type": "integer", "minimum": 1, "description": "Context size in tokens from the catalog entry's contexts. Omit for its default."},
			"parallel_requests": map[string]any{"type": "integer", "enum": []int{1, 2, 4}, "description": "Requests a chat model answers at once. Each one reserves memory for a whole context. Omit to let the fit check choose."},
			"accelerator":       map[string]any{"type": "string", "enum": []string{models.AcceleratorAuto, models.AcceleratorCPU, models.AcceleratorGPU}},
			"node":              map[string]any{"type": "string", "description": "Server name. Omit to let the fit check choose."},
		}), []string{"name", "catalog_id"}, true),
		projectTool("plan_model_connection", "Review giving an application's service the model endpoint and the application's own key as environment variables, or removing them with disconnect. Returns changes, warnings and a ten-minute plan_id. This does not deploy and never returns a key.", map[string]any{
			"model_id": str, "application_id": str, "service": str,
			"disconnect":     map[string]any{"type": "boolean"},
			"url_variable":   map[string]any{"type": "string", "description": "Default OPENAI_BASE_URL, or the variable the service already uses."},
			"key_variable":   map[string]any{"type": "string", "description": "Default OPENAI_API_KEY, or the variable the service already uses."},
			"model_variable": map[string]any{"type": "string", "description": "Optional plain variable that receives the model name, such as OPENAI_MODEL."},
		}, []string{"model_id", "application_id", "service"}, true),
	}
	if s.allowDeploy {
		out = append(out,
			projectTool("deploy_model", "Deploy exactly a previously reviewed plan_id from plan_model. Requires launch with --allow-deploy and deployments:write. Review the fit, effects and warnings with the user before calling. When the fit is unknown, set acknowledge_unknown_fit only after the user accepts the risk. Then follow model_status. Retries use the same idempotency key.", map[string]any{"plan_id": str, "acknowledge_unknown_fit": map[string]any{"type": "boolean"}}, []string{"plan_id"}, false),
			projectTool("connect_model", "Deploy exactly a previously reviewed plan_id from plan_model_connection. Requires launch with --allow-deploy and deployments:write. Review changes with the user before calling. This restarts the application's service. Retries use the same idempotency key.", map[string]any{"plan_id": str}, []string{"plan_id"}, false),
		)
	}
	return out
}

type agentModel struct {
	models.Model
	InternalURL string `json:"internal_url"`
	PublicURL   string `json:"public_url,omitempty"`
}

func (s *Server) models(ctx context.Context) ([]agentModel, error) {
	var list struct {
		Items []agentModel `json:"items"`
	}
	err := s.client(ctx, "GET", "/models?"+url.Values{"project": {s.cfg.Project}, "environment": {s.cfg.Environment}}.Encode(), nil, "", &list)
	return list.Items, err
}

// model accepts an ID or a name and refuses models outside the configured scope.
func (s *Server) model(ctx context.Context, id string) (agentModel, error) {
	var out agentModel
	if !agentID.MatchString(id) {
		return out, errors.New("invalid model ID")
	}
	items, err := s.models(ctx)
	if err != nil {
		return out, err
	}
	for _, item := range items {
		if (item.ID == id || item.Name == id) && item.Project == s.cfg.Project && item.Environment == s.cfg.Environment {
			return item, nil
		}
	}
	return out, errors.New("no such model in the configured project and environment; use list_models")
}

func (s *Server) modelCall(ctx context.Context, name string, raw json.RawMessage) (any, error) {
	switch name {
	case "list_models":
		if err := decodeAgent(raw, &struct{}{}); err != nil {
			return nil, err
		}
		var catalog any
		if err := s.client(ctx, "GET", "/models/catalog", nil, "", &catalog); err != nil {
			return nil, err
		}
		deployed, err := s.models(ctx)
		if err != nil {
			return nil, err
		}
		if deployed == nil {
			deployed = []agentModel{}
		}
		return map[string]any{"catalog": catalog, "deployed": deployed}, nil
	case "inspect_hugging_face_model":
		var in struct {
			Model    string `json:"model"`
			Revision string `json:"revision"`
			Commit   string `json:"commit"`
		}
		if err := decodeAgent(raw, &in); err != nil {
			return nil, err
		}
		query := url.Values{"project": {s.cfg.Project}, "environment": {s.cfg.Environment}, "model": {in.Model}}
		for key, value := range map[string]string{"revision": in.Revision, "commit": in.Commit} {
			if value != "" {
				query.Set(key, value)
			}
		}
		var out any
		err := s.client(ctx, "GET", "/models/hugging-face?"+query.Encode(), nil, "", &out)
		return out, err
	case "model_status":
		var in struct {
			ID string `json:"id"`
		}
		if err := decodeAgent(raw, &in); err != nil {
			return nil, err
		}
		return s.model(ctx, in.ID)
	case "plan_model":
		var in struct {
			Name             string `json:"name"`
			CatalogID        string `json:"catalog_id"`
			Quant            string `json:"quant"`
			Context          int64  `json:"context"`
			Accelerator      string `json:"accelerator"`
			Node             string `json:"node"`
			ParallelRequests int64  `json:"parallel_requests"`
			Revision         string `json:"revision"`
			Commit           string `json:"commit"`
		}
		if err := decodeAgent(raw, &in); err != nil {
			return nil, err
		}
		hub := strings.Contains(in.CatalogID, "/")
		if in.Name == "" || in.CatalogID == "" || in.Quant == "" && !hub || in.Context < 0 {
			return nil, errors.New("supply name, catalog_id and quant from list_models, or name and catalog_id hf.co/owner/name")
		}
		request := models.Request{Project: s.cfg.Project, Environment: s.cfg.Environment, Name: in.Name, CatalogID: in.CatalogID, Quant: in.Quant, Context: in.Context, Accelerator: in.Accelerator, Node: in.Node, ParallelRequests: in.ParallelRequests, Revision: in.Revision, Commit: in.Commit}
		var plan map[string]any
		if err := s.client(ctx, "POST", "/models/plan", request, "", &plan); err != nil {
			return nil, err
		}
		fit, _ := plan["fit"].(map[string]any)
		result := map[string]any{"plan": plan, "deploy_enabled": s.allowDeploy, "acknowledgement_required": false}
		switch fit["verdict"] {
		case models.Fits, models.UnknownFit:
		case models.DoesNotFit:
			result["message"] = "This model does not fit, so there is no plan_id. Read fit.reasons and fit.suggestion, then plan another choice."
			return result, nil
		default:
			return nil, errors.New("the plan has no fit verdict; update Hakopod and plan again")
		}
		// The number depends on free memory, so deploy names the one that was reviewed.
		if selection, _ := plan["selection"].(map[string]any); request.ParallelRequests == 0 {
			if parallel, ok := selection["parallel_requests"].(float64); ok {
				request.ParallelRequests = int64(parallel)
			}
		}
		var deploy any = request
		if hub {
			// The plan's own request names the commit and version that were reviewed.
			if deploy = plan["request"]; deploy == nil {
				return nil, errors.New("the plan has no request; update Hakopod and plan again")
			}
		}
		unknown := fit["verdict"] == models.UnknownFit
		id, expires, err := s.savePlan(agentPlan{Kind: name, Path: "/models", Body: map[string]any{"request": deploy, "plan_digest": plan["plan_digest"]}, UnknownFit: unknown})
		if err != nil {
			return nil, err
		}
		result["plan_id"], result["expires_at"], result["acknowledgement_required"] = id, expires, unknown
		return result, nil
	case "plan_model_connection":
		var in struct {
			ModelID       string `json:"model_id"`
			ApplicationID string `json:"application_id"`
			Service       string `json:"service"`
			Disconnect    bool   `json:"disconnect"`
			URLVariable   string `json:"url_variable"`
			KeyVariable   string `json:"key_variable"`
			ModelVariable string `json:"model_variable"`
		}
		if err := decodeAgent(raw, &in); err != nil {
			return nil, err
		}
		model, err := s.model(ctx, in.ModelID)
		if err != nil {
			return nil, err
		}
		app, err := s.application(ctx, in.ApplicationID)
		if err != nil {
			return nil, err
		}
		if _, ok := app.Spec.Services[in.Service]; !ok {
			return nil, errors.New("unknown service")
		}
		connection := map[string]any{"application_id": app.ID, "service": in.Service}
		if in.Disconnect {
			connection["disconnect"] = true
		}
		for key, value := range map[string]string{"url_variable": in.URLVariable, "key_variable": in.KeyVariable, "model_variable": in.ModelVariable} {
			if value != "" {
				connection[key] = value
			}
		}
		var plan map[string]any
		if err := s.client(ctx, "POST", "/models/"+model.ID+"/connection-plan", connection, "", &plan); err != nil {
			return nil, err
		}
		id, expires, err := s.savePlan(agentPlan{Kind: name, Path: "/models/" + model.ID + "/connect", Body: map[string]any{"connection": connection, "plan_digest": plan["plan_digest"], "confirm_application": plan["application_name"]}})
		if err != nil {
			return nil, err
		}
		return map[string]any{"plan_id": id, "expires_at": expires, "plan": plan, "deploy_enabled": s.allowDeploy}, nil
	case "deploy_model", "connect_model":
		if !s.allowDeploy {
			return nil, errors.New("deployment tools are disabled; launch with --allow-deploy")
		}
		if name == "connect_model" {
			var in struct {
				PlanID string `json:"plan_id"`
			}
			if err := decodeAgent(raw, &in); err != nil {
				return nil, err
			}
			plan, err := s.savedPlan("plan_model_connection", in.PlanID)
			if err != nil {
				return nil, err
			}
			var out store.Deployment
			err = s.client(ctx, "POST", plan.Path, plan.Body, plan.Key, &out)
			return out, err
		}
		var in struct {
			PlanID      string `json:"plan_id"`
			Acknowledge bool   `json:"acknowledge_unknown_fit"`
		}
		if err := decodeAgent(raw, &in); err != nil {
			return nil, err
		}
		plan, err := s.savedPlan("plan_model", in.PlanID)
		if err != nil {
			return nil, err
		}
		body := plan.Body
		if plan.UnknownFit {
			if !in.Acknowledge {
				return nil, errors.New("Hakopod cannot tell whether this model fits; show the user fit.reasons, then set acknowledge_unknown_fit if they accept the risk")
			}
			body = map[string]any{"request": body["request"], "plan_digest": body["plan_digest"], "acknowledge_unknown_fit": true}
		}
		var out agentModel
		err = s.client(ctx, "POST", plan.Path, body, plan.Key, &out)
		return out, err
	}
	return nil, errors.New("unknown model tool")
}
