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
	// A row copied to another environment does not open there, not even in the
	// same project.
	f.exec("INSERT INTO model_hugging_face_tokens(project,environment,sealed) VALUES('demo','development',$1)", sealed)
	if token, err = f.db.HuggingFaceToken(f.ctx, "demo", "development"); err == nil || token != "" {
		t.Fatalf("a row copied within the project opened: %q", token)
	}
	f.exec("DELETE FROM model_hugging_face_tokens WHERE environment='development' AND project='demo'")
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

func TestRepeatedKeyMustNameTheSameHuggingFaceFiles(t *testing.T) {
	f := newModelFixture(t)
	from := func(commit, digest string) ModelAcceptance {
		in := f.request("demo", "development", "one", 4096)
		in.Model.Selection.CatalogID, in.Model.Selection.Digest = "hf.co/maker/tiny", digest
		in.Model.Selection.HuggingFace = &models.HuggingFace{Repository: "maker/tiny", Revision: "main", Commit: commit, Files: []models.HubFile{{Path: "tiny-Q4_K_M.gguf", Bytes: 1, SHA256: digest}}}
		return in
	}
	first, err := f.db.AcceptModel(f.ctx, f.admin, from(strings.Repeat("a", 40), modelTestDigest), "the-same-key")
	f.must(err)
	_, err = f.db.AcceptModel(f.ctx, f.admin, from(strings.Repeat("b", 40), strings.Repeat("1", 64)), "the-same-key")
	f.fails(err, ErrConflict, "idempotency key reused")
	// A client that lost the answer asks for the same files and gets its model.
	again, err := f.db.AcceptModel(f.ctx, f.admin, from(strings.Repeat("a", 40), modelTestDigest), "the-same-key")
	if err != nil || again.ID != first.ID || again.Selection.HuggingFace.Commit != strings.Repeat("a", 40) {
		t.Fatalf("%+v, %v", again, err)
	}
}

// The approved digest names the files, so neither can be swapped alone.
func TestRetryModelChecksTheHuggingFaceFiles(t *testing.T) {
	f := newModelFixture(t)
	source := func(content string) *models.HuggingFace {
		return &models.HuggingFace{Repository: "maker/tiny", Revision: "main", Commit: strings.Repeat("a", 40), Files: []models.HubFile{{Path: "tiny-Q4_K_M.gguf", Bytes: 1, SHA256: strings.Repeat(content, 64)}}}
	}
	in := f.request("demo", "development", "one", 4096)
	in.Model.Selection.CatalogID, in.Model.Selection.HuggingFace = "hf.co/maker/tiny", source("1")
	in.Model.Selection.Digest = source("1").Digest()
	m, err := f.db.AcceptModel(f.ctx, f.admin, in, "deploy-one")
	f.must(err)
	f.work()
	f.step(m.ID, ModelResult{Status: models.StatusError, ErrorCode: models.ErrUpstreamChanged, UpstreamDigest: source("2").Digest()})
	for _, retry := range []ModelRetry{
		{AcceptDigest: source("2").Digest(), HuggingFace: source("3")},
		{AcceptDigest: source("2").Digest()},
	} {
		_, err = f.db.RetryModel(f.ctx, f.admin, m.ID, retry)
		f.fails(err, ErrInput, "does not belong to the model's files")
	}
	m, err = f.db.RetryModel(f.ctx, f.admin, m.ID, ModelRetry{AcceptDigest: source("2").Digest(), HuggingFace: source("2")})
	if err != nil || m.Selection.Digest != source("2").Digest() {
		t.Fatalf("%+v, %v", m, err)
	}
}
