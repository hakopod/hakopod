package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	modelCols = `id,project,environment,name,COALESCE(application_id,''),application,engine,selection,desired,revision,status,error_code,message,next_step,upstream_digest,completed_bytes,total_bytes,weights_cached,published,attempts,next_attempt_at,observed_at,created_at,updated_at`

	maxListedModels    = 200
	maxModelAccessKeys = 20
	modelGatewayLock   = "model-gateway"
	desiredRunning     = "running"
	desiredStopped     = "stopped"
	desiredDeleted     = "deleted"
)

var (
	modelName   = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
	modelDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func scanModel(row scanner) (models.Model, error) {
	var m models.Model
	err := row.Scan(&m.ID, &m.Project, &m.Environment, &m.Name, &m.ApplicationID, &m.Application, &m.Engine, &m.Selection, &m.Desired, &m.Revision, &m.Status, &m.ErrorCode, &m.Message, &m.NextStep, &m.UpstreamDigest, &m.Progress.CompletedBytes, &m.Progress.TotalBytes, &m.WeightsCached, &m.Published, &m.Attempts, &m.NextAttemptAt, &m.ObservedAt, &m.CreatedAt, &m.UpdatedAt)
	return m, err
}

// lockModels serializes changes to one project's models with each other and
// with deployments that bind to them. Take it before any application lock.
func lockModels(ctx context.Context, tx pgx.Tx, project string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,116))", project)
	return err
}

// lockModelGateway follows lockModels when both are needed, and nothing else may
// be locked before it by a transaction that creates a model.
func lockModelGateway(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,117))", modelGatewayLock)
	return err
}

// modelsContext marks a change made by Models itself. Nothing outside this
// package can set it, so every other change to a managed application is refused.
type modelsContext struct{}

func asModels(ctx context.Context) context.Context {
	return context.WithValue(ctx, modelsContext{}, true)
}

func refuseModelManaged(ctx context.Context, q settingsQuerier, applicationID string) error {
	if ctx.Value(modelsContext{}) != nil {
		return nil
	}
	var managed bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM models WHERE application_id=$1 AND deleted_at IS NULL) OR EXISTS(SELECT 1 FROM model_gateway WHERE application_id=$1)`, applicationID).Scan(&managed); err != nil {
		return err
	}
	if managed {
		return fmt.Errorf("%w: This application is managed by Models. Change or delete it from Models.", ErrConflict)
	}
	return nil
}

// ModelAcceptance is one reviewed model deployment. An empty Model.ID creates a
// model; otherwise it changes that model at Model.Revision.
type ModelAcceptance struct {
	Model            models.Model
	Spec             spec.Application
	ExpectedRevision int64 // of the model application
	// Gateway is set when the reviewed plan creates the installation's gateway.
	Gateway *spec.Application
	// Reserved is what ModelReservations returned before the fit check. When
	// another model was placed on the server since, that check was too hopeful.
	Reserved []models.Reservation
}

// ErrModelPlacement means that the fit check must run again.
var ErrModelPlacement = fmt.Errorf("%w: another model was placed on this server while this one was checked; plan again", ErrConflict)

// ModelReservations returns what every running model was promised, whatever its
// scope. It is for the fit check only and must never reach a response.
func (s *Store) ModelReservations(ctx context.Context) ([]models.Reservation, error) {
	return modelReservations(ctx, s.Pool)
}

func modelReservations(ctx context.Context, q rowQuerier) ([]models.Reservation, error) {
	rows, err := q.Query(ctx, "SELECT application_id,selection FROM models WHERE desired='running' AND deleted_at IS NULL AND application_id IS NOT NULL ORDER BY id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (models.Reservation, error) {
		var id string
		var selection models.Selection
		err := row.Scan(&id, &selection)
		return selection.Reservation(id), err
	})
}

// checkModelPlacement runs after the model was saved. The lock is held until
// commit, so of two concurrent deployments the second one sees the first.
func checkModelPlacement(ctx context.Context, tx pgx.Tx, m models.Model, seen []models.Reservation) error {
	if m.Selection.Node == "" {
		return nil
	}
	if err := lockModelGateway(ctx, tx); err != nil {
		return err
	}
	current, err := modelReservations(ctx, tx)
	if err != nil {
		return err
	}
	for _, r := range current {
		if r.ApplicationID == m.ApplicationID || r.Node != m.Selection.Node {
			continue
		}
		if !slices.ContainsFunc(seen, func(s models.Reservation) bool {
			return s.ApplicationID == r.ApplicationID && s.Node == r.Node && s.MemoryBytes >= r.MemoryBytes && s.CPUMillis >= r.CPUMillis && s.GPUs >= r.GPUs
		}) {
			return ErrModelPlacement
		}
	}
	return nil
}

// checkGatewayBudget runs after a key or model of project was saved, and counts
// every running model as published. Nothing that only removes calls it, so a
// removal always succeeds and always finds a configuration that can be applied.
func checkGatewayBudget(ctx context.Context, tx pgx.Tx, project string, access bool) error {
	if err := checkGatewaySize(ctx, tx, access); err != nil {
		return err
	}
	// Stopped models count towards the shares: they can start again, and
	// stopping one must not be a way to get more than a share.
	var names, others, own []string
	var shared bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(name),'{}'),COALESCE(array_agg(name) FILTER(WHERE project<>$1),'{}'),
 ARRAY(SELECT k.id FROM model_keys k LEFT JOIN applications a ON a.id=k.application_id LEFT JOIN models m ON m.id=k.model_id WHERE COALESCE(a.project,m.project)=$1),
 EXISTS(SELECT 1 FROM applications WHERE project NOT IN ($1,$2))
 FROM models WHERE desired<>'deleted' AND deleted_at IS NULL`, project, models.GatewayProject).Scan(&names, &others, &own, &shared); err != nil || !shared {
		return err
	}
	var keys, otherKeys [2][]models.GatewayKey
	for i, kind := range []string{"application", "access"} {
		var err error
		if keys[i], err = gatewayKeys(ctx, tx, "k.kind='"+kind+"'", "m.desired<>'deleted'"); err != nil {
			return err
		}
		for _, k := range keys[i] {
			if !slices.Contains(own, k.ID) {
				otherKeys[i] = append(otherKeys[i], k)
			}
		}
	}
	total, share, err := models.GatewaySize(names, keys[0], keys[1])
	if err != nil {
		return err
	}
	otherTotal, otherShare, err := models.GatewaySize(others, otherKeys[0], otherKeys[1])
	if err != nil {
		return err
	}
	if access && models.GatewayShareExceeded(share, otherShare, models.GatewayAccessBudget) {
		return fmt.Errorf("%w: this project's access keys use more than their share of the model gateway, and the space that is left is kept for other projects; delete access keys that are no longer used, then try again", ErrConflict)
	}
	if models.GatewayShareExceeded(total, otherTotal, models.GatewayBudget) {
		return fmt.Errorf("%w: this project uses more than its share of the model gateway, and the space that is left is kept for other projects; delete unused access keys, disconnect applications or delete models of this project, then try again", ErrConflict)
	}
	return nil
}

// checkGatewaySize is the part of the budget that also holds for a stopped model
// that starts again: the configuration of all running models has to fit.
func checkGatewaySize(ctx context.Context, tx pgx.Tx, access bool) error {
	if err := lockModelGateway(ctx, tx); err != nil {
		return err
	}
	var names []string
	if err := tx.QueryRow(ctx, "SELECT COALESCE(array_agg(name),'{}') FROM models WHERE desired='running' AND deleted_at IS NULL").Scan(&names); err != nil {
		return err
	}
	var keys [2][]models.GatewayKey
	for i, kind := range []string{"application", "access"} {
		var err error
		if keys[i], err = gatewayKeys(ctx, tx, "k.kind='"+kind+"'", "m.desired='running'"); err != nil {
			return err
		}
	}
	total, share, err := models.GatewaySize(names, keys[0], keys[1])
	if err != nil {
		return err
	}
	if access && share > models.GatewayAccessBudget {
		return fmt.Errorf("%w: the access keys of all projects already use all the space the model gateway has for them; delete access keys that are no longer used, then try again", ErrConflict)
	}
	if total > models.GatewayBudget {
		return fmt.Errorf("%w: the model gateway has no space for more models or keys: this change needs %d of %d KiB; delete unused access keys, disconnect applications or delete models, then try again", ErrConflict, (total+1023)>>10, models.GatewayBudget>>10)
	}
	return nil
}

// gatewayKeys lists keys with the models each one may reach. The conditions are
// constants of this package.
func gatewayKeys(ctx context.Context, tx pgx.Tx, which, routed string) ([]models.GatewayKey, error) {
	rows, err := tx.Query(ctx, `SELECT k.id,k.key_hash,COALESCE(array_agg(m.name ORDER BY m.name) FILTER(WHERE m.name IS NOT NULL),'{}'),k.requests_per_minute FROM model_keys k LEFT JOIN applications a ON a.id=k.application_id
 LEFT JOIN models m ON `+routed+` AND m.deleted_at IS NULL AND (k.kind='access' AND m.id=k.model_id OR k.kind='application' AND m.project=a.project AND m.name=ANY(k.models)) WHERE `+which+` GROUP BY k.id ORDER BY k.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (models.GatewayKey, error) {
		var k models.GatewayKey
		err := row.Scan(&k.ID, &k.Hash, &k.Models, &k.RequestsPerMinute)
		return k, err
	})
}

// AcceptModel saves the model and accepts its deployment in one transaction.
func (s *Store) AcceptModel(ctx context.Context, p Principal, in ModelAcceptance, idem string) (models.Model, error) {
	next := in.Model
	if next.Selection.CatalogID == "" || next.Selection.Quant == "" {
		return models.Model{}, fmt.Errorf("%w: choose a model and quant from the catalog", ErrInput)
	}
	if _, ok := in.Spec.Services[models.EngineService]; !ok {
		return models.Model{}, fmt.Errorf("%w: a model application needs its engine service", ErrInput)
	}
	if next.ID != "" {
		current, err := s.Model(ctx, p, next.ID)
		if err != nil {
			return models.Model{}, err
		}
		next.Project, next.Environment, next.Name = current.Project, current.Environment, current.Name
		if in.Spec.Name != current.Application {
			return models.Model{}, fmt.Errorf("%w: a model keeps its application", ErrInput)
		}
	}
	if next.Engine == "" {
		next.Engine = models.EngineOllama
	}
	if !modelName.MatchString(next.Name) || next.Engine != models.EngineOllama {
		return models.Model{}, fmt.Errorf("%w: a model name uses 1-40 lowercase letters, digits or hyphens, beginning with a letter and ending with a letter or digit", ErrInput)
	}
	if !p.Allows("deployments:write", next.Project, next.Environment, in.Spec.Name) {
		return models.Model{}, ErrForbidden
	}
	ctx = asModels(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return models.Model{}, err
	}
	defer tx.Rollback(ctx)
	if err = lockModels(ctx, tx, next.Project); err != nil {
		return models.Model{}, err
	}
	// A client retry is planned again from newer state, so compare what the user
	// chose instead of the rendered specification and revision.
	applicationID, _, err := acceptedWithKey(ctx, tx, p, idem)
	if err != nil {
		return models.Model{}, err
	}
	if applicationID != "" {
		saved, err := scanModel(tx.QueryRow(ctx, "SELECT "+modelCols+" FROM models WHERE application_id=$1", applicationID))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return models.Model{}, err
		}
		if err != nil || next.ID != "" && next.ID != saved.ID || saved.Project != next.Project || saved.Environment != next.Environment || saved.Name != next.Name || !sameModelChoice(saved.Selection, next.Selection) {
			return models.Model{}, fmt.Errorf("%w: idempotency key reused with different input", ErrConflict)
		}
		return saved, nil
	}
	var saved models.Model
	if next.ID == "" {
		saved, err = s.createModel(ctx, tx, p, next, in, idem)
	} else {
		saved, err = s.changeModel(ctx, tx, p, next, in, idem)
	}
	if err != nil {
		return models.Model{}, err
	}
	return saved, tx.Commit(ctx)
}

func sameModelChoice(a, b models.Selection) bool {
	// A catalog update may change a digest; files from Hugging Face are the choice itself.
	if (a.HuggingFace != nil || b.HuggingFace != nil) && a.Digest != b.Digest {
		return false
	}
	return a.CatalogID == b.CatalogID && a.Quant == b.Quant && a.Context == b.Context && a.Accelerator == b.Accelerator && a.Parallel() == b.Parallel()
}

// acceptedWithKey finds the deployment an idempotency key was already used for.
func acceptedWithKey(ctx context.Context, tx pgx.Tx, p Principal, idem string) (applicationID string, app spec.Application, err error) {
	err = tx.QueryRow(ctx, "SELECT application_id,spec FROM deployments WHERE identity_id=$1 AND idempotency_key=$2", p.ID, idem).Scan(&applicationID, &app)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", app, nil
	}
	return applicationID, app, err
}

func (s *Store) acceptModelApplication(ctx context.Context, tx pgx.Tx, p Principal, project, environment string, next spec.Application, expected int64, idem string) (Deployment, error) {
	return s.acceptTx(ctx, tx, p, project, environment, next, expected, idem, nil, nil, nil, nil, nil, nil, false)
}

func auditModel(ctx context.Context, tx pgx.Tx, p Principal, action, resource string, metadata map[string]any) error {
	_, err := tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,$3,$4,$5)", p.ID, p.KeyID, action, resource, JSON(metadata))
	return err
}

func deployedModel(m models.Model) map[string]any {
	out := map[string]any{"name": m.Name, "application_id": m.ApplicationID, "revision": m.Revision}
	if source := m.Selection.HuggingFace; source != nil {
		out["hugging_face"], out["commit"], out["digest"] = source.Repository, source.Commit, m.Selection.Digest
	}
	return out
}

func (s *Store) createModel(ctx context.Context, tx pgx.Tx, p Principal, next models.Model, in ModelAcceptance, idem string) (models.Model, error) {
	taken := fmt.Errorf("%w: a model named %s already exists in this installation; choose another name", ErrConflict, next.Name)
	// Before every other lock but that of lockModels: names and the gateway are
	// shared by all projects, so two first models would wait for each other.
	if err := lockModelGateway(ctx, tx); err != nil {
		return models.Model{}, err
	}
	saved, err := scanModel(tx.QueryRow(ctx, "SELECT "+modelCols+" FROM models WHERE name=$1 AND deleted_at IS NULL", next.Name))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return saved, err
	}
	if err == nil {
		if saved.Project != next.Project || saved.Environment != next.Environment || !p.Allows("deployments:write", saved.Project, saved.Environment, saved.Application) {
			return saved, taken
		}
		if saved.Desired == desiredRunning && sameModelChoice(saved.Selection, next.Selection) {
			return saved, nil
		}
		if saved.Desired == desiredStopped {
			return saved, fmt.Errorf("%w: the model %s is stopped and its weights are kept; start it again or delete its weights from Models", ErrConflict, next.Name)
		}
		return saved, taken
	}
	if in.ExpectedRevision != 0 {
		return saved, fmt.Errorf("%w: a new model needs a new application; plan again", ErrConflict)
	}
	if err = s.ensureModelGateway(ctx, tx, p, in.Gateway, idem); err != nil {
		return saved, err
	}
	d, err := s.acceptModelApplication(ctx, tx, p, next.Project, next.Environment, in.Spec, 0, idem)
	if err != nil {
		return saved, err
	}
	saved, err = scanModel(tx.QueryRow(ctx, "INSERT INTO models(id,project,environment,name,application_id,application,engine,selection,identity_id,key_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING "+modelCols, NewID(), next.Project, next.Environment, next.Name, d.ApplicationID, in.Spec.Name, next.Engine, JSON(next.Selection), p.ID, p.KeyID))
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.ConstraintName == "models_live_names" {
		return saved, taken
	}
	if err != nil {
		return saved, err
	}
	if err = checkModelPlacement(ctx, tx, saved, in.Reserved); err != nil {
		return saved, err
	}
	if err = checkGatewayBudget(ctx, tx, saved.Project, false); err != nil {
		return saved, err
	}
	return saved, auditModel(ctx, tx, p, "model.deploy", saved.ID, deployedModel(saved))
}

func (s *Store) changeModel(ctx context.Context, tx pgx.Tx, p Principal, next models.Model, in ModelAcceptance, idem string) (models.Model, error) {
	saved, err := scanModel(tx.QueryRow(ctx, "SELECT "+modelCols+" FROM models WHERE id=$1", next.ID))
	if err != nil {
		return saved, err
	}
	if saved.Desired == desiredDeleted {
		return saved, fmt.Errorf("%w: this model was deleted; deploy a new one", ErrConflict)
	}
	if saved.Revision != next.Revision {
		return saved, fmt.Errorf("%w: the model changed after it was reviewed; plan again", ErrConflict)
	}
	if saved.Selection.CatalogID != next.Selection.CatalogID || saved.Selection.Quant != next.Selection.Quant {
		return saved, fmt.Errorf("%w: a model keeps its catalog entry and quant; deploy another model instead", ErrInput)
	}
	if _, err = s.acceptModelApplication(ctx, tx, p, saved.Project, saved.Environment, in.Spec, in.ExpectedRevision, idem); err != nil {
		return saved, err
	}
	starts := saved.Desired != desiredRunning
	saved, err = scanModel(tx.QueryRow(ctx, `UPDATE models SET selection=$2,desired='running',revision=revision+1,status='deploying',error_code='',message='',next_step='',upstream_digest='',published=false,attempts=0,next_attempt_at=now(),lease='',lease_until=NULL,identity_id=$3,key_id=$4,updated_at=now() WHERE id=$1 RETURNING `+modelCols, saved.ID, JSON(next.Selection), p.ID, p.KeyID))
	if err != nil {
		return saved, err
	}
	if err = checkModelPlacement(ctx, tx, saved, in.Reserved); err != nil {
		return saved, err
	}
	if starts { // its name returns to the gateway configuration
		if err = checkGatewaySize(ctx, tx, false); err != nil {
			return saved, err
		}
	}
	return saved, auditModel(ctx, tx, p, "model.deploy", saved.ID, deployedModel(saved))
}

// Models lists live models. Without a project or environment it covers every
// scope the principal can read.
func (s *Store) Models(ctx context.Context, p Principal, project, environment string) ([]models.Model, error) {
	if project != "" && environment != "" {
		candidate := p
		candidate.Application = ""
		if !candidate.Allows("deployments:read", project, environment, "") {
			return nil, ErrForbidden
		}
	}
	rows, err := s.Pool.Query(ctx, "SELECT "+modelCols+" FROM models WHERE deleted_at IS NULL AND ($1='' OR project=$1) AND ($2='' OR environment=$2) ORDER BY name", project, environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []models.Model{}
	for rows.Next() && len(items) < maxListedModels {
		m, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		if p.Allows("deployments:read", m.Project, m.Environment, m.Application) {
			items = append(items, m)
		}
	}
	return items, rows.Err()
}

// Model also returns a deleted model, so a client can see that deletion finished.
func (s *Store) Model(ctx context.Context, p Principal, id string) (models.Model, error) {
	return readModel(ctx, s.Pool, p, id)
}

func readModel(ctx context.Context, q settingsQuerier, p Principal, id string) (models.Model, error) {
	m, err := scanModel(q.QueryRow(ctx, "SELECT "+modelCols+" FROM models WHERE id=$1", id))
	if err != nil {
		return models.Model{}, err
	}
	if !p.Allows("deployments:read", m.Project, m.Environment, m.Application) {
		return models.Model{}, pgx.ErrNoRows
	}
	return m, nil
}

// lockModel starts a change to one model: it checks the permission, takes the
// project's lock and returns the state that the change starts from.
func (s *Store) lockModel(ctx context.Context, tx pgx.Tx, p Principal, id string) (models.Model, error) {
	m, err := readModel(ctx, tx, p, id)
	if err != nil {
		return m, err
	}
	if !p.Allows("deployments:write", m.Project, m.Environment, m.Application) {
		return models.Model{}, ErrForbidden
	}
	if err = lockModels(ctx, tx, m.Project); err != nil {
		return models.Model{}, err
	}
	return readModel(ctx, tx, p, id)
}

// redeployFailedModel accepts the saved revision again when its last deployment
// ended without success. Without it, a retry could only repeat the failure.
func (s *Store) redeployFailedModel(ctx context.Context, tx pgx.Tx, p Principal, m models.Model) error {
	if m.ApplicationID == "" {
		return nil
	}
	var status string
	if err := tx.QueryRow(ctx, "SELECT status FROM deployments WHERE application_id=$1 ORDER BY revision DESC LIMIT 1", m.ApplicationID).Scan(&status); err != nil {
		return err
	}
	if status != "failed" && status != "cancelled" {
		return nil
	}
	a, err := scanApp(tx.QueryRow(ctx, "SELECT "+appCols+" FROM applications WHERE id=$1", m.ApplicationID))
	if err != nil {
		return err
	}
	_, err = s.acceptModelApplication(ctx, tx, p, a.Project, a.Environment, a.Spec, a.Revision, "model-retry-"+NewID())
	return err
}

// resizeModelEngine gives the engine the memory a larger download needs.
func (s *Store) resizeModelEngine(ctx context.Context, tx pgx.Tx, p Principal, m models.Model) error {
	a, err := scanApp(tx.QueryRow(ctx, "SELECT "+appCols+" FROM applications WHERE id=$1", m.ApplicationID))
	if err != nil {
		return err
	}
	engine, ok := a.Spec.Services[models.EngineService]
	if !ok || engine.Resources == nil {
		return fmt.Errorf("%w: the model application has no engine to resize; plan the model again", ErrConflict)
	}
	resources := *engine.Resources
	resources.MemoryRequest = models.MemoryQuantity(m.Selection.MemoryMiB)
	resources.MemoryLimit = resources.MemoryRequest
	engine.Resources = &resources
	a.Spec.Services[models.EngineService] = engine
	_, err = s.acceptModelApplication(ctx, tx, p, a.Project, a.Environment, a.Spec, a.Revision, "model-retry-"+NewID())
	return err
}

// ModelRetry is one retry. AcceptDigest approves a moved tag, and the sizes and
// reservations then come from the fit check of that download.
type ModelRetry struct {
	AcceptDigest  string
	DownloadBytes int64
	MemoryMiB     int64
	Reserved      []models.Reservation
	HuggingFace   *models.HuggingFace // the files that AcceptDigest approves
}

// RetryModel resets the attempt count.
func (s *Store) RetryModel(ctx context.Context, p Principal, id string, in ModelRetry) (models.Model, error) {
	if in.AcceptDigest != "" && (!modelDigest.MatchString(in.AcceptDigest) || in.DownloadBytes < 0 || in.MemoryMiB < 0) {
		return models.Model{}, fmt.Errorf("%w: a digest has 64 lowercase hexadecimal characters", ErrInput)
	}
	ctx = asModels(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return models.Model{}, err
	}
	defer tx.Rollback(ctx)
	m, err := s.lockModel(ctx, tx, p, id)
	if err != nil {
		return m, err
	}
	if m.Status == models.StatusDeleted {
		return models.Model{}, fmt.Errorf("%w: this model was deleted; deploy a new one", ErrConflict)
	}
	grew := false
	if in.AcceptDigest != "" {
		if m.ErrorCode != models.ErrUpstreamChanged {
			return models.Model{}, fmt.Errorf("%w: a new digest can be approved only after the model changed in its registry", ErrConflict)
		}
		if (m.Selection.HuggingFace != nil) != (in.HuggingFace != nil) || in.HuggingFace != nil && in.HuggingFace.Digest() != in.AcceptDigest {
			return models.Model{}, fmt.Errorf("%w: the approved digest does not belong to the model's files", ErrInput)
		}
		m.Selection.Digest, m.Selection.DownloadBytes, m.Selection.HuggingFace = in.AcceptDigest, in.DownloadBytes, in.HuggingFace
		if grew = in.MemoryMiB > m.Selection.MemoryMiB; grew {
			m.Selection.MemoryMiB = in.MemoryMiB
		}
		m.Revision++
	} else if m.Status == models.StatusReady || m.Status == models.StatusStopped {
		return m, nil
	}
	if m.Status == models.StatusError {
		if grew {
			err = s.resizeModelEngine(ctx, tx, p, m)
		} else {
			err = s.redeployFailedModel(ctx, tx, p, m)
		}
		if err != nil {
			return models.Model{}, err
		}
		m.Status = models.StatusDeploying
		if m.Desired != desiredRunning {
			m.Status = models.StatusStopping
		}
	}
	m, err = scanModel(tx.QueryRow(ctx, `UPDATE models SET selection=$2,revision=$3,status=$4,error_code='',message='',next_step='',upstream_digest='',completed_bytes=CASE WHEN $7 THEN 0 ELSE completed_bytes END,total_bytes=CASE WHEN $7 THEN 0 ELSE total_bytes END,attempts=0,next_attempt_at=now(),
 lease=CASE WHEN status='error' OR revision<>$3 THEN '' ELSE lease END,lease_until=CASE WHEN status='error' OR revision<>$3 THEN NULL ELSE lease_until END,identity_id=$5,key_id=$6,updated_at=now() WHERE id=$1 RETURNING `+modelCols, m.ID, JSON(m.Selection), m.Revision, m.Status, p.ID, p.KeyID, in.AcceptDigest != ""))
	if err != nil {
		return models.Model{}, err
	}
	if grew {
		if err = checkModelPlacement(ctx, tx, m, in.Reserved); err != nil {
			return models.Model{}, err
		}
	}
	if err = auditModel(ctx, tx, p, "model.retry", m.ID, map[string]any{"name": m.Name, "revision": m.Revision, "digest_approved": in.AcceptDigest != ""}); err != nil {
		return models.Model{}, err
	}
	return m, tx.Commit(ctx)
}

// DeleteModel stops the engine (weights "keep") or also deletes its data
// (weights "delete"). It is refused while an application is connected.
func (s *Store) DeleteModel(ctx context.Context, p Principal, id, confirmName, weights, idem string) (models.Model, error) {
	desired := map[string]string{"keep": desiredStopped, "delete": desiredDeleted}[weights]
	if desired == "" {
		return models.Model{}, fmt.Errorf(`%w: choose whether to "keep" or "delete" the model's weights`, ErrInput)
	}
	ctx = asModels(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return models.Model{}, err
	}
	defer tx.Rollback(ctx)
	m, err := s.lockModel(ctx, tx, p, id)
	if err != nil {
		return m, err
	}
	if confirmName != m.Name {
		return models.Model{}, fmt.Errorf("%w: confirm the model name", ErrInput)
	}
	if m.Status == models.StatusDeleted {
		return m, nil
	}
	// The later step deletes the application and its data for this person.
	if desired == desiredDeleted && !p.CanManageApplication(m.Project, m.Environment, m.Application) {
		return models.Model{}, fmt.Errorf("%w: deleting weights needs a project administrator; keep them to only stop the model", ErrForbidden)
	}
	if m.Desired == desiredDeleted && desired == desiredStopped {
		return models.Model{}, fmt.Errorf("%w: this model's weights are already being deleted", ErrConflict)
	}
	if m.Desired == desired && m.Status != models.StatusError {
		// Repeated. The newest requester finishes it, so an expired session
		// cannot leave a deletion waiting.
		m, err = scanModel(tx.QueryRow(ctx, "UPDATE models SET identity_id=$2,key_id=$3 WHERE id=$1 RETURNING "+modelCols, m.ID, p.ID, p.KeyID))
		if err != nil {
			return models.Model{}, err
		}
		return m, tx.Commit(ctx)
	}
	if m.Desired == desiredRunning {
		applicationID, app, err := acceptedWithKey(ctx, tx, p, idem)
		if err != nil {
			return models.Model{}, err
		}
		if applicationID != "" {
			if applicationID != m.ApplicationID || len(app.Services) != 0 {
				return models.Model{}, fmt.Errorf("%w: idempotency key reused with different input", ErrConflict)
			}
			return m, nil // An old request: the model was started again after it.
		}
		if err = modelUnreferenced(ctx, tx, p, m); err != nil {
			return models.Model{}, err
		}
		if err = s.removeModelEngine(ctx, tx, p, m, idem); err != nil {
			return models.Model{}, err
		}
		if _, err = tx.Exec(ctx, "DELETE FROM model_keys WHERE model_id=$1", m.ID); err != nil {
			return models.Model{}, err
		}
	} else if err = s.redeployFailedModel(ctx, tx, p, m); err != nil {
		return models.Model{}, err
	}
	m, err = scanModel(tx.QueryRow(ctx, `UPDATE models SET desired=$2,revision=revision+1,status='stopping',error_code='',message='',next_step='',upstream_digest='',published=false,attempts=0,next_attempt_at=now(),lease='',lease_until=NULL,identity_id=$3,key_id=$4,updated_at=now() WHERE id=$1 RETURNING `+modelCols, m.ID, desired, p.ID, p.KeyID))
	if err != nil {
		return models.Model{}, err
	}
	if err = auditModel(ctx, tx, p, "model.delete", m.ID, map[string]any{"name": m.Name, "application_id": m.ApplicationID, "weights": weights, "revision": m.Revision}); err != nil {
		return models.Model{}, err
	}
	return m, tx.Commit(ctx)
}

// removeModelEngine accepts an empty revision. Earlier work is cancelled first,
// so a deployment that cannot succeed does not hold up the removal.
func (s *Store) removeModelEngine(ctx context.Context, tx pgx.Tx, p Principal, m models.Model, idem string) error {
	var revision int64
	if err := tx.QueryRow(ctx, "SELECT revision FROM applications WHERE id=$1", m.ApplicationID).Scan(&revision); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE deployments SET cancel_requested=true WHERE application_id=$1 AND status IN ('queued','running')", m.ApplicationID); err != nil {
		return err
	}
	empty, err := spec.Normalize(spec.Application{Name: m.Application, Services: map[string]spec.Service{}})
	if err != nil {
		return err
	}
	_, err = s.acceptModelApplication(ctx, tx, p, m.Project, m.Environment, empty, revision, idem)
	return err
}

type ModelClaim struct {
	Model models.Model
	Lease string
}

// ClaimModel leases one due model for two minutes, or returns pgx.ErrNoRows.
func (s *Store) ClaimModel(ctx context.Context) (ModelClaim, error) {
	lease := NewID()
	m, err := scanModel(s.Pool.QueryRow(ctx, `UPDATE models SET lease=$1,lease_until=clock_timestamp()+interval '2 minutes' WHERE id=(SELECT id FROM models WHERE deleted_at IS NULL AND status NOT IN ('stopped','deleted') AND next_attempt_at<=clock_timestamp() AND (lease_until IS NULL OR lease_until<clock_timestamp()) ORDER BY next_attempt_at,id FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING `+modelCols, lease))
	return ModelClaim{m, lease}, err
}

const modelClaimHeld = " id=$1 AND revision=$2 AND lease=$3 AND lease_until>clock_timestamp() AND deleted_at IS NULL"

var errModelClaimLost = fmt.Errorf("%w: the model changed or another worker took it over", ErrConflict)

// RecordModelProgress extends the lease and saves download progress.
func (s *Store) RecordModelProgress(ctx context.Context, claim ModelClaim, progress models.Progress) error {
	if progress.CompletedBytes < 0 || progress.TotalBytes < 0 {
		return ErrInput
	}
	result, err := s.Pool.Exec(ctx, "UPDATE models SET completed_bytes=$4,total_bytes=$5,lease_until=clock_timestamp()+interval '2 minutes',updated_at=now() WHERE"+modelClaimHeld, claim.Model.ID, claim.Model.Revision, claim.Lease, progress.CompletedBytes, progress.TotalBytes)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return errModelClaimLost
	}
	return nil
}

// ModelResult is the outcome of one reconcile step.
type ModelResult struct {
	Status    models.Status
	ErrorCode models.ErrorCode
	Message   string
	NextStep  string
	// UpstreamDigest is what the registry has now. It is saved only with
	// ErrUpstreamChanged, the error it belongs to.
	UpstreamDigest string
	Progress       models.Progress
	WeightsCached  bool
	Published      bool
	Attempts       int
	Next           time.Duration // until the next step
	Observed       bool          // the engine was probed in this step
}

// modelTransitions lists the states a reconcile step may move to, by desired
// state. Only FinishModelDeletion reaches "deleted", and a running model
// becomes ready only after its route was applied.
var modelTransitions = map[string]map[models.Status][]models.Status{
	desiredRunning: {
		models.StatusDeploying:   {models.StatusDownloading, models.StatusLoading, models.StatusPublishing},
		models.StatusDownloading: {models.StatusDeploying, models.StatusLoading, models.StatusPublishing},
		models.StatusLoading:     {models.StatusDeploying, models.StatusDownloading, models.StatusPublishing},
		models.StatusPublishing:  {models.StatusDeploying, models.StatusDownloading, models.StatusLoading, models.StatusReady},
		models.StatusReady:       {models.StatusDeploying, models.StatusDownloading, models.StatusLoading, models.StatusPublishing},
		models.StatusError:       {models.StatusDeploying, models.StatusDownloading, models.StatusLoading, models.StatusPublishing, models.StatusReady},
	},
	desiredStopped: {
		models.StatusStopping: {models.StatusStopped},
		models.StatusError:    {models.StatusStopping, models.StatusStopped},
	},
	desiredDeleted: {
		models.StatusStopping: {models.StatusDeleting},
		models.StatusDeleting: {},
		models.StatusError:    {models.StatusStopping, models.StatusDeleting},
	},
}

func modelTransitionAllowed(desired string, from, to models.Status) bool {
	allowed, known := modelTransitions[desired][from]
	if !known {
		return false
	}
	if to == from || to == models.StatusError {
		return true
	}
	for _, status := range allowed {
		if status == to {
			return true
		}
	}
	return false
}

func validModelError(code models.ErrorCode) bool {
	switch code {
	case "", models.ErrDeployFailed, models.ErrDownloadFailed, models.ErrUpstreamChanged, models.ErrDiskLow, models.ErrOutOfMemory, models.ErrEngineCrashed, models.ErrGPUNotUsed, models.ErrLoadFailed, models.ErrGatewayUnhealthy, models.ErrAccessDenied:
		return true
	}
	return false
}

// RecordModel saves a step and releases its lease. A lost lease or a changed
// revision returns ErrConflict and saves nothing.
func (s *Store) RecordModel(ctx context.Context, claim ModelClaim, r ModelResult) error {
	m := claim.Model
	if !modelTransitionAllowed(m.Desired, m.Status, r.Status) {
		return fmt.Errorf("%w: a model cannot change from %s to %s", ErrInput, m.Status, r.Status)
	}
	if r.ErrorCode != models.ErrUpstreamChanged {
		r.UpstreamDigest = ""
	}
	if !validModelError(r.ErrorCode) || r.UpstreamDigest != "" && !modelDigest.MatchString(r.UpstreamDigest) || r.Status == models.StatusError && r.ErrorCode == "" || r.Published && m.Desired != desiredRunning || r.Attempts < 0 || r.Next < 0 || r.Next > 24*time.Hour || r.Progress.CompletedBytes < 0 || r.Progress.TotalBytes < 0 {
		return fmt.Errorf("%w: the model result is incomplete or out of range", ErrInput)
	}
	result, err := s.Pool.Exec(ctx, `UPDATE models SET status=$4,error_code=$5,message=$6,next_step=$7,completed_bytes=$8,total_bytes=$9,weights_cached=$10,published=$11,attempts=$12,next_attempt_at=now()+make_interval(secs=>$13),observed_at=CASE WHEN $14 THEN now() ELSE observed_at END,upstream_digest=$15,lease='',lease_until=NULL,updated_at=now() WHERE`+modelClaimHeld,
		m.ID, m.Revision, claim.Lease, r.Status, r.ErrorCode, clipText(r.Message), clipText(r.NextStep), r.Progress.CompletedBytes, r.Progress.TotalBytes, r.WeightsCached, r.Published, r.Attempts, r.Next.Seconds(), r.Observed, r.UpstreamDigest)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return errModelClaimLost
	}
	return nil
}

func clipText(value string) string {
	value = strings.ToValidUTF8(strings.ReplaceAll(value, "\x00", ""), "")
	if len(value) > 2048 {
		value = strings.ToValidUTF8(value[:2048], "")
	}
	return value
}

// FinishModelDeletion deletes the stopped model application with its data and
// marks the model deleted.
func (s *Store) FinishModelDeletion(ctx context.Context, claim ModelClaim) error {
	ctx = asModels(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockModels(ctx, tx, claim.Model.Project); err != nil {
		return err
	}
	var applicationID, keyID string
	err = tx.QueryRow(ctx, "SELECT COALESCE(application_id,''),key_id FROM models WHERE"+modelClaimHeld+" AND desired='deleted' FOR UPDATE", claim.Model.ID, claim.Model.Revision, claim.Lease).Scan(&applicationID, &keyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errModelClaimLost
	}
	if err != nil {
		return err
	}
	if applicationID != "" {
		p, _, err := s.principal(ctx, tx, keyID)
		if err == nil && !p.CanManageApplication(claim.Model.Project, claim.Model.Environment, claim.Model.Application) {
			err = ErrForbidden
		}
		if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) {
			return fmt.Errorf("%w: the person who requested this deletion can no longer finish it; delete the model again", err)
		}
		if err != nil {
			return err
		}
		a, err := scanApp(tx.QueryRow(ctx, "SELECT "+appCols+" FROM applications WHERE id=$1", applicationID))
		if err != nil {
			return err
		}
		if err = deleteEmptyApplicationTx(ctx, tx, p, a, a.Revision, a.Name, true); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, "UPDATE models SET status='deleted',application_id=NULL,error_code='',message='',next_step='',upstream_digest='',weights_cached=false,published=false,lease='',lease_until=NULL,updated_at=now(),deleted_at=now() WHERE id=$1", claim.Model.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// validateModelBindingsTx checks new access only. A name this variable already
// had keeps working when the person or Git grant deploying something else has no
// permission on the model.
func validateModelBindingsTx(ctx context.Context, tx pgx.Tx, p Principal, app Application, specs ...spec.Application) error {
	var gateway bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM model_gateway WHERE application_id IS NOT NULL)").Scan(&gateway); err != nil {
		return err
	}
	if !gateway {
		return fmt.Errorf("%w: this installation has no model gateway yet; deploy a model before connecting an application", ErrConflict)
	}
	for _, next := range specs {
		for name, svc := range next.Services {
			for variable, b := range svc.Bindings {
				switch {
				case b.ModelGateway == "" || b.ModelGateway == spec.ModelGatewayURL:
					continue
				case b.ModelGateway != spec.ModelGatewayKey || len(b.Models) == 0:
					return fmt.Errorf("%w: services.%s.bindings.%s must name at least one model", ErrInput, name, variable)
				}
				current := app.Spec.Services[name].Bindings[variable]
				for _, wanted := range b.Models {
					m, err := scanModel(tx.QueryRow(ctx, "SELECT "+modelCols+" FROM models WHERE name=$1 AND project=$2 AND desired='running' AND deleted_at IS NULL", wanted, app.Project))
					if errors.Is(err, pgx.ErrNoRows) {
						return fmt.Errorf("%w: services.%s.bindings.%s names the model %s, which is not running in this project; deploy that model or remove it from the binding", ErrConflict, name, variable, wanted)
					}
					if err != nil {
						return err
					}
					if current.ModelGateway == spec.ModelGatewayKey && contains(current.Models, wanted) {
						continue
					}
					if !p.Allows("deployments:write", m.Project, m.Environment, m.Application) {
						return fmt.Errorf("%w: connecting the model %s needs permission to deploy in %s/%s", ErrForbidden, wanted, m.Project, m.Environment)
					}
				}
			}
		}
	}
	return nil
}

func usesModelGateway(app spec.Application) bool {
	for _, svc := range app.Services {
		if spec.UsesModelGateway(svc) {
			return true
		}
	}
	return false
}

// modelVersions selects every specification that may be in use: the saved one,
// the last successful deployment and each attempt since. A failed attempt can
// leave pods behind until a later deployment succeeds.
const modelVersions = `SELECT a.id AS application_id,a.spec AS definition FROM applications a WHERE %[1]s
 UNION ALL SELECT a.id,body.definition FROM applications a JOIN deployments d ON d.application_id=a.id CROSS JOIN LATERAL (VALUES(d.spec),(d.resolved_spec),(d.recovery_spec)) body(definition)
 WHERE %[1]s AND d.revision>=COALESCE((SELECT max(revision) FROM deployments WHERE application_id=a.id AND status='succeeded'),0)`

// refreshModelKey sets an application key's models to those its specifications
// name, and deletes the key when none binds it. It reports a missing key.
func refreshModelKey(ctx context.Context, tx pgx.Tx, applicationID string) (missing bool, err error) {
	var exists bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM model_keys WHERE application_id=$1)", applicationID).Scan(&exists); err != nil || !exists {
		return !exists, err
	}
	bound, names, err := boundModels(ctx, tx, applicationID)
	if err != nil {
		return false, err
	}
	if !bound {
		_, err = tx.Exec(ctx, "DELETE FROM model_keys WHERE application_id=$1", applicationID)
		return true, err
	}
	_, err = tx.Exec(ctx, "UPDATE model_keys SET models=$2 WHERE application_id=$1 AND models<>$2", applicationID, names)
	return false, err
}

func boundModels(ctx context.Context, tx pgx.Tx, applicationID string) (bound bool, names []string, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*)>0,COALESCE(array_agg(DISTINCT m.name ORDER BY m.name) FILTER(WHERE m.name IS NOT NULL),'{}') FROM (`+fmt.Sprintf(modelVersions, "a.id=$1")+`) v
 CROSS JOIN LATERAL jsonb_each(v.definition->'services') svc CROSS JOIN LATERAL jsonb_each(svc.value->'bindings') b LEFT JOIN LATERAL jsonb_array_elements_text(b.value->'models') m(name) ON true
 WHERE b.value->>'model_gateway'='key'`, applicationID).Scan(&bound, &names)
	return bound, names, err
}

// acceptModelKey runs after a revision is saved. It creates the application's
// one key with its first key binding, and otherwise only updates its models.
func (s *Store) acceptModelKey(ctx context.Context, tx pgx.Tx, a Application, uses bool) error {
	var before []string
	if err := tx.QueryRow(ctx, "SELECT models FROM model_keys WHERE application_id=$1", a.ID).Scan(&before); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	missing, err := refreshModelKey(ctx, tx, a.ID)
	if err != nil || !uses {
		return err
	}
	if !missing {
		var more bool
		if err = tx.QueryRow(ctx, "SELECT NOT models<@$2 FROM model_keys WHERE application_id=$1", a.ID, before).Scan(&more); err != nil || !more {
			return err
		}
		return checkGatewayBudget(ctx, tx, a.Project, false)
	}
	bound, names, err := boundModels(ctx, tx, a.ID)
	if err != nil || !bound {
		return err
	}
	id := NewID()
	value, hash, err := models.NewKey()
	if err != nil {
		return err
	}
	sealed, err := models.SealKey(s.ModelKeySecret, id, value)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO model_keys(id,kind,name,application_id,models,key_hash,sealed_key) VALUES($1,'application',$2,$3,$4,$5,$6)", id, a.Name, a.ID, names, hash, sealed)
	if err != nil {
		return err
	}
	return checkGatewayBudget(ctx, tx, a.Project, false)
}

// ModelApplication reports an application's trusted part in Models: its role
// ("", "engine" or "gateway") and, when its spec binds a key, that sealed key.
// The key is nil until a revision that binds it was accepted.
func (s *Store) ModelApplication(ctx context.Context, applicationID string, app spec.Application) (role string, key *models.Key, err error) {
	if err = s.Pool.QueryRow(ctx, `SELECT CASE WHEN EXISTS(SELECT 1 FROM model_gateway WHERE application_id=$1) THEN 'gateway' WHEN EXISTS(SELECT 1 FROM models WHERE application_id=$1 AND deleted_at IS NULL) THEN 'engine' ELSE '' END`, applicationID).Scan(&role); err != nil {
		return "", nil, err
	}
	needed := false
	for _, svc := range app.Services {
		for _, b := range svc.Bindings {
			needed = needed || b.ModelGateway == spec.ModelGatewayKey
		}
	}
	if !needed {
		return role, nil, nil
	}
	k, err := scanModelKey(s.Pool.QueryRow(ctx, "SELECT "+modelKeyCols+" FROM model_keys WHERE application_id=$1", applicationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return role, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return role, &k, nil
}

const modelKeyCols = "id,kind,name,COALESCE(application_id,''),COALESCE(model_id,''),models,requests_per_minute,key_hash,sealed_key,created_at"

func scanModelKey(row scanner) (models.Key, error) {
	var k models.Key
	err := row.Scan(&k.ID, &k.Kind, &k.Name, &k.ApplicationID, &k.ModelID, &k.Models, &k.RequestsPerMinute, &k.Hash, &k.Sealed, &k.CreatedAt)
	return k, err
}

// ModelKeys lists a model's access keys. Application keys belong to
// connections and are not listed.
func (s *Store) ModelKeys(ctx context.Context, p Principal, modelID string) ([]models.Key, error) {
	if _, err := s.Model(ctx, p, modelID); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, "SELECT "+modelKeyCols+" FROM model_keys WHERE model_id=$1 AND kind='access' ORDER BY created_at,id LIMIT $2", modelID, maxModelAccessKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []models.Key{}
	for rows.Next() {
		k, err := scanModelKey(rows)
		if err != nil {
			return nil, err
		}
		k.Hash, k.Sealed = "", nil
		items = append(items, k)
	}
	return items, rows.Err()
}

// CreateModelKey returns the key value once. Only its hash is saved.
func (s *Store) CreateModelKey(ctx context.Context, p Principal, modelID, name string, requestsPerMinute int64) (models.Key, string, error) {
	name = strings.TrimSpace(name)
	if !validModelKeyName(name) {
		return models.Key{}, "", fmt.Errorf("%w: a key name has 1-64 printable characters", ErrInput)
	}
	if requestsPerMinute < 0 || requestsPerMinute > 100000 {
		return models.Key{}, "", fmt.Errorf("%w: requests per minute must be 0-100000, where 0 means no limit", ErrInput)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return models.Key{}, "", err
	}
	defer tx.Rollback(ctx)
	m, err := s.lockModel(ctx, tx, p, modelID)
	if err != nil {
		return models.Key{}, "", err
	}
	if m.Desired != desiredRunning {
		return models.Key{}, "", fmt.Errorf("%w: start this model before creating a key", ErrConflict)
	}
	var count int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM model_keys WHERE model_id=$1", m.ID).Scan(&count); err != nil {
		return models.Key{}, "", err
	}
	if count >= maxModelAccessKeys {
		return models.Key{}, "", fmt.Errorf("%w: a model supports at most %d access keys; delete one you no longer use", ErrConflict, maxModelAccessKeys)
	}
	value, hash, err := models.NewKey()
	if err != nil {
		return models.Key{}, "", err
	}
	k, err := scanModelKey(tx.QueryRow(ctx, "INSERT INTO model_keys(id,kind,name,model_id,models,requests_per_minute,key_hash) VALUES($1,'access',$2,$3,$4,$5,$6) RETURNING "+modelKeyCols, NewID(), name, m.ID, []string{m.Name}, requestsPerMinute, hash))
	if err != nil {
		return models.Key{}, "", err
	}
	if err = checkGatewayBudget(ctx, tx, m.Project, true); err != nil {
		return models.Key{}, "", err
	}
	if err = auditModel(ctx, tx, p, "model.key-create", m.ID, map[string]any{"key": k.ID, "name": k.Name, "requests_per_minute": k.RequestsPerMinute}); err != nil {
		return models.Key{}, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return models.Key{}, "", err
	}
	k.Hash = ""
	return k, value, nil
}

func validModelKeyName(name string) bool {
	if n := utf8.RuneCountInString(name); !utf8.ValidString(name) || n < 1 || n > 64 {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// DeleteModelKey succeeds when the key is already gone.
func (s *Store) DeleteModelKey(ctx context.Context, p Principal, modelID, keyID string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	m, err := s.lockModel(ctx, tx, p, modelID)
	if err != nil {
		return err
	}
	result, err := tx.Exec(ctx, "DELETE FROM model_keys WHERE id=$1 AND model_id=$2 AND kind='access'", keyID, m.ID)
	if err != nil || result.RowsAffected() == 0 {
		return err
	}
	if err = auditModel(ctx, tx, p, "model.key-delete", m.ID, map[string]any{"key": keyID}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ModelConnection matches the ModelConnection API schema.
type ModelConnection struct {
	ApplicationID   string   `json:"application_id"`
	ApplicationName string   `json:"application_name"`
	Project         string   `json:"project"`
	Environment     string   `json:"environment"`
	Service         string   `json:"service"`
	Variables       []string `json:"variables"`
}

// ModelConnections lists the applications whose saved, deployed or pending
// specification names this model. A disconnected application stays listed until
// the deployment that disconnects it succeeds.
func (s *Store) ModelConnections(ctx context.Context, p Principal, modelID string) ([]ModelConnection, error) {
	m, err := s.Model(ctx, p, modelID)
	if err != nil {
		return nil, err
	}
	all, err := modelConnections(ctx, s.Pool, m)
	if err != nil {
		return nil, err
	}
	visible := []ModelConnection{}
	for _, c := range all {
		if p.Allows("deployments:read", c.Project, c.Environment, c.ApplicationName) {
			visible = append(visible, c)
		}
	}
	return visible, nil
}

func modelConnections(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, m models.Model) ([]ModelConnection, error) {
	items := []ModelConnection{}
	if m.Desired != desiredRunning {
		return items, nil // Its name may only be in use by history.
	}
	rows, err := q.Query(ctx, `SELECT a.id,a.name,a.project,a.environment,svc.key,array_agg(DISTINCT b.key ORDER BY b.key) FROM (`+fmt.Sprintf(modelVersions, "a.project=$1")+`) v JOIN applications a ON a.id=v.application_id
 CROSS JOIN LATERAL jsonb_each(v.definition->'services') svc CROSS JOIN LATERAL jsonb_each(svc.value->'bindings') b
 WHERE b.value->>'model_gateway' IN ('url','key') AND EXISTS(SELECT 1 FROM jsonb_each(svc.value->'bindings') k WHERE k.value->>'model_gateway'='key' AND k.value->'models' ? $2)
 GROUP BY a.id,a.name,a.project,a.environment,svc.key ORDER BY a.environment,a.name,svc.key LIMIT 1000`, m.Project, m.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c ModelConnection
		if err = rows.Scan(&c.ApplicationID, &c.ApplicationName, &c.Project, &c.Environment, &c.Service, &c.Variables); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

func modelUnreferenced(ctx context.Context, tx pgx.Tx, p Principal, m models.Model) error {
	all, err := modelConnections(ctx, tx, m)
	if err != nil || len(all) == 0 {
		return err
	}
	names, seen, hidden := []string{}, map[string]bool{}, 0
	for _, c := range all {
		if seen[c.ApplicationID] {
			continue
		}
		seen[c.ApplicationID] = true
		if len(names) < 10 && p.Allows("deployments:read", c.Project, c.Environment, c.ApplicationName) {
			names = append(names, c.Environment+"/"+c.ApplicationName)
		} else {
			hidden++
		}
	}
	list := strings.Join(names, ", ")
	if hidden > 0 && list != "" {
		list += fmt.Sprintf(" and %d more", hidden)
	} else if hidden > 0 {
		list = fmt.Sprintf("applications you cannot see (%d)", hidden)
	}
	return fmt.Errorf("%w: disconnect this model and wait for the deployment to succeed first; still connected: %s", ErrConflict, list)
}

const modelGatewayCols = "COALESCE(application_id,''),public,status,message,config_digest,observed_at"

func scanModelGateway(row scanner) (models.Gateway, error) {
	var g models.Gateway
	err := row.Scan(&g.ApplicationID, &g.Public, &g.Status, &g.Message, &g.ConfigDigest, &g.ObservedAt)
	return g, err
}

// ModelGateway returns status "absent" before the first model.
func (s *Store) ModelGateway(ctx context.Context) (models.Gateway, error) {
	return readModelGateway(ctx, s.Pool)
}

func readModelGateway(ctx context.Context, q settingsQuerier) (models.Gateway, error) {
	g, err := scanModelGateway(q.QueryRow(ctx, "SELECT "+modelGatewayCols+" FROM model_gateway WHERE application_id IS NOT NULL"))
	if errors.Is(err, pgx.ErrNoRows) {
		return models.Gateway{Status: "absent"}, nil
	}
	return g, err
}

func gatewayIsPublic(app spec.Application) bool {
	for _, svc := range app.Services {
		if svc.Public {
			return true
		}
	}
	return len(app.Domains) > 0
}

func validGatewaySpec(app spec.Application) bool {
	_, ok := app.Services[models.GatewayService]
	return ok && app.Name == models.GatewayApplication
}

// ensureModelGateway creates the installation's one gateway with its first model.
func (s *Store) ensureModelGateway(ctx context.Context, tx pgx.Tx, p Principal, next *spec.Application, idem string) error {
	g, err := readModelGateway(ctx, tx)
	if err != nil || g.ApplicationID != "" {
		return err
	}
	if err = lockModelGateway(ctx, tx); err != nil {
		return err
	}
	// Another first deployment may have created it while this one waited.
	if g, err = readModelGateway(ctx, tx); err != nil || g.ApplicationID != "" {
		return err
	}
	if !p.IsAdmin() {
		return fmt.Errorf("%w: an administrator must deploy the first model, because it creates the model gateway for the whole installation", ErrForbidden)
	}
	if next == nil {
		return fmt.Errorf("%w: this installation has no model gateway; plan the model again to include it", ErrConflict)
	}
	if !validGatewaySpec(*next) || gatewayIsPublic(*next) {
		return fmt.Errorf("%w: the first gateway revision must be the private model gateway application", ErrInput)
	}
	if err = createGatewayScope(ctx, tx, p); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(idem))
	d, err := s.acceptModelApplication(ctx, tx, p, models.GatewayProject, models.GatewayEnvironment, *next, 0, "model-gateway-"+hex.EncodeToString(sum[:]))
	if err != nil {
		return fmt.Errorf("create the model gateway: %w", err)
	}
	grant, err := s.newGatewayGrant(ctx, tx, p)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO model_gateway(application_id,grant_id) VALUES($1,$2)", d.ApplicationID, grant); err != nil {
		return err
	}
	return auditModel(ctx, tx, p, "model-gateway.create", d.ApplicationID, map[string]any{"revision": d.Revision, "public": false})
}

func createGatewayScope(ctx context.Context, tx pgx.Tx, p Principal) error {
	var retired bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM retired_resource_names WHERE kind='project' AND name=$1 OR kind='environment' AND project=$1 AND name=$2)`, models.GatewayProject, models.GatewayEnvironment).Scan(&retired); err != nil {
		return err
	}
	if retired {
		return fmt.Errorf("%w: the project %s or its %s environment was deleted earlier, and deleted names cannot be used again, so the model gateway cannot be created", ErrConflict, models.GatewayProject, models.GatewayEnvironment)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO projects(name,display_name,description) VALUES($1,'Model gateway','Serves every model in this installation. Managed by Models.') ON CONFLICT DO NOTHING", models.GatewayProject); err != nil {
		return err
	}
	created, err := tx.Exec(ctx, "INSERT INTO environments(project,name) VALUES($1,$2) ON CONFLICT DO NOTHING", models.GatewayProject, models.GatewayEnvironment)
	if err != nil || created.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource) VALUES($1,$2,'environment.create',$3)", p.ID, p.KeyID, models.GatewayProject+"/"+models.GatewayEnvironment)
	return err
}

func (s *Store) newGatewayGrant(ctx context.Context, tx pgx.Tx, p Principal) (string, error) {
	grant, err := s.NewSourceGrant(ctx, tx, p, models.GatewayProject, models.GatewayEnvironment, models.GatewayApplication)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, "UPDATE api_keys SET name='Model gateway deployment grant' WHERE id=$1", grant)
	return grant, err
}

// gatewayPrincipal renews the gateway's grant while it is in use. The grant
// cannot authenticate to the API and reaches only the gateway application; the
// permission of the administrator behind it is checked every time.
func (s *Store) gatewayPrincipal(ctx context.Context) (Principal, error) {
	var grant string
	err := s.Pool.QueryRow(ctx, "SELECT COALESCE(grant_id,'') FROM model_gateway WHERE application_id IS NOT NULL").Scan(&grant)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, fmt.Errorf("%w: this installation has no model gateway", ErrConflict)
	}
	if err != nil {
		return Principal{}, err
	}
	if _, err = s.Pool.Exec(ctx, "UPDATE api_keys SET expires_at=now()+interval '90 days' WHERE id=$1 AND kind='integration' AND revoked_at IS NULL AND expires_at<now()+interval '60 days'", grant); err != nil {
		return Principal{}, err
	}
	p, err := s.KeyPrincipal(ctx, grant)
	if err == nil && !p.Allows("deployments:write", models.GatewayProject, models.GatewayEnvironment, models.GatewayApplication) {
		err = ErrForbidden
	}
	if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) {
		return Principal{}, fmt.Errorf("%w: the administrator who set up the model gateway can no longer deploy it; another administrator must save the gateway settings", err)
	}
	return p, err
}

// ModelGatewayInputs returns published models and the keys that may reach them.
// A key keeps an empty list when none of its models is published.
func (s *Store) ModelGatewayInputs(ctx context.Context) ([]models.Model, []models.GatewayKey, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, "SELECT "+modelCols+" FROM models WHERE published AND desired='running' AND deleted_at IS NULL ORDER BY name")
	if err != nil {
		return nil, nil, err
	}
	published, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (models.Model, error) { return scanModel(row) })
	if err != nil {
		return nil, nil, err
	}
	keys, err := gatewayKeys(ctx, tx, "true", "m.published AND m.desired='running'")
	return published, keys, err
}

// AcceptModelGateway saves an administrator's reviewed gateway change.
func (s *Store) AcceptModelGateway(ctx context.Context, p Principal, public bool, next spec.Application, expected int64, idem string) (models.Gateway, error) {
	if !p.IsAdmin() {
		return models.Gateway{}, ErrForbidden
	}
	if !validGatewaySpec(next) || gatewayIsPublic(next) != public {
		return models.Gateway{}, fmt.Errorf("%w: the gateway application does not match the requested public setting", ErrInput)
	}
	ctx = asModels(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return models.Gateway{}, err
	}
	defer tx.Rollback(ctx)
	if err = lockModelGateway(ctx, tx); err != nil {
		return models.Gateway{}, err
	}
	g, err := readModelGateway(ctx, tx)
	if err != nil {
		return models.Gateway{}, err
	}
	if g.ApplicationID == "" {
		return models.Gateway{}, fmt.Errorf("%w: deploy a model first; it creates the model gateway", ErrConflict)
	}
	applicationID, accepted, err := acceptedWithKey(ctx, tx, p, idem)
	if err != nil {
		return models.Gateway{}, err
	}
	if applicationID != "" {
		if applicationID != g.ApplicationID || gatewayIsPublic(accepted) != public {
			return models.Gateway{}, fmt.Errorf("%w: idempotency key reused with different input", ErrConflict)
		}
		return g, nil
	}
	d, err := s.acceptModelApplication(ctx, tx, p, models.GatewayProject, models.GatewayEnvironment, next, expected, idem)
	if err != nil {
		return models.Gateway{}, err
	}
	// Later revisions act for the administrator who reviewed the gateway last.
	// The previous grant is left to expire: it may still own a pending revision.
	grant, err := s.newGatewayGrant(ctx, tx, p)
	if err != nil {
		return models.Gateway{}, err
	}
	g, err = scanModelGateway(tx.QueryRow(ctx, "UPDATE model_gateway SET public=$1,grant_id=$2,status='deploying',message='',updated_at=now() WHERE id RETURNING "+modelGatewayCols, public, grant))
	if err != nil {
		return models.Gateway{}, err
	}
	if err = auditModel(ctx, tx, p, "model-gateway.update", d.ApplicationID, map[string]any{"revision": d.Revision, "public": public}); err != nil {
		return models.Gateway{}, err
	}
	return g, tx.Commit(ctx)
}

// AcceptModelGatewayRevision submits a rendered configuration with the
// gateway's own scoped grant.
func (s *Store) AcceptModelGatewayRevision(ctx context.Context, next spec.Application, expected int64, idem string) (Deployment, error) {
	if !validGatewaySpec(next) {
		return Deployment{}, fmt.Errorf("%w: this is not the model gateway application", ErrInput)
	}
	p, err := s.gatewayPrincipal(ctx)
	if err != nil {
		return Deployment{}, err
	}
	ctx = asModels(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Deployment{}, err
	}
	defer tx.Rollback(ctx)
	if err = lockModelGateway(ctx, tx); err != nil {
		return Deployment{}, err
	}
	g, err := readModelGateway(ctx, tx)
	if err != nil {
		return Deployment{}, err
	}
	if g.Public != gatewayIsPublic(next) {
		return Deployment{}, fmt.Errorf("%w: the gateway's public setting changed; render the configuration again", ErrConflict)
	}
	// The image that already runs needs no registry, so an outage there cannot
	// delay a deleted key.
	seed, err := resolvedGateway(ctx, tx, g.ApplicationID, next)
	if err != nil {
		return Deployment{}, err
	}
	d, err := s.acceptTx(ctx, tx, p, models.GatewayProject, models.GatewayEnvironment, next, expected, idem, nil, nil, nil, nil, nil, nil, false, seed...)
	if err != nil {
		return Deployment{}, err
	}
	return d, tx.Commit(ctx)
}

// resolvedGateway is next with the image the last successful revision resolved
// to, or nothing when next uses another image.
func resolvedGateway(ctx context.Context, tx pgx.Tx, applicationID string, next spec.Application) ([]spec.Application, error) {
	var requested, resolved spec.Application
	err := tx.QueryRow(ctx, "SELECT spec,resolved_spec FROM deployments WHERE application_id=$1 AND status='succeeded' AND resolved_spec IS NOT NULL ORDER BY revision DESC LIMIT 1", applicationID).Scan(&requested, &resolved)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	service, image := next.Services[models.GatewayService], resolved.Services[models.GatewayService].Image
	if err != nil || len(next.Services) != 1 || requested.Services[models.GatewayService].Image != service.Image || !strings.Contains(image, "@sha256:") {
		return nil, err
	}
	service.Image = image
	next.Services = map[string]spec.Service{models.GatewayService: service}
	return []spec.Application{next}, nil
}

// RecordModelGateway saves an observation. configDigest is what serves traffic.
func (s *Store) RecordModelGateway(ctx context.Context, status, message, configDigest string) error {
	if status != "deploying" && status != "ready" && status != "error" || configDigest != "" && !modelDigest.MatchString(configDigest) {
		return ErrInput
	}
	result, err := s.Pool.Exec(ctx, "UPDATE model_gateway SET status=$1,message=$2,config_digest=$3,observed_at=now(),updated_at=now() WHERE application_id IS NOT NULL", status, clipText(message), configDigest)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("%w: this installation has no model gateway", ErrConflict)
	}
	return nil
}
