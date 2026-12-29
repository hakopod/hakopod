package store

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	StatusPagesPerEnvironment = 10
	statusPageChecks          = 20
)

var statusPageSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// Visitors trust the dashboard's own address, so nobody may use it for a page
// that looks official.
var reservedStatusPageSlugs = map[string]bool{"hakopod": true, "status": true, "login": true, "admin": true, "api": true, "support": true, "security": true, "billing": true, "account": true, "help": true, "settings": true}

type StatusPageCheck struct {
	CheckID string `json:"check_id"`
	Label   string `json:"label"`
}

type StatusPageInput struct {
	Slug      string            `json:"slug"`
	Title     string            `json:"title"`
	Message   string            `json:"message"`
	Published bool              `json:"published"`
	Checks    []StatusPageCheck `json:"checks"`
}

type StatusPage struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	StatusPageInput
	// The API fills in where the page is and who can reach it.
	URL               string    `json:"url"`
	NetworkRestricted bool      `json:"network_restricted"`
	Revision          int64     `json:"revision"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
	CanManage         bool      `json:"can_manage"`
}

func (in StatusPageInput) validate() (StatusPageInput, error) {
	in.Title, in.Message = strings.TrimSpace(in.Title), strings.TrimSpace(in.Message)
	switch {
	case !statusPageSlug.MatchString(in.Slug):
		return in, fmt.Errorf("%w: use an address of 3 to 63 lowercase letters, digits and hyphens, without a hyphen at either end", ErrInput)
	case reservedStatusPageSlugs[in.Slug]:
		return in, fmt.Errorf("%w: the address %s is reserved for Hakopod; choose a different one", ErrInput, in.Slug)
	case !validLabel(in.Title, 80):
		return in, fmt.Errorf("%w: use a title of 1 to 80 characters on one line", ErrInput)
	case !utf8.ValidString(in.Message) || strings.ContainsRune(in.Message, 0) || utf8.RuneCountInString(in.Message) > 1000:
		return in, fmt.Errorf("%w: use a message of at most 1000 characters", ErrInput)
	case len(in.Checks) > statusPageChecks:
		return in, fmt.Errorf("%w: a status page shows at most %d checks", ErrInput, statusPageChecks)
	}
	checks, seen := make([]StatusPageCheck, len(in.Checks)), map[string]bool{}
	for i, check := range in.Checks {
		check.Label = strings.TrimSpace(check.Label)
		if !validLabel(check.Label, 80) {
			return in, fmt.Errorf("%w: give every check a label of 1 to 80 characters on one line", ErrInput)
		}
		if check.CheckID == "" || seen[check.CheckID] {
			return in, fmt.Errorf("%w: choose each check once", ErrInput)
		}
		seen[check.CheckID], checks[i] = true, check
	}
	in.Checks = checks
	return in, nil
}

const statusPageView = `SELECT p.id,p.project,p.environment,p.slug,p.title,p.message,p.published,p.revision,p.created_at,p.updated_at,
 COALESCE((SELECT jsonb_agg(jsonb_build_object('check_id',c.check_id,'label',c.label) ORDER BY c.position) FROM status_page_checks c WHERE c.page_id=p.id),'[]'::jsonb)
 FROM status_pages p WHERE `

func scanStatusPage(r scanner) (StatusPage, error) {
	var v StatusPage
	err := r.Scan(&v.ID, &v.Project, &v.Environment, &v.Slug, &v.Title, &v.Message, &v.Published, &v.Revision, &v.CreatedAt, &v.UpdatedAt, &v.Checks)
	return v, err
}

func (s *Store) StatusPages(ctx context.Context, p Principal, project, environment string) ([]StatusPage, error) {
	if !p.Allows("deployments:read", project, environment, "") {
		return nil, ErrForbidden
	}
	rows, err := s.Pool.Query(ctx, statusPageView+"p.project=$1 AND p.environment=$2 ORDER BY lower(p.title),p.id LIMIT $3", project, environment, StatusPagesPerEnvironment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StatusPage{}
	for rows.Next() {
		v, err := scanStatusPage(rows)
		if err != nil {
			return nil, err
		}
		v.CanManage = p.Allows("deployments:write", project, environment, "")
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) StatusPage(ctx context.Context, p Principal, id string) (StatusPage, error) {
	v, err := scanStatusPage(s.Pool.QueryRow(ctx, statusPageView+"p.id=$1", id))
	if err == nil {
		err = scopedAccess(p, v.Project, v.Environment, false)
	}
	if err != nil {
		return StatusPage{}, err
	}
	v.CanManage = p.Allows("deployments:write", v.Project, v.Environment, "")
	return v, nil
}

func putStatusPageChecks(ctx context.Context, tx pgx.Tx, v StatusPage) error {
	ids, labels := make([]string, len(v.Checks)), make([]string, len(v.Checks))
	for i, check := range v.Checks {
		ids[i], labels[i] = check.CheckID, check.Label
	}
	if _, err := tx.Exec(ctx, "DELETE FROM status_page_checks WHERE page_id=$1", v.ID); err != nil {
		return err
	}
	// Another scope's check fails like a missing one.
	result, err := tx.Exec(ctx, `INSERT INTO status_page_checks(page_id,check_id,label,position)
		SELECT $1,c.id,i.label,i.position FROM unnest($2::text[],$3::text[]) WITH ORDINALITY i(id,label,position)
		JOIN site_checks c ON c.id=i.id AND c.project=$4 AND c.environment=$5`, v.ID, ids, labels, v.Project, v.Environment)
	if err == nil && result.RowsAffected() != int64(len(ids)) {
		return fmt.Errorf("%w: choose checks that exist in this project and environment", ErrInput)
	}
	return err
}

func auditStatusPage(ctx context.Context, tx pgx.Tx, p Principal, v StatusPage, action string) error {
	_, err := tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,$3,$4,$5)", p.ID, p.KeyID, action, v.ID,
		JSON(map[string]any{"project": v.Project, "environment": v.Environment, "slug": v.Slug, "published": v.Published, "checks": len(v.Checks)}))
	return err
}

func statusPageWriteError(err error) error {
	if uniqueViolation(err) {
		return fmt.Errorf("%w: another status page already uses this address; choose a different one", ErrConflict)
	}
	return err
}

func (s *Store) CreateStatusPage(ctx context.Context, p Principal, project, environment string, in StatusPageInput) (StatusPage, error) {
	if !p.Allows("deployments:write", project, environment, "") {
		return StatusPage{}, ErrForbidden
	}
	in, err := in.validate()
	if err != nil {
		return StatusPage{}, err
	}
	v := StatusPage{ID: NewID(), Project: project, Environment: environment, StatusPageInput: in}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return StatusPage{}, err
	}
	defer tx.Rollback(ctx)
	if err = lockScopeForLimit(ctx, tx, "status-pages", project, environment); err != nil {
		return StatusPage{}, err
	}
	var count int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM status_pages WHERE project=$1 AND environment=$2", project, environment).Scan(&count); err != nil {
		return StatusPage{}, err
	}
	if count >= StatusPagesPerEnvironment {
		return StatusPage{}, fmt.Errorf("%w: this environment already has %d status pages, its limit", ErrConflict, StatusPagesPerEnvironment)
	}
	if _, err = tx.Exec(ctx, "INSERT INTO status_pages(id,project,environment,slug,title,message,published,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8)", v.ID, project, environment, v.Slug, v.Title, v.Message, v.Published, p.ID); err != nil {
		return StatusPage{}, statusPageWriteError(err)
	}
	if err = putStatusPageChecks(ctx, tx, v); err != nil {
		return StatusPage{}, err
	}
	if err = auditStatusPage(ctx, tx, p, v, "status_page.create"); err != nil {
		return StatusPage{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return StatusPage{}, err
	}
	return s.StatusPage(ctx, p, v.ID)
}

// lockStatusPage locks a page the caller may change.
func lockStatusPage(ctx context.Context, tx pgx.Tx, p Principal, id string) (StatusPage, error) {
	v, err := scanStatusPage(tx.QueryRow(ctx, statusPageView+"p.id=$1 FOR UPDATE OF p", id))
	if err == nil {
		err = scopedAccess(p, v.Project, v.Environment, true)
	}
	return v, err
}

func (s *Store) UpdateStatusPage(ctx context.Context, p Principal, id string, in StatusPageInput, expectedRevision int64) (StatusPage, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return StatusPage{}, err
	}
	defer tx.Rollback(ctx)
	v, err := lockStatusPage(ctx, tx, p, id)
	if err != nil {
		return StatusPage{}, err
	}
	if v.Revision != expectedRevision {
		return StatusPage{}, ErrConflict
	}
	if v.StatusPageInput, err = in.validate(); err != nil {
		return StatusPage{}, err
	}
	if _, err = tx.Exec(ctx, "UPDATE status_pages SET slug=$2,title=$3,message=$4,published=$5,revision=revision+1,updated_at=now() WHERE id=$1", id, v.Slug, v.Title, v.Message, v.Published); err != nil {
		return StatusPage{}, statusPageWriteError(err)
	}
	if err = putStatusPageChecks(ctx, tx, v); err != nil {
		return StatusPage{}, err
	}
	if err = auditStatusPage(ctx, tx, p, v, "status_page.update"); err != nil {
		return StatusPage{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return StatusPage{}, err
	}
	return s.StatusPage(ctx, p, id)
}

func (s *Store) DeleteStatusPage(ctx context.Context, p Principal, id string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	v, err := lockStatusPage(ctx, tx, p, id)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "DELETE FROM status_pages WHERE id=$1", id); err != nil {
		return err
	}
	if err = auditStatusPage(ctx, tx, p, v, "status_page.delete"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// The public types name every field a visitor may see. Addresses, errors, IDs
// and check names stay out.
type PublicStatusDay struct {
	Day    string  `json:"day"`
	Uptime float64 `json:"uptime"`
}

type PublicStatusOutage struct {
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

type PublicStatusCheck struct {
	Label     string               `json:"label"`
	Kind      string               `json:"kind"`
	Status    string               `json:"status"`
	Uptime90d *float64             `json:"uptime_90d"`
	Days      []PublicStatusDay    `json:"days"`
	Outages   []PublicStatusOutage `json:"outages"`
}

type PublicStatusPage struct {
	Title       string              `json:"title"`
	Message     string              `json:"message"`
	Status      string              `json:"status"`
	GeneratedAt time.Time           `json:"generated_at"`
	Checks      []PublicStatusCheck `json:"checks"`
}

func publicStatus(checks []PublicStatusCheck) string {
	status := "up"
	if len(checks) == 0 {
		status = "unknown"
	}
	for _, c := range checks {
		if c.Status == "down" {
			return "down"
		}
		if c.Status != "up" {
			status = "unknown"
		}
	}
	return status
}

// PublicStatusPage reads a published page. Any other page is a missing row.
func (s *Store) PublicStatusPage(ctx context.Context, slug string) (PublicStatusPage, error) {
	out := PublicStatusPage{Checks: []PublicStatusCheck{}}
	if !statusPageSlug.MatchString(slug) {
		return out, pgx.ErrNoRows
	}
	// One snapshot, so a page cannot be unpublished halfway through.
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	var id string
	if err = tx.QueryRow(ctx, "SELECT id,title,message,now() FROM status_pages WHERE slug=$1 AND published", slug).Scan(&id, &out.Title, &out.Message, &out.GeneratedAt); err != nil {
		return out, err
	}
	out.GeneratedAt = out.GeneratedAt.UTC()
	rows, err := tx.Query(ctx, "SELECT "+siteCheckCols+",p.label FROM status_page_checks p JOIN site_checks c ON c.id=p.check_id WHERE p.page_id=$1 ORDER BY p.position LIMIT $2", id, statusPageChecks)
	if err != nil {
		return out, err
	}
	ids, index := []string{}, map[string]int{}
	for rows.Next() {
		var c SiteCheck
		item := PublicStatusCheck{Days: []PublicStatusDay{}, Outages: []PublicStatusOutage{}}
		if err = rows.Scan(append(c.targets(), &item.Label)...); err != nil {
			rows.Close()
			return out, err
		}
		item.Kind = c.Kind
		if item.Status = siteCheckStatus(c, out.GeneratedAt); item.Status != "up" && item.Status != "down" {
			item.Status = "unknown"
		}
		ids, index[c.ID] = append(ids, c.ID), len(out.Checks)
		out.Checks = append(out.Checks, item)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	out.Status = publicStatus(out.Checks)
	rows, err = tx.Query(ctx, "SELECT check_id,to_char(day,'YYYY-MM-DD'),good,bad FROM (SELECT d.check_id,d.day,"+siteShareCols+` FROM site_check_days d JOIN site_checks c ON c.id=d.check_id
		WHERE d.check_id=ANY($1) AND d.day>(now() AT TIME ZONE 'UTC')::date-90) days WHERE good+bad>0 ORDER BY check_id,day LIMIT $2`, ids, statusPageChecks*91)
	if err != nil {
		return out, err
	}
	good, bad := make([]int64, len(ids)), make([]int64, len(ids))
	for rows.Next() {
		var check string
		var day PublicStatusDay
		var worked, failed int64
		if err = rows.Scan(&check, &day.Day, &worked, &failed); err != nil {
			rows.Close()
			return out, err
		}
		i := index[check]
		day.Uptime = *siteUptime(worked, failed)
		good[i], bad[i] = good[i]+worked, bad[i]+failed
		out.Checks[i].Days = append(out.Checks[i].Days, day)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	for i := range out.Checks {
		out.Checks[i].Uptime90d = siteUptime(good[i], bad[i])
	}
	rows, err = tx.Query(ctx, `SELECT i.id,o.started_at,o.ended_at FROM unnest($1::text[]) i(id) CROSS JOIN LATERAL (
		SELECT started_at,ended_at FROM site_check_outages WHERE check_id=i.id AND (ended_at IS NULL OR ended_at>now()-interval '90 days') ORDER BY started_at DESC,id DESC LIMIT 10) o ORDER BY i.id,o.started_at DESC`, ids)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var check string
		var o PublicStatusOutage
		if err = rows.Scan(&check, &o.StartedAt, &o.EndedAt); err != nil {
			return out, err
		}
		// Visitors need the moment, not the server's time zone.
		o.StartedAt = o.StartedAt.UTC()
		if o.EndedAt != nil {
			*o.EndedAt = o.EndedAt.UTC()
		}
		i := index[check]
		out.Checks[i].Outages = append(out.Checks[i].Outages, o)
	}
	return out, rows.Err()
}
