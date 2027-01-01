package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/api"
	"github.com/hakopod/hakopod/internal/store"
)

const memberPassword = "member password strong"

type testPasskey struct {
	key  *ecdsa.PrivateKey
	id   []byte
	uses uint32
}

func (p *testPasskey) ID() string { return base64.RawURLEncoding.EncodeToString(p.id) }

// answer sends a request and returns only its status and body, for calls whose
// outcome is what the test is about.
func (h *authHarness) answer(method, path, token string, body any) (int, string) {
	h.t.Helper()
	req, err := http.NewRequest(method, h.server.URL+"/api/v1"+path, bytes.NewReader(store.JSON(body)))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := h.server.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	var out bytes.Buffer
	_, _ = out.ReadFrom(res.Body)
	return res.StatusCode, out.String()
}

const unproven = "mfa_verification_required"

// answerCode is the code of a refusal, or the status when there is none.
func (h *authHarness) answerCode(method, path, token string, body any) string {
	h.t.Helper()
	status, text := h.answer(method, path, token, body)
	if match := regexp.MustCompile(`"code":"(\w+)"`).FindStringSubmatch(text); match != nil {
		return match[1]
	}
	return strconv.Itoa(status)
}

// serve puts another server in front of the same database.
func (h *authHarness) serve(server *api.Server) {
	h.server.Close()
	h.server = httptest.NewServer(server.Handler())
	h.t.Cleanup(h.server.Close)
}

func publicKeyOptions(started map[string]any) map[string]any {
	return started["options"].(map[string]any)["publicKey"].(map[string]any)
}

func (h *authHarness) addPasskey(token, password string) (*testPasskey, map[string]any) {
	h.t.Helper()
	started := h.call("POST", "/auth/passkeys/register/start", token, map[string]string{"name": "Laptop", "password": password}, 200)
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		h.t.Fatal(err)
	}
	p := &testPasskey{key: private, id: make([]byte, 32)}
	rand.Read(p.id)
	options := publicKeyOptions(started)
	credential := testRegistration(h.t, p.key, p.id, "localhost", options["challenge"].(string), h.config.PublicURL)
	return p, h.call("POST", "/auth/passkeys/register/finish", token, map[string]any{"challenge": started["challenge"], "credential": credential}, 201)
}

func (h *authHarness) assertion(p *testPasskey, user string, started map[string]any) map[string]any {
	h.t.Helper()
	p.uses++
	return testAssertion(h.t, p.key, p.id, user, "localhost", publicKeyOptions(started)["challenge"].(string), h.config.PublicURL, p.uses)
}

func (h *authHarness) verifyPasskey(token string, p *testPasskey, user string, want int) map[string]any {
	h.t.Helper()
	started := h.call("POST", "/auth/passkeys/verify/start", token, map[string]any{}, 200)
	return h.call("POST", "/auth/passkeys/verify/finish", token, map[string]any{"challenge": started["challenge"], "credential": h.assertion(p, user, started)}, want)
}

func (h *authHarness) login(email, password string) string {
	h.t.Helper()
	return h.call("POST", "/auth/login", "", map[string]string{"email": email, "password": password}, 200)["token"].(string)
}

// member joins by a copied link, the normal way in without mail delivery.
func (h *authHarness) member(owner, email string) (token, id string) {
	h.t.Helper()
	invite := h.call("POST", "/projects/demo/invites", owner, map[string]any{"email": email, "role": "developer"}, 201)
	joined := h.call("POST", "/auth/invites/accept", "", map[string]string{"token": inviteToken(h.t, invite), "name": "Member", "password": memberPassword}, 200)
	return joined["token"].(string), joined["user"].(map[string]any)["id"].(string)
}

func (h *authHarness) requireMFA(owner string) {
	h.t.Helper()
	h.grantAccess(owner, "team_mfa", "oauth_login")
	h.enrollTOTP(owner, "correct horse battery staple")
	h.call("PUT", "/organization/security", owner, map[string]any{"require_mfa": true, "expected_revision": 1}, 200)
}

func (h *authHarness) enrollTOTP(token, password string) []any {
	h.t.Helper()
	started := h.call("POST", "/auth/mfa/totp/start", token, map[string]string{"password": password}, 200)
	return h.call("POST", "/auth/mfa/totp/confirm", token, map[string]any{"challenge": started["challenge"], "code": codeFor(started["secret"].(string))}, 200)["recovery_codes"].([]any)
}

func (h *authHarness) audits(action, resource string) int {
	h.t.Helper()
	var n int
	if err := h.db.Pool.QueryRow(context.Background(), "SELECT count(*) FROM audit_events WHERE action=$1 AND resource=$2", action, resource).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// The password alone must not be enough to add a factor to an account that
// already has one, and so must not turn its session into a verified one.
func TestPasswordAloneCannotAddOrRemoveFactorOnPasskeyAccount(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	passkey, _ := h.addPasskey(token, memberPassword)
	h.requireMFA(owner)

	stolen := h.login("member@example.test", memberPassword)
	if status, body := h.answer("GET", "/projects", stolen, nil); status != 403 {
		t.Fatalf("password alone opened workloads: %d %s", status, body)
	}
	start := map[string]string{"name": "Attacker", "password": memberPassword}
	if status, body := h.answer("POST", "/auth/mfa/totp/start", stolen, start); status == 200 {
		t.Fatalf("password alone began a new authenticator: %s", body)
	}
	if status, body := h.answer("POST", "/auth/passkeys/register/start", stolen, start); status == 200 {
		t.Fatalf("password alone began a new passkey: %s", body)
	}
	if h.call("GET", "/me", stolen, nil, 200)["mfa_verified"] == true {
		t.Fatal("password alone verified the session")
	}

	// The owner of the passkey finishes the same sign-in with it.
	h.verifyPasskey(stolen, passkey, id, 200)
	h.call("GET", "/projects", stolen, nil, 200)
	h.enrollTOTP(stolen, memberPassword)
}

// Without an organization rule the session is usable, so removal is reachable.
func TestPasswordAloneCannotRemovePasskey(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	passkey, _ := h.addPasskey(token, memberPassword)
	stolen := h.login("member@example.test", memberPassword)
	if status, body := h.answer("DELETE", "/auth/passkeys/"+passkey.ID(), stolen, map[string]string{"password": memberPassword}); status == 200 {
		t.Fatalf("password alone removed the passkey: %s", body)
	}
	h.verifyPasskey(stolen, passkey, id, 200)
	h.call("DELETE", "/auth/passkeys/"+passkey.ID(), stolen, map[string]string{"password": memberPassword}, 200)
	if h.audits("passkey.add", id) != 1 || h.audits("passkey.remove", id) != 1 {
		t.Fatal("passkey changes are missing from the audit log")
	}
	var codes int
	if err := h.db.Pool.QueryRow(context.Background(), "SELECT count(*) FROM recovery_codes WHERE identity_id=$1", id).Scan(&codes); err != nil || codes != 0 {
		t.Fatal("recovery codes outlived the last factor", codes, err)
	}
}

// An enrolment begun before the account had a factor must not finish after one
// was added in another session.
func TestEnrolmentBegunBeforeFirstFactorIsRefusedAfterIt(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	token, _ := h.member(owner, "member@example.test")
	stolen := h.login("member@example.test", memberPassword)
	pending := h.call("POST", "/auth/mfa/totp/start", stolen, map[string]string{"password": memberPassword}, 200)
	pendingKey := h.call("POST", "/auth/passkeys/register/start", stolen, map[string]string{"name": "Late", "password": memberPassword}, 200)
	h.addPasskey(token, memberPassword)
	if status, body := h.answer("POST", "/auth/mfa/totp/confirm", stolen, map[string]any{"challenge": pending["challenge"], "code": codeFor(pending["secret"].(string))}); status == 200 {
		t.Fatalf("late authenticator accepted: %s", body)
	}
	private, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	raw := make([]byte, 32)
	rand.Read(raw)
	credential := testRegistration(t, private, raw, "localhost", publicKeyOptions(pendingKey)["challenge"].(string), h.config.PublicURL)
	if status, body := h.answer("POST", "/auth/passkeys/register/finish", stolen, map[string]any{"challenge": pendingKey["challenge"], "credential": credential}); status == 201 {
		t.Fatalf("late passkey accepted: %s", body)
	}
}

// An account with no factor can still enrol when the organization requires one,
// with an authenticator or with a passkey.
func TestAccountWithoutFactorCanEnrolWhenRequired(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	h.member(owner, "first@example.test")
	h.member(owner, "second@example.test")
	h.requireMFA(owner)
	first, second := h.login("first@example.test", memberPassword), h.login("second@example.test", memberPassword)
	h.call("GET", "/projects", first, nil, 403)
	h.enrollTOTP(first, memberPassword)
	h.call("GET", "/projects", first, nil, 200)
	h.call("GET", "/projects", second, nil, 403)
	h.addPasskey(second, memberPassword)
	h.call("GET", "/projects", second, nil, 200)
}

// A lost passkey: the recovery codes issued with the first factor verify the
// password session, once each, and the lost passkey can then be replaced.
func TestLostPasskeyRecoveryCode(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	token, _ := h.member(owner, "member@example.test")
	lost, registered := h.addPasskey(token, memberPassword)
	codes, _ := registered["recovery_codes"].([]any)
	if len(codes) != 10 {
		t.Fatalf("first passkey issued %d recovery codes", len(codes))
	}
	h.requireMFA(owner)
	session := h.login("member@example.test", memberPassword)
	if status, body := h.answer("POST", "/auth/mfa/verify", session, map[string]any{"code": "00000000-00000000"}); status != 401 || !strings.Contains(body, "wrong or was already used") {
		t.Fatal("a wrong code is not explained", status, body)
	}
	h.call("POST", "/auth/mfa/verify", session, map[string]any{"code": codes[0]}, 200)
	h.call("GET", "/projects", session, nil, 200)
	replacement, again := h.addPasskey(session, memberPassword)
	if again["recovery_codes"] != nil {
		t.Fatal("a second passkey silently replaced the saved recovery codes")
	}
	h.call("DELETE", "/auth/passkeys/"+lost.ID(), session, map[string]string{"password": memberPassword}, 200)
	h.call("DELETE", "/auth/passkeys/"+replacement.ID(), session, map[string]string{"password": memberPassword}, 403)
	other := h.login("member@example.test", memberPassword)
	h.call("POST", "/auth/mfa/verify", other, map[string]any{"code": codes[0]}, 401)
	// New codes replace the old set and need a verified session.
	if status, _ := h.answer("POST", "/auth/mfa/recovery-codes", other, map[string]string{"password": memberPassword}); status == 200 {
		t.Fatal("an unverified session received recovery codes")
	}
	fresh := h.call("POST", "/auth/mfa/recovery-codes", session, map[string]string{"password": memberPassword}, 200)["recovery_codes"].([]any)
	h.call("POST", "/auth/mfa/verify", other, map[string]any{"code": codes[1]}, 401)
	h.call("POST", "/auth/mfa/verify", other, map[string]any{"code": fresh[0]}, 200)
}

// A lost passkey with no recovery code left: an administrator resets the
// factors, every session ends, and the password signs in to enrol again.
func TestLostPasskeyAdministratorReset(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	h.addPasskey(token, memberPassword)
	ownerID := h.call("GET", "/me", owner, nil, 200)["id"].(string)
	h.call("POST", "/users/"+id+"/mfa/reset", token, map[string]any{}, 403)
	unverified := h.login("owner@example.test", "correct horse battery staple")
	h.enrollTOTP(owner, "correct horse battery staple")
	h.call("POST", "/users/"+id+"/mfa/reset", unverified, map[string]any{}, 403)
	h.call("POST", "/users/"+ownerID+"/mfa/reset", owner, map[string]any{}, 400)
	// No other administrator resets the owner, whatever they have proven.
	adminToken, adminID := h.member(owner, "admin@example.test")
	h.call("PATCH", "/users/"+adminID, owner, map[string]any{"admin": true, "disabled": false}, 200)
	h.enrollTOTP(adminToken, memberPassword)
	h.call("POST", "/users/"+ownerID+"/mfa/reset", adminToken, map[string]any{}, 400)
	if h.call("GET", "/me", owner, nil, 200)["mfa_verified"] != true || h.audits("mfa.reset", ownerID) != 0 {
		t.Fatal("another administrator reset the owner")
	}
	h.call("POST", "/users/"+id+"/mfa/reset", owner, map[string]any{}, 200)
	h.call("GET", "/me", token, nil, 401)
	if h.audits("mfa.reset", id) != 1 {
		t.Fatal("reset is missing from the audit log")
	}
	session := h.login("member@example.test", memberPassword)
	h.addPasskey(session, memberPassword)
	h.call("GET", "/projects", session, nil, 200)
}

// The owner account is protected from other administrators, so its reset is a
// command run on the server.
func TestOwnerFactorResetFromHost(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	h.addPasskey(owner, "correct horse battery staple")
	ctx := context.Background()
	if err := h.db.ResetFactorsFromHost(ctx, "nobody@example.test", "host"); err == nil {
		t.Fatal("reset an unknown account")
	}
	if err := h.db.ResetFactorsFromHost(ctx, "Owner@example.test", "host"); err != nil {
		t.Fatal(err)
	}
	h.call("GET", "/me", owner, nil, 401)
	h.addPasskey(h.login("owner@example.test", "correct horse battery staple"), "correct horse battery staple")
}

// Turning the authenticator off must not take away the recovery codes a
// remaining passkey depends on.
func TestRecoveryCodesSurviveWhilePasskeyRemains(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	h.addPasskey(token, memberPassword)
	codes := h.enrollTOTP(token, memberPassword)
	h.call("POST", "/auth/mfa/totp/disable", token, map[string]any{"password": memberPassword, "code": codes[0]}, 200)
	if h.audits("mfa.disable", id) != 1 {
		t.Fatal("disabling the authenticator is missing from the audit log")
	}
	session := h.login("member@example.test", memberPassword)
	h.call("POST", "/auth/mfa/verify", session, map[string]any{"code": codes[1]}, 200)
}

// A step-up belongs to the session that started it and to its own passkeys.
func TestPasskeyVerificationIsBoundToSessionAndAccount(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	passkey, _ := h.addPasskey(token, memberPassword)
	otherToken, otherID := h.member(owner, "other@example.test")
	otherKey, _ := h.addPasskey(otherToken, memberPassword)
	a, b := h.login("member@example.test", memberPassword), h.login("member@example.test", memberPassword)
	started := h.call("POST", "/auth/passkeys/verify/start", a, map[string]any{}, 200)
	h.call("POST", "/auth/passkeys/verify/finish", b, map[string]any{"challenge": started["challenge"], "credential": h.assertion(passkey, id, started)}, 401)
	started = h.call("POST", "/auth/passkeys/verify/start", a, map[string]any{}, 200)
	h.call("POST", "/auth/passkeys/verify/finish", a, map[string]any{"challenge": started["challenge"], "credential": h.assertion(otherKey, otherID, started)}, 401)
	for _, session := range []string{a, b} {
		if h.call("GET", "/me", session, nil, 200)["mfa_verified"] == true {
			t.Fatal("a foreign passkey or session verified")
		}
	}
}

// Whoever knows only the password of an administrator must not get another
// administrator, or something that amounts to one: that account could reset the
// factors of the first.
func TestPasswordAloneCannotMakeAnAdministrator(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	h.grantAccess(owner, "team_mfa", "oauth_login")
	_, helper := h.member(owner, "helper@example.test")
	adminToken, admin := h.member(owner, "admin@example.test")
	h.call("PATCH", "/users/"+admin, owner, map[string]any{"admin": true, "disabled": false}, 200)
	key := func(token string, scoped bool, want int) map[string]any {
		body := map[string]any{"name": "key", "permissions": []string{"admin", "agent:admin", "agent:credentials"}, "expires_at": time.Now().Add(time.Hour)}
		if scoped {
			body["project"], body["environment"], body["permissions"] = "demo", "development", []string{"deployments:read"}
		}
		return h.call("POST", "/keys", token, body, want)
	}
	// An administrator without a factor has nothing to prove.
	earlier := key(adminToken, false, 201)["metadata"].(map[string]any)["id"].(string)
	passkey, _ := h.addPasskey(adminToken, memberPassword)

	stolen := h.login("admin@example.test", memberPassword)
	refused := func(what, method, path, token string, body any) {
		t.Helper()
		if status, text := h.answer(method, path, token, body); status != 403 || !strings.Contains(text, "mfa_verification_required") {
			t.Fatalf("%s with the password alone: %d %s", what, status, text)
		}
	}
	refused("raised a role", "PATCH", "/users/"+helper, stolen, map[string]any{"admin": true, "disabled": false})
	// Taking access away stays possible, and does not become a detour.
	h.call("PATCH", "/users/"+helper, stolen, map[string]any{"admin": true, "disabled": true}, 200)
	refused("enabled an administrator", "PATCH", "/users/"+helper, stolen, map[string]any{"admin": true, "disabled": false})
	// The account may still administer a project or a team.
	refused("enabled an account", "PATCH", "/users/"+helper, stolen, map[string]any{"admin": false, "disabled": false})
	installationKey := map[string]any{"name": "key", "permissions": []string{"admin", "agent:admin", "agent:credentials"}, "expires_at": time.Now().Add(time.Hour)}
	refused("created an administrator key", "POST", "/keys", stolen, installationKey)
	refused("rotated an administrator key", "POST", "/keys/"+earlier+"/rotate", stolen, map[string]any{"expires_at": time.Now().Add(time.Hour)})
	key(stolen, true, 201)
	refused("changed a sign-in provider", "PUT", "/installation/login-providers/google", stolen, map[string]any{"enabled": true, "client_id": "client", "client_secret": "secret", "expected_revision": 0})
	refused("changed mail delivery", "PUT", "/installation/smtp", stolen, map[string]any{"enabled": true, "host": "mail.example.test", "port": 587, "security": "starttls", "username": "", "from_email": "from@example.test", "expected_revision": 0})
	approve := func(token string) (string, map[string]any) {
		started := h.call("POST", "/auth/device/start", "", map[string]any{"permissions": []string{"admin", "agent:admin", "agent:credentials"}}, 200)
		return started["device_code"].(string), map[string]any{"user_code": started["user_code"], "approve": true, "scope_id": "installation"}
	}
	_, approval := approve(stolen)
	refused("approved an administrator CLI", "POST", "/auth/device/approve", stolen, approval)

	// A CLI session is judged by its own assurance.
	for _, verified := range []bool{false, true} {
		cli, err := h.db.NewVerifiedSession(context.Background(), admin, "cli", "", "", []string{"admin", "agent:admin", "agent:credentials"}, verified)
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]any{"admin": true, "disabled": false}
		if verified {
			h.call("PATCH", "/users/"+helper, cli.Token, body, 200)
			h.call("PATCH", "/users/"+helper, cli.Token, map[string]any{"admin": false, "disabled": false}, 200)
		} else {
			refused("raised a role from the CLI", "PATCH", "/users/"+helper, cli.Token, body)
		}
	}

	h.verifyPasskey(stolen, passkey, admin, 200)
	device, approval := approve(stolen)
	h.call("POST", "/auth/device/approve", stolen, approval, 200)
	cli := h.call("POST", "/auth/device/token", "", map[string]any{"device_code": device}, 200)["token"].(string)
	h.call("PATCH", "/users/"+helper, cli, map[string]any{"admin": true, "disabled": false}, 200)
	machine := key(stolen, false, 201)["key"].(string)
	h.call("PATCH", "/users/"+helper, machine, map[string]any{"admin": true, "disabled": false}, 200)
}

// Root on the server can reset anybody, so the owner's password alone must not
// open a host terminal or grant one.
func TestPasswordAloneCannotReachTheHost(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	_, helper := h.member(owner, "helper@example.test")
	passkey, _ := h.addPasskey(owner, "correct horse battery staple")
	stolen := h.login("owner@example.test", "correct horse battery staple")
	grant := map[string]any{"node": "*", "permission": "nodes:terminal", "expires_at": time.Now().Add(time.Hour)}
	for path, method := range map[string]string{"/host-access/" + helper: "PUT", "/nodes/node-1/terminal": "POST"} {
		body := grant
		if method == "POST" {
			body = map[string]any{}
		}
		if status, text := h.answer(method, path, stolen, body); status != 403 || !strings.Contains(text, "mfa_verification_required") {
			t.Fatalf("%s with the password alone: %d %s", path, status, text)
		}
	}
	h.verifyPasskey(stolen, passkey, h.call("GET", "/me", stolen, nil, 200)["id"].(string), 200)
	h.call("PUT", "/host-access/"+helper, stolen, grant, 200)
	if status, text := h.answer("POST", "/nodes/node-1/terminal", stolen, map[string]any{}); status != 503 {
		t.Fatal("a verified owner was refused", status, text)
	}
}

// An agent acts with the rights of a person, but only a person at a browser may
// stop asking everybody for a second factor.
func TestOnlyAPersonTurnsOrganizationMFAOff(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	h.grantAccess(owner, "team_mfa")
	const ownerPassword = "correct horse battery staple"
	passkey, _ := h.addPasskey(owner, ownerPassword)
	id := h.call("GET", "/me", owner, nil, 200)["id"].(string)
	revision := 1
	set := func(token string, required bool, want int) map[string]any {
		t.Helper()
		out := h.call("PUT", "/organization/security", token, map[string]any{"require_mfa": required, "expected_revision": revision}, want)
		if want == 200 {
			revision++
		}
		return out
	}
	machine := h.call("POST", "/keys", owner, map[string]any{"name": "agent", "permissions": []string{"admin", "agent:admin", "agent:credentials"}, "expires_at": time.Now().Add(time.Hour)}, 201)["key"].(string)
	session, err := h.db.NewVerifiedSession(context.Background(), id, "cli", "", "", []string{"admin", "agent:admin", "agent:credentials"}, true)
	if err != nil {
		t.Fatal(err)
	}
	// Turning it on stays possible for a verified agent session.
	set(session.Token, true, 200)
	for name, token := range map[string]string{"CLI session": session.Token, "machine key": machine} {
		if code := set(token, false, 403)["error"].(map[string]any)["code"]; code != "forbidden" {
			t.Fatal(name, code)
		}
	}
	if h.call("GET", "/organization/security", owner, nil, 200)["require_mfa"] != true {
		t.Fatal("an agent turned the requirement off")
	}
	set(owner, false, 200)
	// The browser session itself must have proven the factor.
	stolen := h.login("owner@example.test", ownerPassword)
	if code := set(stolen, false, 403)["error"].(map[string]any)["code"]; code != "mfa_verification_required" {
		t.Fatal(code)
	}
	h.verifyPasskey(stolen, passkey, id, 200)
	set(stolen, false, 200)
	// Without a factor there is nothing to prove.
	adminToken, admin := h.member(owner, "admin@example.test")
	h.call("PATCH", "/users/"+admin, owner, map[string]any{"admin": true, "disabled": false}, 200)
	set(adminToken, false, 200)
}
