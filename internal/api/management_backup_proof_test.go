package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/api"
	"github.com/hakopod/hakopod/internal/backup"
	"github.com/hakopod/hakopod/internal/store"
)

// The management database holds password hashes and every stored credential, so
// a copy in somebody else's bucket is as good as an account.
func TestPasswordAloneCannotCopyTheManagementDatabase(t *testing.T) {
	h := newAuthHarness(t, nil)
	server := &api.Server{Store: h.db, Auth: h.config}
	if err := server.ConfigureBackups(api.BackupConfig{}); err != nil {
		t.Fatal(err)
	}
	server.Backups.Runtime = transactionBackupRuntime{}
	h.serve(server)
	ctx := context.Background()
	owner := h.owner()
	id := h.call("GET", "/me", owner, nil, 200)["id"].(string)
	application := store.NewID()
	if _, err := h.db.Pool.Exec(ctx, `INSERT INTO applications(id,project,environment,name,spec) VALUES($1,'demo','development','shop','{"name":"shop","services":{"db":{"image":"postgres:17","env":{"POSTGRES_DB":"app"}}}}')`, application); err != nil {
		t.Fatal(err)
	}
	management := backup.Source{Kind: "management", Engine: "postgresql"}
	database := backup.Source{Kind: "database", ApplicationID: application, Service: "db", Engine: "postgresql", Database: "app"}
	destination := func(token string) string {
		out := h.call("POST", "/backup-destinations", token, backup.DestinationInput{Name: "Bucket", Endpoint: "https://s3.example.test", Region: "auto", Bucket: "backups", Prefix: store.NewID(), AccessKeyID: "fixture", SecretAccessKey: "fixture"}, 201)
		return out["destination"].(map[string]any)["id"].(string)
	}
	schedule := func(destination string, source backup.Source, revision int) map[string]any {
		return map[string]any{"name": "Daily", "destination_id": destination, "source": source, "interval_hours": 24, "retention_count": 3, "enabled": true, "expected_revision": revision}
	}
	rotate := backup.DestinationInput{Name: "Bucket", Endpoint: "https://s3.example.test", Region: "auto", Bucket: "backups", AccessKeyID: "other", SecretAccessKey: "other", ExpectedRevision: 1}
	prefix := func(destination string) backup.DestinationInput {
		in := rotate
		if err := h.db.Pool.QueryRow(ctx, "SELECT config->>'prefix' FROM backup_destinations WHERE id=$1", destination).Scan(&in.Prefix); err != nil {
			t.Fatal(err)
		}
		return in
	}
	backUp := func(token, destination string, source backup.Source) (int, string) {
		t.Helper()
		return h.withKey("POST", "/backups", token, map[string]any{"destination_id": destination, "source": source})
	}
	// Three destinations, each with one kind of management backup, and one without.
	scheduled, copied, running, other := destination(owner), destination(owner), destination(owner), destination(owner)
	daily := h.call("POST", "/backup-schedules", owner, schedule(scheduled, management, 0), 201)["id"].(string)
	ordinary := h.call("POST", "/backup-schedules", owner, schedule(other, database, 0), 201)["id"].(string)
	plainSchedule := h.call("POST", "/backup-schedules", owner, schedule(other, database, 0), 201)["id"].(string)
	if status, text := backUp(owner, running, management); status != 202 {
		t.Fatal(status, text)
	}
	artifact := store.NewID()
	if _, err := h.db.Pool.Exec(ctx, `INSERT INTO backup_artifacts(id,job_id,destination_id,source,object_key,sha256,bytes,format,scope) VALUES($1,$1,$2,$3,'key',repeat('a',64),1,'pg_dump','database')`, artifact, copied, store.JSON(management)); err != nil {
		t.Fatal(err)
	}
	passkey, _ := h.addPasskey(owner, "correct horse battery staple")
	stolen := h.login("owner@example.test", "correct horse battery staple")

	type step struct {
		what, method, path string
		body               any
	}
	target := map[string]any{"application_id": application, "service": "db"}
	steps := []step{
		{"scheduled a copy", "POST", "/backup-schedules", schedule(other, management, 0)},
		{"moved the schedule to another bucket", "PUT", "/backup-schedules/" + daily, schedule(other, management, 1)},
		{"turned the schedule into another one", "PUT", "/backup-schedules/" + daily, schedule(other, database, 1)},
		{"turned another schedule into a copy", "PUT", "/backup-schedules/" + ordinary, schedule(other, management, 1)},
		{"changed a bucket with a schedule", "PUT", "/backup-destinations/" + scheduled, prefix(scheduled)},
		{"changed a bucket with a copy", "PUT", "/backup-destinations/" + copied, prefix(copied)},
		{"changed a bucket with a running copy", "PUT", "/backup-destinations/" + running, prefix(running)},
		{"planned a restore", "POST", "/backup-artifacts/" + artifact + "/restore-plan", target},
		{"restored a copy", "POST", "/backup-artifacts/" + artifact + "/restore", map[string]any{"plan_id": store.NewID(), "confirmation": "x"}},
		{"made a copy", "POST", "/backups", map[string]any{"destination_id": other, "source": management}},
	}
	for _, v := range steps {
		if status, text := h.withKey(v.method, v.path, stolen, v.body); status != 403 || !strings.Contains(text, unproven) {
			t.Errorf("the password alone %s: %d %s", v.what, status, text)
		}
	}
	// Backups of a project's database are ordinary work.
	mine := destination(stolen)
	h.call("PUT", "/backup-destinations/"+mine, stolen, prefix(mine), 200)
	h.call("POST", "/backup-schedules", stolen, schedule(mine, database, 0), 201)
	h.call("PUT", "/backup-schedules/"+plainSchedule, stolen, schedule(other, database, 1), 200)
	if status, text := backUp(stolen, mine, database); status != 202 {
		t.Error("an ordinary backup was refused", status, text)
	}
	h.verifyPasskey(stolen, passkey, id, 200)
	for _, v := range steps {
		if _, text := h.withKey(v.method, v.path, stolen, v.body); strings.Contains(text, unproven) {
			t.Errorf("a verified owner was refused: %s", v.what)
		}
	}
}

// withKey sends a request with an Idempotency-Key of its own.
func (h *authHarness) withKey(method, path, token string, body any) (int, string) {
	h.t.Helper()
	transport := h.server.Client().Transport
	h.server.Client().Transport = idempotent{transport}
	defer func() { h.server.Client().Transport = transport }()
	return h.answer(method, path, token, body)
}

type idempotent struct{ next http.RoundTripper }

func (t idempotent) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Idempotency-Key", store.NewID())
	return t.next.RoundTrip(r)
}
