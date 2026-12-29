package store

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// SiteChecksPerEnvironment bounds the monitor's work and every list.
	SiteChecksPerEnvironment = 50
	siteCheckRetryInterval   = time.Minute
	// Longer than one look plus storing it. A holder that stalls past this loses
	// the right to store its result.
	siteCheckLease = 30 * time.Second
	// siteLooksPerProject keeps one project with many slow sites from taking
	// every slot of the monitor.
	siteLooksPerProject = 4
	// A longer pause between monitor runs counts as the monitor being off.
	siteCheckMonitorGap = 2 * time.Minute

	siteDownRule        = "site-check-down"
	siteCertificateRule = "site-certificate-expiring"
)

// SiteCheck is one outside look at an address, or one job that calls in.
type SiteCheck struct {
	ID                   string     `json:"id"`
	Project              string     `json:"project"`
	Environment          string     `json:"environment"`
	Kind                 string     `json:"kind"`
	Name                 string     `json:"name"`
	Enabled              bool       `json:"enabled"`
	URL                  string     `json:"url"`
	ExpectedStatus       int        `json:"expected_status"`
	IntervalSeconds      int        `json:"interval_seconds"`
	FailuresToAlarm      int        `json:"failures_to_alarm"`
	PeriodSeconds        int        `json:"period_seconds"`
	GraceSeconds         int        `json:"grace_seconds"`
	Revision             int64      `json:"revision"`
	Status               string     `json:"status"`
	ConsecutiveFailures  int        `json:"consecutive_failures"`
	LastCheckedAt        *time.Time `json:"last_checked_at"`
	LastOKAt             *time.Time `json:"last_ok_at"`
	LastStatusCode       int        `json:"last_status_code"`
	LastLatencyMS        int        `json:"last_latency_ms"`
	LastError            string     `json:"last_error"`
	CertificateExpiresAt *time.Time `json:"certificate_expires_at"`
	NextCheckAt          *time.Time `json:"next_check_at"`
	Uptime30d            *float64   `json:"uptime_30d"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
	CanManage            bool       `json:"can_manage"`
	firstFailureAt       *time.Time
	watchedFrom          *time.Time
}

type SiteCheckDay struct {
	Day              string   `json:"day"`
	Uptime           *float64 `json:"uptime"`
	Successes        int      `json:"successes"`
	Failures         int      `json:"failures"`
	AverageLatencyMS int      `json:"average_latency_ms"`
}

type SiteCheckOutage struct {
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Reason    string     `json:"reason"`
}

type SiteCheckDetail struct {
	Check   SiteCheck         `json:"check"`
	Days    []SiteCheckDay    `json:"days"`
	Outages []SiteCheckOutage `json:"outages"`
}

// SiteCheckInput holds the editable fields. A nil field keeps its current value,
// or its default on create.
type SiteCheckInput struct {
	Name            string  `json:"name"`
	Enabled         *bool   `json:"enabled"`
	URL             *string `json:"url"`
	ExpectedStatus  *int    `json:"expected_status"`
	IntervalSeconds *int    `json:"interval_seconds"`
	FailuresToAlarm *int    `json:"failures_to_alarm"`
	PeriodSeconds   *int    `json:"period_seconds"`
	GraceSeconds    *int    `json:"grace_seconds"`
}

func newSiteCheck(project, environment, kind string) SiteCheck {
	return SiteCheck{Project: project, Environment: environment, Kind: kind, Enabled: true, IntervalSeconds: 60, FailuresToAlarm: 3, PeriodSeconds: 86400, GraceSeconds: 3600}
}

func set[T any](target *T, value *T) {
	if value != nil {
		*target = *value
	}
}

// validLabel accepts a short single-line text that people will read.
func validLabel(s string, limit int) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (in SiteCheckInput) apply(c SiteCheck) (SiteCheck, error) {
	c.Name = strings.TrimSpace(in.Name)
	set(&c.Enabled, in.Enabled)
	set(&c.URL, in.URL)
	set(&c.ExpectedStatus, in.ExpectedStatus)
	set(&c.IntervalSeconds, in.IntervalSeconds)
	set(&c.FailuresToAlarm, in.FailuresToAlarm)
	set(&c.PeriodSeconds, in.PeriodSeconds)
	set(&c.GraceSeconds, in.GraceSeconds)
	def := newSiteCheck("", "", "")
	switch {
	case c.Kind != "http" && c.Kind != "job":
		return c, fmt.Errorf("%w: kind must be http or job", ErrInput)
	case !validLabel(c.Name, 80):
		return c, fmt.Errorf("%w: use a name of 1 to 80 characters on one line", ErrInput)
	case c.Kind == "http" && c.URL == "":
		return c, fmt.Errorf("%w: url is required for a site", ErrInput)
	case c.Kind == "http" && (c.PeriodSeconds != def.PeriodSeconds || c.GraceSeconds != def.GraceSeconds):
		return c, fmt.Errorf("%w: period_seconds and grace_seconds apply only to a job", ErrInput)
	case c.Kind == "job" && (c.URL != "" || c.ExpectedStatus != 0 || c.IntervalSeconds != def.IntervalSeconds || c.FailuresToAlarm != def.FailuresToAlarm):
		return c, fmt.Errorf("%w: url, expected_status, interval_seconds and failures_to_alarm apply only to a site", ErrInput)
	case c.ExpectedStatus != 0 && (c.ExpectedStatus < 100 || c.ExpectedStatus > 599):
		return c, fmt.Errorf("%w: expected_status must be 0 or a status code from 100 to 599", ErrInput)
	case c.IntervalSeconds < 60 || c.IntervalSeconds > 3600:
		return c, fmt.Errorf("%w: interval_seconds must be from 60 to 3600", ErrInput)
	case c.FailuresToAlarm < 1 || c.FailuresToAlarm > 10:
		return c, fmt.Errorf("%w: failures_to_alarm must be from 1 to 10", ErrInput)
	case c.PeriodSeconds < 300 || c.PeriodSeconds > 2678400:
		return c, fmt.Errorf("%w: period_seconds must be from 300 to 2678400", ErrInput)
	case c.GraceSeconds < 60 || c.GraceSeconds > 86400:
		return c, fmt.Errorf("%w: grace_seconds must be from 60 to 86400", ErrInput)
	}
	return c, nil
}

// siteUptime rounds down, so a site with failures never shows 100.
func siteUptime(good, bad int64) *float64 {
	if good+bad == 0 {
		return nil
	}
	v := float64(good*10000/(good+bad)) / 100
	return &v
}

// siteShareCols are the two sides of the uptime in site_check_days d: watched
// seconds for a site, calls for a job.
const siteShareCols = "CASE c.kind WHEN 'http' THEN d.up_seconds ELSE d.successes END good,CASE c.kind WHEN 'http' THEN d.down_seconds ELSE d.failures END bad"

// lookInterval is the pause that follows the last look.
func (c SiteCheck) lookInterval() time.Duration {
	if c.ConsecutiveFailures > 0 {
		return siteCheckRetryInterval
	}
	return time.Duration(c.IntervalSeconds) * time.Second
}

func (c SiteCheck) staleAfter() time.Duration { return 3*c.lookInterval() + time.Minute }

// watchedSeconds is the time not counted yet, which counts as the state the last
// look found. Time beyond two intervals counts as neither, because the monitor
// was off.
func (c SiteCheck) watchedSeconds(now time.Time) (up, down int64) {
	if c.watchedFrom == nil { // A job, or a site without a look since it was created, resumed or moved.
		return 0, 0
	}
	watched := int64(max(0, min(now.Sub(*c.watchedFrom), 2*c.lookInterval())).Round(time.Second).Seconds())
	if c.ConsecutiveFailures > 0 {
		return 0, watched
	}
	return watched, 0
}

// siteCheckStatus is the state people see. The stored state of a site is not
// trusted once the monitor stopped looking at it.
func siteCheckStatus(c SiteCheck, now time.Time) string {
	if !c.Enabled {
		return "paused"
	}
	if c.Kind == "http" && c.Status != "pending" && (c.watchedFrom == nil || now.Sub(*c.watchedFrom) > c.staleAfter()) {
		return "stale"
	}
	return c.Status
}

const siteCheckCols = "c.id,c.project,c.environment,c.kind,c.name,c.enabled,c.url,c.expected_status,c.interval_seconds,c.failures_to_alarm,c.period_seconds,c.grace_seconds,c.revision,c.status,c.consecutive_failures,c.first_failure_at,c.watched_from,c.last_checked_at,c.last_ok_at,c.last_status_code,c.last_latency_ms,c.last_error,c.certificate_expires_at,c.next_check_at,c.created_at,c.updated_at"

func (c *SiteCheck) targets() []any {
	return []any{&c.ID, &c.Project, &c.Environment, &c.Kind, &c.Name, &c.Enabled, &c.URL, &c.ExpectedStatus, &c.IntervalSeconds, &c.FailuresToAlarm, &c.PeriodSeconds, &c.GraceSeconds, &c.Revision, &c.Status, &c.ConsecutiveFailures, &c.firstFailureAt, &c.watchedFrom, &c.LastCheckedAt, &c.LastOKAt, &c.LastStatusCode, &c.LastLatencyMS, &c.LastError, &c.CertificateExpiresAt, &c.NextCheckAt, &c.CreatedAt, &c.UpdatedAt}
}

const siteCheckView = "SELECT " + siteCheckCols + `,COALESCE(u.good,0)::bigint,COALESCE(u.bad,0)::bigint,clock_timestamp() FROM site_checks c
 LEFT JOIN LATERAL (SELECT sum(good) good,sum(bad) bad FROM (SELECT ` + siteShareCols + ` FROM site_check_days d WHERE d.check_id=c.id AND d.day>(now() AT TIME ZONE 'UTC')::date-30) days) u ON true WHERE `

func scanSiteCheckView(r scanner, p Principal) (SiteCheck, error) {
	var c SiteCheck
	var good, bad int64
	var now time.Time
	if err := r.Scan(append(c.targets(), &good, &bad, &now)...); err != nil {
		return c, err
	}
	c.Status = siteCheckStatus(c, now)
	c.Uptime30d = siteUptime(good, bad)
	c.CanManage = p.Allows("deployments:write", c.Project, c.Environment, "")
	return c, nil
}

func (s *Store) SiteChecks(ctx context.Context, p Principal, project, environment string) ([]SiteCheck, error) {
	if !p.Allows("deployments:read", project, environment, "") {
		return nil, ErrForbidden
	}
	rows, err := s.Pool.Query(ctx, siteCheckView+"c.project=$1 AND c.environment=$2 ORDER BY lower(c.name),c.id LIMIT $3", project, environment, SiteChecksPerEnvironment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SiteCheck{}
	for rows.Next() {
		c, err := scanSiteCheckView(rows, p)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// scopedAccess hides a resource of another scope as missing, and refuses a
// write only to someone who may already see it.
func scopedAccess(p Principal, project, environment string, write bool) error {
	if !p.Allows("deployments:read", project, environment, "") {
		return pgx.ErrNoRows
	}
	if write && !p.Allows("deployments:write", project, environment, "") {
		return ErrForbidden
	}
	return nil
}

func (s *Store) SiteCheck(ctx context.Context, p Principal, id string, write bool) (SiteCheck, error) {
	c, err := scanSiteCheckView(s.Pool.QueryRow(ctx, siteCheckView+"c.id=$1", id), p)
	if err == nil {
		err = scopedAccess(p, c.Project, c.Environment, write)
	}
	if err != nil {
		return SiteCheck{}, err
	}
	return c, nil
}

func (s *Store) SiteCheckDetail(ctx context.Context, p Principal, id string) (SiteCheckDetail, error) {
	out := SiteCheckDetail{Days: []SiteCheckDay{}, Outages: []SiteCheckOutage{}}
	var err error
	if out.Check, err = s.SiteCheck(ctx, p, id, false); err != nil {
		return out, err
	}
	rows, err := s.Pool.Query(ctx, "SELECT to_char(d.day,'YYYY-MM-DD'),"+siteShareCols+`,d.successes,d.failures,CASE WHEN d.successes>0 THEN (d.latency_total_ms/d.successes)::integer ELSE 0 END
		FROM site_check_days d JOIN site_checks c ON c.id=d.check_id WHERE d.check_id=$1 AND d.day>(now() AT TIME ZONE 'UTC')::date-90 ORDER BY d.day LIMIT 91`, id)
	if err != nil {
		return out, err
	}
	if out.Days, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SiteCheckDay, error) {
		var d SiteCheckDay
		var good, bad int64
		err := r.Scan(&d.Day, &good, &bad, &d.Successes, &d.Failures, &d.AverageLatencyMS)
		d.Uptime = siteUptime(good, bad)
		return d, err
	}); err != nil {
		return out, err
	}
	rows, err = s.Pool.Query(ctx, "SELECT started_at,ended_at,reason FROM site_check_outages WHERE check_id=$1 ORDER BY started_at DESC,id DESC LIMIT 50", id)
	if err != nil {
		return out, err
	}
	out.Outages, err = pgx.CollectRows(rows, pgx.RowToStructByPos[SiteCheckOutage])
	return out, err
}

// lockScopeForLimit serializes creates of one kind in one environment, so
// concurrent requests cannot pass a count together. A missing scope is no row.
func lockScopeForLimit(ctx context.Context, tx pgx.Tx, kind, project, environment string) error {
	var found int
	if err := tx.QueryRow(ctx, "SELECT 1 FROM environments WHERE project=$1 AND name=$2 FOR KEY SHARE", project, environment).Scan(&found); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,117))", kind+":"+project+"/"+environment)
	return err
}

func uniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// checkInKey is the installation's key for check-in addresses, kept in memory.
type checkInKey struct {
	mu     sync.Mutex
	key    []byte
	readAt time.Time
}

func checkInTokenValid(key []byte, token string) bool {
	return len(key) > 0 && len(token) == 64 && hmac.Equal([]byte(token[32:]), []byte(checkInSignature(key, token[:32])))
}

func checkInSignature(key []byte, random string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(random))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func (s *Store) readCheckInKey(ctx context.Context) ([]byte, error) {
	var key []byte
	if err := s.Pool.QueryRow(ctx, "SELECT check_in_key FROM site_check_monitor").Scan(&key); err != nil {
		return nil, err
	}
	s.checkInKey.mu.Lock()
	defer s.checkInKey.mu.Unlock()
	s.checkInKey.key, s.checkInKey.readAt = key, time.Now()
	return key, nil
}

// newCheckInToken returns 128 random bits with their signature, and the hash
// that is stored.
func (s *Store) newCheckInToken(ctx context.Context) (string, string, error) {
	key, err := s.readCheckInKey(ctx)
	if err != nil {
		return "", "", err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	random := hex.EncodeToString(b)
	token := random + checkInSignature(key, random)
	return token, checkInTokenHash(token), nil
}

// CheckInTokenID names a check-in address that this installation made. For any
// other it returns no row without asking the database, so a flood of made-up
// addresses cannot slow down real calls. The address may have been replaced.
func (s *Store) CheckInTokenID(ctx context.Context, token string) (string, error) {
	k := &s.checkInKey
	k.mu.Lock()
	valid, known := checkInTokenValid(k.key, token), len(k.key) > 0
	// A restored database brings another key, so look again now and then.
	reload := !valid && time.Since(k.readAt) > time.Minute
	if reload && known {
		k.readAt = time.Now() // One caller is enough.
	}
	k.mu.Unlock()
	if reload {
		key, err := s.readCheckInKey(ctx)
		if err != nil {
			return "", err
		}
		valid = checkInTokenValid(key, token)
	}
	if !valid {
		return "", pgx.ErrNoRows
	}
	return checkInTokenHash(token), nil
}

func checkInTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// The audit trail names the check, never its address: paths, query strings and
// check-in addresses can carry secrets.
func auditSiteCheck(ctx context.Context, tx pgx.Tx, p Principal, c SiteCheck, action string) error {
	_, err := tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,$3,$4,$5)", p.ID, p.KeyID, action, c.ID,
		JSON(map[string]any{"project": c.Project, "environment": c.Environment, "name": c.Name, "kind": c.Kind, "enabled": c.Enabled}))
	return err
}

// CreateSiteCheck returns the check and, for a job, the secret token of its
// address. Only a hash of the token is kept, so it cannot be shown again.
func (s *Store) CreateSiteCheck(ctx context.Context, p Principal, project, environment, kind string, in SiteCheckInput) (SiteCheck, string, error) {
	if !p.Allows("deployments:write", project, environment, "") {
		return SiteCheck{}, "", ErrForbidden
	}
	c, err := in.apply(newSiteCheck(project, environment, kind))
	if err != nil {
		return SiteCheck{}, "", err
	}
	c.ID = NewID()
	var token string
	var hash *string
	if kind == "job" {
		var h string
		if token, h, err = s.newCheckInToken(ctx); err != nil {
			return SiteCheck{}, "", err
		}
		hash = &h
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return SiteCheck{}, "", err
	}
	defer tx.Rollback(ctx)
	if err = lockScopeForLimit(ctx, tx, "site-checks", project, environment); err != nil {
		return SiteCheck{}, "", err
	}
	var count int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM site_checks WHERE project=$1 AND environment=$2", project, environment).Scan(&count); err != nil {
		return SiteCheck{}, "", err
	}
	if count >= SiteChecksPerEnvironment {
		return SiteCheck{}, "", fmt.Errorf("%w: this environment already has %d site checks, its limit", ErrConflict, SiteChecksPerEnvironment)
	}
	_, err = tx.Exec(ctx, `INSERT INTO site_checks(id,project,environment,name,kind,enabled,url,expected_status,interval_seconds,failures_to_alarm,period_seconds,grace_seconds,token_hash,created_by,next_check_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,CASE WHEN $5='http' AND $6 THEN now() END)`,
		c.ID, project, environment, c.Name, kind, c.Enabled, c.URL, c.ExpectedStatus, c.IntervalSeconds, c.FailuresToAlarm, c.PeriodSeconds, c.GraceSeconds, hash, p.ID)
	if uniqueViolation(err) {
		return SiteCheck{}, "", fmt.Errorf("%w: a check named %s already exists in this environment", ErrConflict, c.Name)
	}
	if err != nil {
		return SiteCheck{}, "", err
	}
	if err = auditSiteCheck(ctx, tx, p, c, "site_check.create"); err != nil {
		return SiteCheck{}, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return SiteCheck{}, "", err
	}
	c, err = s.SiteCheck(ctx, p, c.ID, true)
	return c, token, err
}

// lockSiteCheck locks one check and reads the database clock afterwards. Every
// change of a check's state and alarms happens under this lock and clock, so
// results stay in order across API replicas.
func lockSiteCheck(ctx context.Context, tx pgx.Tx, where string, args ...any) (SiteCheck, time.Time, error) {
	var c SiteCheck
	var now time.Time
	err := tx.QueryRow(ctx, "SELECT "+siteCheckCols+" FROM site_checks c WHERE "+where+" FOR UPDATE", args...).Scan(c.targets()...)
	if err == nil {
		err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now)
	}
	return c, now, err
}

func (s *Store) UpdateSiteCheck(ctx context.Context, p Principal, id string, in SiteCheckInput, expectedRevision int64, emailAvailable bool) (SiteCheck, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return SiteCheck{}, err
	}
	defer tx.Rollback(ctx)
	old, now, err := lockSiteCheck(ctx, tx, "c.id=$1", id)
	if err == nil {
		err = scopedAccess(p, old.Project, old.Environment, true)
	}
	if err != nil {
		return SiteCheck{}, err
	}
	if old.Revision != expectedRevision {
		return SiteCheck{}, ErrConflict
	}
	c, err := in.apply(old)
	if err != nil {
		return SiteCheck{}, err
	}
	if old.watchedFrom != nil && (c.URL != old.URL || c.Enabled != old.Enabled || c.IntervalSeconds != old.IntervalSeconds) {
		// The time so far was watched with the old settings.
		up, down := old.watchedSeconds(now)
		if err = addSiteCheckDay(ctx, tx, id, now, siteCheckDayCounts{up: up, down: down}); err != nil {
			return SiteCheck{}, err
		}
		c.watchedFrom = &now
		if siteCheckStatus(old, now) == "stale" {
			c.watchedFrom = nil // An edit is not a look.
		}
	}
	if c.URL != old.URL {
		// What is known belongs to the old address.
		c.LastCheckedAt, c.LastOKAt, c.CertificateExpiresAt = nil, nil, nil
	}
	if c.URL != old.URL || c.Enabled != old.Enabled {
		c.Status, c.ConsecutiveFailures, c.firstFailureAt, c.watchedFrom = "pending", 0, nil, nil
		c.LastError, c.LastStatusCode, c.LastLatencyMS, c.NextCheckAt = "", 0, 0, nil
		if _, err = tx.Exec(ctx, "UPDATE site_check_outages SET ended_at=GREATEST($2,started_at) WHERE check_id=$1 AND ended_at IS NULL", id, now); err != nil {
			return SiteCheck{}, err
		}
		why := c.Name + " was paused"
		if c.URL != old.URL {
			why = "The address of " + c.Name + " changed"
		} else if c.Enabled {
			why = c.Name + " was resumed"
		}
		if err = resolveSiteCheckAlarms(ctx, tx, id, why+"; this alarm no longer applies.", now, emailAvailable); err != nil {
			return SiteCheck{}, err
		}
	}
	if c.Kind == "http" && c.Enabled {
		c.NextCheckAt = &now // Show the effect of an edit at the next look.
	} else if c.Enabled && !old.Enabled && c.LastCheckedAt != nil {
		// A job that called before is expected again, from now on.
		next := now.Add(time.Duration(c.PeriodSeconds+c.GraceSeconds) * time.Second)
		c.NextCheckAt = &next
	} else if c.NextCheckAt != nil && (c.PeriodSeconds != old.PeriodSeconds || c.GraceSeconds != old.GraceSeconds) {
		// Keep the time already waited, but never call a job late at once.
		next := c.NextCheckAt.Add(time.Duration(c.PeriodSeconds+c.GraceSeconds-old.PeriodSeconds-old.GraceSeconds) * time.Second)
		if soonest := now.Add(time.Duration(c.GraceSeconds) * time.Second); next.Before(soonest) {
			next = soonest
		}
		c.NextCheckAt = &next
	}
	_, err = tx.Exec(ctx, `UPDATE site_checks SET name=$2,enabled=$3,url=$4,expected_status=$5,interval_seconds=$6,failures_to_alarm=$7,period_seconds=$8,grace_seconds=$9,
		status=$10,consecutive_failures=$11,first_failure_at=$12,last_error=$13,last_status_code=$14,last_latency_ms=$15,last_checked_at=$16,last_ok_at=$17,certificate_expires_at=$18,next_check_at=$19,
		revision=revision+1,updated_at=$20,watched_from=$21,lease='',lease_until=NULL WHERE id=$1`,
		id, c.Name, c.Enabled, c.URL, c.ExpectedStatus, c.IntervalSeconds, c.FailuresToAlarm, c.PeriodSeconds, c.GraceSeconds,
		c.Status, c.ConsecutiveFailures, c.firstFailureAt, c.LastError, c.LastStatusCode, c.LastLatencyMS, c.LastCheckedAt, c.LastOKAt, c.CertificateExpiresAt, c.NextCheckAt, now, c.watchedFrom)
	if uniqueViolation(err) {
		return SiteCheck{}, fmt.Errorf("%w: a check named %s already exists in this environment", ErrConflict, c.Name)
	}
	if err != nil {
		return SiteCheck{}, err
	}
	if err = auditSiteCheck(ctx, tx, p, c, "site_check.update"); err != nil {
		return SiteCheck{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return SiteCheck{}, err
	}
	return s.SiteCheck(ctx, p, id, true)
}

func (s *Store) DeleteSiteCheck(ctx context.Context, p Principal, id string, emailAvailable bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	c, now, err := lockSiteCheck(ctx, tx, "c.id=$1", id)
	if err == nil {
		err = scopedAccess(p, c.Project, c.Environment, true)
	}
	if err != nil {
		return err
	}
	if err = resolveSiteCheckAlarms(ctx, tx, id, "The check "+c.Name+" was removed; this alarm no longer applies.", now, emailAvailable); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "DELETE FROM site_checks WHERE id=$1", id); err != nil {
		return err
	}
	if err = auditSiteCheck(ctx, tx, p, c, "site_check.delete"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RotateSiteCheckToken replaces a job's secret address. The old one stops at once.
func (s *Store) RotateSiteCheckToken(ctx context.Context, p Principal, id string) (SiteCheck, string, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return SiteCheck{}, "", err
	}
	defer tx.Rollback(ctx)
	c, now, err := lockSiteCheck(ctx, tx, "c.id=$1", id)
	if err == nil {
		err = scopedAccess(p, c.Project, c.Environment, true)
	}
	if err != nil {
		return SiteCheck{}, "", err
	}
	if c.Kind != "job" {
		return SiteCheck{}, "", fmt.Errorf("%w: only a job has a check-in address", ErrInput)
	}
	token, hash, err := s.newCheckInToken(ctx)
	if err != nil {
		return SiteCheck{}, "", err
	}
	if _, err = tx.Exec(ctx, "UPDATE site_checks SET token_hash=$2,revision=revision+1,updated_at=$3 WHERE id=$1", id, hash, now); err != nil {
		return SiteCheck{}, "", err
	}
	if err = auditSiteCheck(ctx, tx, p, c, "site_check.rotate_address"); err != nil {
		return SiteCheck{}, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return SiteCheck{}, "", err
	}
	c, err = s.SiteCheck(ctx, p, id, true)
	return c, token, err
}

// SiteCheckLook is what one look at an address found. Error is plain text for
// people and never contains the address.
type SiteCheckLook struct {
	OK         bool
	StatusCode int
	LatencyMS  int
	Error      string
	// Both are set only for a certificate that was verified.
	CertificateExpiresAt *time.Time
	CertificateLifetime  time.Duration
}

// siteCheckResult is a look, a call from a job, or a missing call.
type siteCheckResult struct {
	SiteCheckLook
	missed bool
	at     time.Time // when it happened, for the start of an outage
}

// siteCheckAfter is the next state after one result. It reports whether the
// result starts or ends an outage.
func siteCheckAfter(c SiteCheck, r siteCheckResult, now time.Time) (next SiteCheck, opened, closed bool) {
	threshold := 1
	if c.Kind == "http" {
		threshold = c.FailuresToAlarm
		if c.Status != "down" && c.LastCheckedAt != nil && now.Sub(*c.LastCheckedAt) > c.staleAfter() {
			// Failures from before the monitor was off are not in a row with this one.
			c.ConsecutiveFailures, c.firstFailureAt = 0, nil
		}
	}
	if c.LastError = r.Error; c.Kind == "http" {
		c.watchedFrom = &now
	}
	if !r.missed {
		c.LastCheckedAt, c.LastStatusCode, c.LastLatencyMS = &now, r.StatusCode, r.LatencyMS
	}
	if r.CertificateExpiresAt != nil {
		c.CertificateExpiresAt = r.CertificateExpiresAt
	}
	if r.OK {
		closed = c.Status == "down"
		c.Status, c.ConsecutiveFailures, c.firstFailureAt, c.LastOKAt = "up", 0, nil, &now
		return c, false, closed
	}
	c.ConsecutiveFailures++
	if c.firstFailureAt == nil {
		at := r.at
		c.firstFailureAt = &at
	}
	if c.Status != "down" && c.ConsecutiveFailures >= threshold {
		c.Status, opened = "down", true
	}
	return c, opened, false
}

// nextSiteCheck is when a site is looked at again, or when a missing call counts.
func nextSiteCheck(c SiteCheck, r siteCheckResult, now time.Time) time.Time {
	period, grace := time.Duration(c.PeriodSeconds)*time.Second, time.Duration(c.GraceSeconds)*time.Second
	switch {
	case c.Kind == "job" && r.missed:
		if next := r.at.Add(period); next.After(now) {
			return next
		}
		return now.Add(period)
	case c.Kind == "job":
		return now.Add(period + grace)
	case c.ConsecutiveFailures > 0:
		return now.Add(c.lookInterval())
	}
	// Spread sites that started together.
	interval := c.lookInterval()
	return now.Add(interval + mathrand.N(interval/20))
}

type siteCheckDayCounts struct {
	successes, failures, latency int
	up, down                     int64
}

func addSiteCheckDay(ctx context.Context, tx pgx.Tx, id string, now time.Time, n siteCheckDayCounts) error {
	_, err := tx.Exec(ctx, `INSERT INTO site_check_days(check_id,day,successes,failures,latency_total_ms,up_seconds,down_seconds) VALUES($1,($2::timestamptz AT TIME ZONE 'UTC')::date,$3,$4,$5,$6,$7)
		ON CONFLICT(check_id,day) DO UPDATE SET successes=site_check_days.successes+$3,failures=site_check_days.failures+$4,latency_total_ms=site_check_days.latency_total_ms+$5,up_seconds=site_check_days.up_seconds+$6,down_seconds=site_check_days.down_seconds+$7`,
		id, now, n.successes, n.failures, n.latency, n.up, n.down)
	return err
}

// recordSiteCheck stores one result with its history and alarms. The caller
// holds the check's row lock.
func recordSiteCheck(ctx context.Context, tx pgx.Tx, old SiteCheck, r siteCheckResult, now time.Time, emailAvailable bool) error {
	c, opened, closed := siteCheckAfter(old, r, now)
	next := nextSiteCheck(c, r, now)
	if _, err := tx.Exec(ctx, `UPDATE site_checks SET status=$2,consecutive_failures=$3,first_failure_at=$4,last_checked_at=$5,last_ok_at=$6,last_status_code=$7,last_latency_ms=$8,last_error=$9,certificate_expires_at=$10,next_check_at=$11,watched_from=$12,lease='',lease_until=NULL WHERE id=$1`,
		c.ID, c.Status, c.ConsecutiveFailures, c.firstFailureAt, c.LastCheckedAt, c.LastOKAt, c.LastStatusCode, c.LastLatencyMS, c.LastError, c.CertificateExpiresAt, next, c.watchedFrom); err != nil {
		return err
	}
	counts := siteCheckDayCounts{failures: 1}
	if r.OK {
		counts = siteCheckDayCounts{successes: 1, latency: r.LatencyMS}
	}
	counts.up, counts.down = old.watchedSeconds(now)
	if err := addSiteCheckDay(ctx, tx, c.ID, now, counts); err != nil {
		return err
	}
	if opened {
		if _, err := tx.Exec(ctx, "INSERT INTO site_check_outages(check_id,started_at,reason) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", c.ID, c.firstFailureAt, c.LastError); err != nil {
			return err
		}
	}
	if closed {
		if _, err := tx.Exec(ctx, "UPDATE site_check_outages SET ended_at=GREATEST($2,started_at) WHERE check_id=$1 AND ended_at IS NULL", c.ID, now); err != nil {
			return err
		}
	}
	if c.Status == "down" || r.OK {
		if err := observeSiteDown(ctx, tx, c, now, emailAvailable); err != nil {
			return err
		}
	}
	if r.CertificateExpiresAt != nil {
		return observeSiteCertificate(ctx, tx, c, !certificateExpiring(*r.CertificateExpiresAt, r.CertificateLifetime, now), now, emailAvailable)
	}
	return nil
}

// certificateExpiring uses a share of the lifetime too, so short-lived
// certificates that renew late by design do not raise an alarm.
func certificateExpiring(expires time.Time, lifetime time.Duration, now time.Time) bool {
	return expires.Sub(now) < min(14*24*time.Hour, lifetime/3)
}

func observeSiteDown(ctx context.Context, tx pgx.Tx, c SiteCheck, now time.Time, emailAvailable bool) error {
	summary := c.Name + " works again."
	if c.Status == "down" {
		summary = c.Name + " is down: " + c.LastError
	}
	return observeSiteAlarm(ctx, tx, c, siteDownRule, c.Name, summary, c.Status != "down", now, emailAvailable)
}

func observeSiteCertificate(ctx context.Context, tx pgx.Tx, c SiteCheck, healthy bool, now time.Time, emailAvailable bool) error {
	until := c.CertificateExpiresAt.UTC().Format("2 January 2006")
	summary := "The certificate of " + c.Name + " expires on " + until + "."
	if healthy {
		summary = "The certificate of " + c.Name + " was renewed. It is valid until " + until + "."
	}
	// Slack shows only the resource name, so it has to tell the two rules apart.
	return observeSiteAlarm(ctx, tx, c, siteCertificateRule, c.Name+" certificate", summary, healthy, now, emailAvailable)
}

// observeSiteAlarm applies one fact. The check counts its own failures, so the
// alarm does not wait again.
func observeSiteAlarm(ctx context.Context, tx pgx.Tx, c SiteCheck, rule, resource, summary string, healthy bool, now time.Time, emailAvailable bool) error {
	o := AlarmObservation{AlarmScope: AlarmScope{Project: c.Project, Environment: c.Environment}, Rule: rule, ResourceType: "check", ResourceID: c.ID, ResourceName: resource, Health: "unhealthy", Summary: summary, At: now}
	if healthy {
		o.Health = "healthy"
		var active bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM alarm_states WHERE fingerprint=$1 AND active_incident_id IS NOT NULL)", o.fingerprint()).Scan(&active); err != nil || !active {
			return err
		}
	}
	settings, err := effectiveAlarmSettings(ctx, tx, o.AlarmScope)
	if err != nil {
		return err
	}
	settings.HoldSeconds = 0
	if !settings.Enabled {
		o.Health = "unknown"
	}
	return applyAlarmObservation(ctx, tx, o, settings, emailAvailable)
}

func resolveSiteCheckAlarms(ctx context.Context, tx pgx.Tx, id, summary string, now time.Time, emailAvailable bool) error {
	items, err := removedAlarms(ctx, tx, " AND a.resource_type='check' AND a.resource_id=$2", []any{now, id}, "")
	if err != nil {
		return err
	}
	for _, item := range items {
		if err = resolveRemovedAlarm(ctx, tx, item, summary, now, emailAvailable); err != nil {
			return err
		}
	}
	return nil
}

// SiteCheckClaim is the right to store one look.
type SiteCheckClaim struct {
	ID, URL, Lease string
	ExpectedStatus int
	Revision       int64
}

// ClaimSiteChecks takes due sites. The lease keeps other API replicas away
// until the look is stored or its holder is gone. Projects take turns: each has
// at most siteLooksPerProject looks in progress across all replicas, and its
// further sites leave their places to others. A free place goes to the project
// with the fewest looks in progress, so a few slow projects cannot keep it.
func (s *Store) ClaimSiteChecks(ctx context.Context, limit int) ([]SiteCheckClaim, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// One claim at a time, so replicas count each other's leases and do not pick
	// the same sites.
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('site-check-claim',117))"); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `WITH due AS (
			SELECT id,next_check_at,leased,count(*) FILTER (WHERE leased) OVER (PARTITION BY project)+row_number() OVER (PARTITION BY project,leased ORDER BY next_check_at,id) AS place
			FROM (SELECT id,project,next_check_at,COALESCE(lease_until>clock_timestamp(),false) AS leased FROM site_checks WHERE enabled AND kind='http' AND next_check_at<=now()) c)
		UPDATE site_checks SET lease=$1,lease_until=clock_timestamp()+$2::interval WHERE id IN (
			SELECT c.id FROM site_checks c JOIN due ON due.id=c.id WHERE NOT due.leased AND due.place<=$3 AND c.enabled AND c.next_check_at<=now()
			ORDER BY due.place,due.next_check_at,c.id LIMIT $4 FOR UPDATE OF c SKIP LOCKED) RETURNING id,url,lease,expected_status,revision`, NewID(), siteCheckLease, siteLooksPerProject, limit)
	if err != nil {
		return nil, err
	}
	claims, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SiteCheckClaim])
	if err != nil {
		return nil, err
	}
	return claims, tx.Commit(ctx)
}

// FinishSiteCheckLook stores a look. It returns ErrConflict when the check was
// changed, paused, deleted or claimed by someone else in the meantime.
func (s *Store) FinishSiteCheckLook(ctx context.Context, claim SiteCheckClaim, look SiteCheckLook, emailAvailable bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	c, now, err := lockSiteCheck(ctx, tx, "c.id=$1 AND c.lease=$2 AND c.lease<>'' AND c.revision=$3 AND c.enabled", claim.ID, claim.Lease, claim.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if err = recordSiteCheck(ctx, tx, c, siteCheckResult{SiteCheckLook: look, at: now}, now, emailAvailable); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CheckIn records a job's call. A paused job accepts it without a change.
func (s *Store) CheckIn(ctx context.Context, token string, ok, emailAvailable bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	c, now, err := lockSiteCheck(ctx, tx, "c.token_hash=$1", checkInTokenHash(token))
	if err != nil || !c.Enabled {
		return err
	}
	r := siteCheckResult{SiteCheckLook: SiteCheckLook{OK: ok}, at: now}
	if !ok {
		r.Error = "The job reported a failure."
	}
	if err = recordSiteCheck(ctx, tx, c, r, now, emailAvailable); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func humanPeriod(seconds int) string {
	for _, unit := range []struct {
		size int
		name string
	}{{86400, "day"}, {3600, "hour"}, {60, "minute"}, {1, "second"}} {
		if n := seconds / unit.size; seconds%unit.size == 0 && n > 0 {
			if n == 1 {
				return unit.name
			}
			return fmt.Sprintf("%d %ss", n, unit.name)
		}
	}
	return "0 seconds"
}

// RunSiteCheckJobs finds jobs that did not call in time. The monitor's own
// absence is given back first, in the same transaction, so a restart or an
// update of Hakopod does not blame the jobs.
func (s *Store) RunSiteCheckJobs(ctx context.Context, emailAvailable bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var last, now time.Time
	if err = tx.QueryRow(ctx, "SELECT last_run_at FROM site_check_monitor FOR UPDATE").Scan(&last); err != nil {
		return err
	}
	if err = tx.QueryRow(ctx, "UPDATE site_check_monitor SET last_run_at=clock_timestamp() RETURNING last_run_at").Scan(&now); err != nil {
		return err
	}
	if gap := now.Sub(last); gap > siteCheckMonitorGap {
		// A call received since then already moved its own deadline. So did a
		// resume, which leaves no call, so nobody gets more than a fresh start.
		if _, err = tx.Exec(ctx, "UPDATE site_checks SET next_check_at=LEAST(next_check_at+$1::interval,$3::timestamptz+make_interval(secs=>period_seconds+grace_seconds)) WHERE kind='job' AND enabled AND next_check_at>$2 AND (last_checked_at IS NULL OR last_checked_at<=$2)", gap, last, now); err != nil {
			return err
		}
	}
	late, err := lockSiteCheckBatch(ctx, tx, "c.enabled AND c.kind='job' AND c.next_check_at<=$1 ORDER BY c.next_check_at,c.id", now)
	if err != nil {
		return err
	}
	for _, c := range late {
		reason := "No check-in, expected every " + humanPeriod(c.PeriodSeconds) + "."
		if c.LastCheckedAt != nil {
			reason = "No check-in since " + c.LastCheckedAt.UTC().Format("2006-01-02 15:04 UTC") + ", expected every " + humanPeriod(c.PeriodSeconds) + "."
		}
		r := siteCheckResult{SiteCheckLook: SiteCheckLook{Error: reason}, missed: true, at: *c.NextCheckAt}
		if err = recordSiteCheck(ctx, tx, c, r, now, emailAvailable); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RefreshSiteCheckAlarms repeats known facts that no look renews every minute:
// a silent job and an expiring certificate. Otherwise the inbox would call
// their alarms unknown after five minutes.
func (s *Store) RefreshSiteCheckAlarms(ctx context.Context, emailAvailable bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	const state = "EXISTS(SELECT 1 FROM alarm_states st WHERE st.fingerprint="
	jobs, err := lockSiteCheckBatch(ctx, tx, `c.enabled AND c.kind='job' AND (
		(c.status='down' AND NOT `+state+`'`+siteDownRule+`:'||c.id AND st.last_checked_at>$1::timestamptz-interval '1 minute'))
		OR (c.status='up' AND `+state+`'`+siteDownRule+`:'||c.id AND st.active_incident_id IS NOT NULL AND st.last_checked_at<$1::timestamptz-interval '1 minute'))) ORDER BY c.id`, now)
	if err != nil {
		return err
	}
	sites, err := lockSiteCheckBatch(ctx, tx, `c.enabled AND c.kind='http' AND c.certificate_expires_at IS NOT NULL AND c.last_checked_at>$1::timestamptz-make_interval(secs=>3*c.interval_seconds+60)
		AND `+state+`'`+siteCertificateRule+`:'||c.id AND st.active_incident_id IS NOT NULL AND st.last_checked_at<$1::timestamptz-interval '1 minute') ORDER BY c.id`, now)
	if err != nil {
		return err
	}
	// Another transaction may have stored a newer fact before the locks.
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	for _, c := range jobs {
		if err = observeSiteDown(ctx, tx, c, now, emailAvailable); err != nil {
			return err
		}
	}
	for _, c := range sites {
		if err = observeSiteCertificate(ctx, tx, c, false, now, emailAvailable); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func lockSiteCheckBatch(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]SiteCheck, error) {
	rows, err := tx.Query(ctx, "SELECT "+siteCheckCols+" FROM site_checks c WHERE "+where+" LIMIT 50 FOR UPDATE OF c SKIP LOCKED", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SiteCheck, error) {
		var c SiteCheck
		return c, r.Scan(c.targets()...)
	})
}

// PruneSiteChecks removes one bounded batch of history older than 90 days.
func (s *Store) PruneSiteChecks(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, "DELETE FROM site_check_days WHERE (check_id,day) IN (SELECT check_id,day FROM site_check_days WHERE day<(now() AT TIME ZONE 'UTC')::date-90 LIMIT 1000)"); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, "DELETE FROM site_check_outages WHERE id IN (SELECT id FROM site_check_outages WHERE ended_at<now()-interval '90 days' LIMIT 1000)")
	return err
}
