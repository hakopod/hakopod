package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/store"
)

type siteCheckFlags struct {
	URL, Interval, Every, Grace string
	ExpectedStatus              int
	JSON                        bool
}

// seconds sets one duration field when its flag was given.
func (f siteCheckFlags) seconds(body map[string]any, field, name, value string) error {
	if value == "" {
		return nil
	}
	d, err := parseSpan(value)
	if err != nil || d%time.Second != 0 {
		return &exitError{2, "--" + name + " needs a duration such as 5m, 2h or 1d"}
	}
	body[field] = int64(d / time.Second)
	return nil
}

// checksCommand manages site checks. add makes a site from --url or a job from --every.
func checksCommand(ctx context.Context, c *client, cfg config, args []string, f siteCheckFlags, out io.Writer) error {
	usage := &exitError{2, "usage: hakopod checks list | checks add NAME --url URL [--expected-status CODE] [--interval 1m] | checks add NAME --every 1d [--grace 1h] | checks remove NAME_OR_ID"}
	if len(args) == 0 || (args[0] != "list" || len(args) != 1) && (args[0] != "add" && args[0] != "remove" || len(args) != 2) {
		return usage
	}
	if args[0] != "add" && (f.URL != "" || f.Interval != "" || f.Every != "" || f.Grace != "" || f.ExpectedStatus != 0) {
		return &exitError{2, "--url, --expected-status, --interval, --every and --grace apply only to checks add"}
	}
	if args[0] == "add" {
		body := map[string]any{"project": cfg.Project, "environment": cfg.Environment, "name": args[1], "kind": "http"}
		switch {
		case (f.URL == "") == (f.Every == ""):
			return &exitError{2, "give either --url for a site or --every for a job"}
		case f.URL != "" && f.Grace != "":
			return &exitError{2, "--grace applies only to a job"}
		case f.Every != "" && (f.Interval != "" || f.ExpectedStatus != 0):
			return &exitError{2, "--interval and --expected-status apply only to a site"}
		case f.URL != "":
			body["url"], body["expected_status"] = f.URL, f.ExpectedStatus
		default:
			body["kind"] = "job"
		}
		if err := errors.Join(f.seconds(body, "interval_seconds", "interval", f.Interval), f.seconds(body, "period_seconds", "every", f.Every), f.seconds(body, "grace_seconds", "grace", f.Grace)); err != nil {
			return &exitError{2, err.Error()}
		}
		var created struct {
			Check      store.SiteCheck `json:"check"`
			CheckInURL string          `json:"check_in_url"`
		}
		if err := c.request(ctx, "POST", "/site-checks", body, "", &created); err != nil {
			return err
		}
		if f.JSON {
			return printJSON(created)
		}
		fmt.Fprintf(out, "added %s (%s)\n", created.Check.Name, created.Check.ID)
		if created.CheckInURL != "" {
			address := created.CheckInURL
			if strings.HasPrefix(address, "/") {
				address = c.url + address // The server does not know its public address.
			}
			fmt.Fprintf(out, "\nCall this secret address after each successful run. It is shown only now:\n\n  your-command && curl -fsS --retry 5 --retry-connrefused -X POST \"%s\"\n", address)
		}
		return nil
	}
	var page struct {
		Items []store.SiteCheck `json:"items"`
	}
	if err := c.request(ctx, "GET", "/site-checks?"+url.Values{"project": {cfg.Project}, "environment": {cfg.Environment}}.Encode(), nil, "", &page); err != nil {
		return err
	}
	if args[0] == "list" {
		if f.JSON {
			return printJSON(map[string]any{"items": page.Items})
		}
		for _, check := range page.Items {
			uptime := "-"
			if check.Uptime30d != nil {
				uptime = fmt.Sprintf("%.2f%%", *check.Uptime30d)
			}
			target := check.URL
			if check.Kind == "job" {
				target = "every " + strings.NewReplacer("h0m0s", "h", "m0s", "m").Replace((time.Duration(check.PeriodSeconds) * time.Second).String())
			}
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\n", check.ID, check.Name, check.Status, uptime, target, check.LastError)
		}
		return nil
	}
	for _, check := range page.Items {
		if check.ID != args[1] && check.Name != args[1] {
			continue
		}
		if err := c.request(ctx, "DELETE", "/site-checks/"+url.PathEscape(check.ID), nil, "", nil); err != nil {
			return err
		}
		if f.JSON {
			return printJSON(map[string]any{"id": check.ID, "deleted": true})
		}
		fmt.Fprintf(out, "removed %s and its history\n", check.Name)
		return nil
	}
	return &exitError{2, "no check named " + args[1] + " in " + cfg.Project + "/" + cfg.Environment}
}
