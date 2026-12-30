package actions

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Lists of runs and jobs are far larger than runner answers.
const maxRunListBytes = 4 << 20

// WorkflowRun is one run as a rerun needs it: whether it is still going, how
// it ended, and which attempt that was.
type WorkflowRun struct {
	ID         int64     `json:"id"`
	RunAttempt int64     `json:"run_attempt"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// RunJob is one job of a run with the runner that took it.
type RunJob struct {
	ID         int64    `json:"id"`
	RunID      int64    `json:"run_id"`
	RunAttempt int64    `json:"run_attempt"`
	Status     string   `json:"status"`
	Conclusion string   `json:"conclusion"`
	RunnerID   int64    `json:"runner_id"`
	RunnerName string   `json:"runner_name"`
	Labels     []string `json:"labels"`
}

// Lost reports a job that ended without success. A stopped runner's job reads
// failure or cancelled.
func (j RunJob) Lost() bool {
	switch j.Conclusion {
	case "failure", "cancelled", "timed_out", "startup_failure":
		return true
	}
	return false
}

// WorkflowRun reads one run's state.
func (c *Client) WorkflowRun(ctx context.Context, repository string, runID int64) (WorkflowRun, error) {
	var run WorkflowRun
	if !ValidRepository(repository) || runID <= 0 {
		return run, errors.New("invalid workflow run")
	}
	err := c.requestBounded(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/runs/%d?exclude_pull_requests=true", repository, runID), nil, &run, maxRunListBytes)
	if err == nil && (run.ID != runID || run.RunAttempt < 1 || run.Status == "") {
		return WorkflowRun{}, errors.New("GitHub returned another workflow run")
	}
	return run, err
}

// WorkflowRuns reads one page of a repository's runs created since a time,
// newest first. more reports that another page may follow.
func (c *Client) WorkflowRuns(ctx context.Context, repository string, since time.Time, page int) (runs []WorkflowRun, more bool, err error) {
	if !ValidRepository(repository) || page < 1 {
		return nil, false, errors.New("invalid workflow run list")
	}
	var out struct {
		Runs []WorkflowRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("/repos/%s/actions/runs?exclude_pull_requests=true&per_page=50&page=%d&created=%s", repository, page, url.QueryEscape(">="+since.UTC().Format(time.RFC3339)))
	if err = c.requestBounded(ctx, http.MethodGet, path, nil, &out, maxRunListBytes); err != nil {
		return nil, false, err
	}
	return out.Runs, len(out.Runs) >= 50, nil
}

// RunJobs reads the jobs of one attempt, or of every attempt when it is zero.
// truncated reports a run with more than 500.
func (c *Client) RunJobs(ctx context.Context, repository string, runID, attempt int64) (jobs []RunJob, truncated bool, err error) {
	if !ValidRepository(repository) || runID <= 0 || attempt < 0 {
		return nil, false, errors.New("invalid workflow run")
	}
	path := fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?filter=all&", repository, runID)
	if attempt > 0 {
		path = fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d/jobs?", repository, runID, attempt)
	}
	for page := 1; page <= 5; page++ {
		var out struct {
			Jobs []RunJob `json:"jobs"`
		}
		if err = c.requestBounded(ctx, http.MethodGet, fmt.Sprintf("%sper_page=100&page=%d", path, page), nil, &out, maxRunListBytes); err != nil {
			return nil, false, err
		}
		jobs = append(jobs, out.Jobs...)
		if len(out.Jobs) < 100 {
			return jobs, false, nil
		}
	}
	return jobs, true, nil
}

// PushedRepositories lists up to 30 repositories of an organization pushed to
// since a time, most recent first. more reports that others were left out.
func (c *Client) PushedRepositories(ctx context.Context, organization string, since time.Time) (repositories []string, more bool, err error) {
	if !(Target{Organization: organization}).Valid() {
		return nil, false, errors.New("invalid organization")
	}
	var out []struct {
		Name     string    `json:"full_name"`
		Archived bool      `json:"archived"`
		PushedAt time.Time `json:"pushed_at"`
	}
	if err = c.requestBounded(ctx, http.MethodGet, "/orgs/"+url.PathEscape(organization)+"/repos?sort=pushed&direction=desc&per_page=30", nil, &out, maxRunListBytes); err != nil {
		return nil, false, err
	}
	for _, r := range out {
		owner, _, _ := strings.Cut(r.Name, "/")
		if !r.Archived && !r.PushedAt.Before(since) && ValidRepository(r.Name) && strings.EqualFold(owner, organization) {
			repositories = append(repositories, r.Name)
		}
	}
	return repositories, len(out) >= 30 && !out[len(out)-1].PushedAt.Before(since), nil
}

// RerunJob reruns one job of a run and the jobs that depend on it. It needs
// Actions write permission on the repository.
func (c *Client) RerunJob(ctx context.Context, repository string, jobID int64) error {
	if !ValidRepository(repository) || jobID <= 0 {
		return errors.New("invalid workflow job")
	}
	return c.request(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/actions/jobs/%d/rerun", repository, jobID), map[string]any{}, nil)
}

// RerunFailedJobs reruns every failed job of a workflow run's latest attempt.
// It needs Actions write permission on the repository.
func (c *Client) RerunFailedJobs(ctx context.Context, repository string, runID int64) error {
	if !ValidRepository(repository) || runID <= 0 {
		return errors.New("invalid workflow run")
	}
	return c.request(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/actions/runs/%d/rerun-failed-jobs", repository, runID), map[string]any{}, nil)
}
