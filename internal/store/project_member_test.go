package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSetProjectMemberChecksSubjectAndRecordsChange(t *testing.T) {
	db := isolatedDatabase(t)
	ctx := context.Background()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(statement, err)
		}
	}
	exec("INSERT INTO projects(name) VALUES('demo') ON CONFLICT DO NOTHING")
	for _, id := range []string{"admin", "lead", "mate", "stranger", "disabled"} {
		exec("INSERT INTO identities(id,name,email,admin,disabled) VALUES($1,$1,$1||'@example.test',$1='admin',$1='disabled')", id)
	}
	exec("INSERT INTO identities(id,name) VALUES('robot','robot')")
	for _, team := range []string{"own", "foreign"} {
		exec("INSERT INTO teams(id,name) VALUES($1,$1)", team)
	}
	exec("INSERT INTO team_members(team_id,identity_id,role) VALUES('own','lead','member'),('own','mate','member'),('foreign','stranger','member')")
	exec("INSERT INTO project_members(project,identity_id,role) VALUES('demo','lead','admin')")
	principal := func(id string) Principal {
		t.Helper()
		session, err := db.NewSession(ctx, id, "browser", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return session.User
	}
	admin, lead := principal("admin"), principal("lead")
	missing := func(why string, err error) {
		t.Helper()
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s: %v", why, err)
		}
	}
	missing("unknown person", db.SetProjectMember(ctx, admin, "demo", "nobody", "", "viewer"))
	missing("machine identity", db.SetProjectMember(ctx, admin, "demo", "robot", "", "viewer"))
	missing("disabled person", db.SetProjectMember(ctx, admin, "demo", "disabled", "", "viewer"))
	missing("unknown team", db.SetProjectMember(ctx, admin, "demo", "", "nobody", "viewer"))
	missing("unknown project", db.SetProjectMember(ctx, admin, "nowhere", "mate", "", "viewer"))
	missing("removing a person who is no member", db.SetProjectMember(ctx, admin, "demo", "stranger", "", ""))
	missing("a stranger, by a project administrator", db.SetProjectMember(ctx, lead, "demo", "stranger", "", "viewer"))
	missing("a foreign team, by a project administrator", db.SetProjectMember(ctx, lead, "demo", "", "foreign", "viewer"))
	var events int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM audit_events WHERE action='project.member'").Scan(&events); err != nil || events != 0 {
		t.Fatal("a refused change was recorded", events, err)
	}
	for _, change := range []struct {
		by             Principal
		id, team, role string
	}{
		{lead, "mate", "", "viewer"}, {lead, "", "own", "viewer"}, {admin, "stranger", "", "developer"},
		{lead, "stranger", "", "viewer"}, {lead, "stranger", "", ""}, {admin, "", "own", ""},
	} {
		if err := db.SetProjectMember(ctx, change.by, "demo", change.id, change.team, change.role); err != nil {
			t.Fatal(change, err)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, "SELECT identity_id=$1 AND resource='demo' AND metadata->>'role'=$2 AND COALESCE(metadata->>'identity_id','')=$3 AND COALESCE(metadata->>'team_id','')=$4 FROM audit_events WHERE action='project.member' ORDER BY id DESC LIMIT 1", change.by.ID, change.role, change.id, change.team).Scan(&recorded); err != nil || !recorded {
			t.Fatal("change is not in the audit log", change, err)
		}
	}
	missing("unknown team member", db.SetTeamMember(ctx, admin, "own", "nobody", "member"))
}
