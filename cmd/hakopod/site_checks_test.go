package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChecksCommand(t *testing.T) {
	var requests []string
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+strings.TrimPrefix(r.URL.RequestURI(), "/api/v1"))
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case r.Method == "GET":
			io.WriteString(w, `{"items":[{"id":"c1","name":"shop","kind":"http","status":"down","url":"https://shop.example.com","uptime_30d":99.5,"last_error":"The connection was refused."},{"id":"c2","name":"backup","kind":"job","status":"pending","period_seconds":86400,"uptime_30d":null}]}`)
		case r.Method == "DELETE":
			io.WriteString(w, `{"deleted":true}`)
		case body["kind"] == "job":
			io.WriteString(w, `{"check":{"id":"c2","name":"backup","kind":"job"},"check_in_url":"https://hakopod.example.com/api/v1/webhooks/check-ins/secret"}`)
		default:
			io.WriteString(w, `{"check":{"id":"c1","name":"shop","kind":"http"},"check_in_url":""}`)
		}
	}))
	defer server.Close()
	c := &client{url: server.URL, key: "k", http: server.Client()}
	run := func(f siteCheckFlags, args ...string) (string, error) {
		var out bytes.Buffer
		err := checksCommand(context.Background(), c, config{Project: "demo", Environment: "production"}, args, f, &out)
		return out.String(), err
	}
	out, err := run(siteCheckFlags{}, "list")
	if err != nil || requests[0] != "GET /site-checks?environment=production&project=demo" || out != "c1\tshop\tdown\t99.50%\thttps://shop.example.com\tThe connection was refused.\nc2\tbackup\tpending\t-\tevery 24h\t\n" {
		t.Fatal(out, requests, err)
	}
	out, err = run(siteCheckFlags{URL: "https://shop.example.com", Interval: "5m", ExpectedStatus: 204}, "add", "shop")
	if err != nil || body["kind"] != "http" || body["interval_seconds"] != 300.0 || body["expected_status"] != 204.0 || body["project"] != "demo" || strings.Contains(out, "curl") {
		t.Fatal(out, body, err)
	}
	out, err = run(siteCheckFlags{Every: "1d", Grace: "2h"}, "add", "backup")
	if err != nil || body["kind"] != "job" || body["period_seconds"] != 86400.0 || body["grace_seconds"] != 7200.0 || body["url"] != nil || !strings.Contains(out, `your-command && curl -fsS --retry 5 --retry-connrefused -X POST "https://hakopod.example.com/api/v1/webhooks/check-ins/secret"`) {
		t.Fatal(out, body, err)
	}
	if out, err = run(siteCheckFlags{}, "remove", "backup"); err != nil || requests[len(requests)-1] != "DELETE /site-checks/c2" || out != "removed backup and its history\n" {
		t.Fatal(out, requests, err)
	}
	sent := len(requests)
	for _, bad := range []struct {
		f    siteCheckFlags
		args []string
	}{
		{siteCheckFlags{}, nil}, {siteCheckFlags{}, []string{"add"}}, {siteCheckFlags{}, []string{"add", "x"}}, {siteCheckFlags{}, []string{"show", "x"}},
		{siteCheckFlags{URL: "https://a.example", Every: "1d"}, []string{"add", "x"}}, {siteCheckFlags{URL: "https://a.example", Grace: "1h"}, []string{"add", "x"}},
		{siteCheckFlags{Every: "1d", Interval: "5m"}, []string{"add", "x"}}, {siteCheckFlags{Every: "soon"}, []string{"add", "x"}}, {siteCheckFlags{URL: "https://a.example"}, []string{"list"}},
	} {
		if _, err := run(bad.f, bad.args...); err == nil {
			t.Errorf("accepted %v %+v", bad.args, bad.f)
		}
	}
	if len(requests) != sent {
		t.Fatal("a refused command reached the server")
	}
	if _, err = run(siteCheckFlags{}, "remove", "missing"); err == nil || !strings.Contains(err.Error(), "no check named missing in demo/production") {
		t.Fatal(err)
	}
}
