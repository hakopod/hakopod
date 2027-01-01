package store

import (
	"context"
	"testing"
)

// Accounts from before the change: what the database can tell apart decides
// whether their verified mark counts as proof.
func TestMigration120KeepsAccountsAndQuestionsUnrecordedProof(t *testing.T) {
	db := isolatedDatabase(t)
	ctx := context.Background()
	for _, statement := range []string{
		"DROP TABLE dns_record_writes",
		"ALTER TABLE identities DROP COLUMN email_proof_unknown",
		"ALTER TABLE invites DROP COLUMN mail_digest",
		"DELETE FROM schema_migrations WHERE version=120",
	} {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	accounts := []struct {
		name                         string
		password, verified, provider bool
		audit                        string
		unknown, review              bool
	}{
		{name: "invited", password: true, verified: true, audit: "invite.accept", unknown: true},
		{name: "registered", password: true, verified: true, audit: "account.register"},
		{name: "reset", password: true, verified: true, audit: "account.password.reset"},
		{name: "joined", password: true, verified: true, provider: true, audit: "invite.accept", review: true},
		{name: "provider", verified: true, provider: true, audit: "account.register"},
		{name: "unverified", password: true},
	}
	for _, a := range accounts {
		var hash []byte
		if a.password {
			hash = []byte("hash")
		}
		if _, err := db.Pool.Exec(ctx, "INSERT INTO identities(id,name,email,email_verified,password_hash) VALUES($1,$1,$1||'@example.test',$2,$3)", a.name, a.verified, hash); err != nil {
			t.Fatal(err)
		}
		if a.audit != "" {
			if _, err := db.Pool.Exec(ctx, "INSERT INTO audit_events(identity_id,action,resource) VALUES($1,$2,$1)", a.name, a.audit); err != nil {
				t.Fatal(err)
			}
		}
		if a.provider {
			if _, err := db.Pool.Exec(ctx, "INSERT INTO oauth_identities(provider,subject,identity_id) VALUES('google',$1,$1)", a.name); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		var verified, unknown, review bool
		if err := db.Pool.QueryRow(ctx, "SELECT email_verified,email_proof_unknown,EXISTS(SELECT 1 FROM audit_events WHERE action='account.review' AND resource=i.id) FROM identities i WHERE id=$1", a.name).Scan(&verified, &unknown, &review); err != nil {
			t.Fatal(err)
		}
		if verified != a.verified || unknown != a.unknown || review != a.review {
			t.Fatalf("%s: verified %v, proof unknown %v, review %v", a.name, verified, unknown, review)
		}
	}
	// The previous version may still be running and does not know the column.
	if _, err := db.Pool.Exec(ctx, "INSERT INTO identities(id,name,email,email_verified) VALUES('late','late','late@example.test',true)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveOAuthAccount(ctx, "google", "late", "late@example.test", "", false, ""); err != ErrAddressUnproven {
		t.Fatal("an account of the previous version counts as proven", err)
	}
	// A provider sign-in for the questioned account is refused, one that was
	// connected before keeps working, and neither loses its verified mark.
	if _, err := db.ResolveOAuthAccount(ctx, "google", "new", "invited@example.test", "", false, ""); err != ErrAddressUnproven {
		t.Fatal("joined an account without recorded proof", err)
	}
	if id, err := db.ResolveOAuthAccount(ctx, "google", "joined", "joined@example.test", "", false, ""); err != nil || id != "joined" {
		t.Fatal("an existing connection stopped working", id, err)
	}
	if id, err := db.ResolveOAuthAccount(ctx, "google", "registered", "registered@example.test", "", false, ""); err != nil || id != "registered" {
		t.Fatal("a registered account can no longer use its provider", id, err)
	}
}
