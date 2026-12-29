package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func ptr[T any](v T) *T { return &v }

// near allows for the real time a slow test run adds.
func near(got, want int) bool { return got >= want && got <= want+10 }

func TestSiteCheckStateTransitions(t *testing.T) {
	now := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-time.Minute)
	first := now.Add(-2 * time.Minute)
	ok, bad := siteCheckResult{SiteCheckLook: SiteCheckLook{OK: true, StatusCode: 200}, at: now}, siteCheckResult{SiteCheckLook: SiteCheckLook{Error: "Broken."}, at: now}
	for _, c := range []struct {
		name           string
		kind, status   string
		failures       int
		checked        *time.Time
		result         siteCheckResult
		wantStatus     string
		wantFailures   int
		opened, closed bool
		wantFirst      *time.Time
	}{
		{"first look works", "http", "pending", 0, nil, ok, "up", 0, false, false, nil},
		{"first failure keeps pending", "http", "pending", 0, nil, bad, "pending", 1, false, false, &now},
		{"second failure keeps up", "http", "up", 1, &recent, bad, "up", 2, false, false, &first},
		{"third failure is down since the first", "http", "up", 2, &recent, bad, "down", 3, true, false, &first},
		{"further failures stay down", "http", "down", 3, &recent, bad, "down", 4, false, false, &first},
		{"one success recovers", "http", "down", 9, &recent, ok, "up", 0, false, true, nil},
		{"old failures do not count after a monitor pause", "http", "up", 2, ptr(now.Add(-time.Hour)), bad, "up", 1, false, false, &now},
		{"a job is down at once", "job", "up", 0, &recent, bad, "down", 1, true, false, &now},
		{"a job can fail first", "job", "pending", 0, nil, bad, "down", 1, true, false, &now},
	} {
		t.Run(c.name, func(t *testing.T) {
			check := newSiteCheck("demo", "development", c.kind)
			check.Status, check.ConsecutiveFailures, check.LastCheckedAt = c.status, c.failures, c.checked
			if c.failures > 0 {
				check.firstFailureAt = &first
			}
			next, opened, closed := siteCheckAfter(check, c.result, now)
			if next.Status != c.wantStatus || next.ConsecutiveFailures != c.wantFailures || opened != c.opened || closed != c.closed {
				t.Fatalf("got %s/%d opened=%v closed=%v", next.Status, next.ConsecutiveFailures, opened, closed)
			}
			if (next.firstFailureAt == nil) != (c.wantFirst == nil) || c.wantFirst != nil && !next.firstFailureAt.Equal(*c.wantFirst) {
				t.Fatalf("first failure %v, want %v", next.firstFailureAt, c.wantFirst)
			}
		})
	}
}

func TestSiteCheckShownStatusUptimeAndPeriods(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		enabled  bool
		kind     string
		status   string
		interval int
		failures int
		age      time.Duration
		want     string
	}{
		{false, "http", "up", 60, 0, 0, "paused"}, {true, "http", "pending", 60, 0, time.Hour, "pending"},
		{true, "http", "up", 60, 0, 239 * time.Second, "up"}, {true, "http", "up", 60, 0, 241 * time.Second, "stale"},
		{true, "http", "up", 3600, 0, 3 * time.Hour, "up"}, {true, "http", "down", 3600, 3, 5 * time.Minute, "stale"},
		{true, "job", "up", 60, 0, 48 * time.Hour, "up"},
	} {
		at := now.Add(-c.age)
		if got := siteCheckStatus(SiteCheck{Enabled: c.enabled, Kind: c.kind, Status: c.status, IntervalSeconds: c.interval, ConsecutiveFailures: c.failures, watchedFrom: &at}, now); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
	if siteUptime(0, 0) != nil || *siteUptime(10, 0) != 100 || *siteUptime(99999999, 1) != 99.99 || *siteUptime(57, 43) != 57 || *siteUptime(0, 4) != 0 {
		t.Error("uptime is rounded wrongly")
	}
	for seconds, want := range map[int]string{86400: "day", 604800: "7 days", 3600: "hour", 5400: "90 minutes", 300: "5 minutes", 301: "301 seconds"} {
		if got := humanPeriod(seconds); got != want {
			t.Errorf("humanPeriod(%d)=%q", seconds, got)
		}
	}
	day := 24 * time.Hour
	if certificateExpiring(now.Add(15*day), 90*day, now) || !certificateExpiring(now.Add(13*day), 90*day, now) || certificateExpiring(now.Add(3*day), 6*day, now) || !certificateExpiring(now.Add(day), 6*day, now) {
		t.Error("certificate limit is wrong")
	}
}

func TestSiteCheckInputDefaultsAndKinds(t *testing.T) {
	for name, c := range map[string]struct {
		kind string
		in   SiteCheckInput
		ok   bool
	}{
		"site":                         {"http", SiteCheckInput{Name: "shop", URL: ptr("https://shop.example.com")}, true},
		"site with job defaults":       {"http", SiteCheckInput{Name: "shop", URL: ptr("https://shop.example.com"), PeriodSeconds: ptr(86400), GraceSeconds: ptr(3600)}, true},
		"site with a job field":        {"http", SiteCheckInput{Name: "shop", URL: ptr("https://shop.example.com"), PeriodSeconds: ptr(300)}, false},
		"site without an address":      {"http", SiteCheckInput{Name: "shop"}, false},
		"job":                          {"job", SiteCheckInput{Name: "backup"}, true},
		"job with empty site fields":   {"job", SiteCheckInput{Name: "backup", URL: ptr(""), ExpectedStatus: ptr(0), IntervalSeconds: ptr(60), FailuresToAlarm: ptr(3)}, true},
		"job with an address":          {"job", SiteCheckInput{Name: "backup", URL: ptr("https://shop.example.com")}, false},
		"unknown kind":                 {"tcp", SiteCheckInput{Name: "x"}, false},
		"empty name":                   {"job", SiteCheckInput{Name: "  "}, false},
		"line break in the name":       {"job", SiteCheckInput{Name: "a\nb"}, false},
		"impossible status":            {"http", SiteCheckInput{Name: "shop", URL: ptr("https://shop.example.com"), ExpectedStatus: ptr(42)}, false},
		"too frequent":                 {"http", SiteCheckInput{Name: "shop", URL: ptr("https://shop.example.com"), IntervalSeconds: ptr(5)}, false},
		"period too short":             {"job", SiteCheckInput{Name: "backup", PeriodSeconds: ptr(60)}, false},
		"zero failures before alarm":   {"http", SiteCheckInput{Name: "shop", URL: ptr("https://shop.example.com"), FailuresToAlarm: ptr(0)}, false},
		"grace longer than a full day": {"job", SiteCheckInput{Name: "backup", GraceSeconds: ptr(86401)}, false},
	} {
		got, err := c.in.apply(newSiteCheck("demo", "development", c.kind))
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v", name, err)
		}
		if c.ok && (!got.Enabled || got.IntervalSeconds != 60 || got.FailuresToAlarm != 3 || got.PeriodSeconds != 86400 || got.GraceSeconds != 3600) {
			t.Errorf("%s: defaults %+v", name, got)
		}
	}
}

type siteFixture struct {
	*testing.T
	db  *Store
	p   Principal
	ctx context.Context
}

func newSiteFixture(t *testing.T) siteFixture {
	db := isolatedDatabase(t)
	return siteFixture{t, db, bootstrapPrincipal(t, db), context.Background()}
}

func (f siteFixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.db.Pool.Exec(f.ctx, sql, args...); err != nil {
		f.Fatal(err)
	}
}

func (f siteFixture) site(name string, failures int) SiteCheck {
	f.Helper()
	c, token, err := f.db.CreateSiteCheck(f.ctx, f.p, "demo", "development", "http", SiteCheckInput{Name: name, URL: ptr("https://shop.example.com/health?key=hidden"), FailuresToAlarm: &failures})
	if err != nil || token != "" {
		f.Fatal(token, err)
	}
	return c
}

func (f siteFixture) job(name string) (SiteCheck, string) {
	f.Helper()
	c, token, err := f.db.CreateSiteCheck(f.ctx, f.p, "demo", "development", "job", SiteCheckInput{Name: name})
	if err != nil || len(token) != 64 {
		f.Fatal(token, err)
	}
	return c, token
}

func (f siteFixture) get(id string) SiteCheckDetail {
	f.Helper()
	d, err := f.db.SiteCheckDetail(f.ctx, f.p, id)
	if err != nil {
		f.Fatal(err)
	}
	return d
}

func (f siteFixture) claim(id string) SiteCheckClaim {
	f.Helper()
	f.exec("UPDATE site_checks SET next_check_at=now() WHERE id=$1", id)
	claims, err := f.db.ClaimSiteChecks(f.ctx, 16)
	if err != nil {
		f.Fatal(err)
	}
	for _, claim := range claims {
		if claim.ID == id {
			return claim
		}
	}
	f.Fatal("the check was not claimed")
	return SiteCheckClaim{}
}

func (f siteFixture) look(id string, look SiteCheckLook) {
	f.Helper()
	if err := f.db.FinishSiteCheckLook(f.ctx, f.claim(id), look, false); err != nil {
		f.Fatal(err)
	}
}

func (f siteFixture) alarms(status string) []Alarm {
	f.Helper()
	page, err := f.db.Alarms(f.ctx, f.p, AlarmScope{}, status, "", 50)
	if err != nil {
		f.Fatal(err)
	}
	return page.Items
}

var (
	lookOK  = SiteCheckLook{OK: true, StatusCode: 200, LatencyMS: 40}
	lookBad = SiteCheckLook{StatusCode: 503, LatencyMS: 9, Error: "The site answered with status 503."}
)

func TestSiteCheckOutageAlarmAndRecovery(t *testing.T) {
	f := newSiteFixture(t)
	c := f.site("shop", 2)
	if c.Status != "pending" || c.NextCheckAt == nil || c.Uptime30d != nil || !c.CanManage {
		t.Fatalf("new check: %+v", c)
	}
	f.look(c.ID, lookOK)
	f.look(c.ID, lookBad)
	if d := f.get(c.ID); d.Check.Status != "up" || d.Check.LastError != lookBad.Error || len(d.Outages) != 0 || len(f.alarms("")) != 0 {
		t.Fatalf("one failure already counts: %+v", d)
	}
	f.look(c.ID, lookBad)
	d := f.get(c.ID)
	if d.Check.Status != "down" || len(d.Outages) != 1 || d.Outages[0].EndedAt != nil || d.Outages[0].Reason != lookBad.Error || !d.Outages[0].StartedAt.Before(*d.Check.LastCheckedAt) {
		t.Fatalf("outage: %+v", d)
	}
	if wait := time.Until(*d.Check.NextCheckAt); wait > 61*time.Second || wait < 50*time.Second {
		t.Fatalf("a failing site is looked at again in %s", wait)
	}
	active := f.alarms("active")
	if len(active) != 1 || active[0].Rule != "site-check-down" || active[0].ResourceType != "check" || active[0].ResourceID != c.ID || active[0].ResourceName != "shop" || active[0].Project != "demo" || active[0].Environment != "development" || active[0].ApplicationID != "" || active[0].Summary != "shop is down: The site answered with status 503." {
		t.Fatalf("alarm: %+v", active)
	}
	f.look(c.ID, SiteCheckLook{Error: "The connection was refused."})
	if again := f.alarms("active"); len(again) != 1 || again[0].ID != active[0].ID || !again[0].LastObservedAt.After(active[0].LastObservedAt) || again[0].Summary != "shop is down: The connection was refused." {
		t.Fatalf("a longer outage: %+v", again)
	}
	f.look(c.ID, lookOK)
	d = f.get(c.ID)
	if d.Check.Status != "up" || d.Check.LastError != "" || d.Outages[0].EndedAt == nil || len(d.Days) != 1 || d.Days[0].Successes != 2 || d.Days[0].Failures != 3 || d.Days[0].AverageLatencyMS != 40 || d.Days[0].Uptime != nil || d.Check.Uptime30d != nil {
		t.Fatalf("recovery: %+v", d)
	}
	if recovered := f.alarms("recovered"); len(recovered) != 1 || recovered[0].Summary != "shop works again." {
		t.Fatalf("recovered alarm: %+v", recovered)
	}
}

// The uptime follows the clock, not the number of looks: a failing site is
// looked at every minute, whatever its interval.
func TestSiteCheckUptimeFollowsWatchedTime(t *testing.T) {
	f := newSiteFixture(t)
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	from, to := day.Add(12*time.Hour+30*time.Minute), day.Add(13*time.Hour+30*time.Minute)
	for _, c := range []struct {
		interval int
		down     time.Duration
		want     float64
	}{
		{60, time.Hour, 95.83},  // 82740 of 86340 s: 00:00 to 23:59.
		{300, time.Hour, 95.81}, // 82500 of 86100 s: 00:00 to 23:55.
		// The look at 13:00 is the first to see the outage, and the one at 13:30
		// the first after it: 82800 of 84600 s, 00:00 to 23:30.
		{3600, 30 * time.Minute, 97.87},
	} {
		check := f.site(humanPeriod(c.interval), 3)
		f.exec("UPDATE site_checks SET interval_seconds=$2 WHERE id=$1", check.ID, c.interval)
		tx, err := f.db.Pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for now := day; now.Before(day.Add(24 * time.Hour)); {
			old, _, err := lockSiteCheck(f.ctx, tx, "c.id=$1", check.ID)
			if err != nil {
				t.Fatal(err)
			}
			look := lookOK
			if !now.Before(from) && now.Before(to) {
				look = lookBad
			}
			result := siteCheckResult{SiteCheckLook: look, at: now}
			if err = recordSiteCheck(f.ctx, tx, old, result, now, false); err != nil {
				t.Fatal(err)
			}
			next, _, _ := siteCheckAfter(old, result, now)
			now = now.Add(next.lookInterval())
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		d := f.get(check.ID)
		if len(d.Days) != 1 || *d.Days[0].Uptime != c.want || *d.Check.Uptime30d != c.want {
			t.Errorf("every %s: uptime %v, want %v", check.Name, *d.Check.Uptime30d, c.want)
		}
		if len(d.Outages) != 1 || d.Outages[0].EndedAt.Sub(d.Outages[0].StartedAt) != c.down {
			t.Errorf("every %s: outages %+v", check.Name, d.Outages)
		}
	}
}

func TestSiteCheckWatchedTime(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name, kind, status string
		interval, failures int
		age                time.Duration
		up, down           int64
	}{
		{"working", "http", "up", 300, 0, 301600 * time.Millisecond, 302, 0},
		{"down", "http", "down", 300, 5, time.Minute, 0, 60},
		{"failed before the alarm", "http", "up", 300, 1, time.Minute, 0, 60},
		{"first look failed", "http", "pending", 300, 1, time.Minute, 0, 60},
		{"monitor off while working", "http", "up", 300, 0, 9 * time.Hour, 600, 0},
		{"monitor off while down", "http", "down", 3600, 3, 9 * time.Hour, 0, 120},
	} {
		at := now.Add(-c.age)
		check := SiteCheck{Kind: c.kind, Status: c.status, IntervalSeconds: c.interval, ConsecutiveFailures: c.failures, watchedFrom: &at}
		if up, down := check.watchedSeconds(now); up != c.up || down != c.down {
			t.Errorf("%s: %d up, %d down", c.name, up, down)
		}
		check.watchedFrom = nil
		if up, down := check.watchedSeconds(now); up+down != 0 {
			t.Errorf("%s: the first look adds time", c.name)
		}
	}
	// The same through real edits: only the time between looks counts.
	f := newSiteFixture(t)
	c := f.site("shop", 3)
	older := func() {
		f.exec("UPDATE site_checks SET watched_from=watched_from-interval '50 seconds',last_checked_at=last_checked_at-interval '50 seconds'")
	}
	f.look(c.ID, lookBad)
	older()
	f.look(c.ID, lookOK)
	older()
	f.look(c.ID, lookOK)
	if d := f.get(c.ID); *d.Check.Uptime30d < 40 || *d.Check.Uptime30d > 60 {
		t.Fatalf("a failure before the alarm: %v", *d.Check.Uptime30d)
	}
	for _, in := range []SiteCheckInput{{Name: "shop", Enabled: ptr(false)}, {Name: "shop", Enabled: ptr(true)}, {Name: "shop", URL: ptr("https://other.example.com")}} {
		older()
		if _, err := f.db.UpdateSiteCheck(f.ctx, f.p, c.ID, in, f.get(c.ID).Check.Revision, false); err != nil {
			t.Fatal(err)
		}
		if in.Enabled == nil || *in.Enabled {
			f.look(c.ID, lookOK)
		}
	}
	var up, down int
	if err := f.db.Pool.QueryRow(f.ctx, "SELECT up_seconds,down_seconds FROM site_check_days").Scan(&up, &down); err != nil || !near(up, 150) || !near(down, 50) {
		t.Fatalf("%d up, %d down, %v", up, down, err)
	}
}

func TestSiteCheckClaimsAreSharedBetweenProjects(t *testing.T) {
	f := newSiteFixture(t)
	for i, project := range []string{"busy", "small", "late"} {
		f.exec("INSERT INTO projects(name) VALUES($1)", project)
		f.exec("INSERT INTO environments(project,name) VALUES($1,'one'),($1,'two')", project)
		f.exec(`INSERT INTO site_checks(id,project,environment,name,kind,url,created_by,next_check_at) SELECT $1||'-'||n,$1,CASE WHEN n%2=0 THEN 'one' ELSE 'two' END,'site '||n,'http','https://example.com',$2,now()-make_interval(mins=>$3::integer)
			FROM generate_series(1,$4::integer) n`, project, f.p.ID, 60-10*i, []int{40, 2, 20}[i])
	}
	held := func() map[string]int {
		t.Helper()
		rows, err := f.db.Pool.Query(f.ctx, "SELECT project,count(*) FROM site_checks WHERE lease_until>now() GROUP BY project")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		var project string
		var n int
		if _, err = pgx.ForEachRow(rows, []any{&project, &n}, func() error { out[project] = n; return nil }); err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The project with the oldest 40 sites fills its share, not the free slots.
	claims, err := f.db.ClaimSiteChecks(f.ctx, 16)
	if got := held(); err != nil || len(claims) != 10 || got["busy"] != 4 || got["small"] != 2 || got["late"] != 4 {
		t.Fatalf("%d claims, %v %v", len(claims), got, err)
	}
	if more, err := f.db.ClaimSiteChecks(f.ctx, 16); err != nil || len(more) != 0 {
		t.Fatalf("a second claim ignored the leases: %v %v", more, err)
	}
	for _, claim := range claims {
		if strings.HasPrefix(claim.ID, "busy") {
			if err = f.db.FinishSiteCheckLook(f.ctx, claim, lookOK, false); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if more, err := f.db.ClaimSiteChecks(f.ctx, 16); err != nil || len(more) != 1 || !strings.HasPrefix(more[0].ID, "busy") {
		t.Fatalf("a finished look did not make room: %v %v", more, err)
	}
	// Many replicas at once keep to the limit and still use every free place.
	for range 3 {
		f.exec("UPDATE site_checks SET lease_until=now()-interval '1 second',next_check_at=now()")
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if _, err := f.db.ClaimSiteChecks(f.ctx, 3); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if got := held(); got["busy"] != 4 || got["small"] != 2 || got["late"] != 4 {
			t.Fatalf("%v", got)
		}
	}
}

func TestSiteCheckFreePlaceGoesToAWaitingProject(t *testing.T) {
	f := newSiteFixture(t)
	add := func(project string, sites, late int) {
		f.exec("INSERT INTO projects(name) VALUES($1)", project)
		f.exec("INSERT INTO environments(project,name) VALUES($1,'one')", project)
		f.exec(`INSERT INTO site_checks(id,project,environment,name,kind,url,created_by,next_check_at) SELECT $1||'-'||n,$1,'one','site '||n,'http','https://example.com',$2,now()-make_interval(mins=>$3::integer)
			FROM generate_series(1,$4::integer) n`, project, f.p.ID, late, sites)
	}
	for i := range 4 {
		add("slow-"+string(rune('a'+i)), 20, 60)
	}
	claims, err := f.db.ClaimSiteChecks(f.ctx, 16)
	if err != nil || len(claims) != 16 {
		t.Fatal(claims, err)
	}
	add("small", 1, 1)
	if err = f.db.FinishSiteCheckLook(f.ctx, claims[0], lookOK, false); err != nil {
		t.Fatal(err)
	}
	if next, err := f.db.ClaimSiteChecks(f.ctx, 1); err != nil || len(next) != 1 || next[0].ID != "small-1" {
		t.Fatalf("the free place went to %v %v", next, err)
	}
}

// An edit closes the time watched so far under the settings it was watched with.
func TestSiteCheckEditsKeepWatchedTime(t *testing.T) {
	f := newSiteFixture(t)
	edit := func(id string, in SiteCheckInput) SiteCheck {
		t.Helper()
		in.Name = f.get(id).Check.Name
		c, err := f.db.UpdateSiteCheck(f.ctx, f.p, id, in, f.get(id).Check.Revision, false)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	older := func(id string, seconds int) {
		t.Helper()
		f.exec("UPDATE site_checks SET watched_from=watched_from-make_interval(secs=>$2::integer),last_checked_at=last_checked_at-make_interval(secs=>$2::integer) WHERE id=$1", id, seconds)
	}
	watched := func(id string) (up, down int) {
		t.Helper()
		if err := f.db.Pool.QueryRow(f.ctx, "SELECT COALESCE(sum(up_seconds),0)::integer,COALESCE(sum(down_seconds),0)::integer FROM site_check_days WHERE check_id=$1", id).Scan(&up, &down); err != nil {
			t.Fatal(err)
		}
		return up, down
	}
	for name, in := range map[string]SiteCheckInput{"paused": {Enabled: ptr(false)}, "moved": {URL: ptr("https://other.example.com")}} {
		c := f.site(name, 3)
		f.look(c.ID, lookOK)
		older(c.ID, 60)
		f.look(c.ID, lookBad)
		older(c.ID, 60)
		edit(c.ID, in)
		up, down := watched(c.ID)
		if !near(up, 60) || !near(down, 60) {
			t.Errorf("%s after a failure: %d up, %d down", name, up, down)
		}
		if name == "paused" {
			edit(c.ID, SiteCheckInput{Enabled: ptr(true)})
		}
		f.look(c.ID, lookOK)
		if laterUp, laterDown := watched(c.ID); laterUp != up || laterDown != down {
			t.Errorf("%s: the first look afterwards adds time: %d up, %d down", name, laterUp, laterDown)
		}
	}
	c := f.site("faster", 3)
	edit(c.ID, SiteCheckInput{IntervalSeconds: ptr(3600)})
	f.look(c.ID, lookOK)
	older(c.ID, 3000)
	if c = edit(c.ID, SiteCheckInput{IntervalSeconds: ptr(60)}); c.Status != "up" {
		t.Errorf("a shorter interval made the check %s", c.Status)
	}
	f.look(c.ID, lookOK)
	if up, down := watched(c.ID); !near(up, 3000) || down != 0 {
		t.Errorf("a shorter interval: %d up, %d down", up, down)
	}
	// Nobody looked for a day, and a longer interval must not hide that.
	older(c.ID, 86400)
	if c = edit(c.ID, SiteCheckInput{IntervalSeconds: ptr(3600)}); c.Status != "stale" {
		t.Errorf("a longer interval made a stale check %s", c.Status)
	}
}

func TestSiteCheckResumedJobGetsTheGapOnce(t *testing.T) {
	f := newSiteFixture(t)
	c, token := f.job("backup")
	if err := f.db.CheckIn(f.ctx, token, true, false); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		if _, err := f.db.UpdateSiteCheck(f.ctx, f.p, c.ID, SiteCheckInput{Name: "backup", Enabled: &enabled}, f.get(c.ID).Check.Revision, false); err != nil {
			t.Fatal(err)
		}
	}
	f.exec("UPDATE site_checks SET last_checked_at=now()-interval '20 hours'")
	f.exec("UPDATE site_check_monitor SET last_run_at=now()-interval '10 hours'")
	if err := f.db.RunSiteCheckJobs(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	if wait := time.Until(*f.get(c.ID).Check.NextCheckAt); wait > 25*time.Hour+time.Minute || wait < 25*time.Hour-time.Minute {
		t.Fatalf("a job resumed now is due in %s", wait)
	}
}

func TestStatusPageAddressesThatLookOfficial(t *testing.T) {
	for _, slug := range []string{"hakopod", "status", "login", "admin", "api", "support", "security", "billing", "account", "help", "settings"} {
		if _, err := (StatusPageInput{Slug: slug, Title: "Acme"}).validate(); !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), "is reserved") {
			t.Errorf("%s: %v", slug, err)
		}
	}
	if _, err := (StatusPageInput{Slug: "acme-support", Title: "Acme"}).validate(); err != nil {
		t.Error(err)
	}
}

func TestSiteCheckCertificateAlarm(t *testing.T) {
	f := newSiteFixture(t)
	c := f.site("shop", 3)
	day := 24 * time.Hour
	soon, later := time.Now().Add(5*day), time.Now().Add(80*day)
	expiring, renewed := lookOK, lookOK
	expiring.CertificateExpiresAt, expiring.CertificateLifetime = &soon, 90*day
	renewed.CertificateExpiresAt, renewed.CertificateLifetime = &later, 90*day
	f.look(c.ID, expiring)
	active := f.alarms("active")
	if len(active) != 1 || active[0].Rule != "site-certificate-expiring" || active[0].Summary != "The certificate of shop expires on "+soon.UTC().Format("2 January 2006")+"." {
		t.Fatalf("certificate alarm: %+v", active)
	}
	f.exec("UPDATE alarm_states SET last_checked_at=now()-interval '10 minutes'")
	f.exec("UPDATE alarm_incidents SET last_observed_at=now()-interval '10 minutes'")
	if err := f.db.RefreshSiteCheckAlarms(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	if fresh := f.alarms("active"); len(fresh) != 1 || fresh[0].ObservationStatus != "unhealthy" {
		t.Fatalf("the alarm went stale between looks: %+v", fresh)
	}
	// A failed handshake says nothing about the date, so the known one stays.
	f.look(c.ID, SiteCheckLook{Error: "The certificate is not trusted."})
	if d := f.get(c.ID); d.Check.CertificateExpiresAt == nil || !d.Check.CertificateExpiresAt.Equal(soon.Truncate(time.Microsecond)) || len(f.alarms("active")) != 1 {
		t.Fatalf("certificate date: %v", d.Check.CertificateExpiresAt)
	}
	f.look(c.ID, renewed)
	if len(f.alarms("active")) != 0 || !strings.Contains(f.alarms("recovered")[0].Summary, "was renewed") {
		t.Fatalf("renewal: %+v", f.alarms(""))
	}
}

func TestSiteCheckLeaseAndRevisionGuards(t *testing.T) {
	f := newSiteFixture(t)
	c := f.site("shop", 1)
	var wg sync.WaitGroup
	total := make(chan int, 8)
	for range 8 {
		wg.Go(func() {
			claims, err := f.db.ClaimSiteChecks(f.ctx, 16)
			if err != nil {
				t.Error(err)
			}
			total <- len(claims)
		})
	}
	wg.Wait()
	close(total)
	claimed := 0
	for n := range total {
		claimed += n
	}
	if claimed != 1 {
		t.Fatalf("%d replicas look at the same site", claimed)
	}
	f.exec("UPDATE site_checks SET lease_until=now()-interval '1 second'")
	old := f.claim(c.ID)
	f.exec("UPDATE site_checks SET lease_until=now()-interval '1 second'")
	newer := f.claim(c.ID)
	if err := f.db.FinishSiteCheckLook(f.ctx, old, lookBad, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("an expired holder stored its result: %v", err)
	}
	if err := f.db.FinishSiteCheckLook(f.ctx, newer, lookOK, false); err != nil {
		t.Fatal(err)
	}
	if err := f.db.FinishSiteCheckLook(f.ctx, newer, lookBad, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("one claim stored two results: %v", err)
	}
	for _, in := range []SiteCheckInput{{Name: "shop", URL: ptr("https://new.example.com")}, {Name: "shop", Enabled: ptr(false)}} {
		claim := f.claim(c.ID)
		if _, err := f.db.UpdateSiteCheck(f.ctx, f.p, c.ID, in, claim.Revision, false); err != nil {
			t.Fatal(err)
		}
		if err := f.db.FinishSiteCheckLook(f.ctx, claim, lookBad, false); !errors.Is(err, ErrConflict) {
			t.Fatalf("a look at the old settings was stored: %v", err)
		}
	}
	if d := f.get(c.ID); d.Check.Status != "paused" || d.Check.NextCheckAt != nil || d.Check.LastCheckedAt != nil || len(d.Outages) != 0 {
		t.Fatalf("%+v", d)
	}
	f.exec("UPDATE site_checks SET next_check_at=now()")
	if claims, err := f.db.ClaimSiteChecks(f.ctx, 16); err != nil || len(claims) != 0 {
		t.Fatalf("a paused site was claimed: %v %v", claims, err)
	}
}

func TestSiteCheckEditsResetAndResolveAlarms(t *testing.T) {
	f := newSiteFixture(t)
	for name, in := range map[string]SiteCheckInput{"paused": {Name: "paused", Enabled: ptr(false)}, "moved": {Name: "moved", URL: ptr("https://other.example.com")}} {
		c := f.site(name, 1)
		f.look(c.ID, lookBad)
		if _, err := f.db.UpdateSiteCheck(f.ctx, f.p, c.ID, in, c.Revision+1, false); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale revision: %v", err)
		}
		// Changing something else keeps the outage and the omitted fields.
		same, err := f.db.UpdateSiteCheck(f.ctx, f.p, c.ID, SiteCheckInput{Name: name, IntervalSeconds: ptr(300)}, c.Revision, false)
		if err != nil || same.Status != "down" || same.URL != c.URL || same.FailuresToAlarm != 1 || len(f.alarms("active")) != 1 {
			t.Fatalf("%+v %v", same, err)
		}
		if _, err = f.db.UpdateSiteCheck(f.ctx, f.p, c.ID, in, same.Revision, false); err != nil {
			t.Fatal(err)
		}
		d := f.get(c.ID)
		if d.Outages[0].EndedAt == nil || d.Check.ConsecutiveFailures != 0 || d.Check.LastError != "" || len(f.alarms("active")) != 0 {
			t.Fatalf("%s: %+v", name, d)
		}
		if name == "moved" && (d.Check.Status != "pending" || d.Check.NextCheckAt == nil) {
			t.Fatalf("a new address starts at %s", d.Check.Status)
		}
	}
	// A deleted check leaves with its alarm.
	c := f.site("gone", 1)
	f.look(c.ID, lookBad)
	if err := f.db.DeleteSiteCheck(f.ctx, f.p, c.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SiteCheck(f.ctx, f.p, c.ID, false); !errors.Is(err, pgx.ErrNoRows) || len(f.alarms("active")) != 0 {
		t.Fatalf("deleted check: %v %+v", err, f.alarms("active"))
	}
}

func TestSiteCheckJobLateFailAndRecovery(t *testing.T) {
	f := newSiteFixture(t)
	c, token := f.job("backup")
	run := func() {
		t.Helper()
		if err := f.db.RunSiteCheckJobs(f.ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	call := func(ok bool) {
		t.Helper()
		if err := f.db.CheckIn(f.ctx, token, ok, false); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if d := f.get(c.ID); d.Check.Status != "pending" || d.Check.NextCheckAt != nil {
		t.Fatalf("a job is expected before its first call: %+v", d.Check)
	}
	call(true)
	if d := f.get(c.ID); d.Check.Status != "up" || time.Until(*d.Check.NextCheckAt) < 24*time.Hour+59*time.Minute {
		t.Fatalf("%+v", d.Check)
	}
	late := func() {
		f.exec("UPDATE site_checks SET next_check_at=now()-interval '1 second' WHERE id=$1", c.ID)
	}
	f.exec("UPDATE site_checks SET last_checked_at='2026-01-03 14:05:09Z' WHERE id=$1", c.ID)
	late()
	run()
	run()
	d := f.get(c.ID)
	if d.Check.Status != "down" || d.Days[0].Failures != 1 || len(d.Outages) != 1 || d.Outages[0].Reason != "No check-in since 2026-01-03 14:05 UTC, expected every day." {
		t.Fatalf("late job: %+v", d)
	}
	if active := f.alarms("active"); len(active) != 1 || active[0].Summary != "backup is down: No check-in since 2026-01-03 14:05 UTC, expected every day." {
		t.Fatalf("late job alarm: %+v", active)
	}
	late()
	run()
	if d = f.get(c.ID); d.Days[0].Failures != 2 || len(d.Outages) != 1 {
		t.Fatalf("the next missed period: %+v", d)
	}
	f.exec("UPDATE alarm_states SET last_checked_at=now()-interval '10 minutes'")
	f.exec("UPDATE alarm_incidents SET last_observed_at=now()-interval '10 minutes'")
	if err := f.db.RefreshSiteCheckAlarms(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	if active := f.alarms("active"); len(active) != 1 || active[0].ObservationStatus != "unhealthy" {
		t.Fatalf("a silent job's alarm went stale: %+v", active)
	}
	call(true)
	if d = f.get(c.ID); d.Check.Status != "up" || d.Outages[0].EndedAt == nil || len(f.alarms("active")) != 0 {
		t.Fatalf("recovered job: %+v", d)
	}
	call(false)
	if d = f.get(c.ID); d.Check.Status != "down" || d.Outages[0].Reason != "The job reported a failure." || len(f.alarms("active")) != 1 {
		t.Fatalf("failed job: %+v", d)
	}
	paused, err := f.db.UpdateSiteCheck(f.ctx, f.p, c.ID, SiteCheckInput{Name: "backup", Enabled: ptr(false)}, d.Check.Revision, false)
	if err != nil {
		t.Fatal(err)
	}
	call(false)
	if d = f.get(c.ID); d.Check.Status != "paused" || d.Check.ConsecutiveFailures != 0 || len(f.alarms("active")) != 0 {
		t.Fatalf("a paused job changed: %+v", d.Check)
	}
	// It called before, so it is expected within a full period from now, even
	// when the period changes in the same request.
	resumed, err := f.db.UpdateSiteCheck(f.ctx, f.p, c.ID, SiteCheckInput{Name: "backup", Enabled: ptr(true), PeriodSeconds: ptr(7200)}, paused.Revision, false)
	if err != nil || resumed.Status != "pending" || resumed.NextCheckAt == nil || !resumed.NextCheckAt.Equal(resumed.UpdatedAt.Add(3*time.Hour)) {
		t.Fatalf("%+v %v", resumed, err)
	}
	late()
	run()
	if d = f.get(c.ID); d.Check.Status != "down" || len(f.alarms("active")) != 1 {
		t.Fatalf("a resumed job stayed silent without an alarm: %+v", d.Check)
	}
	idle, _ := f.job("never called")
	for _, enabled := range []bool{false, true} {
		if idle, err = f.db.UpdateSiteCheck(f.ctx, f.p, idle.ID, SiteCheckInput{Name: "never called", Enabled: &enabled}, idle.Revision, false); err != nil || idle.NextCheckAt != nil {
			t.Fatalf("a job is expected before its first call: %+v %v", idle, err)
		}
	}
	_, next, err := f.db.RotateSiteCheckToken(f.ctx, f.p, c.ID)
	if err != nil || next == token {
		t.Fatal(err)
	}
	if err = f.db.CheckIn(f.ctx, token, true, false); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the old address still works: %v", err)
	}
	if err = f.db.CheckIn(f.ctx, next, true, false); err != nil {
		t.Fatal(err)
	}
	site := f.site("shop", 1)
	if _, _, err = f.db.RotateSiteCheckToken(f.ctx, f.p, site.ID); !errors.Is(err, ErrInput) {
		t.Fatalf("a site got a check-in address: %v", err)
	}
	var stored string
	if err = f.db.Pool.QueryRow(f.ctx, "SELECT string_agg(s::text,'') FROM site_checks s").Scan(&stored); err != nil || strings.Contains(stored, next) {
		t.Fatalf("the token is stored in the clear: %v", err)
	}
	if err = f.db.Pool.QueryRow(f.ctx, "SELECT string_agg(a::text,'') FROM audit_events a").Scan(&stored); err != nil || !strings.Contains(stored, "site_check.rotate_address") {
		t.Fatal("changes are missing from the audit trail", err)
	}
	for _, secret := range []string{token, next, checkInTokenHash(next), "key=hidden", "/health"} {
		if strings.Contains(stored, secret) {
			t.Fatalf("the audit trail contains %q", secret)
		}
	}
}

func TestSiteCheckMonitorGapIsGivenBack(t *testing.T) {
	f := newSiteFixture(t)
	// The monitor was off for three hours. One job was due an hour into that
	// time, one was already late before it, one called after the restart.
	credited, token := f.job("credited")
	overdue, _ := f.job("overdue")
	early, earlyToken := f.job("early")
	if err := f.db.CheckIn(f.ctx, token, true, false); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE site_checks SET status='up',last_checked_at=now()-interval '27 hours'")
	f.exec("UPDATE site_check_monitor SET last_run_at=now()-interval '3 hours'")
	f.exec("UPDATE site_checks SET next_check_at=now()-interval '2 hours' WHERE id=$1", credited.ID)
	f.exec("UPDATE site_checks SET next_check_at=now()-interval '4 hours' WHERE id=$1", overdue.ID)
	if err := f.db.CheckIn(f.ctx, earlyToken, true, false); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 { // Replicas must not give the time back more than once.
		wg.Go(func() {
			if err := f.db.RunSiteCheckJobs(f.ctx, false); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if c := f.get(credited.ID).Check; c.Status != "up" || time.Until(*c.NextCheckAt) < 59*time.Minute || time.Until(*c.NextCheckAt) > 61*time.Minute {
		t.Fatalf("credited job: %+v", c)
	}
	if c := f.get(overdue.ID).Check; c.Status != "down" {
		t.Fatalf("a job that was late before the gap: %+v", c)
	}
	if c := f.get(early.ID).Check; time.Until(*c.NextCheckAt) > 25*time.Hour+time.Minute {
		t.Fatalf("a fresh deadline moved: %s", c.NextCheckAt)
	}
}

func TestSiteCheckLimitsUnderConcurrency(t *testing.T) {
	f := newSiteFixture(t)
	f.exec(`INSERT INTO site_checks(id,project,environment,name,kind,url,created_by) SELECT 'seed-'||n,'demo','development','seed '||n,'http','https://example.com',$1 FROM generate_series(1,$2::integer) n`, f.p.ID, SiteChecksPerEnvironment-2)
	f.exec(`INSERT INTO status_pages(id,project,environment,slug,title,created_by) SELECT 'page-'||n,'demo','development','page-'||n,'Page',$1 FROM generate_series(1,$2::integer) n`, f.p.ID, StatusPagesPerEnvironment-2)
	var wg sync.WaitGroup
	var mu sync.Mutex
	checks, pages := 0, 0
	for i := range 8 {
		name := "extra-" + string(rune('a'+i))
		wg.Go(func() {
			_, _, err := f.db.CreateSiteCheck(f.ctx, f.p, "demo", "development", "job", SiteCheckInput{Name: name})
			_, pageErr := f.db.CreateStatusPage(f.ctx, f.p, "demo", "development", StatusPageInput{Slug: name, Title: name})
			mu.Lock()
			defer mu.Unlock()
			for _, e := range []error{err, pageErr} {
				if e != nil && !errors.Is(e, ErrConflict) {
					t.Error(e)
				}
			}
			if err == nil {
				checks++
			}
			if pageErr == nil {
				pages++
			}
		})
	}
	wg.Wait()
	if checks != 2 || pages != 2 {
		t.Fatalf("%d checks and %d pages passed the limit check", checks, pages)
	}
	if _, _, err := f.db.CreateSiteCheck(f.ctx, f.p, "demo", "missing", "job", SiteCheckInput{Name: "x"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing environment: %v", err)
	}
}

func TestSiteCheckAlarmsAndNodeAlarmsStayApart(t *testing.T) {
	f := newSiteFixture(t)
	f.exec("INSERT INTO environments(project,name) VALUES('demo','temporary')")
	c, _, err := f.db.CreateSiteCheck(f.ctx, f.p, "demo", "temporary", "http", SiteCheckInput{Name: "shop", URL: ptr("https://shop.example.com"), FailuresToAlarm: ptr(1)})
	if err != nil {
		t.Fatal(err)
	}
	f.look(c.ID, lookBad)
	future := time.Now().Add(time.Second)
	if err = f.db.UnknownNodeAlarms(f.ctx, future); err != nil {
		t.Fatal(err)
	}
	if err = f.db.RemovedAlarmResources(f.ctx, "node", "", 0, nil, future, false); err != nil {
		t.Fatal(err)
	}
	if err = f.db.RemovedAlarmResources(f.ctx, "check", "", 0, nil, future, false); err != nil {
		t.Fatal(err)
	}
	if active := f.alarms("active"); len(active) != 1 || active[0].ObservationStatus != "unhealthy" {
		t.Fatalf("node upkeep changed a site alarm: %+v", active)
	}
	// Disabling alarms for the environment keeps new ones from opening.
	quiet, _ := f.job("quiet")
	if _, err = f.db.PutAlarmSettings(f.ctx, f.p, AlarmScope{Project: "demo", Environment: "development"}, AlarmSettingsInput{}); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE site_checks SET status='up',next_check_at=now() WHERE id=$1", quiet.ID)
	if err = f.db.RunSiteCheckJobs(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	if f.get(quiet.ID).Check.Status != "down" || len(f.alarms("active")) != 1 {
		t.Fatal("a turned-off alarm opened")
	}
	f.exec("DELETE FROM environments WHERE project='demo' AND name='temporary'")
	if err = f.db.RemovedAlarmResources(f.ctx, "check", "", 0, nil, future.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	if recovered := f.alarms("recovered"); len(recovered) != 1 || recovered[0].Summary != "The check shop was removed; this alarm no longer applies." {
		t.Fatalf("a deleted environment kept its alarm: %+v", f.alarms(""))
	}
}

func TestSiteCheckAlarmReachesScopedPeopleByEmail(t *testing.T) {
	f := newSiteFixture(t)
	if _, err := f.db.PutAlarmSettings(f.ctx, f.p, AlarmScope{Project: "demo"}, AlarmSettingsInput{Enabled: true, HoldSeconds: 3600, EmailEnabled: true}); err != nil {
		t.Fatal(err)
	}
	c := f.site("shop", 1)
	if err := f.db.FinishSiteCheckLook(f.ctx, f.claim(c.ID), lookBad, true); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE identities SET email='operator@example.test',email_verified=true")
	if err := f.db.FanoutAlarmEmail(f.ctx); err != nil {
		t.Fatal(err)
	}
	mail, err := f.db.ClaimAlarmEmail(f.ctx)
	if err != nil || mail == nil || mail.Summary != "shop is down: The site answered with status 503." || mail.ResourceName != "shop" {
		t.Fatalf("mail: %+v %v", mail, err)
	}
	reader := Principal{ID: f.p.ID, Email: "viewer@example.test", CredentialType: "browser", Permissions: []string{"deployments:read"}, ProjectRoles: []ProjectRole{{Project: "demo", Role: "viewer"}}}
	page, err := f.db.Alarms(f.ctx, reader, AlarmScope{Project: "demo"}, "active", "", 25)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("a project viewer cannot see the alarm: %+v %v", page, err)
	}
	if _, err = f.db.ReadAlarm(f.ctx, reader, page.Items[0].ID, true); err != nil {
		t.Fatal(err)
	}
	other := reader
	other.ProjectRoles = []ProjectRole{{Project: "other", Role: "viewer"}}
	if page, err = f.db.Alarms(f.ctx, other, AlarmScope{}, "", "", 25); err != nil || len(page.Items) != 0 {
		t.Fatalf("the alarm leaked: %+v %v", page, err)
	}
}

func TestSiteCheckPruneKeepsRecentAndOpenHistory(t *testing.T) {
	f := newSiteFixture(t)
	c := f.site("shop", 1)
	f.exec("INSERT INTO site_check_days(check_id,day,successes) SELECT $1,(now() AT TIME ZONE 'UTC')::date-n,1 FROM unnest(ARRAY[0,89,91,400]) n", c.ID)
	f.exec("INSERT INTO site_check_outages(check_id,started_at,ended_at,reason) VALUES($1,now()-interval '200 days',now()-interval '199 days','old'),($1,now()-interval '95 days',now()-interval '1 day','recent'),($1,now()-interval '300 days',NULL,'open')", c.ID)
	if err := f.db.PruneSiteChecks(f.ctx); err != nil {
		t.Fatal(err)
	}
	d := f.get(c.ID)
	if len(d.Days) != 2 || d.Days[0].Day > d.Days[1].Day || len(d.Outages) != 2 || d.Outages[0].Reason != "recent" || d.Outages[1].Reason != "open" {
		t.Fatalf("%+v", d)
	}
}
