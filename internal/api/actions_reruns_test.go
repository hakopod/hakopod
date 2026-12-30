package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/actions"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

// rerunGitHub is the part of the GitHub API that reruns use. A rerun of a run
// that is still going is refused with the same 403 as a missing permission.
type rerunGitHub struct {
	repositories []string
	runs         map[int64]*rerunRun
	asked        []string // accepted reruns
	repeated     []any    // IDs of the jobs they ran again
	calls        []string
	noWrite      bool // no Actions write permission
	noRead       bool
	broken       int  // the next reruns answer 502
	loseAnswer   bool // the next rerun is accepted, but its answer is lost
	stale        bool // runs still show the attempt before the rerun
	next         int64
	latency      func(*http.Request) time.Duration
	statuses     map[string]int // other answers by path prefix
	old          []string       // repositories nobody pushed to for months
}
type rerunRun struct {
	repository, status, conclusion string
	attempt                        int64
	updated                        time.Time
	jobs                           []map[string]any
	workflow                       int64 // its own by default
	event, sha                     string
}

func (g *rerunGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api.github.com" {
		return nil, errors.New("unexpected host")
	}
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	if g.latency != nil {
		select {
		case <-time.After(g.latency(r)):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	status, body := g.answer(r)
	if status == 0 {
		return nil, errors.New("connection lost")
	}
	data, _ := json.Marshal(body)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(data))), Request: r}, nil
}

func (g *rerunGitHub) answer(r *http.Request) (int, any) {
	refused := map[string]string{"message": "provider text that must not be kept"}
	if g.noRead {
		return 403, refused
	}
	for prefix, status := range g.statuses {
		if strings.HasPrefix(r.URL.Path, prefix) {
			return status, refused
		}
	}
	page := func(list []any) []any {
		size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		from := min(len(list), max(0, n-1)*size)
		return list[from:min(len(list), from+size)]
	}
	show := func(id int64, run *rerunRun) map[string]any {
		attempt, status, conclusion := run.attempt, run.status, run.conclusion
		if g.stale && attempt > 1 {
			attempt, status, conclusion = attempt-1, "queued", ""
		}
		workflow, event, sha := run.workflow, run.event, run.sha
		if workflow == 0 {
			workflow = id
		}
		if event == "" {
			event = "push"
		}
		if sha == "" {
			sha = fmt.Sprint("commit-", id)
		}
		return map[string]any{"id": id, "run_attempt": attempt, "status": status, "conclusion": conclusion, "updated_at": run.updated,
			"workflow_id": workflow, "event": event, "head_branch": "main", "head_sha": sha, "run_number": id, "created_at": time.Now().Add(-time.Hour), "head_repository": map[string]any{"id": 5}}
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if parts[0] == "orgs" {
		out := []any{}
		for _, name := range g.repositories {
			out = append(out, map[string]any{"full_name": name, "pushed_at": time.Now()})
		}
		for _, name := range g.old {
			out = append(out, map[string]any{"full_name": name, "pushed_at": time.Now().AddDate(0, -6, 0)})
		}
		return 200, out
	}
	repository, parts := parts[1]+"/"+parts[2], parts[4:]
	if len(parts) == 1 || parts[0] == "workflows" {
		out := []any{}
		for _, id := range slices.Backward(slices.Sorted(maps.Keys(g.runs))) {
			run := g.runs[id]
			if run.repository != repository {
				continue
			}
			if v := show(id, run); len(parts) == 1 || fmt.Sprint(v["workflow_id"]) == parts[1] && v["event"] == r.URL.Query().Get("event") && v["head_branch"] == r.URL.Query().Get("branch") {
				out = append(out, v)
			}
		}
		return 200, map[string]any{"workflow_runs": page(out)}
	}
	id, _ := strconv.ParseInt(parts[1], 10, 64)
	accept := func(run *rerunRun, name string, again func(map[string]any) bool) (int, any) {
		if g.noWrite || run.status != "completed" {
			return 403, refused
		}
		if g.broken > 0 {
			g.broken--
			return 502, refused
		}
		g.asked = append(g.asked, name)
		run.attempt++
		run.status, run.conclusion, run.updated = "queued", "", time.Now()
		for _, j := range slices.Clone(run.jobs) {
			if j["run_attempt"] == run.attempt-1 && again(j) {
				g.addJob(run, "", "queued", "")["labels"] = j["labels"]
				g.repeated = append(g.repeated, j["id"])
			}
		}
		if g.loseAnswer {
			g.loseAnswer = false
			return 0, nil
		}
		return 201, map[string]any{}
	}
	if parts[0] == "jobs" {
		for _, run := range g.runs {
			for _, j := range run.jobs {
				if j["id"] == id && run.repository == repository {
					return accept(run, fmt.Sprintf("job %d", id), func(other map[string]any) bool { return other["id"] == id })
				}
			}
		}
		return 404, refused
	}
	run := g.runs[id]
	if run == nil || run.repository != repository {
		return 404, refused
	}
	switch {
	case len(parts) == 2:
		return 200, show(id, run)
	case parts[2] == "rerun-failed-jobs":
		return accept(run, fmt.Sprintf("run %d", id), func(j map[string]any) bool { return j["conclusion"] == "failure" || j["conclusion"] == "cancelled" })
	}
	out := []any{}
	for _, j := range run.jobs {
		if parts[2] == "jobs" || fmt.Sprint(j["run_attempt"]) == parts[3] {
			out = append(out, j)
		}
	}
	return 200, map[string]any{"jobs": page(out)}
}

func (g *rerunGitHub) addJob(run *rerunRun, runner, status, conclusion string) map[string]any {
	g.next++
	j := map[string]any{"id": 1000 + g.next, "run_id": 0, "run_attempt": run.attempt, "status": status, "conclusion": conclusion, "runner_id": 0, "runner_name": runner, "labels": []string{"hakopod"},
		"started_at": time.Now().Add(-10 * time.Minute), "completed_at": time.Now().Add(-5 * time.Minute)}
	run.jobs = append(run.jobs, j)
	return j
}

type rerunHarness struct {
	*testing.T
	s     *Server
	f     *actionsFake
	cloud *vmFake
	gh    *rerunGitHub
	pool  store.ActionsPool
	now   time.Time // the request budget's clock
	paid  actions.RequestBudget
}

func newRerunHarness(t *testing.T, replicas int32) *rerunHarness {
	s, f, cloud, p := vmHarness(t, replicas)
	setCapacity(t, s, func(c *store.ActionsCapacity) { c.MaxInstances = 10 })
	gh := &rerunGitHub{runs: map[int64]*rerunRun{}}
	old := http.DefaultTransport
	http.DefaultTransport = gh
	t.Cleanup(func() { http.DefaultTransport = old })
	h := &rerunHarness{T: t, s: s, f: f, cloud: cloud, gh: gh, pool: p, now: time.Now()}
	h.paid = actions.NewRequestBudget(func() time.Time { return h.now })
	s.actionsClient = func(string) (runnerProvider, error) {
		client, err := actions.NewWithBudget("control-plane-fixture-only", &h.paid)
		return jitFake{f, client}, err
	}
	return h
}

func (h *rerunHarness) exec(query string, args ...any) {
	h.Helper()
	if _, err := h.s.Store.Pool.Exec(context.Background(), query, args...); err != nil {
		h.Fatal(err)
	}
}

func (h *rerunHarness) configure(change func(*store.ActionsPool)) {
	h.Helper()
	change(&h.pool)
	h.exec(`UPDATE actions_pools SET config=$1,removed=$2`, store.JSON(h.pool.Config), h.pool.Removed)
}

func (h *rerunHarness) reconcile() {
	h.Helper()
	for range 4 {
		_ = h.s.reconcileActionsPool(context.Background(), actionsTarget(h.pool), h.pool)
	}
}

// runners starts the pool's runners; busy ones are seen running a job.
func (h *rerunHarness) runners(busy bool) []store.ActionsSlot {
	h.Helper()
	h.reconcile()
	for _, i := range h.cloud.instances {
		if i.State == "pending" {
			i.State = "running"
		}
	}
	for id, r := range h.f.runners {
		r.Busy = busy
		h.f.runners[id] = r
	}
	h.reconcile()
	slots, err := h.s.Store.ActionsSlots(context.Background(), h.pool.ApplicationID, h.pool.Service)
	if err != nil || len(slots) == 0 {
		h.Fatal(slots, err)
	}
	return slots
}

// job puts a job of a run on a slot's runner.
func (h *rerunHarness) job(run int64, slot store.ActionsSlot, status, conclusion string) map[string]any {
	if h.gh.runs[run] == nil {
		h.gh.runs[run] = &rerunRun{repository: "team/repo", status: "in_progress", attempt: 1, updated: time.Now()}
	}
	j := h.gh.addJob(h.gh.runs[run], "hakopod-"+slot.ID, status, conclusion)
	j["runner_id"] = slot.RunnerID
	return j
}

func (h *rerunHarness) end(run int64, conclusion string) {
	h.gh.runs[run].status, h.gh.runs[run].conclusion, h.gh.runs[run].updated = "completed", conclusion, time.Now()
}

// reclaim takes the slots' VMs away; the pool records it and cleans up.
func (h *rerunHarness) reclaim(slots ...store.ActionsSlot) {
	h.Helper()
	for _, v := range slots {
		h.cloud.instances[v.InstanceID].State, h.cloud.instances[v.InstanceID].StateReason = "terminated", "Server.SpotInstanceTermination"
		delete(h.f.runners, v.RunnerID)
	}
	h.reconcile()
	for _, v := range slots {
		if left, err := h.s.Store.ActionsSlot(context.Background(), v.ID); err != nil || left != nil {
			h.Fatal("the reclaimed slot was not cleaned up", err)
		}
	}
}

func (h *rerunHarness) webhook(action string, run int64, job map[string]any) {
	h.Helper()
	body := store.JSON(map[string]any{"action": action, "repository": map[string]any{"full_name": h.gh.runs[run].repository}, "workflow_job": map[string]any{
		"id": job["id"], "labels": job["labels"], "run_id": run, "run_attempt": job["run_attempt"], "conclusion": job["conclusion"], "runner_name": job["runner_name"], "runner_id": job["runner_id"]}})
	if err := h.s.recordActionsJob(context.Background(), defaultGitConnection("github"), body); err != nil {
		h.Fatal(err)
	}
}

// pass makes everything due and runs the rerun worker.
func (h *rerunHarness) pass(times int) {
	h.Helper()
	for range times {
		h.exec(`UPDATE actions_evictions SET next_check_at=now() WHERE next_check_at IS NOT NULL`)
		h.now = h.now.Add(30 * time.Second)
		h.s.rerunLostJobs(context.Background())
	}
}

// tick is one pass 30 seconds later; only what is due by then is checked.
func (h *rerunHarness) tick(times int) {
	h.Helper()
	for range times {
		h.exec(`UPDATE actions_evictions SET next_check_at=next_check_at-interval '30 seconds'`)
		h.now = h.now.Add(30 * time.Second)
		h.s.rerunLostJobs(context.Background())
	}
}

// addPool adds a second pool to the application.
func (h *rerunHarness) addPool(service string, change func(*spec.Actions)) store.ActionsPool {
	h.Helper()
	p := h.pool
	a := *p.Config.Actions
	change(&a)
	p.Service, p.Config.Actions = service, &a
	h.exec(`INSERT INTO actions_pools SELECT (jsonb_populate_record(p,jsonb_build_object('service',$1::text,'config',$2::jsonb))).* FROM actions_pools p WHERE service=$3`, service, store.JSON(p.Config), h.pool.Service)
	return p
}

// lose records the interruption of a runner that is already cleaned up. id is
// one hex digit; the runner's slot repeats it.
func (h *rerunHarness) lose(p store.ActionsPool, id string, busy bool) store.ActionsSlot {
	h.Helper()
	slot := store.ActionsSlot{ID: strings.Repeat(id, 32), ApplicationID: p.ApplicationID, Service: p.Service, Config: p.Config, RunnerID: 900, CreatedAt: time.Now().Add(-10 * time.Minute)}
	if err := h.s.Store.RecordActionsEviction(h.Context(), slot, "aws-spot", "i-"+id, "c7i.xlarge"); err != nil {
		h.Fatal(err)
	}
	h.exec(`UPDATE actions_evictions SET job_seen=$2 WHERE slot_id=$1`, slot.ID, busy)
	return slot
}

func (h *rerunHarness) stateOf(slot store.ActionsSlot) (state, reason string) {
	h.Helper()
	if err := h.s.Store.Pool.QueryRow(h.Context(), `SELECT state,rerun_error FROM actions_evictions WHERE slot_id=$1`, slot.ID).Scan(&state, &reason); err != nil {
		h.Fatal(err)
	}
	return state, reason
}

func (h *rerunHarness) wantSlot(slot store.ActionsSlot, want, reason string) {
	h.Helper()
	if state, text := h.stateOf(slot); state != want || !strings.Contains(text, reason) {
		h.Fatalf("%s: state %q (%s), want %q (%s); calls %v", slot.Service, state, text, want, reason, h.gh.calls)
	}
}

func jobName(job map[string]any) string { return fmt.Sprintf("job %d", job["id"]) }

func (h *rerunHarness) age(by string) {
	h.Helper()
	h.exec(`UPDATE actions_evictions SET evicted_at=evicted_at-$1::interval,slot_created_at=slot_created_at-$1::interval,requested_at=requested_at-$1::interval`, by)
}

func (h *rerunHarness) wantAsked(want ...string) {
	h.Helper()
	if !slices.Equal(h.gh.asked, want) {
		h.Fatalf("reruns %v, want %v; calls %v", h.gh.asked, want, h.gh.calls)
	}
}

func (h *rerunHarness) wantState(want string) store.ActionsEviction {
	h.Helper()
	evictions, err := h.s.Store.ActionsEvictions(context.Background(), h.pool.ApplicationID, h.pool.Service)
	if err != nil || len(evictions) == 0 {
		h.Fatal(evictions, err)
	}
	for _, e := range evictions {
		if e.State != want {
			h.Fatalf("state %q (%s), want %q", e.State, e.RerunError, want)
		}
	}
	return evictions[0]
}

func (h *rerunHarness) alarms(status string) []store.Alarm {
	h.Helper()
	list, err := h.s.Store.Alarms(context.Background(), store.Principal{ID: "root", Admin: true, Permissions: []string{"admin"}}, store.AlarmScope{}, status, "", 50)
	if err != nil {
		h.Fatal(err)
	}
	return list.Items
}

func (h *rerunHarness) wantQuiet() {
	h.Helper()
	if a := h.alarms(""); len(a) != 0 {
		h.Fatalf("unexpected alarm: %+v", a)
	}
}

func TestSpotRerunWithoutWebhook(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	job := h.job(77, slot, "completed", "failure")
	h.job(78, store.ActionsSlot{ID: strings.Repeat("a", 32)}, "completed", "failure") // another pool's failure
	h.end(77, "failure")
	h.end(78, "failure")
	h.reclaim(slot)
	h.pass(3)
	h.wantAsked(fmt.Sprintf("job %d", job["id"]))
	if e := h.wantState("rerun"); e.RunID != 77 || e.RunAttempt != 1 || e.RerunAt == nil {
		t.Fatalf("%+v", e)
	}
	h.wantQuiet()
	// The replacement already started on spot; the next launch is on-demand.
	launches := len(h.cloud.launches)
	for _, i := range h.cloud.instances {
		i.State = "terminated"
	}
	h.reconcile()
	if len(h.cloud.launches) != launches+1 || h.cloud.launches[launches].Spot {
		t.Fatal("the rerun did not get an on-demand launch")
	}
}

func TestSpotRerunWithoutWebhookInOrganizationPool(t *testing.T) {
	h := newRerunHarness(t, 1)
	h.configure(func(p *store.ActionsPool) {
		p.Config.Actions.Repository, p.Config.Actions.Organization = "", "team"
	})
	slot := h.runners(true)[0]
	for n := range 12 {
		h.gh.repositories = append(h.gh.repositories, fmt.Sprintf("team/other-%d", n))
		h.gh.runs[int64(100+n)] = &rerunRun{repository: fmt.Sprintf("team/other-%d", n), status: "completed", conclusion: "failure", attempt: 1, updated: time.Now()}
	}
	h.gh.repositories = append(h.gh.repositories, "team/repo", "elsewhere/repo")
	job := h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.reclaim(slot)
	before := len(h.gh.calls)
	h.pass(1)
	if made := len(h.gh.calls) - before; made > rerunSearchCalls {
		t.Fatal("one pass made too many requests", made)
	}
	h.wantState("searching")
	h.pass(5) // the search continues where it stopped
	h.wantAsked(fmt.Sprintf("job %d", job["id"]))
	h.wantState("rerun")
	if slices.ContainsFunc(h.gh.calls, func(c string) bool { return strings.Contains(c, "elsewhere") }) {
		t.Fatal("searched a repository outside the organization")
	}
}

func TestSpotRerunWebhookBeforeReclaimIsKnown(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	job := h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.webhook("completed", 77, job) // the cloud still shows the VM running
	h.pass(1)
	h.wantAsked()
	h.reclaim(slot)
	h.pass(3)
	h.wantAsked(fmt.Sprintf("job %d", job["id"]))
	h.wantState("rerun")
}

func TestSpotRerunWaitsForTheRun(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	job := h.job(77, slot, "completed", "failure") // a sibling job still runs
	h.reclaim(slot)
	h.webhook("completed", 77, job)
	h.pass(4)
	h.wantAsked()
	h.wantState("waiting")
	h.end(77, "failure")
	h.gh.stale = true // right after the rerun GitHub still shows the old attempt
	h.pass(4)
	h.wantAsked(fmt.Sprintf("job %d", job["id"]))
	h.wantState("rerun")
	h.wantQuiet()
	if slices.Contains(h.gh.calls[:len(h.gh.calls)-1], "POST /repos/team/repo/actions/runs/77/rerun-failed-jobs") {
		t.Fatal("asked while the run was going")
	}
}

func TestSpotRerunRefusedRaisesAlarm(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.reclaim(slot)
	h.gh.noWrite = true
	h.pass(6)
	h.wantAsked()
	e := h.wantState("failed")
	if !strings.Contains(e.RerunError, "HTTP 403") || !strings.Contains(e.RerunError, "Actions read and write permission on team/repo") || strings.Contains(e.RerunError, "provider text") {
		t.Fatal(e.RerunError)
	}
	posts := 0
	for _, c := range h.gh.calls {
		if strings.HasPrefix(c, "POST") {
			posts++
		}
	}
	if posts != rerunRefusalLimit {
		t.Fatal("a refusal is final after a second look", posts)
	}
	active := h.alarms("active")
	if len(active) != 1 || !strings.Contains(active[0].Summary, "team/repo run 77") || !strings.Contains(active[0].Summary, "permission") ||
		active[0].Project != "tenant-a" || active[0].Environment != "production" || active[0].Service != "runner" || active[0].ObservationStatus != "unhealthy" {
		t.Fatalf("%+v", active)
	}
	// The alarm follows the pool's scope, and is no incident for agent policies.
	reader := store.Principal{ID: "reader", Permissions: []string{"deployments:read"}, IdentityPermissions: []string{"deployments:read"}, Project: "tenant-b"}
	if list, err := h.s.Store.Alarms(t.Context(), reader, store.AlarmScope{}, "", "", 50); err != nil || len(list.Items) != 0 {
		t.Fatal("another project sees the alarm", list, err)
	}
	reader.Project = "tenant-a"
	if list, err := h.s.Store.Alarms(t.Context(), reader, store.AlarmScope{}, "", "", 50); err != nil || len(list.Items) != 1 {
		t.Fatal("the pool's project does not see the alarm", list, err)
	}
	if _, incident, err := h.s.Store.AgentAccessContext(t.Context(), "root", "tenant-a", "production"); err != nil || incident {
		t.Fatal("a lost job opened the incident exception", err)
	}
	// Somebody fixes it by rerunning the job.
	h.gh.runs[77].attempt = 2
	h.pass(1)
	h.wantState("already_rerun")
	if a := h.alarms("recovered"); len(a) != 1 || a[0].Summary != "The run was rerun." || a[0].ObservationStatus != "healthy" {
		t.Fatalf("%+v", a)
	}
	h.wantAsked()
}

func TestSpotRerunAlarmEndsAfterAWeek(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.reclaim(slot)
	h.gh.noWrite = true
	h.pass(4)
	if len(h.alarms("active")) != 1 {
		t.Fatal("no alarm")
	}
	h.exec(`UPDATE actions_evictions SET alarm_until=now(),rerun_at=now()-interval '8 days'`)
	h.pass(2)
	if a := h.alarms("active"); len(a) != 0 {
		t.Fatalf("%+v", a)
	}
	if a := h.alarms("recovered"); len(a) != 1 || a[0].ObservationStatus != "unknown" {
		t.Fatalf("%+v", a)
	}
}

func TestSpotRerunTransientErrorThenSuccess(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	job := h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.reclaim(slot)
	h.gh.broken = 1
	h.pass(2)
	h.wantAsked()
	h.wantState("waiting")
	h.age("3 minutes") // the claim of an unanswered request is over
	h.pass(1)
	h.wantAsked(fmt.Sprintf("job %d", job["id"]))
	h.wantState("rerun")
	h.wantQuiet()
}

func TestSpotRerunGivesUpWithAnAlarm(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.reclaim(slot)
	h.gh.broken = 100
	for range rerunFailureLimit + 2 {
		h.now = h.now.Add(20 * time.Minute) // past the budget's pause
		h.pass(1)
		h.exec(`UPDATE actions_evictions SET requested_at=requested_at-interval '3 minutes'`)
	}
	h.wantState("failed")
	if len(h.alarms("active")) != 1 {
		t.Fatal("nobody was told")
	}
}

// The process stops, or the connection breaks, between the claim and GitHub's
// answer. Neither may lose the rerun or cause a second one.
func TestSpotRerunSurvivesALostAnswer(t *testing.T) {
	for name, landed := range map[string]bool{"request arrived": true, "request never sent": false} {
		t.Run(name, func(t *testing.T) {
			h := newRerunHarness(t, 1)
			slot := h.runners(true)[0]
			job := h.job(77, slot, "completed", "failure")
			h.end(77, "failure")
			h.reclaim(slot)
			want := fmt.Sprintf("job %d", job["id"])
			if landed {
				h.gh.loseAnswer = true
				h.pass(2)
			} else {
				h.pass(0)
				h.webhook("completed", 77, job)
				h.exec(`UPDATE actions_evictions SET requested_at=now()`)
				h.pass(2)
				h.wantAsked() // too early to tell
				h.age("3 minutes")
			}
			h.pass(3)
			h.wantAsked(want)
			h.wantState("rerun")
			var grants int
			if err := h.s.Store.Pool.QueryRow(t.Context(), `SELECT on_demand_launches FROM actions_pools`).Scan(&grants); err != nil || grants != 1 {
				t.Fatal("on-demand grant", grants, err)
			}
		})
	}
}

func TestSpotRerunLeavesOtherRunsAlone(t *testing.T) {
	for _, c := range []struct {
		name, state string
		busy        bool
		prepare     func(*rerunHarness, store.ActionsSlot)
	}{
		{"rerun by a person", "already_rerun", true, func(h *rerunHarness, v store.ActionsSlot) {
			h.job(77, v, "completed", "failure")
			h.gh.runs[77].attempt = 2
			h.gh.addJob(h.gh.runs[77], "", "queued", "")
		}},
		{"run cancelled by a person", "cancelled", true, func(h *rerunHarness, v store.ActionsSlot) {
			h.job(77, v, "completed", "cancelled")
			h.end(77, "cancelled")
		}},
		{"job finished in time", "finished", true, func(h *rerunHarness, v store.ActionsSlot) {
			h.job(77, v, "completed", "success")
			h.gh.addJob(h.gh.runs[77], "GitHub Actions 1", "completed", "failure")
			h.end(77, "failure")
		}},
		{"idle runner", "no_job", false, func(h *rerunHarness, v store.ActionsSlot) {
			h.job(77, store.ActionsSlot{ID: strings.Repeat("b", 32)}, "completed", "failure")
			h.end(77, "failure")
		}},
		{"idle runner without read permission", "unchecked", false, func(h *rerunHarness, v store.ActionsSlot) { h.gh.noRead = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRerunHarness(t, 1)
			slot := h.runners(c.busy)[0]
			c.prepare(h, slot)
			h.reclaim(slot)
			h.age("5 minutes")
			h.pass(4)
			h.wantAsked()
			h.wantState(c.state)
			h.wantQuiet()
			before := len(h.gh.calls)
			h.pass(2)
			if len(h.gh.calls) != before {
				t.Fatal("kept asking GitHub", h.gh.calls[before:])
			}
		})
	}
}

// A job cancelled on its own, in a run nobody cancelled, was lost.
func TestSpotRerunOfACancelledJob(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	job := h.job(77, slot, "completed", "cancelled")
	h.end(77, "failure")
	h.reclaim(slot)
	h.webhook("completed", 77, job)
	h.pass(1)
	h.wantAsked(fmt.Sprintf("job %d", job["id"]))
}

// The runner's VM was not reclaimed, so the job failed on its own.
func TestSpotRerunIgnoresAFailureOfTheJob(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	job := h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.cloud.instances[slot.InstanceID].State = "terminated"
	delete(h.f.runners, slot.RunnerID)
	h.webhook("completed", 77, job)
	h.reconcile()
	h.pass(3)
	h.wantAsked()
	h.wantQuiet()
	if e, err := h.s.Store.ActionsEvictions(t.Context(), h.pool.ApplicationID, h.pool.Service); err != nil || len(e) != 0 {
		t.Fatal(e, err)
	}
}

func TestSpotRerunOfTwoJobsInOneRun(t *testing.T) {
	h := newRerunHarness(t, 2)
	slots := h.runners(true)
	if len(slots) != 2 {
		t.Fatal(slots)
	}
	first := h.job(77, slots[0], "completed", "failure")
	h.job(77, slots[1], "completed", "failure")
	h.end(77, "failure")
	// The second VM's reclaim is not known yet: a rerun of only the first
	// job would shut the second one out.
	h.cloud.instances[slots[0].InstanceID].State, h.cloud.instances[slots[0].InstanceID].StateReason = "terminated", "Server.SpotInstanceTermination"
	h.webhook("completed", 77, first)
	h.pass(2)
	h.wantAsked()
	h.reclaim(slots...)
	h.pass(2)
	h.wantAsked("run 77")
	h.wantState("rerun")
	var grants int
	if err := h.s.Store.Pool.QueryRow(t.Context(), `SELECT on_demand_launches FROM actions_pools`).Scan(&grants); err != nil || grants != 2 {
		t.Fatal("one on-demand launch per lost job", grants, err)
	}
}

func TestSpotRerunStopsAtSpotRetries(t *testing.T) {
	h := newRerunHarness(t, 1)
	one := int64(1)
	h.configure(func(p *store.ActionsPool) { p.Config.Actions.SpotRetries = &one })
	for attempt := range 2 {
		slot := h.runners(true)[0]
		job := h.job(77, slot, "completed", "failure")
		h.end(77, "failure")
		h.reclaim(slot)
		h.webhook("completed", 77, job)
		h.pass(3)
		if len(h.gh.asked) != 1 {
			t.Fatal("attempt", attempt+1, h.gh.asked)
		}
	}
	active := h.alarms("active")
	if len(active) != 1 || !strings.Contains(active[0].Summary, "already used its 1 automatic reruns") {
		t.Fatalf("%+v", active)
	}
}

func TestSpotRerunTellsWhenTheJobIsNotFound(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	h.reclaim(slot)
	h.pass(2)
	h.wantState("searching")
	h.wantQuiet()
	h.age("2 hours")
	h.pass(1)
	h.wantState("failed")
	if a := h.alarms("active"); len(a) != 1 || !strings.Contains(a[0].Summary, "could not find the job") || !strings.Contains(a[0].Summary, "team/repo") {
		t.Fatalf("%+v", a)
	}
}

// Without a webhook nothing tells a scale-to-zero pool that the rerun is queued.
func TestSpotRerunStartsARunnerInAScaleToZeroPool(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(true)[0]
	h.configure(func(p *store.ActionsPool) { p.Config.Actions.IdleSeconds = 60 })
	job := h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.reclaim(slot)
	h.exec(`UPDATE actions_pools SET active_at=now()-interval '1 hour'`)
	launches := len(h.cloud.launches)
	h.reconcile()
	if len(h.cloud.launches) != launches {
		t.Fatal("an idle pool started a runner")
	}
	h.pass(3)
	h.wantAsked(fmt.Sprintf("job %d", job["id"]))
	h.reconcile()
	if len(h.cloud.launches) != launches+1 || h.cloud.launches[launches].Spot {
		t.Fatal("the rerun got no on-demand runner", len(h.cloud.launches)-launches)
	}
	// Once the job runs, it is no longer demand; the pool can go to zero.
	jobs := h.gh.runs[77].jobs
	jobs[len(jobs)-1]["status"] = "in_progress"
	h.gh.runs[77].status = "in_progress"
	h.pass(1)
	var demand int
	if err := h.s.Store.Pool.QueryRow(t.Context(), `SELECT count(*) FROM actions_demand`).Scan(&demand); err != nil || demand != 0 {
		t.Fatal(demand, err)
	}
	h.end(77, "success")
	h.pass(1)
	before := len(h.gh.calls)
	h.pass(1)
	if len(h.gh.calls) != before {
		t.Fatal("kept following a finished rerun")
	}
}

// A pause that another request with the same credential caused is not GitHub's
// answer to this one, and a rate limit is not a missing permission.
func TestSpotRerunRefusalIsGitHubsOwnAnswer(t *testing.T) {
	budget := actions.NewRequestBudget(nil)
	client, err := actions.NewWithBudget("control-plane-fixture-only", &budget)
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{"Retry-After": {"60"}}
	old := http.DefaultTransport
	http.DefaultTransport = actionsTestTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Header: header, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
	})
	defer func() { http.DefaultTransport = old }()
	ask := func() (bool, error) {
		return askGitHub(t.Context(), func(ctx context.Context) error { return client.RerunFailedJobs(ctx, "team/repo", 1) })
	}
	if asked, err := ask(); !asked || err == nil || rerunRefusal(err) != 0 {
		t.Fatal("a rate limit reads as a refusal", asked, err)
	}
	if asked, err := ask(); asked || err == nil || rerunRefusal(err) != 0 {
		t.Fatal("a paused credential reads as a refusal", asked, err)
	}
	header = http.Header{}
	budget = actions.NewRequestBudget(nil)
	if asked, err := ask(); !asked || rerunRefusal(err) != 403 {
		t.Fatal("a refusal is not recognised", asked, err)
	}
}

// A slow GitHub must not stop a search from getting further.
func TestSpotRerunSlowSearchKeepsItsProgress(t *testing.T) {
	h := newRerunHarness(t, 1)
	shortRerunTimes(t)
	h.gh.latency = func(*http.Request) time.Duration { return 80 * time.Millisecond }
	slot := h.lose(h.pool, "a", true)
	job := h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	for run := range int64(8) { // newer runs with many jobs are read first
		for range 250 {
			h.job(100+run, store.ActionsSlot{ID: "other"}, "completed", "failure")
		}
		h.end(100+run, "failure")
	}
	h.tick(3)
	h.wantAsked()
	h.tick(40)
	h.wantAsked(jobName(job))
}

// Neither may one pool's slow search keep other pools and alarms waiting.
func TestSpotRerunSlowPoolDoesNotStarveOthers(t *testing.T) {
	h := newRerunHarness(t, 1)
	shortRerunTimes(t)
	h.gh.latency = func(r *http.Request) time.Duration {
		if strings.HasPrefix(r.URL.Path, "/repos/team/repo/") {
			return time.Second
		}
		return 0
	}
	other := h.addPool("other", func(a *spec.Actions) { a.Repository = "team/other" })
	off := int64(0)
	quiet := h.addPool("quiet", func(a *spec.Actions) { a.Repository, a.SpotRetries = "team/other", &off })
	stuck := h.lose(h.pool, "a", true)
	h.exec(`UPDATE actions_evictions SET next_check_at=now()-interval '1 hour'`)
	h.gh.runs[80] = &rerunRun{repository: "team/other", attempt: 1}
	h.gh.runs[81] = &rerunRun{repository: "team/other", attempt: 1}
	job := h.job(80, h.lose(other, "b", true), "completed", "failure")
	h.job(81, h.lose(quiet, "c", true), "completed", "failure")
	h.end(80, "failure")
	h.end(81, "failure")
	h.tick(12)
	h.wantAsked(jobName(job))
	if len(h.alarms("active")) != 1 {
		t.Fatal("the slow pool kept the alarm waiting")
	}
	h.exec(`UPDATE actions_evictions SET evicted_at=now()-interval '4 hours' WHERE slot_id=$1`, stuck.ID)
	h.tick(4)
	h.wantSlot(stuck, "failed", "no usable answer")
}

// GitHub's "rerun failed jobs" does not know pools. A job of a pool that opted
// out, or has no reruns left, must not be repeated by it.
func TestSpotRerunRespectsEveryPoolOfTheRun(t *testing.T) {
	off, one := int64(0), int64(1)
	for _, c := range []struct {
		name    string
		retries *int64
		prepare func(h *rerunHarness, deploys store.ActionsPool) map[string]any // the deploy job
		alarms  int
	}{
		{"opted out and lost", &off, func(h *rerunHarness, deploys store.ActionsPool) map[string]any {
			return h.job(77, h.lose(deploys, "d", true), "completed", "failure")
		}, 1},
		{"no reruns left", &one, func(h *rerunHarness, deploys store.ActionsPool) map[string]any {
			h.lose(deploys, "e", true)
			h.exec(`UPDATE actions_evictions SET state='rerun',next_check_at=NULL,repository='team/repo',run_id=77,run_attempt=1`)
			h.gh.runs[77] = &rerunRun{repository: "team/repo", attempt: 2}
			return h.job(77, h.lose(deploys, "d", true), "completed", "failure")
		}, 1},
		{"opted out and failed by itself", &off, func(h *rerunHarness, deploys store.ActionsPool) map[string]any {
			h.job(77, h.lose(h.pool, "e", true), "completed", "failure") // two lost jobs: one rerun cannot take both
			return h.job(77, store.ActionsSlot{ID: strings.Repeat("d", 32)}, "completed", "failure")
		}, 1},
		{"opted out and lost in an earlier attempt", &off, func(h *rerunHarness, deploys store.ActionsPool) map[string]any {
			deploy := h.job(77, h.lose(deploys, "d", true), "completed", "failure")
			deploy["labels"] = []string{"deploys"}
			h.exec(`UPDATE actions_evictions SET state='failed',next_check_at=NULL,repository='team/repo',run_id=77,run_attempt=1`)
			h.gh.runs[77].attempt = 2
			h.job(77, h.lose(h.pool, "e", true), "completed", "failure")
			return deploy
		}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRerunHarness(t, 1)
			deploys := h.addPool("deploys", func(a *spec.Actions) { a.Labels, a.SpotRetries = []string{"deploys"}, c.retries })
			deploy := c.prepare(h, deploys)
			deploy["labels"] = []string{"deploys"}
			slot := h.lose(h.pool, "a", true)
			h.job(77, slot, "completed", "failure")
			h.end(77, "failure")
			h.pass(6)
			if len(h.gh.asked) != 1 || !strings.HasPrefix(h.gh.asked[0], "job ") || slices.Contains(h.gh.repeated, deploy["id"]) {
				t.Fatalf("reruns %v repeated %v; the deploy is %v", h.gh.asked, h.gh.repeated, deploy["id"])
			}
			// Hakopod's own rerun of another job does not end the alarm.
			if a := h.alarms("active"); len(a) != c.alarms || !strings.Contains(a[0].Summary, "Not rerun") {
				t.Fatalf("%+v", a)
			}
		})
	}
}

// The other lost job can belong to a pool of another project.
func TestSpotRerunTellsTheOtherProject(t *testing.T) {
	h := newRerunHarness(t, 1)
	off := int64(0)
	deploys := h.addPool("deploys", func(a *spec.Actions) { a.Labels, a.SpotRetries = []string{"deploys"}, &off })
	h.exec(`UPDATE actions_pools SET project='tenant-b' WHERE service='deploys'`)
	slot, other := h.lose(h.pool, "a", true), h.lose(deploys, "d", true)
	job := h.job(77, slot, "completed", "failure")
	h.job(77, other, "completed", "failure")["labels"] = []string{"deploys"}
	h.end(77, "failure")
	h.webhook("completed", 77, job) // only this one is known so far
	h.pass(4)
	h.wantAsked(jobName(job))
	h.wantSlot(other, "failed", "automatic reruns are off")
	if a := h.alarms("active"); len(a) != 1 || a[0].Project != "tenant-b" {
		t.Fatalf("%+v", a)
	}
}

// One lost matrix job makes GitHub cancel its healthy siblings.
func TestSpotRerunRepeatsSiblingsThatGitHubCancelled(t *testing.T) {
	// sibling is a cancelled job that never started.
	sibling := func(h *rerunHarness, labels ...string) map[string]any {
		j := h.gh.addJob(h.gh.runs[77], "", "completed", "cancelled")
		j["labels"] = labels
		return j
	}
	off := int64(0)
	deploys := func(a *spec.Actions) { a.Labels, a.SpotRetries = []string{"deploys"}, &off }
	for _, c := range []struct {
		name string
		add  func(*rerunHarness)
		all  bool
	}{
		{"cancelled siblings", func(*rerunHarness) {}, true},
		{"a job failed by itself", func(h *rerunHarness) {
			h.gh.addJob(h.gh.runs[77], "GitHub Actions 1", "completed", "failure")["labels"] = []string{"ubuntu-latest"}
		}, false},
		{"a final check reported the lost job", func(h *rerunHarness) {
			j := h.gh.addJob(h.gh.runs[77], "GitHub Actions 1", "completed", "failure")
			j["labels"], j["started_at"] = []string{"ubuntu-latest"}, time.Now().Add(-4*time.Minute)
		}, true},
		{"a final check of a pool that opted out", func(h *rerunHarness) {
			h.addPool("deploys", deploys)
			j := h.gh.addJob(h.gh.runs[77], "", "completed", "failure")
			j["labels"], j["started_at"] = []string{"deploys"}, time.Now().Add(-4*time.Minute)
		}, false},
		{"a cancelled job of a pool that opted out", func(h *rerunHarness) {
			h.addPool("deploys", deploys)
			sibling(h, "deploys")
		}, false},
		{"a cancelled job without labels", func(h *rerunHarness) { sibling(h) }, false},
		{"a runner of Hakopod that no pool explains", func(h *rerunHarness) {
			sibling(h, "gone")["runner_name"] = "hakopod-" + strings.Repeat("9", 32)
		}, false},
		{"another project only claims the job", func(h *rerunHarness) {
			h.addPool("deploys", deploys)
			h.exec(`UPDATE actions_pools SET project='tenant-b' WHERE service='deploys'`)
			sibling(h, "deploys")
		}, true},
		{"another project's pool had a runner here", func(h *rerunHarness) {
			p := h.addPool("deploys", deploys)
			h.exec(`UPDATE actions_pools SET project='tenant-b' WHERE service='deploys'`)
			slot, err := h.s.Store.NewActionsSlot(h.Context(), p)
			if err == nil {
				err = h.s.Store.UpdateActionsSlot(h.Context(), slot.ID, 808, "online")
			}
			if err == nil { // its job is over and the pool is at zero again
				err = h.s.Store.DeleteActionsSlot(h.Context(), slot.ID)
			}
			if err != nil {
				h.Fatal(err)
			}
			sibling(h, "deploys")
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRerunHarness(t, 1)
			job := h.job(77, h.lose(h.pool, "a", true), "completed", "failure")
			h.gh.addJob(h.gh.runs[77], "", "completed", "cancelled") // never started
			h.gh.addJob(h.gh.runs[77], "GitHub Actions 2", "completed", "success")
			c.add(h)
			h.end(77, "failure")
			h.pass(3)
			h.wantState("rerun")
			if c.all {
				h.wantAsked("run 77")
				h.wantQuiet()
				return
			}
			// The run stays red until somebody reruns the cancelled jobs.
			h.wantAsked(jobName(job))
			if a := h.alarms("active"); len(a) != 1 || !strings.Contains(a[0].Summary, "GitHub had cancelled other jobs") {
				t.Fatalf("%+v", a)
			}
			h.pass(2)
			if len(h.alarms("active")) != 1 {
				t.Fatal("Hakopod's own rerun ended the alarm")
			}
			h.gh.runs[77].attempt = 3
			h.pass(1)
			h.wantState("rerun")
			if a := h.alarms("recovered"); len(a) != 1 || a[0].Summary != "The run was rerun." {
				t.Fatalf("%+v", a)
			}
		})
	}
}

// A rerun joins its concurrency group again: it could cancel newer work or put
// an old deploy over a newer one.
func TestSpotRerunLeavesARunWithANewerOne(t *testing.T) {
	for _, c := range []struct {
		name, event, sha, state string
		alarms                  int
	}{
		{"pull request", "pull_request", "", "superseded", 0},
		{"deploy of the same commit with other inputs", "workflow_dispatch", "commit-77", "failed", 1},
		{"push", "push", "", "failed", 1},
		{"same commit", "push", "commit-77", "rerun", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRerunHarness(t, 1)
			slot := h.lose(h.pool, "a", true)
			job := h.job(77, slot, "completed", "failure")
			h.end(77, "failure")
			h.gh.runs[77].workflow, h.gh.runs[77].event = 7, c.event
			h.gh.runs[78] = &rerunRun{repository: "team/repo", status: "in_progress", attempt: 1, updated: time.Now(), workflow: 7, event: c.event, sha: c.sha}
			h.gh.runs[79] = &rerunRun{repository: "team/repo", status: "in_progress", attempt: 1, updated: time.Now(), workflow: 8, event: c.event}
			h.pass(4)
			if c.state == "rerun" {
				h.wantAsked(jobName(job))
				h.wantSlot(slot, "rerun", "")
			} else {
				h.wantAsked()
				h.wantSlot(slot, c.state, "Not rerun: a newer run of this workflow exists")
			}
			if a := h.alarms("active"); len(a) != c.alarms {
				t.Fatalf("%+v", a)
			}
		})
	}
	t.Run("unknown", func(t *testing.T) {
		h := newRerunHarness(t, 1)
		slot := h.lose(h.pool, "a", true)
		job := h.job(77, slot, "completed", "failure")
		h.end(77, "failure")
		h.gh.statuses = map[string]int{"/repos/team/repo/actions/workflows/": 502}
		h.pass(4)
		h.wantAsked() // not blindly
		h.wantSlot(slot, "waiting", "")
		h.gh.statuses = nil
		h.now = h.now.Add(20 * time.Minute)
		h.pass(1)
		h.wantAsked(jobName(job))
	})
}

// Every 403 pauses the credential for all its users, runner registration too.
func TestSpotRerunSearchStopsAtRefusals(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprint("busy ", busy), func(t *testing.T) {
			h := newRerunHarness(t, 1)
			h.configure(func(p *store.ActionsPool) { p.Config.Actions.Repository, p.Config.Actions.Organization = "", "team" })
			for n := range 20 {
				h.gh.repositories = append(h.gh.repositories, fmt.Sprint("team/hidden-", n))
			}
			h.gh.statuses = map[string]int{"/repos/": 403}
			slot := h.lose(h.pool, "a", busy)
			h.age("5 minutes")
			h.tick(60)
			if refused := len(h.gh.calls) - 1; refused > 2 {
				t.Error("refused requests", refused)
			}
			state := "unchecked"
			if busy {
				state = "failed"
			}
			h.wantSlot(slot, state, "HTTP 403")
		})
	}
}

// A pause that others caused is not an answer to this pool.
func TestSpotRerunPauseIsNoFailure(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.lose(h.pool, "a", true)
	job := h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.webhook("completed", 77, job)
	other, err := actions.NewWithBudget("control-plane-fixture-only", &h.paid)
	if err != nil {
		t.Fatal(err)
	}
	h.gh.statuses = map[string]int{"/repos/other/": 429}
	for range rerunFailureLimit + 4 {
		h.now = h.now.Add(20 * time.Minute)
		_ = other.RerunFailedJobs(t.Context(), "other/repo", 1)
		h.pass(1)
	}
	h.wantSlot(slot, "waiting", "")
	h.now = h.now.Add(20 * time.Minute)
	h.pass(1)
	h.wantAsked(jobName(job))
}

// Refusals between good answers pause the credential just the same.
func TestSpotRerunSearchCountsAllRefusals(t *testing.T) {
	h := newRerunHarness(t, 1)
	h.configure(func(p *store.ActionsPool) { p.Config.Actions.Repository, p.Config.Actions.Organization = "", "team" })
	h.gh.statuses = map[string]int{}
	for n := range 20 {
		h.gh.repositories = append(h.gh.repositories, fmt.Sprintf("team/open-%d", n), fmt.Sprintf("team/hidden-%d", n))
	}
	h.gh.statuses["/repos/team/hidden-"] = 403
	slot := h.lose(h.pool, "a", true)
	h.tick(60)
	refused := 0
	for _, c := range h.gh.calls {
		if strings.Contains(c, "hidden") {
			refused++
		}
	}
	if refused > rerunRefusalLimit {
		t.Error("refused requests", refused)
	}
	h.wantSlot(slot, "failed", "HTTP 403")
}

// A run can lose a second VM long after the first.
func TestSpotRerunWaitsForALateSecondVM(t *testing.T) {
	h := newRerunHarness(t, 2)
	slots := h.runners(true)
	first := h.job(77, slots[0], "completed", "failure")
	second := h.job(77, slots[1], "in_progress", "")
	h.reclaim(slots[0])
	h.webhook("completed", 77, first)
	h.pass(1)
	h.age("15 minutes")
	second["status"], second["conclusion"] = "completed", "failure"
	h.end(77, "failure")
	h.pass(2)
	h.wantAsked() // the second VM's interruption is not recorded yet
	h.reclaim(slots[1])
	h.pass(2)
	h.wantAsked("run 77")
	h.wantState("rerun")
	h.wantQuiet()
}

// Even later, Hakopod has already rerun the first job alone.
func TestSpotRerunTellsWhenOnlyAnotherJobWasRerun(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprint("stale ", stale), func(t *testing.T) {
			h := newRerunHarness(t, 2)
			slots := h.runners(true)
			first := h.job(77, slots[0], "completed", "failure")
			h.job(77, slots[1], "completed", "failure")
			h.end(77, "failure")
			h.gh.runs[77].updated = time.Now().Add(-11 * time.Minute)
			h.reclaim(slots[0])
			h.age("15 minutes")
			h.gh.stale = stale
			h.pass(2)
			h.wantAsked(jobName(first))
			h.reclaim(slots[1])
			h.pass(3)
			h.wantAsked(jobName(first))
			h.wantSlot(slots[1], "failed", "reran another lost job of this run")
			if a := h.alarms("active"); len(a) != 1 || !strings.Contains(a[0].Summary, "reran another lost job") {
				t.Fatalf("%+v", a)
			}
			h.gh.stale = false
			h.gh.runs[77].attempt = 3
			h.pass(1)
			h.wantSlot(slots[1], "already_rerun", "")
			if len(h.alarms("recovered")) != 1 {
				t.Fatal("the alarm did not recover")
			}
		})
	}
}

// A job found after a rerun of all failed jobs was part of it.
func TestSpotRerunOfAllCoversALateJob(t *testing.T) {
	h := newRerunHarness(t, 1)
	h.job(77, h.lose(h.pool, "a", true), "completed", "failure")
	h.job(77, h.lose(h.pool, "b", true), "completed", "failure")
	late := store.ActionsSlot{ID: strings.Repeat("c", 32), RunnerID: 900}
	job := h.job(77, late, "completed", "failure")
	h.end(77, "failure")
	h.pass(3)
	h.wantAsked("run 77")
	h.lose(h.pool, "c", true)
	h.webhook("completed", 77, job)
	h.pass(2)
	h.wantAsked("run 77")
	h.wantState("rerun")
	h.wantQuiet()
}

// Only GitHub's yes to one job is a reason to give up on the others.
func TestSpotRerunTriesTheNextJobAfterARefusal(t *testing.T) {
	off := int64(0)
	for _, c := range []struct {
		name   string
		status int
		second func(*rerunHarness) store.ActionsPool
	}{
		{"another pool", 403, func(h *rerunHarness) store.ActionsPool { return h.addPool("second", func(*spec.Actions) {}) }},
		{"the same pool", 404, func(h *rerunHarness) store.ActionsPool { return h.pool }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRerunHarness(t, 1)
			h.addPool("deploys", func(a *spec.Actions) { a.Labels, a.SpotRetries = []string{"deploys"}, &off })
			slot, other := h.lose(h.pool, "a", true), h.lose(c.second(h), "b", true)
			first, second := h.job(77, slot, "completed", "failure"), h.job(77, other, "completed", "failure")
			h.gh.addJob(h.gh.runs[77], "", "completed", "failure")["labels"] = []string{"deploys"}
			h.end(77, "failure")
			h.webhook("completed", 77, first)
			h.gh.statuses = map[string]int{fmt.Sprintf("/repos/team/repo/actions/jobs/%d/", first["id"]): c.status}
			h.exec(`UPDATE actions_evictions SET next_check_at=NULL WHERE slot_id=$1`, other.ID)
			h.s.rerunLostJobs(t.Context()) // refused, and nothing was rerun yet
			h.wantAsked()
			if state, reason := h.stateOf(other); state == "failed" {
				t.Fatal("given up for a rerun that GitHub refused:", reason)
			}
			h.webhook("completed", 77, second)
			h.exec(`UPDATE actions_evictions SET next_check_at=now() WHERE next_check_at IS NULL`)
			for range 5 {
				h.now = h.now.Add(20 * time.Minute) // past the budget's pause
				h.pass(1)
			}
			h.wantAsked(jobName(second))
			h.wantSlot(other, "rerun", "")
			h.wantSlot(slot, "failed", "") // for its refusal or because the other one was rerun
			if len(h.alarms("active")) != 1 {
				t.Fatal("nobody was told about the refused job")
			}
		})
	}
}

// While an answer is open, no other pool may ask: whose request started the new
// attempt could not be told.
func TestSpotRerunAsksForOnePoolAtATime(t *testing.T) {
	for _, landed := range []bool{false, true} {
		t.Run(fmt.Sprint("landed ", landed), func(t *testing.T) {
			off := int64(0)
			h := newRerunHarness(t, 1)
			h.addPool("deploys", func(a *spec.Actions) { a.Labels, a.SpotRetries = []string{"deploys"}, &off })
			slot, other := h.lose(h.pool, "a", true), h.lose(h.addPool("second", func(*spec.Actions) {}), "b", true)
			first, second := h.job(77, slot, "completed", "failure"), h.job(77, other, "completed", "failure")
			h.gh.addJob(h.gh.runs[77], "", "completed", "failure")["labels"] = []string{"deploys"}
			h.end(77, "failure")
			h.webhook("completed", 77, first)
			h.webhook("completed", 77, second)
			h.gh.stale, h.gh.loseAnswer = true, landed
			if !landed {
				h.gh.broken = 1
			}
			h.pass(3)
			posts := 0
			for _, c := range h.gh.calls {
				if strings.HasPrefix(c, "POST") {
					posts++
				}
			}
			if posts != 1 {
				t.Fatal("requests while the first answer is open:", posts)
			}
			h.age("3 minutes")
			h.gh.stale = false
			h.now = h.now.Add(20 * time.Minute)
			h.pass(3)
			if len(h.gh.asked) != 1 {
				t.Fatal(h.gh.asked)
			}
			rerun, left := slot, other
			if h.gh.asked[0] == jobName(second) {
				rerun, left = other, slot
			}
			h.wantSlot(rerun, "rerun", "")
			h.wantSlot(left, "failed", "reran another lost job")
		})
	}
}

// GitHub can name the job after Hakopod stopped looking.
func TestSpotRerunAcceptsALateWebhook(t *testing.T) {
	for _, c := range []struct {
		name, state string
		busy        bool
		age         string
		accepted    bool
	}{
		{"no job found", "no_job", false, "5 minutes", true},
		{"could not tell", "unchecked", false, "5 minutes", true},
		{"seen but not found", "failed", true, "2 hours", true},
		{"too old", "no_job", false, "25 hours", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRerunHarness(t, 1)
			slot := h.lose(h.pool, "a", c.busy)
			h.age(c.age)
			h.gh.noRead = c.state == "unchecked"
			h.pass(2)
			h.wantSlot(slot, c.state, "")
			h.gh.noRead, h.now = false, h.now.Add(20*time.Minute)
			job := h.job(77, slot, "completed", "failure")
			h.end(77, "failure")
			h.webhook("completed", 77, job)
			h.pass(2)
			if !c.accepted {
				h.wantAsked()
				h.wantSlot(slot, c.state, "")
				return
			}
			h.wantAsked(jobName(job))
			h.wantSlot(slot, "rerun", "")
			if a := h.alarms("active"); len(a) != 0 {
				t.Fatalf("%+v", a)
			}
		})
	}
}

func TestSpotRerunOfAVeryLargeRun(t *testing.T) {
	for _, webhook := range []bool{false, true} {
		t.Run(fmt.Sprint("webhook ", webhook), func(t *testing.T) {
			h := newRerunHarness(t, 1)
			slot := h.lose(h.pool, "a", false)
			h.age("5 minutes")
			for range 520 {
				h.job(77, store.ActionsSlot{ID: "other"}, "completed", "success")
			}
			job := h.job(77, slot, "completed", "failure")
			h.end(77, "failure")
			if webhook {
				h.webhook("completed", 77, job)
			}
			h.pass(6)
			h.wantAsked()
			if !webhook {
				h.wantSlot(slot, "unchecked", "most recent workflow runs")
				return
			}
			h.wantSlot(slot, "failed", "more than 500 jobs")
			if len(h.alarms("active")) != 1 {
				t.Fatal("nobody was told")
			}
		})
	}
}

// The runner that picked the rerun up counts as busy; its job is no longer
// queued, whether or not GitHub was asked again.
func TestSpotRerunStartsOneRunnerForOneJob(t *testing.T) {
	h := newRerunHarness(t, 3)
	h.configure(func(p *store.ActionsPool) { p.Config.Actions.IdleSeconds = 60 })
	job := h.job(77, h.lose(h.pool, "a", true), "completed", "failure")
	h.end(77, "failure")
	h.pass(3)
	h.wantAsked(jobName(job))
	h.runners(true)
	h.reconcile()
	if len(h.cloud.launches) != 1 {
		t.Fatal("runners started for one rerun:", len(h.cloud.launches))
	}
}

// A cleanup that finds the runner busy is the only one to see its job.
func TestSpotRerunCleanupSeesTheJob(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.runners(false)[0]
	runner := h.f.runners[slot.RunnerID]
	runner.Busy = true
	h.f.runners[slot.RunnerID] = runner
	client, _ := h.s.actionsClient("")
	if gone, err := h.s.cleanupActionsSlot(t.Context(), actionsTarget(h.pool), h.pool, slot, client, false); err != nil || gone {
		t.Fatal(gone, err)
	}
	h.reclaim(slot)
	list, err := h.s.Store.ActionsEvictions(t.Context(), h.pool.ApplicationID, h.pool.Service)
	if err != nil || len(list) != 1 || !list[0].JobSeen {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestSpotRerunKeepsTheRunnersRepository(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.lose(h.pool, "a", true)
	job := h.job(77, slot, "completed", "failure")
	h.end(77, "failure")
	h.configure(func(p *store.ActionsPool) {
		a := *p.Config.Actions
		a.Repository, p.Config.Actions = "team/new", &a
	})
	later := h.lose(h.pool, "b", true)
	h.gh.runs[80] = &rerunRun{repository: "team/new", attempt: 1}
	second := h.job(80, later, "completed", "failure")
	h.end(80, "failure")
	h.pass(8)
	slices.Sort(h.gh.asked)
	h.wantAsked(jobName(job), jobName(second))
}

func TestSpotRerunWebhookOfAnotherRunner(t *testing.T) {
	h := newRerunHarness(t, 1)
	slot := h.lose(h.pool, "a", true)
	job := h.job(77, slot, "completed", "failure")
	job["runner_id"] = 901
	h.webhook("completed", 77, job)
	h.wantSlot(slot, "searching", "")
	job["runner_id"] = 0 // not known
	h.webhook("completed", 77, job)
	h.wantSlot(slot, "waiting", "")
}

func TestSpotRerunSaysWhenRepositoriesWereLeftOut(t *testing.T) {
	h := newRerunHarness(t, 1)
	h.configure(func(p *store.ActionsPool) { p.Config.Actions.Repository, p.Config.Actions.Organization = "", "team" })
	h.gh.repositories, h.gh.old = []string{"team/repo"}, []string{"team/nightly"}
	slot := h.lose(h.pool, "a", false)
	h.age("5 minutes")
	h.pass(3)
	h.wantSlot(slot, "unchecked", "No job was seen")
	h.wantQuiet()
}

func shortRerunTimes(t *testing.T) {
	search, group := rerunSearchTime, rerunGroupTime
	rerunSearchTime, rerunGroupTime = 200*time.Millisecond, 400*time.Millisecond
	t.Cleanup(func() { rerunSearchTime, rerunGroupTime = search, group })
}

func TestDecideRerun(t *testing.T) {
	const pool, other, deploys = "pool", "other", "deploys"
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	slot := func(c string) string { return strings.Repeat(c, 32) }
	runner := func(c, service, state string) store.ActionsRunner {
		return store.ActionsRunner{SlotID: slot(c), ApplicationID: "app", Service: service, State: state, Attached: state != ""}
	}
	job := func(id int64, runner, conclusion string, labels ...string) actions.RunJob {
		return actions.RunJob{ID: id, RunAttempt: 2, RunnerName: runner, Conclusion: conclusion, Labels: labels, StartedAt: at, CompletedAt: at.Add(5 * time.Minute)}
	}
	check := job(9, "GitHub Actions 1", "failure", "ubuntu-latest")
	check.StartedAt = at.Add(6 * time.Minute)
	earlier := job(8, "", "failure", deploys)
	earlier.RunAttempt = 1
	a, b := runner("a", pool, "waiting"), runner("b", pool, "waiting")
	lostA, lostB := job(1, "hakopod-"+slot("a"), "failure", "ci"), job(2, "hakopod-"+slot("b"), "failure", "ci")
	for _, c := range []struct {
		name    string
		change  func(*rerunFacts)
		runners []store.ActionsRunner
		jobs    []actions.RunJob
		scope   string
		ask     []int64
		refused []string
	}{
		{"one lost job", nil, []store.ActionsRunner{a}, []actions.RunJob{lostA}, "job", []int64{1}, nil},
		{"two lost jobs", nil, []store.ActionsRunner{a, b}, []actions.RunJob{lostA, lostB}, "all", []int64{1, 2}, nil},
		{"two pools", nil, []store.ActionsRunner{a, runner("b", other, "waiting")}, []actions.RunJob{lostA, lostB}, "all", []int64{1, 2}, nil},
		{"cancelled siblings", nil, []store.ActionsRunner{a}, []actions.RunJob{lostA, job(3, "", "cancelled", "ci")}, "all", []int64{1}, nil},
		{"cancelled siblings and a final check", nil, []store.ActionsRunner{a}, []actions.RunJob{lostA, job(3, "", "cancelled", "ci"), check}, "all", []int64{1}, nil},
		{"cancelled siblings of an own failure", nil, []store.ActionsRunner{a}, []actions.RunJob{lostA, job(3, "", "cancelled", "ci"), job(4, "", "failure", "ci")}, "part", []int64{1}, nil},
		{"a cancelled deploy", nil, []store.ActionsRunner{a}, []actions.RunJob{lostA, job(3, "", "cancelled", deploys)}, "part", []int64{1}, nil},
		{"a failed deploy", nil, []store.ActionsRunner{a, b}, []actions.RunJob{lostA, lostB, job(3, "", "failure", deploys)}, "job", []int64{1}, nil},
		{"a deploy of an earlier attempt", func(f *rerunFacts) { f.older = []actions.RunJob{earlier} }, []store.ActionsRunner{a, b}, []actions.RunJob{lostA, lostB}, "job", []int64{1}, nil},
		{"earlier attempts not all read", func(f *rerunFacts) { f.olderTruncated = true }, []store.ActionsRunner{a, b}, []actions.RunJob{lostA, lostB}, "job", []int64{1}, nil},
		{"a lost deploy", nil, []store.ActionsRunner{a, runner("b", deploys, "waiting")}, []actions.RunJob{lostA, lostB}, "job", []int64{1}, []string{slot("b")}},
		{"only a lost deploy", nil, []store.ActionsRunner{runner("b", deploys, "waiting")}, []actions.RunJob{lostB}, "", nil, []string{slot("b")}},
		{"the other pool's turn", func(f *rerunFacts) { f.service = other }, []store.ActionsRunner{a, runner("b", other, "waiting")}, []actions.RunJob{lostA, lostB, job(3, "", "failure", deploys)}, "job", []int64{2}, nil},
		{"no job of this pool", func(f *rerunFacts) { f.service = other }, []store.ActionsRunner{a}, []actions.RunJob{lostA}, "", nil, nil},
		{"after a refusal to the other pool", nil, []store.ActionsRunner{a, runner("b", other, "failed")}, []actions.RunJob{lostA, lostB}, "all", []int64{1}, nil},
		{"a job without labels", nil, []store.ActionsRunner{a, b}, []actions.RunJob{lostA, lostB, job(3, "", "failure")}, "job", []int64{1}, nil},
		{"an unknown runner of Hakopod", nil, []store.ActionsRunner{a, b}, []actions.RunJob{lostA, lostB, job(3, "hakopod-"+slot("9"), "failure", "gone")}, "job", []int64{1}, nil},
		{"a runner of an unknown pool", nil, []store.ActionsRunner{a, b, runner("c", "gone", "")}, []actions.RunJob{lostA, lostB, job(3, "hakopod-"+slot("c"), "failure", "ci")}, "job", []int64{1}, nil},
		{"too many jobs", func(f *rerunFacts) { f.truncated = true }, []store.ActionsRunner{a, b}, []actions.RunJob{lostA}, "job", []int64{1}, []string{slot("b")}},
		{"another attempt's interruption", nil, []store.ActionsRunner{{SlotID: slot("a"), ApplicationID: "app", Service: pool, State: "waiting"}}, []actions.RunJob{lostA}, "", nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := rerunFacts{application: "app", service: pool, attempt: 2, jobs: c.jobs, runners: map[string]store.ActionsRunner{}}
			for _, r := range c.runners {
				f.runners[r.SlotID] = r
			}
			for service, label := range map[string]string{pool: "ci", other: "ci", deploys: deploys} {
				p := store.ActionsRerunPool{ApplicationID: "app", Service: service, Config: spec.Service{Actions: &spec.Actions{Labels: []string{label}}}}
				if service == deploys {
					p.Refusal = "automatic reruns are off for this pool"
				}
				f.pools = append(f.pools, p)
			}
			if c.change != nil {
				c.change(&f)
			}
			plan := decideRerun(f)
			var ask []int64
			for _, v := range plan.jobs {
				ask = append(ask, v.id)
			}
			var refused []string
			for r := range plan.refused {
				refused = append(refused, r.SlotID)
			}
			if plan.scope != c.scope || !slices.Equal(ask, c.ask) || !slices.Equal(refused, c.refused) {
				t.Fatalf("scope %q jobs %v refused %v; want %q %v %v", plan.scope, ask, refused, c.scope, c.ask, c.refused)
			}
		})
	}
}

// A pool that gave up its own job must not take the other pool's rerun, whose
// answer was lost, for somebody else's.
func TestSpotRerunAlarmDuringLostAnswer(t *testing.T) {
	off := int64(0)
	h := newRerunHarness(t, 1)
	deploys := h.addPool("deploys", func(a *spec.Actions) { a.Labels, a.SpotRetries = []string{"deploys"}, &off })
	test, deploy := h.lose(h.pool, "a", true), h.lose(deploys, "b", true)
	first, second := h.job(77, test, "completed", "failure"), h.job(77, deploy, "completed", "failure")
	second["labels"] = []string{"deploys"}
	h.end(77, "failure")
	h.webhook("completed", 77, first)
	h.webhook("completed", 77, second)
	h.gh.loseAnswer = true
	h.s.rerunLostJobs(t.Context())
	h.exec(`UPDATE actions_evictions SET next_check_at=CASE WHEN slot_id=$1 THEN now()-interval '1 minute' ELSE now()+interval '20 seconds' END`, deploy.ID)
	h.now = h.now.Add(20 * time.Minute)
	h.s.rerunLostJobs(t.Context())
	if state, reason := h.stateOf(deploy); state != "failed" || len(h.alarms("active")) != 1 {
		t.Fatal(state, reason, h.alarms("active"))
	}
	if state, reason := h.stateOf(test); state != "rerun" {
		t.Fatal(state, reason)
	}
}
