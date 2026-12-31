package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/store"
)

// modelHub is what Models needs from models.Hub.
type modelHub interface {
	Model(ctx context.Context, repository, revision, token string) (models.HubModel, error)
	Source(ctx context.Context, m models.HubModel, v models.HubVersion, token string) (models.HuggingFace, error)
	Conversions(ctx context.Context, repository string) ([]models.HubConversion, error)
	CheckToken(ctx context.Context, token string) error
	Locate(ctx context.Context, s models.HuggingFace, version, token string) (models.HuggingFace, models.HubModel, error)
	CheckUpstream(ctx context.Context, s models.Selection, token string) (models.HuggingFace, error)
	Download(ctx context.Context, exec models.Exec, dial models.Dial, s models.Selection, token string, progress func(models.Progress)) error
}

// modelHubTimeout bounds one look at Hugging Face for a request. Clients wait a
// little longer than this.
const modelHubTimeout = 60 * time.Second

func (s *Server) modelHub() modelHub {
	if s.modelTestHub != nil {
		return s.modelTestHub
	}
	s.hub.once.Do(func() { s.hub.client = models.NewHub() })
	return s.hub.client
}

// sharedHub is made on first use, so its cache serves every request.
type sharedHub struct {
	once   sync.Once
	client *models.Hub
}

// hubProblem gives an answer of Hugging Face its HTTP status. It never becomes
// a 401 or 403, which would say something about the caller's own session.
func hubProblem(err error) error {
	var refused *models.HubError
	if !errors.As(err, &refused) {
		return err
	}
	status := 409
	switch refused.Code {
	case models.HubInvalid:
		status = 400
	case models.HubNotFound:
		status = 404
	case models.HubRateLimited, models.HubUnreachable:
		status = 503
	}
	return modelProblem{status, string(refused.Code), refused.Message}
}

// huggingFaceSource finds the version a request names. in was checked for
// access to its environment, whose saved token may be used.
func (s *Server) huggingFaceSource(ctx context.Context, in models.Request) (models.HuggingFace, models.HubVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, modelHubTimeout)
	defer cancel()
	var none models.HuggingFace
	token, err := s.Store.HuggingFaceToken(ctx, in.Project, in.Environment)
	if err != nil {
		return none, models.HubVersion{}, err
	}
	m, version, err := s.readHuggingFace(ctx, in.CatalogID, in.Revision, in.Commit, token)
	if err != nil {
		return none, models.HubVersion{}, err
	}
	if in.Quant != "" {
		version.Version, version.File = in.Quant, ""
	}
	chosen, err := m.Choose(version.Version, version.File)
	if err != nil {
		return none, models.HubVersion{}, err
	}
	source, err := s.modelHub().Source(ctx, m, chosen, token)
	return source, chosen, err
}

// readHuggingFace lists a repository at a commit, or at a branch when no commit
// is given.
func (s *Server) readHuggingFace(ctx context.Context, model, revision, commit, token string) (models.HubModel, models.HubReference, error) {
	ref, err := models.ParseHubReference(model)
	if err != nil {
		return models.HubModel{}, ref, err
	}
	if revision == "" {
		revision = ref.Revision
	}
	if revision == "" {
		revision = "main"
	}
	at := revision
	if commit != "" {
		if !models.ValidHubCommit(commit) {
			return models.HubModel{}, ref, modelProblem{400, "hugging_face_invalid", "commit: use the full commit, 40 hexadecimal characters."}
		}
		at = commit
	}
	if !models.ValidHubRevision(revision) {
		return models.HubModel{}, ref, modelProblem{400, "hugging_face_invalid", "revision: use the name of a branch or tag, or a commit."}
	}
	m, err := s.modelHub().Model(ctx, ref.Repository, at, token)
	m.Revision = revision
	return m, ref, err
}

// changedHuggingFaceSource reads the files that an approved new digest stands for.
func (s *Server) changedHuggingFaceSource(ctx context.Context, m models.Model, digest string) (models.HuggingFace, error) {
	ctx, cancel := context.WithTimeout(ctx, modelHubTimeout)
	defer cancel()
	was := *m.Selection.HuggingFace
	token, err := s.Store.HuggingFaceToken(ctx, m.Project, m.Environment)
	if err != nil {
		return was, err
	}
	now, listing, err := s.modelHub().Locate(ctx, was, m.Selection.Quant, token)
	if err != nil && !errors.Is(err, models.ErrUpstreamDigest) {
		return was, err
	}
	if found := now.Digest(); found != digest || listing.Commit == "" {
		return was, modelProblem{409, "digest_changed", "Hugging Face now has another version, " + found + ". Retry the model without a digest to see the new one, then review and approve it."}
	}
	version, err := listing.Choose(m.Selection.Quant, "")
	if err != nil {
		return was, err
	}
	source, err := s.modelHub().Source(ctx, listing, version, token)
	if err != nil {
		return was, err
	}
	if source.Kind != was.Kind {
		return was, modelProblem{409, "model_kind_changed", "The new files are another kind of model. Deploy them as a new model."}
	}
	return source, nil
}

func huggingFaceWarnings(source models.HuggingFace) []string {
	publisher, _, _ := strings.Cut(source.Repository, "/")
	page := "https://huggingface.co/" + source.Repository
	out := []string{fmt.Sprintf("%s publishes these files on Hugging Face. They are not part of the Hakopod catalog, and nobody at Hakopod has tested them.", publisher)}
	switch {
	case source.License == "":
		out = append(out, "The publisher states no license. Find out what you may do with the model before you use it: "+page)
	case !openModelLicense.MatchString(source.License):
		out = append(out, fmt.Sprintf("The publisher states the license %q, which Hakopod does not know as an open-source license. Read its terms before you use the model: %s", source.License, page))
	}
	if source.Gated != "" {
		out = append(out, "This model is gated. The publisher's terms apply to everyone who uses it here: "+page)
	}
	if source.TokenUsed {
		out = append(out, "Hakopod downloads this model with the Hugging Face token saved for this environment. Keep the token until the download is complete.")
	}
	if source.Kind == "chat" && !source.ChatTemplate {
		out = append(out, "This file has no chat template, so it is probably a base model. Its answers to chat messages may not make sense.")
	}
	return out
}

type huggingFaceView struct {
	Repository   string                 `json:"repository"`
	Publisher    string                 `json:"publisher"`
	Revision     string                 `json:"revision"`
	Commit       string                 `json:"commit"`
	License      string                 `json:"license"`
	Gated        string                 `json:"gated"` // no, auto or manual
	Private      bool                   `json:"private"`
	TokenUsed    bool                   `json:"token_used"`
	TokenSaved   bool                   `json:"token_saved"`
	Downloads    int64                  `json:"downloads"`
	BaseModels   []string               `json:"base_models"`
	Unlisted     int                    `json:"unlisted_files"`
	Available    bool                   `json:"inventory_available"`
	Selected     string                 `json:"selected_quant,omitempty"`
	Architecture string                 `json:"architecture,omitempty"`
	ChatTemplate bool                   `json:"chat_template"`
	Entry        *modelCatalogEntry     `json:"entry,omitempty"`
	Problem      *huggingFaceViewReason `json:"problem,omitempty"`
	Conversions  []models.HubConversion `json:"conversions"`
}

type huggingFaceViewReason struct {
	Code    models.HubErrorCode `json:"code"`
	Message string              `json:"message"`
}

func (s *Server) hubScope(w http.ResponseWriter, r *http.Request) (project, environment string, ok bool) {
	project, environment = scope(r)
	if err := s.modelsAvailable(); err != nil {
		modelFailure(w, err)
		return "", "", false
	}
	if !validScope(project, environment) {
		problem(w, 400, "missing_context", "specify project and environment")
		return "", "", false
	}
	if !who(r).AllowsDatabase(project, environment, true) {
		failure(w, store.ErrForbidden)
		return "", "", false
	}
	return project, environment, true
}

// huggingFaceModel shows what a repository holds and what of it fits here. It
// needs the right to deploy, because it may read with the saved token.
func (s *Server) huggingFaceModel(w http.ResponseWriter, r *http.Request) {
	project, environment, ok := s.hubScope(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), modelHubTimeout)
	defer cancel()
	token, err := s.Store.HuggingFaceToken(ctx, project, environment)
	if err != nil {
		failure(w, err)
		return
	}
	query := r.URL.Query()
	m, ref, err := s.readHuggingFace(ctx, query.Get("model"), query.Get("revision"), query.Get("commit"), token)
	if err != nil {
		modelFailure(w, err)
		return
	}
	publisher, _, _ := strings.Cut(m.Repository, "/")
	view := huggingFaceView{
		Repository: m.Repository, Publisher: publisher, Revision: m.Revision, Commit: m.Commit, License: m.License, Gated: "no", Private: m.Private,
		TokenUsed: m.TokenUsed, TokenSaved: token != "", Downloads: m.Downloads, BaseModels: append([]string{}, m.BaseModels...), Unlisted: m.Unlisted, Conversions: []models.HubConversion{},
	}
	if m.Gated != "" {
		view.Gated = m.Gated
	}
	chosen, err := m.Choose(ref.Version, ref.File)
	var source models.HuggingFace
	if err == nil {
		source, err = s.modelHub().Source(ctx, m, chosen, token)
	}
	var refused *models.HubError
	switch {
	case errors.As(err, &refused) && (refused.Code == models.HubNoGGUF || refused.Code == models.HubUnsupported):
		view.Problem = &huggingFaceViewReason{refused.Code, refused.Message}
		if refused.Code == models.HubNoGGUF {
			// Without the list the answer is still useful.
			if found, err := s.modelHub().Conversions(ctx, m.Repository); err == nil {
				view.Conversions = found
			}
		}
	case err != nil:
		modelFailure(w, err)
		return
	default:
		var nodes []models.Node
		if rt := s.modelRuntime(); rt != nil {
			nodes, _, err = s.modelInventory(ctx, rt, "")
			view.Available = err == nil
		}
		entry := source.Entry(m.Versions)
		entry.DefaultQuant = m.Default().Name
		item := catalogView(models.Default().With(entry), entry, nodes, view.Available, who(r))
		view.Entry, view.Selected, view.Architecture, view.ChatTemplate = &item, chosen.Name, source.Architecture, source.ChatTemplate
		view.TokenUsed = view.TokenUsed || source.TokenUsed
	}
	write(w, 200, view)
}

func (s *Server) huggingFaceToken(w http.ResponseWriter, r *http.Request) {
	project, environment, ok := s.hubScope(w, r)
	if !ok {
		return
	}
	at, err := s.Store.HuggingFaceTokenState(r.Context(), who(r), project, environment)
	if err != nil {
		failure(w, err)
		return
	}
	writeTokenState(w, at)
}

func writeTokenState(w http.ResponseWriter, at *time.Time) {
	out := map[string]any{"saved": at != nil}
	if at != nil {
		out["updated_at"] = at
	}
	write(w, 200, out)
}

func (s *Server) saveHuggingFaceToken(w http.ResponseWriter, r *http.Request) {
	project, environment, ok := s.hubScope(w, r)
	if !ok {
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Token = strings.TrimSpace(in.Token)
	if !models.ValidHubToken(in.Token) {
		problem(w, 400, "invalid_token", "Enter the whole token on one line. Hugging Face tokens start with hf_.")
		return
	}
	if err := s.modelHub().CheckToken(r.Context(), in.Token); err != nil {
		modelFailure(w, err)
		return
	}
	at, err := s.Store.SaveHuggingFaceToken(r.Context(), who(r), project, environment, in.Token)
	if err != nil {
		failure(w, err)
		return
	}
	writeTokenState(w, &at)
}

func (s *Server) deleteHuggingFaceToken(w http.ResponseWriter, r *http.Request) {
	project, environment, ok := s.hubScope(w, r)
	if !ok {
		return
	}
	deleted, err := s.Store.DeleteHuggingFaceToken(r.Context(), who(r), project, environment)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]any{"deleted": deleted})
}
