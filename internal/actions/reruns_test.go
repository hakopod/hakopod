package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRerunRequests(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	jobs := func(n int) string {
		list := make([]RunJob, n)
		for i := range list {
			list[i] = RunJob{ID: int64(i + 1), RunID: 42, RunnerName: "hakopod-fixture", Conclusion: "failure"}
		}
		data, _ := json.Marshal(map[string]any{"jobs": list})
		return string(data)
	}
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		page := r.URL.Query().Get("page")
		switch r.URL.Path {
		case "/repos/team/repo/actions/runs/42":
			fmt.Fprint(w, `{"id":42,"run_attempt":2,"status":"completed","conclusion":"failure"}`)
		case "/repos/team/repo/actions/runs/43":
			fmt.Fprint(w, `{"id":42,"run_attempt":2,"status":"completed"}`)
		case "/repos/team/repo/actions/runs":
			fmt.Fprint(w, `{"workflow_runs":[{"id":42,"run_attempt":1,"status":"completed"}]}`)
		case "/repos/team/repo/actions/runs/42/attempts/1/jobs":
			if page == "1" {
				fmt.Fprint(w, jobs(100))
			} else {
				fmt.Fprint(w, jobs(1))
			}
		case "/repos/team/repo/actions/runs/42/jobs":
			fmt.Fprint(w, jobs(100))
		case "/orgs/team/repos":
			fmt.Fprint(w, `[{"full_name":"team/new","pushed_at":"2026-12-20T00:00:00Z"},{"full_name":"team/archived","archived":true,"pushed_at":"2026-12-20T00:00:00Z"},{"full_name":"other/repo","pushed_at":"2026-12-20T00:00:00Z"},{"full_name":"team/old","pushed_at":"2026-01-01T00:00:00Z"}]`)
		default:
			w.WriteHeader(201)
		}
	}))
	defer server.Close()
	c, _ := New("github_fixture_private_credential")
	c.base = server.URL
	ctx := context.Background()

	if run, err := c.WorkflowRun(ctx, "team/repo", 42); err != nil || run.RunAttempt != 2 || run.Conclusion != "failure" {
		t.Fatal(run, err)
	}
	if _, err := c.WorkflowRun(ctx, "team/repo", 43); err == nil {
		t.Fatal("accepted another run's state")
	}
	if runs, more, err := c.WorkflowRuns(ctx, "team/repo", since, 1); err != nil || more || len(runs) != 1 {
		t.Fatal(runs, more, err)
	}
	if list, more, err := c.RunJobs(ctx, "team/repo", 42, 1, 1); err != nil || !more || len(list) != 100 || !list[0].Lost() {
		t.Fatal(len(list), more, err)
	}
	if list, more, err := c.RunJobs(ctx, "team/repo", 42, 1, 2); err != nil || more || len(list) != 1 {
		t.Fatal(len(list), more, err)
	}
	if list, more, err := c.RunJobs(ctx, "team/repo", 42, 0, 5); err != nil || !more || len(list) != 100 {
		t.Fatal(len(list), more, err)
	}
	// team/old was left out, and a schedule can still run there.
	if repositories, more, err := c.PushedRepositories(ctx, "team", since); err != nil || !more || !slices.Equal(repositories, []string{"team/new"}) {
		t.Fatal(repositories, more, err)
	}
	if err := c.RerunJob(ctx, "team/repo", 7); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"GET /repos/team/repo/actions/runs?exclude_pull_requests=true&per_page=50&page=1&created=%3E%3D2026-12-01T00%3A00%3A00Z",
		"GET /repos/team/repo/actions/runs/42/jobs?filter=all&per_page=100&page=5",
		"POST /repos/team/repo/actions/jobs/7/rerun",
	} {
		if !slices.Contains(got, want) {
			t.Error("missing request", want, got)
		}
	}

	sent := len(got)
	_, e1 := c.WorkflowRun(ctx, "../x", 1)
	_, _, e2 := c.WorkflowRuns(ctx, "team/repo?x", since, 1)
	_, _, e3 := c.RunJobs(ctx, "team/repo", 0, 1, 1)
	_, _, e4 := c.PushedRepositories(ctx, "../team", since)
	if e1 == nil || e2 == nil || e3 == nil || e4 == nil || c.RerunJob(ctx, "team/repo", 0) == nil || len(got) != sent {
		t.Fatal("invalid input reached GitHub", got[sent:])
	}
}

func TestRateLimitsAreNotRefusals(t *testing.T) {
	for name, test := range map[string]struct {
		status  int
		header  string
		value   string
		limited bool
	}{
		"permission":         {403, "", "", false},
		"missing":            {404, "", "", false},
		"quota":              {403, "X-RateLimit-Remaining", "0", true},
		"quota left":         {403, "X-RateLimit-Remaining", "4000", false},
		"secondary":          {403, "Retry-After", "60", true},
		"too many":           {429, "", "", true},
		"missing, last call": {404, "X-RateLimit-Remaining", "0", false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.header != "" {
					w.Header().Set(test.header, test.value)
				}
				w.WriteHeader(test.status)
				fmt.Fprint(w, "private-provider-value")
			}))
			defer server.Close()
			for _, budget := range []*RequestBudget{nil, {}} {
				c, err := NewWithBudget("github_fixture_private_credential", budget)
				if err != nil {
					t.Fatal(err)
				}
				c.base = server.URL
				err = c.RerunJob(context.Background(), "team/repo", 7)
				var status *StatusError
				if !errors.As(err, &status) || status.Status != test.status || status.Limited != test.limited || strings.Contains(err.Error(), "private") {
					t.Fatalf("budget %t: %#v", budget != nil, err)
				}
			}
		})
	}
}

func TestNewerWorkflowRun(t *testing.T) {
	run := WorkflowRun{ID: 1, WorkflowID: 9, RunNumber: 5, Event: "push", HeadBranch: "a&b", HeadSHA: "old", CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	run.HeadRepository.ID = 3
	for name, test := range map[string]struct {
		change func(*WorkflowRun)
		newer  bool
	}{
		"newer":       {func(*WorkflowRun) {}, true},
		"same commit": {func(r *WorkflowRun) { r.HeadSHA = "old" }, false},
		"older":       {func(r *WorkflowRun) { r.RunNumber = 4 }, false},
		"a fork":      {func(r *WorkflowRun) { r.HeadRepository.ID = 4 }, false},
	} {
		t.Run(name, func(t *testing.T) {
			other := run
			other.ID, other.RunNumber, other.HeadSHA = 2, 6, "new"
			test.change(&other)
			var got string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.RequestURI()
				_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []WorkflowRun{other, run}})
			}))
			defer server.Close()
			c, _ := New("github_fixture_private_credential")
			c.base = server.URL
			newer, err := c.NewerWorkflowRun(context.Background(), "team/repo", run)
			if err != nil || newer != test.newer {
				t.Fatal(newer, err)
			}
			if want := "/repos/team/repo/actions/workflows/9/runs?branch=a%26b&created=%3E%3D2026-12-01T00%3A00%3A00Z&event=push&exclude_pull_requests=true&page=1&per_page=100"; got != want {
				t.Fatal(got)
			}
		})
	}
	// Runs of one commit are the same work only for events without inputs.
	for event, newer := range map[string]bool{"push": false, "pull_request": false, "pull_request_target": false, "merge_group": false, "schedule": false,
		"workflow_dispatch": true, "repository_dispatch": true, "pull_request_review": true, "pull_request_review_comment": true, "workflow_run": true, "release": true} {
		old, later := run, run
		old.Event, later.Event, later.ID, later.RunNumber = event, event, 2, 6
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []WorkflowRun{later, old}})
		}))
		c, _ := New("github_fixture_private_credential")
		c.base = server.URL
		if got, err := c.NewerWorkflowRun(context.Background(), "team/repo", old); err != nil || got != newer {
			t.Error("a later", event, "run of the same commit reads as newer:", got, err)
		}
		server.Close()
	}
	c, _ := New("github_fixture_private_credential")
	if _, err := c.NewerWorkflowRun(context.Background(), "team/repo", WorkflowRun{ID: 1}); err == nil {
		t.Fatal("an unknown workflow reads as not newer")
	}
}
