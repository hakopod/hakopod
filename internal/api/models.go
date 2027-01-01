package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
	"github.com/jackc/pgx/v5"
)

// modelRuntime is the part of cluster.Client that Models needs.
type modelRuntime interface {
	ModelNodes(ctx context.Context, excludeApplicationID string, reserved []models.Reservation) ([]models.Node, error)
	ModelDial(applicationID, service string, port int) models.Dial
	ModelExec(applicationID, service string) models.Exec
	ModelPod(ctx context.Context, applicationID, service string) (cluster.ModelPod, error)
	ModelNodeDiskFree(ctx context.Context, node string) (int64, error)
	ValidateDeliveryWithReport(ctx context.Context, t cluster.Target) (cluster.PreflightReport, error)
}

type modelEngine interface {
	models.Engine
	CheckUpstream(ctx context.Context, s models.Selection) (string, error)
	Upstream(ctx context.Context, s models.Selection) (digest string, downloadBytes int64, err error)
}

func (s *Server) modelRuntime() modelRuntime {
	if s.modelTestRuntime != nil {
		return s.modelTestRuntime
	}
	if s.Cluster == nil {
		return nil
	}
	return s.Cluster
}

// modelInventory reads the servers as the fit check needs them. The promises to
// running models are read first, so that AcceptModel notices any later one.
func (s *Server) modelInventory(ctx context.Context, rt modelRuntime, exclude string) ([]models.Node, []models.Reservation, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	reserved, err := s.Store.ModelReservations(ctx)
	if err != nil {
		return nil, nil, err
	}
	nodes, err := rt.ModelNodes(ctx, exclude, reserved)
	return nodes, reserved, err
}

func (s *Server) modelEngine() modelEngine {
	if s.modelTestEngine != nil {
		return s.modelTestEngine
	}
	return models.Ollama{}
}

// ConfigureModels is called once, before the workers start. domain is the
// installation's application domain, or "" when it has none.
func (s *Server) ConfigureModels(domain string) {
	s.modelDomain = strings.ToLower(strings.Trim(domain, "."))
	if s.Store == nil {
		return
	}
	s.Store.ModelKeySecret = s.authEncryptionKey()
	if s.Cluster != nil {
		s.Cluster.SetModelRuntimeResolver(s.resolveModelRuntime)
	}
}

// resolveModelRuntime never waits for the gateway: an application can start
// before its key is active there.
func (s *Server) resolveModelRuntime(ctx context.Context, applicationID string, app spec.Application) (cluster.ModelRuntime, error) {
	role, key, err := s.Store.ModelApplication(ctx, applicationID, app)
	if err != nil {
		return cluster.ModelRuntime{}, err
	}
	out := cluster.ModelRuntime{Role: role}
	uses := false
	for _, svc := range app.Services {
		uses = uses || spec.UsesModelGateway(svc)
	}
	if !uses {
		return out, nil
	}
	gateway, err := s.Store.ModelGateway(ctx)
	if err != nil {
		return cluster.ModelRuntime{}, err
	}
	if gateway.ApplicationID == "" {
		return cluster.ModelRuntime{}, errors.New("this installation has no model gateway; deploy a model, or remove the model_gateway bindings")
	}
	out.URL = modelInternalURL(gateway)
	if key != nil {
		if out.Key, err = models.OpenKey(s.Store.ModelKeySecret, key.ID, key.Sealed); err != nil {
			return cluster.ModelRuntime{}, err
		}
	}
	return out, nil
}

func (s *Server) registerModelRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/models/catalog", s.modelCatalog)
	mux.HandleFunc("GET /api/v1/models/hugging-face", s.huggingFaceModel)
	mux.HandleFunc("GET /api/v1/models/hugging-face/token", s.huggingFaceToken)
	mux.HandleFunc("PUT /api/v1/models/hugging-face/token", s.saveHuggingFaceToken)
	mux.HandleFunc("DELETE /api/v1/models/hugging-face/token", s.deleteHuggingFaceToken)
	mux.HandleFunc("GET /api/v1/models", s.models)
	mux.HandleFunc("POST /api/v1/models", s.deployModel)
	mux.HandleFunc("POST /api/v1/models/plan", s.planModel)
	mux.HandleFunc("GET /api/v1/models/{id}", s.model)
	mux.HandleFunc("DELETE /api/v1/models/{id}", s.deleteModel)
	mux.HandleFunc("POST /api/v1/models/{id}/plan", s.planModelChange)
	mux.HandleFunc("POST /api/v1/models/{id}/deploy", s.deployModelChange)
	mux.HandleFunc("POST /api/v1/models/{id}/retry", s.retryModel)
	mux.HandleFunc("GET /api/v1/models/{id}/connections", s.modelConnections)
	mux.HandleFunc("POST /api/v1/models/{id}/connection-plan", s.modelConnectionPlan)
	mux.HandleFunc("POST /api/v1/models/{id}/connect", s.connectModel)
	mux.HandleFunc("GET /api/v1/models/{id}/keys", s.modelKeys)
	mux.HandleFunc("POST /api/v1/models/{id}/keys", s.createModelKey)
	mux.HandleFunc("DELETE /api/v1/models/{id}/keys/{key_id}", s.deleteModelKey)
	mux.HandleFunc("GET /api/v1/model-gateway", s.modelGateway)
	mux.HandleFunc("POST /api/v1/model-gateway/plan", s.planModelGateway)
	mux.HandleFunc("POST /api/v1/model-gateway/deploy", s.deployModelGateway)
}

// modelProblem is a refusal with its own HTTP status and code.
type modelProblem struct {
	status        int
	code, message string
}

func (e modelProblem) Error() string { return e.message }

func modelFailure(w http.ResponseWriter, err error) {
	err = hubProblem(err)
	var refused modelProblem
	if errors.As(err, &refused) {
		problem(w, refused.status, refused.code, refused.message)
		return
	}
	failure(w, err)
}

// modelAcceptFailure reports acceptance errors as POST /deployments does.
func modelAcceptFailure(w http.ResponseWriter, err error) {
	for _, known := range []error{store.ErrConflict, store.ErrForbidden, store.ErrUnauthorized, store.ErrInput, pgx.ErrNoRows} {
		if errors.Is(err, known) {
			failure(w, err)
			return
		}
	}
	if isMissingSecrets(err) {
		failure(w, err)
		return
	}
	problem(w, 400, "invalid_deployment", err.Error())
}

func (s *Server) modelsAvailable() error {
	if s.Auth.DeploymentMode == cluster.DeploymentManagedCloud {
		return modelProblem{409, "models_unavailable", "Models run on self-hosted installations only."}
	}
	return nil
}

func (s *Server) modelHostname() string {
	if s.modelDomain == "" {
		return ""
	}
	return "models." + s.modelDomain
}

func modelInternalURL(g models.Gateway) string {
	if g.ApplicationID == "" {
		return ""
	}
	return fmt.Sprintf("http://%s:%d/v1", cluster.ModelServiceHost(g.ApplicationID, models.GatewayService), models.GatewayPort)
}

// modelPublicURL is empty while the public route is off. The gateway's observed
// address supplies the scheme and port that its ingress really uses.
func (s *Server) modelPublicURL(ctx context.Context, g models.Gateway) string {
	host := s.modelHostname()
	if !g.Public || host == "" || g.ApplicationID == "" {
		return ""
	}
	scheme, port := "https", ""
	if u, err := url.Parse(s.Auth.PublicURL); err == nil && u.Scheme == "http" {
		scheme = "http"
	}
	if app, err := s.Store.Application(ctx, g.ApplicationID); err == nil {
		var observed cluster.Observation
		_ = json.Unmarshal(app.Observed, &observed)
		for _, svc := range observed.Services {
			if u, err := url.Parse(svc.URL); svc.Name == models.GatewayService && err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				scheme = u.Scheme
				if u.Port() != "" {
					port = ":" + u.Port()
				}
			}
		}
	}
	return scheme + "://" + host + port + "/v1"
}

type modelView struct {
	models.Model
	InternalURL string `json:"internal_url,omitempty"`
	PublicURL   string `json:"public_url,omitempty"`
}

func (s *Server) modelViews(ctx context.Context, items ...models.Model) ([]modelView, error) {
	gateway, err := s.Store.ModelGateway(ctx)
	if err != nil {
		return nil, err
	}
	internal, public := modelInternalURL(gateway), s.modelPublicURL(ctx, gateway)
	out := make([]modelView, len(items))
	for i, m := range items {
		out[i] = modelView{m, internal, public}
	}
	return out, nil
}

func (s *Server) writeModel(w http.ResponseWriter, r *http.Request, status int, m models.Model) {
	views, err := s.modelViews(r.Context(), m)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, status, views[0])
}

type modelCatalogQuant struct {
	models.Quant
	Fit *models.FitResult `json:"fit,omitempty"`
}

type modelCatalogEntry struct {
	models.Entry
	BytesPerToken *int64              `json:"bytes_per_token,omitempty"` // hides the embedded field
	Quants        []modelCatalogQuant `json:"quants"`
}

func (s *Server) modelCatalog(w http.ResponseWriter, r *http.Request) {
	gateway, err := s.Store.ModelGateway(r.Context())
	if err != nil {
		failure(w, err)
		return
	}
	catalog := models.Default()
	var nodes []models.Node
	available := false
	if rt := s.modelRuntime(); rt != nil && s.modelsAvailable() == nil {
		nodes, _, err = s.modelInventory(r.Context(), rt, "")
		available = err == nil
	}
	if !available {
		nodes = nil
	}
	items := make([]modelCatalogEntry, 0, len(catalog.Items))
	for _, entry := range catalog.Items {
		items = append(items, catalogView(entry, available, who(r), func(r models.Request) (models.FitResult, error) {
			_, fit, err := catalog.Resolve(r, nodes, nil)
			return fit, err
		}))
	}
	write(w, 200, map[string]any{"version": catalog.Version, "items": items, "gateway_status": gateway.Status, "inventory_available": available})
}

// listedModel is the request that a list checks the fit of a model for.
func listedModel(id, quant string) models.Request {
	return models.Request{Project: "catalog", Environment: "production", Name: "catalog", CatalogID: id, Quant: quant, ParallelRequests: 1}
}

// catalogView is one model with the fit of each version, when it is known.
func catalogView(entry models.Entry, available bool, p store.Principal, check func(models.Request) (models.FitResult, error)) modelCatalogEntry {
	item := modelCatalogEntry{Entry: entry, Quants: make([]modelCatalogQuant, 0, len(entry.Quants))}
	for _, quant := range entry.Quants {
		q := modelCatalogQuant{Quant: quant}
		if available {
			if fit, err := check(listedModel(entry.ID, quant.Name)); err == nil {
				if !p.IsAdmin() {
					fit = summarizedFit(fit)
				}
				q.Fit = &fit
			}
		}
		item.Quants = append(item.Quants, q)
	}
	return item
}

// summarizedFit is a catalog result for people who cannot read the
// installation's servers. It also leaves out which server that would be.
func summarizedFit(f models.FitResult) models.FitResult {
	f = f.WithoutCapacity()
	f.Node, f.GPUProduct, f.Warnings = "", "", []string{}
	return f
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	project, environment := scope(r)
	if !validScope(project, environment) {
		problem(w, 400, "missing_context", "specify project and environment")
		return
	}
	items, err := s.Store.Models(r.Context(), who(r), project, environment)
	if err != nil {
		failure(w, err)
		return
	}
	views, err := s.modelViews(r.Context(), items...)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]any{"items": views})
}

func (s *Server) model(w http.ResponseWriter, r *http.Request) {
	m, err := s.Store.Model(r.Context(), who(r), r.PathValue("id"))
	if err != nil {
		failure(w, err)
		return
	}
	s.writeModel(w, r, 200, m)
}

// writableModel loads a model that the caller may change.
func (s *Server) writableModel(r *http.Request) (models.Model, error) {
	m, err := s.Store.Model(r.Context(), who(r), r.PathValue("id"))
	if err == nil && !who(r).AllowsDatabase(m.Project, m.Environment, true) {
		err = store.ErrForbidden
	}
	return m, err
}

type modelPlan struct {
	request     models.Request
	selection   models.Selection
	fit         models.FitResult
	spec        spec.Application
	previous    *store.Application
	gateway     *spec.Application // set when the plan creates the gateway
	effects     []models.Effect
	warnings    []string
	digest      string
	application string
	reserved    []models.Reservation // what the fit check counted
}

func (p modelPlan) expected() int64 {
	if p.previous == nil {
		return 0
	}
	return p.previous.Revision
}

// buildModelPlan does everything that plan and deploy must agree on. current is
// nil for a new model.
func (s *Server) buildModelPlan(ctx context.Context, p store.Principal, in models.Request, current *models.Model) (modelPlan, error) {
	plan := modelPlan{request: in}
	if err := s.modelsAvailable(); err != nil {
		return plan, err
	}
	if !validScope(in.Project, in.Environment) {
		return plan, modelProblem{400, "missing_context", "project and environment are required"}
	}
	if !p.AllowsDatabase(in.Project, in.Environment, true) {
		return plan, store.ErrForbidden
	}
	if !slug.MatchString(in.Name) {
		return plan, modelProblem{400, "invalid_name", "name: use 1-40 lowercase letters, digits or hyphens, beginning with a letter and ending with a letter or digit"}
	}
	rt := s.modelRuntime()
	if rt == nil {
		return plan, modelProblem{503, "cluster_unavailable", "Kubernetes is not configured, so Hakopod cannot check whether the model fits."}
	}
	var exists bool
	if err := s.Store.Pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM environments WHERE project=$1 AND name=$2)", in.Project, in.Environment).Scan(&exists); err != nil {
		return plan, err
	}
	if !exists {
		return plan, modelProblem{400, "invalid_scope", "This project or environment does not exist. Create it first, or choose another."}
	}

	exclude := ""
	var selected *models.Current
	catalog := models.Default()
	var source *models.HuggingFace
	var nodes []models.Node
	var reserved []models.Reservation
	inventory := func() (_ []models.Node, err error) {
		if nodes == nil {
			if nodes, reserved, err = s.modelInventory(ctx, rt, exclude); err != nil {
				nodes, err = nil, errModelCapacity
			}
		}
		return nodes, err
	}
	if current != nil {
		catalog, source = catalog.ForModel(current.Selection), current.Selection.HuggingFace
	} else if strings.Contains(in.CatalogID, "/") { // a catalog id has none
		found, version, versions, err := s.huggingFaceSource(ctx, in, inventory)
		if err != nil {
			return plan, err
		}
		// Say which files were found, so that deploying them asks for the same ones.
		in.CatalogID, in.Quant, in.Revision, in.Commit = models.HuggingFacePrefix+found.Repository, version.Name, found.Revision, found.Commit
		plan.request, source, catalog = in, &found, catalog.With(found.Entry(versions))
	} else if in.Revision != "" || in.Commit != "" {
		return plan, modelProblem{400, "invalid_model", "revision and commit belong to a model from Hugging Face. Leave them out for a catalog model."}
	}
	if current == nil {
		if err := s.modelNameFree(ctx, in); err != nil {
			return plan, err
		}
		name, err := s.modelApplicationName(ctx, in)
		if err != nil {
			return plan, err
		}
		plan.application = name
	} else {
		if current.Desired == "deleted" || current.ApplicationID == "" {
			return plan, modelProblem{409, "model_deleted", "This model is being deleted. Deploy it again under a new name."}
		}
		app, err := s.Store.Application(ctx, current.ApplicationID)
		if err != nil {
			return plan, err
		}
		plan.previous, plan.application = &app, app.Name
		exclude, selected = app.ID, currentModel(*current)
	}
	if _, err := inventory(); err != nil {
		return plan, err
	}
	plan.reserved = reserved
	var err error
	if plan.selection, plan.fit, err = catalog.Resolve(in, nodes, selected); err != nil {
		return plan, modelProblem{400, "invalid_model", err.Error()}
	}
	plan.selection.HuggingFace = source
	// Leaving out a default and naming it are the same request.
	plan.request.Context, plan.request.ParallelRequests = plan.selection.Context, plan.selection.ParallelRequests
	if plan.request.Accelerator == "" {
		plan.request.Accelerator = models.AcceleratorAuto
	}

	application := spec.Application{SchemaVersion: 1, Name: plan.application, Services: map[string]spec.Service{
		models.EngineService: s.modelEngine().Service(plan.selection),
	}}
	if source != nil {
		// Hakopod copies the files in, so the engine needs no internet access.
		application.Networks = map[string]spec.Network{"default": {Internal: true}}
	}
	plan.spec, err = spec.Normalize(application)
	if err != nil {
		return plan, modelProblem{400, "invalid_spec", err.Error()}
	}
	if _, err = s.Store.ResolveVirtualNetworks(ctx, in.Project, in.Environment, plan.spec); err != nil {
		return plan, modelProblem{400, "invalid_network", err.Error()}
	}
	checks, err := s.checkModelDelivery(ctx, rt, &plan.fit, "", cluster.Target{ApplicationID: exclude, Project: in.Project, Environment: in.Environment, Spec: plan.spec})
	if err != nil {
		return plan, err
	}
	plan.warnings = append(spec.Warnings(plan.spec), checks...)

	gateway, err := s.Store.ModelGateway(ctx)
	if err != nil {
		return plan, err
	}
	if gateway.ApplicationID == "" {
		config, err := models.GatewayConfig(nil, nil)
		if err != nil {
			return plan, err
		}
		next, err := models.GatewayApplicationSpec(config, false, "")
		if err != nil {
			return plan, err
		}
		if _, err = s.checkModelDelivery(ctx, rt, &plan.fit, "Model gateway: ", cluster.Target{Project: models.GatewayProject, Environment: models.GatewayEnvironment, Spec: next}); err != nil {
			return plan, err
		}
		plan.gateway = &next
		if !p.IsAdmin() {
			plan.warnings = append(plan.warnings, firstModelAdministrator)
		}
	}
	plan.warnings = append(plan.warnings, modelWarnings(plan.selection, plan.fit)...)
	plan.effects = s.modelEffects(ctx, plan, current, gateway)

	reviewed := struct {
		Request             models.Request
		Selection           models.Selection
		Verdict             string
		Spec                spec.Application
		Gateway             *spec.Application
		ModelID             string
		ModelRevision       int64
		ApplicationRevision int64
		Public              bool
	}{Request: plan.request, Selection: plan.selection, Verdict: plan.fit.Verdict, Spec: plan.spec, Gateway: plan.gateway, ApplicationRevision: plan.expected(), Public: gateway.Public}
	if current != nil {
		reviewed.ModelID, reviewed.ModelRevision = current.ID, current.Revision
	}
	plan.digest = modelDigest(reviewed)
	return plan, nil
}

var errModelCapacity = modelProblem{503, "cluster_unavailable", "Kubernetes capacity could not be read, so Hakopod cannot check whether the model fits. Retry when the cluster is reachable."}

func currentModel(m models.Model) *models.Current {
	current := &models.Current{Selection: m.Selection, WeightsCached: m.WeightsCached}
	if !m.WeightsCached {
		current.DownloadedBytes = m.Progress.CompletedBytes
	}
	return current
}

const firstModelAdministrator = "An installation administrator must deploy the first model, because it creates the model gateway that all projects share."

func modelDigest(v any) string {
	sum := sha256.Sum256(store.JSON(v))
	return hex.EncodeToString(sum[:])
}

// modelNameFree checks the installation-wide name, which is also the name
// clients send to the gateway.
func (s *Server) modelNameFree(ctx context.Context, in models.Request) error {
	var project, environment string
	err := s.Store.Pool.QueryRow(ctx, "SELECT project,environment FROM models WHERE name=$1 AND deleted_at IS NULL", in.Name).Scan(&project, &environment)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if project == in.Project && environment == in.Environment {
		return modelProblem{409, "model_exists", "A model named " + in.Name + " already exists here. Open it to change or start it, or choose another name."}
	}
	return modelProblem{409, "model_name_taken", "Another model in this installation uses the name " + in.Name + ". Model names are shared by all projects, so choose another."}
}

// modelApplicationName gives plan and deploy the same free name. Deleted
// application names stay retired, so the suffix also depends on the attempt.
func (s *Server) modelApplicationName(ctx context.Context, in models.Request) (string, error) {
	base := in.Name
	if len(base) > 29 { // model-, the name and -0000 must fit in 40 characters
		base = strings.TrimRight(base[:29], "-")
	}
	for attempt := range 1000 {
		sum := sha256.Sum256(fmt.Appendf(nil, "model-application:%s:%s:%s:%d", in.Project, in.Environment, in.Name, attempt))
		name := "model-" + base + "-" + hex.EncodeToString(sum[:2])
		var taken bool
		err := s.Store.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM retired_resource_names WHERE kind='application' AND project=$1 AND environment=$2 AND name=$3)
			OR EXISTS(SELECT 1 FROM applications WHERE project=$1 AND environment=$2 AND name=$3)`, in.Project, in.Environment, name).Scan(&taken)
		if err != nil {
			return "", err
		}
		if !taken {
			return name, nil
		}
	}
	return "", modelProblem{409, "model_name_taken", "This model name was used too many times here. Choose another name."}
}

// checkModelDelivery runs the checks of an ordinary plan and returns what they
// could not verify. A capacity shortage makes the fit negative instead of
// failing, so the caller can still show the whole plan.
func (s *Server) checkModelDelivery(ctx context.Context, rt modelRuntime, fit *models.FitResult, prefix string, target cluster.Target) ([]string, error) {
	report, err := rt.ValidateDeliveryWithReport(ctx, target)
	var warnings []string
	blocked := false
	for _, check := range report.Checks {
		switch check.Status {
		case "unknown":
			warnings = append(warnings, prefix+check.Message)
		case "blocked":
			blocked = true
			if reason := prefix + check.Message; !slices.Contains(fit.Reasons, reason) {
				fit.Reasons = append(fit.Reasons, reason)
			}
		}
	}
	if blocked {
		fit.Verdict = models.DoesNotFit
		return warnings, nil
	}
	// A model that fits nowhere has no server, which the checks may also reject.
	if err != nil && fit.Verdict != models.DoesNotFit {
		return nil, modelProblem{409, "delivery_unavailable", prefix + err.Error()}
	}
	return warnings, nil
}

var openModelLicense = regexp.MustCompile(`(?i)^(apache|mit|bsd|isc)\b`)

func modelWarnings(selection models.Selection, fit models.FitResult) []string {
	var out []string
	if source := selection.HuggingFace; source != nil {
		out = append(out, huggingFaceWarnings(*source)...)
	} else if entry, _, ok := models.Default().Find(selection.CatalogID, selection.Quant); ok && !openModelLicense.MatchString(entry.License) {
		out = append(out, fmt.Sprintf("%s uses the %s license, which is not an open-source license. Read its terms before you use the model: %s", entry.Name, entry.License, entry.LicenseURL))
	}
	if selection.Kind == "embedding" {
		out = append(out, "This model returns embeddings. It cannot answer chat requests.")
	} else if selection.Accelerator == models.AcceleratorCPU {
		out = append(out, "This model runs on the CPU, so answers are slow compared with a GPU.")
	}
	if fit.Verdict == models.UnknownFit {
		out = append(out, "Hakopod cannot confirm that this model fits. To deploy it anyway, acknowledge the unknown fit.")
	}
	return out
}

func (s *Server) modelEffects(ctx context.Context, plan modelPlan, current *models.Model, gateway models.Gateway) []models.Effect {
	sel := plan.selection
	server := sel.Node
	if server == "" {
		server = "a server with enough capacity"
	}
	resources := fmt.Sprintf("%d MiB of memory and up to %s CPU cores", sel.MemoryMiB, sel.CPULimit)
	if sel.Parallel() > 1 {
		resources = fmt.Sprintf("answers %d requests at once, %s", sel.Parallel(), resources)
	}
	if sel.Accelerator == models.AcceleratorGPU {
		resources += ", with one whole GPU"
	}
	name := plan.request.Name
	action, volume, route, interruption := "create", "create", "create", ""
	if current != nil {
		action, volume = "update", "keep"
		if current.Published {
			route, interruption = "update", ". Requests fail while the engine restarts and loads the model."
		}
	}
	effects := []models.Effect{
		{Kind: "workload", Action: action, Name: plan.application, Detail: "Ollama on " + server + ", " + resources},
		{Kind: "volume", Action: volume, Name: models.EngineService + "-data", Detail: fmt.Sprintf("%d GiB on %s for the model's weights", sel.VolumeGiB, server)},
	}
	if plan.gateway != nil {
		effects = append(effects,
			models.Effect{Kind: "gateway", Action: "create", Name: models.GatewayApplication, Detail: "One shared gateway in the new project " + models.GatewayProject + ", environment " + models.GatewayEnvironment + ". It checks a key on every request."},
			models.Effect{Kind: "route", Action: route, Name: name, Detail: "Applications send this model name. The private address is assigned when the gateway is created."})
	} else {
		effects = append(effects,
			models.Effect{Kind: "gateway", Action: "keep", Name: models.GatewayApplication, Detail: "The installation's model gateway"},
			models.Effect{Kind: "route", Action: route, Name: name, Detail: "Applications send this model name to " + modelInternalURL(gateway) + interruption})
	}
	if public := s.modelPublicURL(ctx, gateway); public != "" {
		effects = append(effects, models.Effect{Kind: "domain", Action: "keep", Name: s.modelHostname(), Detail: "The model is also reachable from the internet at " + public + " with an access key"})
	}
	return effects
}

// fitFor leaves out what the principal cannot read about the installation.
func (p modelPlan) fitFor(principal store.Principal) models.FitResult {
	if principal.IsAdmin() {
		return p.fit
	}
	return p.fit.WithoutCapacity()
}

func (p modelPlan) body(principal store.Principal) map[string]any {
	var previous *spec.Application
	id, failed := "", false
	if p.previous != nil {
		previous, id = &p.previous.Spec, p.previous.ID
		failed = p.previous.Status == "failed" || p.previous.Status == "recovered"
	}
	warnings := p.warnings
	if warnings == nil {
		warnings = []string{}
	}
	return map[string]any{
		"application_id": id, "expected_revision": p.expected(), "spec": p.spec, "changes": spec.Diff(previous, p.spec), "warnings": warnings,
		"resource_profiles": spec.Profiles, "provenance": map[string]store.SourceBuild{}, "last_release_failed": failed,
		"required_secrets": []string{}, "missing_secrets": []string{},
		"request": p.request, "selection": p.selection, "fit": p.fitFor(principal), "effects": p.effects, "plan_digest": p.digest,
	}
}

func (s *Server) planModel(w http.ResponseWriter, r *http.Request) {
	var in models.Request
	if !decode(w, r, &in) {
		return
	}
	plan, err := s.buildModelPlan(r.Context(), who(r), in, nil)
	if err != nil {
		modelFailure(w, err)
		return
	}
	write(w, 200, plan.body(who(r)))
}

// modelRequestOf repeats the request that would produce a saved model, with
// another context or number of parallel requests when one is given.
func modelRequestOf(m models.Model, tokens, parallel int64) models.Request {
	if tokens == 0 {
		tokens = m.Selection.Context
	}
	return models.Request{Project: m.Project, Environment: m.Environment, Name: m.Name, CatalogID: m.Selection.CatalogID, Quant: m.Selection.Quant,
		Context: tokens, ParallelRequests: parallel, Accelerator: m.Selection.Accelerator, Node: m.Selection.Node}
}

func (s *Server) planModelChange(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Context          int64 `json:"context"`
		ParallelRequests int64 `json:"parallel_requests"`
	}
	if !decode(w, r, &in) {
		return
	}
	m, err := s.writableModel(r)
	if err != nil {
		failure(w, err)
		return
	}
	plan, err := s.buildModelPlan(r.Context(), who(r), modelRequestOf(m, in.Context, in.ParallelRequests), &m)
	if err != nil {
		modelFailure(w, err)
		return
	}
	write(w, 200, plan.body(who(r)))
}

func modelDoesNotFit(fit models.FitResult) error {
	message := "This model does not fit. " + strings.Join(fit.Reasons, " ")
	if fit.Suggestion != nil {
		message += " " + fit.Suggestion.Message
	}
	return modelProblem{409, "model_does_not_fit", strings.TrimSpace(message)}
}

// refuse returns why a recomputed plan may not be deployed.
func (p modelPlan) refuse(principal store.Principal, digest string, acknowledged bool) error {
	if p.gateway != nil && !principal.IsAdmin() {
		return modelProblem{403, "administrator_required", firstModelAdministrator + " Ask an administrator to deploy it."}
	}
	if p.fit.Verdict == models.DoesNotFit {
		return modelDoesNotFit(p.fitFor(principal))
	}
	if digest != p.digest {
		return modelProblem{409, "plan_changed", "The plan changed after you reviewed it. Review the new plan, then deploy again."}
	}
	if p.fit.Verdict != models.Fits && !acknowledged {
		return modelProblem{409, "fit_unknown", "Hakopod cannot confirm that this model fits. Set acknowledge_unknown_fit to deploy it anyway."}
	}
	return nil
}

// acceptModelPlan builds the reviewed plan again and accepts it. When another
// model took space on the same server in the meantime, it checks once more with
// that model counted.
func (s *Server) acceptModelPlan(w http.ResponseWriter, r *http.Request, in models.Request, current *models.Model, digest string, acknowledged bool, idem string) {
	for attempt := 1; ; attempt++ {
		plan, err := s.buildModelPlan(r.Context(), who(r), in, current)
		if err == nil {
			err = plan.refuse(who(r), digest, acknowledged)
		}
		if err != nil {
			modelFailure(w, err)
			return
		}
		m := models.Model{Project: in.Project, Environment: in.Environment, Name: in.Name, Application: plan.application, Engine: models.EngineOllama}
		if current != nil {
			m = *current
		}
		m.Selection, m.Desired = plan.selection, "running"
		accepted, err := s.Store.AcceptModel(r.Context(), who(r), store.ModelAcceptance{Model: m, Spec: plan.spec, ExpectedRevision: plan.expected(), Gateway: plan.gateway, Reserved: plan.reserved}, idem)
		if errors.Is(err, store.ErrModelPlacement) && attempt < 3 {
			continue
		}
		if err != nil {
			modelAcceptFailure(w, err)
			return
		}
		s.writeModel(w, r, 202, accepted)
		return
	}
}

func (s *Server) deployModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Request         models.Request `json:"request"`
		PlanDigest      string         `json:"plan_digest"`
		AcknowledgedFit bool           `json:"acknowledge_unknown_fit"`
	}
	if !decode(w, r, &in) {
		return
	}
	idem, ok := backupIdempotency(w, r)
	if !ok {
		return
	}
	// Deploying the same model and name again, or repeating a request whose
	// answer was lost, returns the model that already exists.
	if existing, found, err := s.sameModel(r, in.Request); err != nil {
		failure(w, err)
		return
	} else if found {
		s.writeModel(w, r, 202, existing)
		return
	}
	s.acceptModelPlan(w, r, in.Request, nil, in.PlanDigest, in.AcknowledgedFit, idem)
}

func (s *Server) sameModel(r *http.Request, in models.Request) (models.Model, bool, error) {
	if !validScope(in.Project, in.Environment) {
		return models.Model{}, false, nil // buildModelPlan explains it
	}
	if !who(r).AllowsDatabase(in.Project, in.Environment, true) {
		return models.Model{}, false, store.ErrForbidden
	}
	var id string
	err := s.Store.Pool.QueryRow(r.Context(), "SELECT id FROM models WHERE project=$1 AND environment=$2 AND name=$3 AND desired='running' AND deleted_at IS NULL", in.Project, in.Environment, in.Name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.Model{}, false, nil
	}
	if err != nil {
		return models.Model{}, false, err
	}
	m, err := s.Store.Model(r.Context(), who(r), id)
	sel := m.Selection
	if source := sel.HuggingFace; source != nil && in.Commit != "" && in.Commit != source.Commit {
		return m, false, err
	}
	return m, err == nil && sel.CatalogID == in.CatalogID && sel.Quant == in.Quant && (in.Context == 0 || in.Context == sel.Context) && (in.ParallelRequests == 0 || in.ParallelRequests == sel.Parallel()) && (in.Node == "" || in.Node == sel.Node) &&
		(in.Accelerator == "" || in.Accelerator == models.AcceleratorAuto || in.Accelerator == sel.Accelerator), err
}

// replayedDeployment finds the deployment an earlier identical request created.
func (s *Server) replayedDeployment(ctx context.Context, p store.Principal, idem string) (*store.Deployment, error) {
	var id string
	err := s.Store.Pool.QueryRow(ctx, "SELECT id FROM deployments WHERE identity_id=$1 AND idempotency_key=$2", p.ID, idem).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d, err := s.Store.Deployment(ctx, id)
	return &d, err
}

var errModelKeyReused = fmt.Errorf("%w: idempotency key reused with different input", store.ErrConflict)

func (s *Server) deployModelChange(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Context          int64  `json:"context"`
		ParallelRequests int64  `json:"parallel_requests"`
		PlanDigest       string `json:"plan_digest"`
		AcknowledgedFit  bool   `json:"acknowledge_unknown_fit"`
	}
	if !decode(w, r, &in) {
		return
	}
	idem, ok := backupIdempotency(w, r)
	if !ok {
		return
	}
	m, err := s.writableModel(r)
	if err != nil {
		failure(w, err)
		return
	}
	earlier, err := s.replayedDeployment(r.Context(), who(r), idem)
	if err != nil {
		failure(w, err)
		return
	}
	if earlier != nil {
		if earlier.ApplicationID != m.ApplicationID || in.Context != 0 && in.Context != m.Selection.Context || in.ParallelRequests != 0 && in.ParallelRequests != m.Selection.Parallel() {
			failure(w, errModelKeyReused)
			return
		}
		s.writeModel(w, r, 202, m)
		return
	}
	s.acceptModelPlan(w, r, modelRequestOf(m, in.Context, in.ParallelRequests), &m, in.PlanDigest, in.AcknowledgedFit, idem)
}

var modelDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Server) retryModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AcceptDigest string `json:"accept_digest"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.AcceptDigest = strings.TrimPrefix(in.AcceptDigest, "sha256:")
	if in.AcceptDigest != "" && !modelDigestPattern.MatchString(in.AcceptDigest) {
		problem(w, 400, "invalid_digest", "accept_digest must be the 64-character SHA-256 digest shown with the model.")
		return
	}
	m, err := s.writableModel(r)
	if err != nil {
		failure(w, err)
		return
	}
	retry, err := s.checkModelRetry(r.Context(), who(r), m, in.AcceptDigest)
	if err != nil {
		modelFailure(w, err)
		return
	}
	m, err = s.Store.RetryModel(r.Context(), who(r), m.ID, retry)
	if err != nil {
		modelAcceptFailure(w, err)
		return
	}
	s.writeModel(w, r, 202, m)
}

// checkModelRetry runs the fit check again before a running model gets another
// try, because the server may have less room than when it was deployed. An
// approved digest is another download, so its size is read first. A fit that
// cannot be confirmed was acknowledged at deployment and may continue.
func (s *Server) checkModelRetry(ctx context.Context, principal store.Principal, m models.Model, digest string) (store.ModelRetry, error) {
	retry := store.ModelRetry{AcceptDigest: digest}
	if m.Desired != "running" || m.Status == models.StatusReady && digest == "" {
		return retry, nil
	}
	if digest != "" && m.ErrorCode != models.ErrUpstreamChanged {
		return retry, nil // RetryModel refuses it with the reason
	}
	catalog := models.Default().ForModel(m.Selection)
	if _, _, listed := catalog.Find(m.Selection.CatalogID, m.Selection.Quant); !listed && digest == "" {
		return retry, nil // an update removed it from the catalog, so its needs are unknown
	}
	rt := s.modelRuntime()
	if rt == nil {
		return retry, errModelCapacity
	}
	current := currentModel(m)
	if digest != "" && m.Selection.HuggingFace != nil {
		source, err := s.changedHuggingFaceSource(ctx, m, digest)
		if err != nil {
			return retry, err
		}
		current.Digest, current.DownloadBytes, current.WeightsCached, current.DownloadedBytes = digest, source.Bytes(), false, 0
		current.HuggingFace, retry.HuggingFace = &source, &source
		catalog = models.Default().ForModel(current.Selection)
	} else if digest != "" {
		found, size, err := s.modelEngine().Upstream(ctx, m.Selection)
		if err != nil {
			return retry, modelProblem{503, "registry_unavailable", "The size of the new version could not be read. " + sentence(err) + " Try again later."}
		}
		if found != digest {
			return retry, modelProblem{409, "digest_changed", "The registry now has another version, " + found + ". Retry the model without a digest to see the new one, then review and approve it."}
		}
		current.Digest, current.DownloadBytes, current.WeightsCached, current.DownloadedBytes = digest, size, false, 0
	}
	nodes, reserved, err := s.modelInventory(ctx, rt, m.ApplicationID)
	if err != nil {
		return retry, errModelCapacity
	}
	selection, fit, err := catalog.Resolve(modelRequestOf(m, 0, 0), nodes, current)
	if err != nil {
		return retry, modelProblem{400, "invalid_model", err.Error()}
	}
	if fit.Verdict == models.DoesNotFit {
		return retry, modelDoesNotFit(modelPlan{fit: fit}.fitFor(principal))
	}
	retry.DownloadBytes, retry.MemoryMiB, retry.Reserved = selection.DownloadBytes, selection.MemoryMiB, reserved
	return retry, nil
}

func (s *Server) deleteModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ConfirmName string `json:"confirm_name"`
		Weights     string `json:"weights"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Weights != "keep" && in.Weights != "delete" {
		problem(w, 400, "invalid_request", `weights: choose "keep" to stop the model and keep its data, or "delete" to delete both.`)
		return
	}
	idem, ok := backupIdempotency(w, r)
	if !ok {
		return
	}
	m, err := s.Store.DeleteModel(r.Context(), who(r), r.PathValue("id"), in.ConfirmName, in.Weights, idem)
	if err != nil {
		modelAcceptFailure(w, err)
		return
	}
	s.writeModel(w, r, 202, m)
}
