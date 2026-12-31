package store

import (
	"bytes"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/models"
)

const testHubToken = "hf_StoreTestTokenThatMustNotLeak"

func TestHuggingFaceTokenStaysInItsEnvironment(t *testing.T) {
	f := newModelFixture(t)
	writer := f.key("demo", "production", "deployments:read", "deployments:write")
	reader := f.key("demo", "production", "deployments:read")
	other := f.key("other", "development", "deployments:read", "deployments:write")

	if at, err := f.db.HuggingFaceTokenState(f.ctx, writer, "demo", "production"); err != nil || at != nil {
		t.Fatalf("%v, %v", at, err)
	}
	for _, p := range []Principal{reader, other} {
		_, err := f.db.SaveHuggingFaceToken(f.ctx, p, "demo", "production", testHubToken)
		f.fails(err, ErrForbidden, "")
		_, err = f.db.HuggingFaceTokenState(f.ctx, p, "demo", "production")
		f.fails(err, ErrForbidden, "")
		_, err = f.db.DeleteHuggingFaceToken(f.ctx, p, "demo", "production")
		f.fails(err, ErrForbidden, "")
	}
	for _, token := range []string{"", "short", "two words here", "line\nbreak", strings.Repeat("a", 513)} {
		_, err := f.db.SaveHuggingFaceToken(f.ctx, writer, "demo", "production", token)
		f.fails(err, ErrInput, "")
		if token != "" && strings.Contains(err.Error(), token) {
			t.Fatal("the error repeats the token")
		}
	}
	_, err := f.db.SaveHuggingFaceToken(f.ctx, f.admin, "demo", "missing", testHubToken)
	f.fails(err, ErrInput, "does not exist")

	_, err = f.db.SaveHuggingFaceToken(f.ctx, writer, "demo", "production", "hf_first_token")
	f.must(err)
	_, err = f.db.SaveHuggingFaceToken(f.ctx, writer, "demo", "production", testHubToken)
	f.must(err)
	token, err := f.db.HuggingFaceToken(f.ctx, "demo", "production")
	if err != nil || token != testHubToken {
		t.Fatalf("%q, %v", token, err)
	}
	if token, err = f.db.HuggingFaceToken(f.ctx, "other", "development"); err != nil || token != "" {
		t.Fatalf("another environment got %q, %v", token, err)
	}

	var sealed []byte
	f.must(f.db.Pool.QueryRow(f.ctx, "SELECT sealed FROM model_hugging_face_tokens WHERE project='demo'").Scan(&sealed))
	if bytes.Contains(sealed, []byte(testHubToken)) {
		t.Fatal("the token is stored in clear")
	}
	// A row copied to another environment does not open there.
	f.exec("INSERT INTO model_hugging_face_tokens(project,environment,sealed) VALUES('other','development',$1)", sealed)
	if token, err = f.db.HuggingFaceToken(f.ctx, "other", "development"); err == nil || token != "" {
		t.Fatalf("a copied row opened: %q", token)
	}
	if n := f.count("audit_events WHERE action='model.hugging_face_token.save'"); n != 2 {
		t.Fatalf("%d audit events", n)
	}
	if n := f.count("audit_events WHERE metadata::text LIKE '%hf_%' OR resource LIKE '%hf_%'"); n != 0 {
		t.Fatal("the audit log shows a token")
	}
	deleted, err := f.db.DeleteHuggingFaceToken(f.ctx, writer, "demo", "production")
	if err != nil || !deleted {
		t.Fatal(deleted, err)
	}
	if deleted, err = f.db.DeleteHuggingFaceToken(f.ctx, writer, "demo", "production"); err != nil || deleted {
		t.Fatal(deleted, err)
	}
	if n := f.count("audit_events WHERE action='model.hugging_face_token.delete'"); n != 1 {
		t.Fatalf("%d audit events", n)
	}
	// Deleting the environment takes its token with it.
	f.exec("DELETE FROM environments WHERE project='other' AND name='development'")
	if n := f.count("model_hugging_face_tokens"); n != 0 {
		t.Fatalf("%d tokens left", n)
	}
}

func TestSameModelChoiceComparesHuggingFaceFiles(t *testing.T) {
	a := models.Selection{CatalogID: "hf.co/a/b", Quant: "Q4_0", Digest: "1", HuggingFace: &models.HuggingFace{}}
	b := a
	if b.Digest = "2"; sameModelChoice(a, b) {
		t.Fatal("other files are the same choice")
	}
	if b.Digest = "1"; !sameModelChoice(a, b) {
		t.Fatal("the same files are another choice")
	}
	if !sameModelChoice(models.Selection{CatalogID: "x", Digest: "1"}, models.Selection{CatalogID: "x", Digest: "2"}) {
		t.Fatal("a catalog update made another choice")
	}
}
