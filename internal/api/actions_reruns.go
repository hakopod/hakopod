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

const (
	// GitHub calls one pool's search may make per pass. The pool's runners
	// often share the credential and its request budget.
	rerunSearchCalls = 8
	// Pages of 50 runs read per repository.
	rerunRunPages, rerunOrganizationRunPages = 10, 2
	// How long a job that was seen running is looked for, and how long a run
	// may take to end.
	rerunSearchLimit = time.Hour
	rerunWaitLimit   = 24 * time.Hour
	// About three hours of unanswered requests in a row.
	rerunFailureLimit = 16
	// A 403 can be a rate limit without its headers, so ask twice.
	rerunRefusalLimit = 2
)

// rerunProvider is the part of GitHub a rerun needs.
type rerunProvider interface {
	WorkflowRun(context.Context, string, int64) (actions.WorkflowRun, error)
	WorkflowRuns(context.Context, string, time.Time, int) ([]actions.WorkflowRun, bool, error)
	RunJobs(context.Context, string, int64, int64) ([]actions.RunJob, bool, error)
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
	done := map[string]bool{}
	for _, e := range due {
		group := fmt.Sprint(e.ApplicationID, "/", e.Service, "/", e.State, "/", e.Repository, "/", e.RunID, "/", e.RunAttempt)
		if done[group] || ctx.Err() != nil {
			continue
		}
		done[group] = true
		if err = s.advanceRerun(ctx, e); err != nil {
			slog.Warn("An Actions spot rerun could not advance", "slot", e.SlotID, "error", err.Error())
		}
	}
	if err = s.Store.RefreshActionsRerunAlarms(ctx, s.alarmEmailAvailable(ctx)); err != nil {
		slog.Warn("Actions spot rerun alarms could not be updated", "error", err.Error())
	}
}

// advanceRerun does one interruption group's next check. Errors from GitHub
// or the credential come back here to be retried or to end the attempt.
func (s *Server) advanceRerun(ctx context.Context, e store.ActionsEviction) error {
	p, err := s.Store.ActionsPool(ctx, e.ApplicationID, e.Service)
	if err != nil || p == nil || p.Config.Actions == nil {
		return err
	}
	if p.Removed {
		step := store.ActionsRerunStep{State: "unchecked", Error: "The runner pool was removed."}
		if e.State == "rerun" || e.State == "failed" {
			step.State, step.Error = e.State, e.RerunError
		}
		return s.Store.StepActionsRerun(ctx, e, step)
	}
	client, err := s.rerunClient(ctx, *p)
	if err == nil {
		switch e.State {
		case "searching":
			err = s.findLostJobs(ctx, *p, client)
		case "waiting":
			err = s.rerunLostJob(ctx, *p, client, e)
		case "rerun":
			err = s.followRerun(ctx, *p, client, e)
		case "failed":
			err = s.watchLostRun(ctx, client, e)
		}
	}
	if err == nil {
		return nil
	}
	// Whatever could not be asked now is asked again; only GitHub's answers
	// count toward giving up.
	next := time.Now().Add(min(30*time.Second<<min(e.Failures, 5), 15*time.Minute))
	var retry *actions.RetryError
	if errors.As(err, &retry) {
		next = maxTime(next, retry.At)
	}
	refused, failed := rerunRefusal(err) != 0, retry == nil || !retry.Local
	limit := rerunWaitLimit
	if e.State == "searching" {
		limit = 3 * rerunSearchLimit
	}
	switch reason := rerunFailure(err, e); {
	case refused && e.Refusals+1 >= rerunRefusalLimit, !refused && failed && e.Failures+1 >= rerunFailureLimit,
		(e.State == "searching" || e.State == "waiting") && time.Since(e.EvictedAt) > limit:
		return s.giveUpRerun(ctx, e, reason)
	}
	return s.Store.RetryActionsRerun(ctx, e, next, refused, failed && !refused)
}

// giveUpRerun ends the checks with a reason. It raises an alarm unless no job
// was seen on the VM or the job was already rerun or reported.
func (s *Server) giveUpRerun(ctx context.Context, e store.ActionsEviction, reason string) error {
	switch e.State {
	case "searching":
		for _, seen := range []bool{false, true} {
			step := store.ActionsRerunStep{State: "unchecked", Error: reason}
			if seen {
				step = store.ActionsRerunStep{State: "failed", Error: reason, Alarm: true}
			}
			slots, err := s.searchingSlots(ctx, e.ApplicationID, e.Service, func(v store.ActionsEviction) bool { return v.JobSeen == seen })
			if err != nil {
				return err
			}
			if err = s.Store.StepActionsRerun(ctx, e, step, slots...); err != nil {
				return err
			}
		}
		return s.Store.SaveActionsRerunSearch(ctx, e.ApplicationID, e.Service, nil)
	case "waiting":
		return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: "failed", Error: reason, Alarm: true, Next: rerunWatchInterval})
	}
	return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: e.State, Error: e.RerunError, Alarm: e.State == "failed"})
}

func (s *Server) searchingSlots(ctx context.Context, application, service string, match func(store.ActionsEviction) bool) ([]string, error) {
	list, err := s.Store.SearchingActionsEvictions(ctx, application, service)
	slots := []string{} // empty, not nil: nil would mean the whole group
	for _, v := range list {
		if match(v) {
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
}

func (e *rerunRefusedError) Error() string { return e.err.Error() }
func (e *rerunRefusedError) Unwrap() error { return e.err }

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
		err = &rerunRefusedError{status.Status, err}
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

const rerunWatchInterval = 30 * time.Minute

// rerunLostJob waits until GitHub accepts a rerun of the run, then asks once.
// GitHub refuses a rerun while any job of the run is queued or in progress,
// with the same status as a missing permission, so the run is read first.
func (s *Server) rerunLostJob(ctx context.Context, p store.ActionsPool, client rerunProvider, e store.ActionsEviction) error {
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
		return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: "already_rerun"})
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
	var jobs []actions.RunJob
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		jobs, _, err = client.RunJobs(ctx, e.Repository, e.RunID, e.RunAttempt)
		return
	}); err != nil {
		return err
	}
	// Only a job that ended without success on a reclaimed VM was lost.
	failed, passed := map[string]int64{}, []string{}
	for _, j := range jobs {
		slot, ok := strings.CutPrefix(j.RunnerName, "hakopod-")
		switch {
		case !ok || !actionsSlotID.MatchString(slot):
		case j.Lost():
			failed[slot] = j.ID
			// Another VM of the same run may still be searched for.
			if err := s.Store.RecordActionsEvictedJob(ctx, slot, e.Repository, e.RunID, e.RunAttempt, j.ID, p.Project, p.Environment); err != nil {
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
	slots := make([]string, 0, len(failed))
	for slot := range failed {
		slots = append(slots, slot)
	}
	lost, unsettled, err := s.Store.OpenActionsEvictions(ctx, slots)
	if err != nil {
		return err
	}
	if len(lost) == 0 {
		if slices.Contains(passed, e.SlotID) {
			return nil
		}
		// The delivery or the search named this job, so GitHub is behind or
		// the run has more jobs than are read.
		return errors.New("GitHub does not list the lost job yet")
	}
	// A second single-job rerun would be refused, so first learn whether the
	// other failed runners were reclaimed too.
	if unsettled > 0 && time.Since(e.EvictedAt) < 10*time.Minute {
		return s.Store.StepActionsRerun(ctx, e, wait)
	}
	claimed, reason, err := s.Store.ClaimActionsRerun(ctx, e, lost, p.Config.Actions.EffectiveSpotRetries())
	if err != nil {
		return err
	}
	if reason != "" {
		return s.giveUpRerun(ctx, e, "Not rerun: "+reason+" (spot_retries). Rerun the job in GitHub.")
	}
	if !claimed {
		return s.Store.StepActionsRerun(ctx, e, wait)
	}
	asked, err := askGitHub(ctx, func(ctx context.Context) error {
		if len(lost) == 1 {
			return client.RerunJob(ctx, e.Repository, failed[lost[0]])
		}
		return client.RerunFailedJobs(ctx, e.Repository, e.RunID)
	})
	if err == nil {
		return s.Store.FinishActionsRerun(ctx, e, true)
	}
	// After a lost answer the claim stays: the next pass sees whether the
	// run's attempt moved on before it asks again.
	if !asked || rerunRefusal(err) != 0 {
		if e := s.Store.FinishActionsRerun(ctx, e, false); e != nil {
			return e
		}
	}
	return err
}

// followRerun starts runners for a rerun in a scale-to-zero pool. Its queued
// jobs count as demand, as if their webhook delivery had arrived.
func (s *Server) followRerun(ctx context.Context, p store.ActionsPool, client rerunProvider, e store.ActionsEviction) error {
	stop := store.ActionsRerunStep{State: "rerun"}
	if p.Config.Actions.IdleSeconds == 0 || e.RerunAt == nil || time.Since(*e.RerunAt) > rerunWaitLimit {
		return s.Store.StepActionsRerun(ctx, e, stop)
	}
	var run actions.WorkflowRun
	var jobs []actions.RunJob
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		run, err = client.WorkflowRun(ctx, e.Repository, e.RunID)
		return
	}); err != nil {
		return err
	}
	if run.RunAttempt > e.RunAttempt {
		if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
			jobs, _, err = client.RunJobs(ctx, e.Repository, e.RunID, e.RunAttempt+1)
			return
		}); err != nil {
			return err
		}
	}
	for _, j := range jobs {
		if store.ActionsJobMatches(p.Config, j.Labels) {
			if err := s.Store.SetActionsDemand(ctx, p.ApplicationID, p.Service, j.ID, j.Status == "queued"); err != nil {
				return err
			}
		}
	}
	if run.RunAttempt <= e.RunAttempt || run.RunAttempt == e.RunAttempt+1 && run.Status != "completed" {
		stop.Next = rerunInterval(*e.RerunAt)
	}
	return s.Store.StepActionsRerun(ctx, e, stop)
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
	if run.RunAttempt > e.RunAttempt {
		return s.Store.StepActionsRerun(ctx, e, store.ActionsRerunStep{State: "already_rerun"})
	}
	step := store.ActionsRerunStep{State: "failed", Error: e.RerunError, Alarm: true}
	if e.RerunAt != nil && time.Since(*e.RerunAt) < 7*24*time.Hour {
		step.Next = rerunWatchInterval
	}
	return s.Store.StepActionsRerun(ctx, e, step)
}

// findLostJobs looks through GitHub's workflow runs for the jobs of a pool's
// reclaimed runners. A pass makes a few calls and the next one continues.
func (s *Server) findLostJobs(ctx context.Context, p store.ActionsPool, client rerunProvider) error {
	list, err := s.Store.SearchingActionsEvictions(ctx, p.ApplicationID, p.Service)
	if err != nil || len(list) == 0 {
		return err
	}
	open := map[string]store.ActionsEviction{}
	for _, e := range list {
		open[e.SlotID] = e
	}
	group, target := list[0], p.Config.Actions.Target()
	search, err := s.Store.ActionsRerunSearch(ctx, p.ApplicationID, p.Service)
	if err != nil {
		return err
	}
	calls := 0
	if search == nil {
		search = &store.ActionsRerunSearch{Started: time.Now(), Since: time.Now(), Page: 1}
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
		}
	}
	pages := rerunRunPages
	if target.Organization != "" {
		pages = rerunOrganizationRunPages
	}
	for len(search.Repositories) > 0 && len(open) > 0 && calls < rerunSearchCalls {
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
		if status := rerunRefusal(err); status != 0 {
			// An organization can have repositories the credential cannot read.
			search.Refused, search.Truncated, search.Runs, search.Page, err = status, true, nil, 0, nil
		}
		if err != nil {
			if e := s.Store.SaveActionsRerunSearch(ctx, p.ApplicationID, p.Service, search); e != nil {
				return e
			}
			return err
		}
	}
	if len(open) == 0 {
		return s.Store.SaveActionsRerunSearch(ctx, p.ApplicationID, p.Service, nil)
	}
	if len(search.Repositories) > 0 {
		if err = s.Store.SaveActionsRerunSearch(ctx, p.ApplicationID, p.Service, search); err != nil {
			return err
		}
		return s.Store.StepActionsRerun(ctx, group, store.ActionsRerunStep{State: "searching", Next: time.Second})
	}
	for _, e := range open {
		if err = s.Store.StepActionsRerun(ctx, e, searchOutcome(e, *search, target), e.SlotID); err != nil {
			return err
		}
	}
	return s.Store.SaveActionsRerunSearch(ctx, p.ApplicationID, p.Service, nil)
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

// matchRunJobs attaches every searched runner that took a job of the run.
func (s *Server) matchRunJobs(ctx context.Context, p store.ActionsPool, client rerunProvider, search *store.ActionsRerunSearch, repository string, open map[string]store.ActionsEviction) error {
	var jobs []actions.RunJob
	run := search.Runs[0]
	if _, err := askGitHub(ctx, func(ctx context.Context) (err error) {
		jobs, _, err = client.RunJobs(ctx, repository, run, 0)
		return
	}); err != nil {
		return err
	}
	search.Runs = search.Runs[1:]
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
		if err := s.Store.RecordActionsEvictedJob(ctx, slot, repository, run, j.RunAttempt, j.ID, p.Project, p.Environment); err != nil {
			return err
		}
	}
	return nil
}

// searchOutcome decides about a runner that a whole search did not find. Only
// a runner that was seen working can have lost a job worth an alarm.
func searchOutcome(e store.ActionsEviction, search store.ActionsRerunSearch, target actions.Target) store.ActionsRerunStep {
	where := target.Repository
	if where == "" {
		where = "the organization " + target.Organization
	}
	age, settled := time.Since(e.EvictedAt), 2*time.Minute
	if e.JobSeen {
		settled = 0
	}
	switch {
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
