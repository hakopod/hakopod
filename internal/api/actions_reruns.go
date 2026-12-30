package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/actions"
	"github.com/hakopod/hakopod/internal/store"
)

// A slow GitHub may use up one interruption group's time, not the next one's.
// A search stops earlier to leave time for the request it is in.
var (
	rerunSearchTime = 10 * time.Second
	rerunGroupTime  = 20 * time.Second
)

const (
	// No more groups are started after this much of a pass.
	rerunPassTime = 10 * time.Second
	// GitHub requests one pool's search may make per pass. The pool's runners
	// often share the credential and its request budget.
	rerunSearchCalls = 8
	// Pages of 100 jobs read per run.
	rerunJobPages = 5
	// Pages of 50 runs read per repository.
	rerunRunPages, rerunOrganizationRunPages = 10, 2
	// How long a job that was seen running is looked for, and how long a run
	// may take to end.
	rerunSearchLimit = time.Hour
	rerunWaitLimit   = 24 * time.Hour
	// About three hours of unanswered requests in a row.
	rerunFailureLimit = 16
	// A 403 can be a rate limit without its headers, so ask twice. A whole
	// search ends after as many.
	rerunRefusalLimit = 2
)

// rerunProvider is the part of GitHub a rerun needs.
type rerunProvider interface {
	WorkflowRun(context.Context, string, int64) (actions.WorkflowRun, error)
	WorkflowRuns(context.Context, string, time.Time, int) ([]actions.WorkflowRun, bool, error)
	NewerWorkflowRun(context.Context, string, actions.WorkflowRun) (bool, error)
	RunJobs(context.Context, string, int64, int64, int) ([]actions.RunJob, bool, error)
	PushedRepositories(context.Context, string, time.Time) ([]string, bool, error)
	RerunJob(context.Context, string, int64) error
	RerunFailedJobs(context.Context, string, int64) error
}

// rerunLostJobs reruns the jobs that spot interruptions stopped. Every step
// is one row's state in PostgreSQL, so a restart continues where it stopped.
func (s *Server) rerunLostJobs(ctx context.Context) {
	unlock := s.lockActionsWork(ctx, "hakopod.actions.reruns")
	if unlock == nil {
		return
	}
	defer unlock()
	due, err := s.Store.DueActionsReruns(ctx)
	if err != nil {
		slog.Warn("Actions spot reruns could not be read", "error", err.Error())
		return
	}
	done, started := map[string]bool{}, time.Now()
	for _, e := range due {
		group := fmt.Sprint(e.ApplicationID, "/", e.Service, "/", e.State, "/", e.Target, "/", e.Repository, "/", e.RunID, "/", e.RunAttempt)
		if done[group] {
			continue
		}
		// Every check moves its group's next one back, so the groups left
		// over come first in the next pass.
		if ctx.Err() != nil || time.Since(started) > rerunPassTime {
			break
		}
		done[group] = true
		if err = s.advanceRerun(ctx, e); err != nil {
			slog.Warn("An Actions spot rerun could not advance", "slot", e.SlotID, "error", err.Error())
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err = s.Store.RefreshActionsRerunAlarms(ctx, s.alarmEmailAvailable(ctx)); err != nil {
		slog.Warn("Actions spot rerun alarms could not be updated", "error", err.Error())
	}
}

// recording keeps a result although the group's time is over.
func recording(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

// advanceRerun does one interruption group's next check. Errors from GitHub
// or the credential come back here to be retried or to end the attempt.
func (s *Server) advanceRerun(ctx context.Context, e store.ActionsEviction) error {
	group, cancel := context.WithTimeout(ctx, rerunGroupTime)
	defer cancel()
	err := s.checkRerun(group, &e)
	if err == nil || ctx.Err() != nil { // the server stops: nothing was learned
		return nil
	}
	// Whatever could not be asked now is asked again; only GitHub's answers
	// count toward giving up.
	next := time.Now().Add(min(30*time.Second<<min(e.Failures, 5), 15*time.Minute))
	var retry *actions.RetryError
	if errors.As(err, &retry) {
		next = maxTime(next, retry.At)
	}
	var paused *rerunPausedError
	refused, failed := rerunRefusal(err) != 0, !errors.As(err, &paused)
	limit := rerunWaitLimit
	if e.State == "searching" {
		limit = 3 * rerunSearchLimit
	}
	record, stop := recording(ctx)
	defer stop()
	switch reason := rerunFailure(err, e); {
	case refused && e.Refusals+1 >= rerunRefusalLimit, !refused && failed && e.Failures+1 >= rerunFailureLimit,
		(e.State == "searching" || e.State == "waiting") && time.Since(e.EvictedAt) > limit:
		var answer *rerunRefusedError
		if errors.As(err, &answer) {
			return s.giveUpRerun(record, e, reason, answer.slots...)
		}
		return s.giveUpRerun(record, e, reason)
	}
	return s.Store.RetryActionsRerun(record, e, next, refused, failed && !refused)
}

func (s *Server) checkRerun(ctx context.Context, e *store.ActionsEviction) error {
	p, err := s.Store.ActionsPool(ctx, e.ApplicationID, e.Service)
	if err != nil || p == nil || p.Config.Actions == nil {
		return err
	}
	if p.Removed {
		step := store.ActionsRerunStep{State: "unchecked", Error: "The runner pool was removed."}
		if e.State == "rerun" || e.State == "failed" {
			step.State, step.Error = e.State, e.RerunError
		}
		return s.Store.StepActionsRerun(ctx, *e, step)
	}
	client, err := s.rerunClient(ctx, *p)
	if err != nil {
		return err
	}
	switch e.State {
	case "searching":
		return s.findLostJobs(ctx, *p, client, e)
	case "waiting":
		return s.rerunLostJob(ctx, client, *e)
	case "rerun":
		return s.followRerun(ctx, *p, client, *e)
	case "failed":
		return s.watchLostRun(ctx, client, *e)
	}
	return nil
}

// giveUpRerun ends the checks with a reason. It raises an alarm unless no job
// was seen on the VM or the job was already rerun or reported. Named slots are
// the only ones of a waiting group that it is over for.
func (s *Server) giveUpRerun(ctx context.Context, e store.ActionsEviction, reason string, slots ...string) error {
	switch e.State {
	case "searching":
		for _, seen := range []bool{false, true} {
			step := store.ActionsRerunStep{State: "unchecked", Error: reason}
			if seen {
				step = store.ActionsRerunStep{State: "failed", Error: reason, Alarm: true}
			}
			slots, err := s.searchingSlots(ctx, e, seen)
			if err != nil {
				return err
			}
			if err = s.Store.StepActionsRerun(ctx, e, step, slots...); err != nil {
				return err
			}
		}
		return s.Store.SaveActionsRerunSearch(ctx, e.ApplicationID, e.Service, nil)
	case "waiting":
		return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: "failed", Error: reason, Alarm: true, Next: rerunWatchInterval}, slots...)
	}
	return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: e.State, Error: e.RerunError, Alarm: e.RerunError != ""})
}

func (s *Server) searchingSlots(ctx context.Context, e store.ActionsEviction, seen bool) ([]string, error) {
	list, err := s.Store.SearchingActionsEvictions(ctx, e.ApplicationID, e.Service, e.Target)
	slots := []string{} // empty, not nil: nil would mean the whole group
	for _, v := range list {
		if v.JobSeen == seen {
			slots = append(slots, v.SlotID)
		}
	}
	return slots, err
}

func (s *Server) rerunClient(ctx context.Context, p store.ActionsPool) (rerunProvider, error) {
	config := p.Config
	jobs := *config.Actions
	jobs.Credential = jobs.EffectiveJobsCredential()
	config.Actions = &jobs
	client, err := s.runnerClient(ctx, actionsTarget(p), config)
	if err != nil {
		return nil, err
	}
	rerun, ok := client.(rerunProvider)
	if !ok {
		return nil, errors.New("the runner provider cannot rerun jobs")
	}
	return rerun, nil
}

// rerunRefusedError is GitHub's own no to the call that was just made, unlike
// a pause that another request with the same credential caused.
type rerunRefusedError struct {
	status int
	err    error
	slots  []string // the lost job it is about; none if it holds for them all
}

func (e *rerunRefusedError) Error() string { return e.err.Error() }
func (e *rerunRefusedError) Unwrap() error { return e.err }

// rerunPausedError is a request that Hakopod held back for the credential's
// sake. It says nothing about the run.
type rerunPausedError struct{ err error }

func (e *rerunPausedError) Error() string { return e.err.Error() }
func (e *rerunPausedError) Unwrap() error { return e.err }

func rerunRefusal(err error) int {
	var refused *rerunRefusedError
	if errors.As(err, &refused) {
		return refused.status
	}
	return 0
}

// askGitHub makes one call and classifies its error. asked reports whether a
// request left Hakopod at all.
func askGitHub(ctx context.Context, call func(context.Context) error) (asked bool, err error) {
	ctx, progress := actions.TrackRequests(ctx)
	err = call(ctx)
	var status *actions.StatusError
	if errors.As(err, &status) && progress() && !status.Limited && slices.Contains([]int{401, 403, 404, 410, 422}, status.Status) {
		err = &rerunRefusedError{status: status.Status, err: err}
	}
	var retry *actions.RetryError
	if errors.As(err, &retry) && !progress() {
		err = &rerunPausedError{err}
	}
	return progress(), err
}

// rerunFailure explains a final error on the interruption and in its alarm.
func rerunFailure(err error, e store.ActionsEviction) string {
	where := e.Repository
	if where == "" {
		where = "the pool's repositories"
	}
	if status := rerunRefusal(err); status != 0 {
		return fmt.Sprintf("Not rerun: GitHub refused the request (HTTP %d). Give the pool's jobs credential Actions read and write permission on %s, then rerun the job in GitHub.", status, where)
	}
	return fmt.Sprintf("Not rerun: GitHub gave no usable answer in time. Check the pool's jobs credential, then rerun the job of %s in GitHub.", where)
}

// rerunInterval checks often at first: most runs end within minutes.
func rerunInterval(since time.Time) time.Duration {
	switch age := time.Since(since); {
	case age < 10*time.Minute:
		return 20 * time.Second // every pass
	case age < time.Hour:
		return 2 * time.Minute
	}
	return 5 * time.Minute
}

const (
	rerunWatchInterval = 30 * time.Minute
	rerunAlarmTime     = 7 * 24 * time.Hour
)

// rerunLostJob waits until GitHub accepts a rerun of the run, then asks once.
// GitHub refuses a rerun while any job of the run is queued or in progress,
// with the same status as a missing permission, so the run is read first.
func (s *Server) rerunLostJob(ctx context.Context, client rerunProvider, e store.ActionsEviction) error {
	var run actions.WorkflowRun
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		run, err = client.WorkflowRun(ctx, e.Repository, e.RunID)
		return
	}); err != nil {
		return err
	}
	if run.RunAttempt > e.RunAttempt {
		// If the answer to our own request was lost, it was that request.
		if err := s.Store.FinishActionsRerun(ctx, e, true); err != nil {
			return err
		}
	}
	switch later, err := s.laterRerun(ctx, e, run); {
	case err != nil:
		return err
	case later == "already_rerun":
		return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: later})
	case later == "rerun": // this job was found only after the request
		if _, err := s.Store.ClaimActionsRerun(ctx, e, []string{e.SlotID}, "all"); err != nil {
			return err
		}
		return s.Store.FinishActionsRerun(ctx, e, true)
	case later == "failed":
		return s.giveUpRerun(ctx, e, "Not rerun: Hakopod reran another lost job of this run alone, and GitHub accepts only one such rerun of an attempt. Rerun this job in GitHub once the run has ended.")
	}
	wait := store.ActionsRerunStep{State: "waiting", Next: rerunInterval(e.EvictedAt)}
	ended := run.Status == "completed" && run.RunAttempt == e.RunAttempt
	if !ended && time.Since(e.EvictedAt) < rerunWaitLimit {
		return s.Store.StepActionsRerun(ctx, e, wait)
	}
	if ended && run.Conclusion == "cancelled" {
		return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: "cancelled"})
	}
	if e.RequestedAt != nil && time.Since(*e.RequestedAt) < 2*time.Minute {
		return s.Store.StepActionsRerun(ctx, e, wait) // GitHub may still show the old attempt
	}
	jobs, truncated, err := attemptJobs(ctx, client, e, e.RunAttempt)
	if err != nil {
		return err
	}
	// Only a job that ended without success on a reclaimed VM was lost.
	failed, passed := []string{}, []string{}
	for _, j := range jobs {
		slot, ok := strings.CutPrefix(j.RunnerName, "hakopod-")
		switch {
		case !ok || !actionsSlotID.MatchString(slot):
		case j.Lost():
			failed = append(failed, slot)
			// Another VM of the same run may still be searched for, also for a
			// pool of another project. Its own GitHub target must match.
			if err := s.Store.RecordActionsEvictedJob(ctx, slot, e.Repository, e.RunID, e.RunAttempt, j.ID, j.RunnerID, "", ""); err != nil {
				return err
			}
		case j.Status == "completed":
			passed = append(passed, slot)
		}
	}
	if err := s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: "finished"}, passed...); err != nil {
		return err
	}
	if !ended {
		return s.giveUpRerun(ctx, e, "Not rerun: the run did not end within 24 hours, and GitHub accepts a rerun only after that. Rerun the job in GitHub.")
	}
	list, err := s.Store.ActionsRunners(ctx, e, failed)
	if err != nil {
		return err
	}
	facts := rerunFacts{application: e.ApplicationID, service: e.Service, attempt: e.RunAttempt, jobs: jobs, truncated: truncated, runners: map[string]store.ActionsRunner{}}
	unsettled, open, listed := false, false, false
	for _, r := range list {
		facts.runners[r.SlotID] = r
		unsettled = unsettled || r.State == ""
		open = open || r.Lost()
		listed = listed || r.Lost() && slices.Contains(failed, r.SlotID)
	}
	if !open {
		return nil // every job ended in time
	}
	if !listed && !truncated {
		// The delivery or the search named this job, so GitHub is behind.
		return errors.New("GitHub does not list the lost job yet")
	}
	// GitHub reruns either one job or all failed ones, so first learn whether
	// the other failed runners were reclaimed too. They can fail long after
	// this one.
	if unsettled && time.Since(maxTime(e.EvictedAt, run.UpdatedAt)) < 10*time.Minute {
		return s.Store.StepActionsRerun(ctx, e, wait)
	}
	// A rerun joins its concurrency group again. It could cancel newer work,
	// or put an old deploy over a newer one.
	var newer bool
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		newer, err = client.NewerWorkflowRun(ctx, e.Repository, run)
		return
	}); err != nil {
		return err
	}
	if newer {
		if strings.HasPrefix(run.Event, "pull_request") { // nobody needs the old commit's result
			return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: "superseded", Error: "Not rerun: a newer run of this workflow exists for the pull request, so the old result is no longer needed."})
		}
		return s.giveUpRerun(ctx, e, "Not rerun: a newer run of this workflow exists, and a rerun could undo its work. Rerun the job in GitHub if it is still needed.")
	}
	if facts.pools, err = s.Store.ActionsRerunPools(ctx, e); err != nil {
		return err
	}
	plan := decideRerun(facts)
	if plan.scope == "all" && e.RunAttempt > 1 {
		// A job that failed in an earlier attempt may still count as failed.
		if facts.older, facts.olderTruncated, err = attemptJobs(ctx, client, e, 0); err != nil {
			return err
		}
		plan = decideRerun(facts)
	}
	for r, reason := range plan.refused {
		group := e
		group.ApplicationID, group.Service, group.Target, group.State = r.ApplicationID, r.Service, r.Target, "waiting"
		if err := s.Store.StepActionsRerun(ctx, group, store.ActionsRerunStep{State: "failed", Error: reason, Alarm: true, Next: rerunWatchInterval}, r.SlotID); err != nil {
			return err
		}
	}
	if len(plan.jobs) == 0 { // refused, or another pool's turn comes first
		return s.Store.StepActionsRerun(ctx, e, wait)
	}
	slots := []string{}
	for _, v := range plan.jobs {
		slots = append(slots, v.runner.SlotID)
	}
	claimed, err := s.Store.ClaimActionsRerun(ctx, e, slots, plan.scope)
	if err != nil {
		return err
	}
	if !claimed {
		return s.Store.StepActionsRerun(ctx, e, wait)
	}
	asked, err := askGitHub(ctx, func(ctx context.Context) error {
		if plan.scope == "all" {
			return client.RerunFailedJobs(ctx, e.Repository, e.RunID)
		}
		return client.RerunJob(ctx, e.Repository, plan.jobs[0].id)
	})
	record, stop := recording(ctx)
	defer stop()
	if err == nil {
		return s.Store.FinishActionsRerun(record, e, true)
	}
	var refused *rerunRefusedError
	if errors.As(err, &refused) && plan.scope != "all" && refused.status != 401 && refused.status != 403 {
		refused.slots = slots // the credential may still rerun the pool's next job
	}
	// After a lost answer the claim stays: the next pass sees whether the
	// run's attempt moved on before it asks again.
	if !asked || refused != nil {
		if e := s.Store.FinishActionsRerun(record, e, false); e != nil {
			return e
		}
	}
	return err
}

// laterRerun says what the attempts after a lost job's own mean for it: rerun
// if Hakopod repeated every failed job, already_rerun if somebody else started
// one, failed if Hakopod only reran single jobs, or nothing without any.
func (s *Server) laterRerun(ctx context.Context, e store.ActionsEviction, run actions.WorkflowRun) (string, error) {
	own, err := s.Store.ActionsOwnReruns(ctx, e)
	if err != nil {
		return "", err
	}
	latest, later := run.RunAttempt, ""
	for attempt := range own { // GitHub may still show the attempt before
		latest = max(latest, attempt+1)
	}
	for attempt := e.RunAttempt; attempt < latest; attempt++ {
		all, ours := own[attempt]
		switch {
		case !ours:
			return "already_rerun", nil
		case all:
			return "rerun", nil
		}
		later = "failed"
	}
	return later, nil
}

// rerunFacts is all that decides about a run attempt that has ended.
type rerunFacts struct {
	application, service      string // the pool whose turn it is
	attempt                   int64
	jobs, older               []actions.RunJob // of this attempt, and of all once they are read
	truncated, olderTruncated bool
	runners                   map[string]store.ActionsRunner // by slot
	pools                     []store.ActionsRerunPool
}

type lostJob struct {
	id     int64
	ended  time.Time
	runner store.ActionsRunner
}

// rerunPlan names the jobs to ask for now, with the scope of that request (see
// migration 118), and the lost jobs that must not be repeated. A lost job in
// neither has its turn later: with its own pool, or once GitHub has answered.
type rerunPlan struct {
	scope   string
	jobs    []lostJob
	refused map[store.ActionsRunner]string
}

// decideRerun chooses between GitHub's two reruns. The one of all failed jobs
// does not know pools and repeats every failed and cancelled job, so it needs
// every such job to be allowed. The other one repeats a single job, once.
func decideRerun(f rerunFacts) rerunPlan {
	plan := rerunPlan{refused: map[store.ActionsRunner]string{}}
	lost, failures, reported, seen := []lostJob{}, []actions.RunJob{}, 0, map[string]bool{}
	cancelled, forbidden := false, f.truncated
	for _, j := range f.jobs {
		if !j.Lost() {
			continue
		}
		r := f.runners[strings.TrimPrefix(j.RunnerName, "hakopod-")]
		seen[r.SlotID] = true
		refusal := rerunJobRefusal(f.pools, r, j)
		forbidden = forbidden || refusal != ""
		switch {
		case r.Lost() && refusal != "":
			plan.refused[r] = "Not rerun: " + refusal + " (spot_retries). Rerun the job in GitHub."
		case r.Lost():
			lost = append(lost, lostJob{j.ID, j.CompletedAt, r})
		case r.Attached && r.State == "failed": // GitHub refused it to its own pool
			reported++
		case j.Conclusion == "cancelled": // by a fail-fast matrix, for example
			cancelled = true
		default:
			failures = append(failures, j)
		}
	}
	for _, r := range f.runners {
		if f.truncated && r.Lost() && !seen[r.SlotID] {
			plan.refused[r] = "Not rerun: the run has more than 500 jobs, and Hakopod did not find the lost one among those it reads. Rerun the job in GitHub."
		}
	}
	if len(lost) == 0 {
		return plan
	}
	for _, j := range f.older {
		forbidden = forbidden || j.RunAttempt < f.attempt && j.Lost() && rerunJobRefusal(f.pools, store.ActionsRunner{}, j) != ""
	}
	// A job that started after the lost one ended often only reports it, such
	// as a last check with if: always(). It did not fail by itself.
	ownFailure := slices.ContainsFunc(failures, func(j actions.RunJob) bool {
		return lost[0].ended.IsZero() || j.StartedAt.Before(lost[0].ended)
	})
	if !forbidden && !f.olderTruncated && (len(lost)+reported > 1 || cancelled && !ownFailure) {
		plan.scope, plan.jobs = "all", lost
		return plan
	}
	// One job alone, asked for with its own pool's credential.
	for _, v := range lost {
		if v.runner.ApplicationID == f.application && v.runner.Service == f.service {
			plan.scope, plan.jobs = "job", []lostJob{v}
			if cancelled {
				plan.scope = "part"
			}
			break
		}
	}
	return plan
}

// rerunJobRefusal says why a job must not be repeated. Without a known runner
// every pool that could have run the job has a say. A job that may be one of
// Hakopod's, but fits no pool, is not repeated either.
func rerunJobRefusal(pools []store.ActionsRerunPool, r store.ActionsRunner, j actions.RunJob) string {
	matched := false
	for _, p := range pools {
		switch {
		case r.SlotID == "" && store.ActionsJobMatches(p.Config, j.Labels):
			if matched = true; p.Refusal != "" {
				return p.Refusal
			}
		case r.SlotID != "" && p.ApplicationID == r.ApplicationID && p.Service == r.Service:
			return p.Refusal
		}
	}
	slot, ours := strings.CutPrefix(j.RunnerName, "hakopod-")
	if !matched && (r.SlotID != "" || len(j.Labels) == 0 || ours && actionsSlotID.MatchString(slot)) {
		return "Hakopod cannot tell which pool the job belongs to"
	}
	return ""
}

// attemptJobs reads the jobs of a run attempt, or of all attempts when it is
// zero. truncated reports a run with more than 500.
func attemptJobs(ctx context.Context, client rerunProvider, e store.ActionsEviction, attempt int64) (jobs []actions.RunJob, truncated bool, err error) {
	for page := 1; page <= rerunJobPages; page++ {
		var next []actions.RunJob
		if _, err = askGitHub(ctx, func(ctx context.Context) (err error) {
			next, truncated, err = client.RunJobs(ctx, e.Repository, e.RunID, attempt, page)
			return
		}); err != nil || !truncated {
			return append(jobs, next...), false, err
		}
		jobs = append(jobs, next...)
	}
	return jobs, true, nil
}

// followRerun starts runners for a rerun in a scale-to-zero pool. Its queued
// jobs count as demand, as if their webhook delivery had arrived. It also
// notices the further rerun that a run with jobs left out needs.
func (s *Server) followRerun(ctx context.Context, p store.ActionsPool, client rerunProvider, e store.ActionsEviction) error {
	step := store.ActionsRerunStep{State: "rerun", Error: e.RerunError, Alarm: e.RerunError != ""}
	age := rerunAlarmTime
	if e.RerunAt != nil {
		age = time.Since(*e.RerunAt)
	}
	demand, watched := p.Config.Actions.IdleSeconds > 0 && age < rerunWaitLimit, step.Alarm && age < rerunAlarmTime
	if !demand && !watched {
		return s.Store.StepActionsRerun(ctx, e, step)
	}
	var run actions.WorkflowRun
	var jobs []actions.RunJob
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		run, err = client.WorkflowRun(ctx, e.Repository, e.RunID)
		return
	}); err != nil {
		return err
	}
	if demand && run.RunAttempt > e.RunAttempt {
		var err error
		if jobs, _, err = attemptJobs(ctx, client, e, e.RunAttempt+1); err != nil {
			return err
		}
	}
	for _, j := range jobs {
		if store.ActionsJobMatches(p.Config, j.Labels) {
			if err := s.Store.SetActionsDemand(ctx, p.ApplicationID, p.Service, j.ID, j.Status == "queued", true); err != nil {
				return err
			}
		}
	}
	if watched {
		later, err := s.laterRerun(ctx, e, run)
		if err != nil {
			return err
		}
		if step.Next = rerunWatchInterval; later == "already_rerun" || later == "rerun" {
			step = store.ActionsRerunStep{State: "rerun"}
		}
	}
	if demand && (run.RunAttempt <= e.RunAttempt || run.RunAttempt == e.RunAttempt+1 && run.Status != "completed") {
		step.Next = rerunInterval(*e.RerunAt)
	}
	return s.Store.StepActionsRerun(ctx, e, step)
}

// watchLostRun notices that somebody reran a run Hakopod could not, which
// resolves its alarm.
func (s *Server) watchLostRun(ctx context.Context, client rerunProvider, e store.ActionsEviction) error {
	var run actions.WorkflowRun
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		run, err = client.WorkflowRun(ctx, e.Repository, e.RunID)
		return
	}); err != nil {
		return err
	}
	later, err := s.laterRerun(ctx, e, run)
	if err != nil {
		return err
	}
	if later == "already_rerun" || later == "rerun" {
		return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: later})
	}
	step := store.ActionsRerunStep{State: "failed", Error: e.RerunError, Alarm: true}
	if e.RerunAt != nil && time.Since(*e.RerunAt) < rerunAlarmTime {
		step.Next = rerunWatchInterval
	}
	return s.Store.StepActionsRerun(ctx, e, step)
}

// findLostJobs looks through GitHub's workflow runs for the jobs of a pool's
// reclaimed runners. A pass makes a few requests and the next one continues.
func (s *Server) findLostJobs(ctx context.Context, p store.ActionsPool, client rerunProvider, group *store.ActionsEviction) error {
	list, err := s.Store.SearchingActionsEvictions(ctx, p.ApplicationID, p.Service, group.Target)
	if err != nil || len(list) == 0 {
		return err
	}
	open := map[string]store.ActionsEviction{}
	for _, e := range list {
		open[e.SlotID] = e
	}
	target := group.GitHubTarget()
	search, err := s.Store.ActionsRerunSearch(ctx, p.ApplicationID, p.Service)
	if err != nil {
		return err
	}
	if search != nil && search.Target != group.Target {
		// The pool moved to another repository. Its older search goes first.
		others, err := s.Store.SearchingActionsEvictions(ctx, p.ApplicationID, p.Service, search.Target)
		if err != nil {
			return err
		}
		if len(others) > 0 {
			return s.Store.StepActionsRerun(ctx, *group, store.ActionsRerunStep{State: "searching", Next: 30 * time.Second})
		}
		search = nil
	}
	started, calls := time.Now(), 0
	if search == nil {
		search = &store.ActionsRerunSearch{Target: group.Target, Started: time.Now(), Since: time.Now(), Page: 1}
		for _, e := range list {
			// The job ran while the slot existed and ended with its VM. An
			// hour covers a reclaim that the cloud reported late.
			since := maxTime(e.SlotCreatedAt, e.EvictedAt.Add(-time.Hour))
			if since.Before(search.Since) {
				search.Since = since
			}
		}
		if target.Organization == "" {
			search.Repositories = []string{target.Repository}
		} else {
			calls++
			if _, err = askGitHub(ctx, func(ctx context.Context) (err error) {
				search.Repositories, search.Truncated, err = client.PushedRepositories(ctx, target.Organization, search.Since.AddDate(0, 0, -30))
				return
			}); err != nil {
				return err
			}
			group.Failures, group.Refusals = 0, 0
		}
	}
	pages := rerunRunPages
	if target.Organization != "" {
		pages = rerunOrganizationRunPages
	}
	for len(search.Repositories) > 0 && len(open) > 0 && calls < rerunSearchCalls && time.Since(started) < rerunSearchTime {
		repository := search.Repositories[0]
		if len(search.Runs) == 0 && search.Page == 0 {
			search.Repositories, search.Page = search.Repositories[1:], 1
			continue
		}
		calls++
		if len(search.Runs) == 0 {
			err = s.readRunPage(ctx, client, search, repository, pages)
		} else {
			err = s.matchRunJobs(ctx, p, client, search, repository, open)
		}
		status := rerunRefusal(err)
		if status != 0 || err == nil { // it got further, so earlier failures no longer count
			group.Failures, group.Refusals = 0, 0
		}
		if status != 0 {
			// An organization can have repositories the credential cannot read.
			search.Refused, search.Truncated, search.Runs, search.JobPage, search.Page, err = status, true, nil, 0, 0, nil
			// Every 403 also pauses the credential for the pool's runners.
			if status == 403 {
				search.Forbidden++
			}
			if search.Forbidden >= rerunRefusalLimit {
				search.Repositories = nil
			}
			continue
		}
		if err != nil {
			break
		}
	}
	ctx, stop := recording(ctx)
	defer stop()
	if err != nil {
		if e := s.saveRerunSearch(ctx, p, *group, search); e != nil {
			return e
		}
		return err
	}
	if len(open) == 0 {
		return s.Store.SaveActionsRerunSearch(ctx, p.ApplicationID, p.Service, nil)
	}
	if len(search.Repositories) > 0 {
		for _, e := range open {
			if time.Since(e.EvictedAt) > 3*rerunSearchLimit { // out of time
				search.Truncated = true
				if err = s.Store.StepActionsRerun(ctx, e, searchOutcome(e, *search), e.SlotID); err != nil {
					return err
				}
			}
		}
		return s.saveRerunSearch(ctx, p, *group, search)
	}
	for _, e := range open {
		if err = s.Store.StepActionsRerun(ctx, e, searchOutcome(e, *search), e.SlotID); err != nil {
			return err
		}
	}
	return s.Store.SaveActionsRerunSearch(ctx, p.ApplicationID, p.Service, nil)
}

// saveRerunSearch lets the next pass continue the search.
func (s *Server) saveRerunSearch(ctx context.Context, p store.ActionsPool, group store.ActionsEviction, search *store.ActionsRerunSearch) error {
	if err := s.Store.SaveActionsRerunSearch(ctx, p.ApplicationID, p.Service, search); err != nil || group.Failures > 0 || group.Refusals > 0 {
		return err
	}
	return s.Store.StepActionsRerun(ctx, group, store.ActionsRerunStep{State: "searching", Next: time.Second})
}

// readRunPage queues the runs of one page that can hold a lost job: those
// still going, or that ended since the search's window began.
func (s *Server) readRunPage(ctx context.Context, client rerunProvider, search *store.ActionsRerunSearch, repository string, pages int) error {
	var runs []actions.WorkflowRun
	var more bool
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		// A run can be days older than its last job.
		runs, more, err = client.WorkflowRuns(ctx, repository, search.Since.AddDate(0, 0, -7), search.Page)
		return
	}); err != nil {
		return err
	}
	later := []int64{}
	for _, r := range runs {
		switch {
		case r.Status == "completed" && r.UpdatedAt.Before(search.Since):
		case r.Conclusion == "success":
			later = append(later, r.ID) // a lost job usually fails its run
		default:
			search.Runs = append(search.Runs, r.ID)
		}
	}
	search.Runs = append(search.Runs, later...)
	search.Page++
	if !more || search.Page > pages {
		search.Truncated = search.Truncated || more
		search.Page = 0
	}
	return nil
}

// matchRunJobs reads one page of a run's jobs and attaches every searched
// runner that took one of them.
func (s *Server) matchRunJobs(ctx context.Context, p store.ActionsPool, client rerunProvider, search *store.ActionsRerunSearch, repository string, open map[string]store.ActionsEviction) error {
	var jobs []actions.RunJob
	var more bool
	run := search.Runs[0]
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		jobs, more, err = client.RunJobs(ctx, repository, run, 0, search.JobPage+1)
		return
	}); err != nil {
		return err
	}
	if search.JobPage++; !more || search.JobPage >= rerunJobPages {
		search.Truncated = search.Truncated || more
		search.Runs, search.JobPage = search.Runs[1:], 0
	}
	// A later attempt can repeat a job it did not run again; the first counts.
	slices.SortStableFunc(jobs, func(a, b actions.RunJob) int { return int(a.RunAttempt - b.RunAttempt) })
	for _, j := range jobs {
		slot := strings.TrimPrefix(j.RunnerName, "hakopod-")
		e, ok := open[slot]
		if !ok || j.RunnerName != "hakopod-"+slot || e.RunnerID != 0 && j.RunnerID != 0 && j.RunnerID != e.RunnerID {
			continue
		}
		delete(open, slot)
		if j.Status == "completed" && !j.Lost() {
			if err := s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: "finished"}, slot); err != nil {
				return err
			}
			continue
		}
		if err := s.Store.RecordActionsEvictedJob(ctx, slot, repository, run, j.RunAttempt, j.ID, j.RunnerID, p.Project, p.Environment); err != nil {
			return err
		}
	}
	return nil
}

// searchOutcome decides about a runner that a whole search did not find. Only
// a runner that was seen working can have lost a job worth an alarm.
func searchOutcome(e store.ActionsEviction, search store.ActionsRerunSearch) store.ActionsRerunStep {
	target := e.GitHubTarget()
	where := target.Repository
	if where == "" {
		where = "the organization " + target.Organization
	}
	age, settled := time.Since(e.EvictedAt), 2*time.Minute
	if e.JobSeen {
		settled = 0
	}
	switch {
	case search.Forbidden >= rerunRefusalLimit:
		step := store.ActionsRerunStep{State: "unchecked", Error: fmt.Sprintf("GitHub refused to show the workflow runs of several repositories of %s (HTTP 403), so Hakopod stopped looking for a job.", where)}
		if e.JobSeen {
			step = store.ActionsRerunStep{State: "failed", Alarm: true, Error: fmt.Sprintf("Not rerun: GitHub refused to show the workflow runs of several repositories of %s (HTTP 403). Give the pool's jobs credential Actions read and write permission on every repository it serves, then rerun the job in GitHub.", where)}
		}
		return step
	case search.Started.Before(e.EvictedAt.Add(settled)): // an idle runner could still get a job
		return store.ActionsRerunStep{State: "searching", Next: time.Minute}
	case !e.JobSeen && search.Refused != 0 && target.Repository != "":
		return store.ActionsRerunStep{State: "unchecked", Error: fmt.Sprintf("GitHub would not show the workflow runs of %s (HTTP %d), so Hakopod cannot tell whether a job was running.", where, search.Refused)}
	case !e.JobSeen && search.Truncated:
		return store.ActionsRerunStep{State: "unchecked", Error: "No job was seen on this VM or found in the most recent workflow runs of " + where + "."}
	case !e.JobSeen:
		return store.ActionsRerunStep{State: "no_job"}
	case search.Refused != 0 && target.Repository != "" && age > 10*time.Minute:
		return store.ActionsRerunStep{State: "failed", Alarm: true, Error: fmt.Sprintf("Not rerun: GitHub would not show the workflow runs of %s (HTTP %d). Give the pool's jobs credential Actions read and write permission there, then rerun the job in GitHub.", where, search.Refused)}
	case age > rerunSearchLimit:
		return store.ActionsRerunStep{State: "failed", Alarm: true, Error: "Not rerun: Hakopod could not find the job in the recent workflow runs of " + where + ". Look for a job that failed at the time of the interruption and rerun it in GitHub."}
	}
	return store.ActionsRerunStep{State: "searching", Next: 5 * time.Minute}
}
