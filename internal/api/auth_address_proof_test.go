package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/api"
	"github.com/hakopod/hakopod/internal/store"
)

func inviteToken(t *testing.T, invite map[string]any) string {
	t.Helper()
	u, err := url.Parse(invite["invite_url"].(string))
	if err != nil || u.Query().Get("token") == "" {
		t.Fatal("invitation has no link", err)
	}
	return u.Query().Get("token")
}

func mailedInviteToken(t *testing.T, received <-chan string) string {
	t.Helper()
	select {
	case body := <-received:
		_, rest, found := strings.Cut(body, "/login/invite?token=")
		if !found {
			t.Fatal("invitation mail has no link")
		}
		token, err := url.QueryUnescape(strings.Fields(rest)[0])
		if err != nil {
			t.Fatal(err)
		}
		return token
	case <-time.After(2 * time.Second):
		t.Fatal("no invitation mail")
	}
	return ""
}

func (h *authHarness) emailVerified(id string) bool {
	h.t.Helper()
	var verified bool
	if err := h.db.Pool.QueryRow(context.Background(), "SELECT email_verified FROM identities WHERE id=$1", id).Scan(&verified); err != nil {
		h.t.Fatal(err)
	}
	return verified
}

func localMail(address string) func(*api.AuthConfig) {
	return func(c *api.AuthConfig) {
		c.SMTPAllowDelivery, c.SMTPAllowInsecure = true, true
		c.SMTPAddress, c.SMTPFrom = address, "accounts@example.test"
	}
}

// Whoever created a link can open it, so accepting one says nothing about the
// address, and a later provider sign-in for that address must not join it.
func TestCopiedInvitationDoesNotProveAddress(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	_, id := h.member(owner, "victim@example.test")
	if h.emailVerified(id) {
		t.Fatal("a copied link marked the address verified")
	}
	joined, err := h.db.ResolveOAuthAccount(context.Background(), "google", "victim-subject", "victim@example.test", "Victim", false, "")
	if !errors.Is(err, store.ErrAddressUnproven) || joined != "" {
		t.Fatalf("provider sign-in joined an account with somebody else's password: %q %v", joined, err)
	}
	h.login("victim@example.test", memberPassword)
}

// The API hands the link to the person inviting even when it also sends a mail,
// so only the mailed link may count as proof.
func TestOnlyTheMailedInvitationLinkProvesAddress(t *testing.T) {
	address, received := registrationSMTP(t)
	h := newAuthHarness(t, localMail(address))
	owner := h.owner()
	accept := func(token string) string {
		return h.call("POST", "/auth/invites/accept", "", map[string]string{"token": token, "name": "Member", "password": memberPassword}, 200)["user"].(map[string]any)["id"].(string)
	}
	invite := func(email string) (shown, mailed string) {
		created := h.call("POST", "/projects/demo/invites", owner, map[string]any{"email": email, "role": "viewer", "deliver": true}, 201)
		return inviteToken(t, created), mailedInviteToken(t, received)
	}
	shown, mailed := invite("first@example.test")
	if shown == mailed {
		t.Fatal("the person inviting can see the mailed link")
	}
	if h.emailVerified(accept(shown)) {
		t.Fatal("the link shown to the person inviting proved the address")
	}
	h.call("POST", "/auth/invites/accept", "", map[string]string{"token": mailed, "name": "Again", "password": memberPassword}, 401)
	_, mailed = invite("second@example.test")
	if h.call("POST", "/auth/invites/inspect", "", map[string]string{"token": mailed}, 200)["email"] != "second@example.test" {
		t.Fatal("mailed link cannot be inspected")
	}
	id := accept(mailed)
	if !h.emailVerified(id) {
		t.Fatal("the mailed link did not prove the address")
	}
	joined, err := h.db.ResolveOAuthAccount(context.Background(), "google", "second-subject", "second@example.test", "Second", false, "")
	if err != nil || joined != id {
		t.Fatal("provider sign-in refused a proven address", err)
	}
}

// An existing account accepting a copied link while signed in stays unproven.
func TestSignedInCopiedInvitationDoesNotProveAddress(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	team := h.call("POST", "/teams", owner, map[string]string{"name": "Platform"}, 201)
	invite := h.call("POST", "/teams/"+team["id"].(string)+"/invites", owner, map[string]any{"email": "member@example.test", "role": "member"}, 201)
	h.addPasskey(token, memberPassword)
	session := h.call("POST", "/auth/invites/accept", token, map[string]string{"token": inviteToken(t, invite)}, 200)
	if h.emailVerified(id) {
		t.Fatal("a copied link marked an existing address verified")
	}
	if session["user"].(map[string]any)["mfa_verified"] != true {
		t.Fatal("accepting an invitation dropped the session's verified factor")
	}
}

type providerFixture struct {
	client  *http.Client
	email   atomic.Value
	subject atomic.Value
}

func newProviderFixture(t *testing.T) (*providerFixture, func(*api.AuthConfig)) {
	t.Helper()
	f := &providerFixture{client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/token" {
			_, _ = io.WriteString(w, `{"access_token":"token","token_type":"Bearer","expires_in":300}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": f.subject.Load(), "email": f.email.Load(), "email_verified": true, "name": "Provider"})
	}))
	t.Cleanup(server.Close)
	return f, func(c *api.AuthConfig) {
		c.GoogleClientID, c.GoogleClientSecret = "google-test", "provider-secret"
		c.GoogleAuthURL, c.GoogleTokenURL, c.GoogleUserInfoURL = server.URL+"/authorize", server.URL+"/token", server.URL+"/userinfo"
	}
}

func (f *providerFixture) finish(h *authHarness, state string, cookies []*http.Cookie) (int, map[string]any) {
	h.t.Helper()
	req, _ := http.NewRequest("GET", h.server.URL+"/api/v1/auth/oauth/google/callback?"+url.Values{"state": {state}, "code": {"code"}}.Encode(), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	res, err := f.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err = json.NewDecoder(res.Body).Decode(&out); err != nil {
		h.t.Fatal(err)
	}
	return res.StatusCode, out
}

func (f *providerFixture) signIn(h *authHarness, subject, email string) (int, map[string]any) {
	h.t.Helper()
	f.subject.Store(subject)
	f.email.Store(email)
	res, err := f.client.Get(h.server.URL + "/api/v1/auth/oauth/google/start")
	if err != nil {
		h.t.Fatal(err)
	}
	res.Body.Close()
	location, _ := url.Parse(res.Header.Get("Location"))
	return f.finish(h, location.Query().Get("state"), res.Cookies())
}

// connect starts from inside the account and returns what the provider callback
// answers. between runs while the browser is at the provider.
func (f *providerFixture) connect(h *authHarness, token, password, subject, email string, between func()) (int, map[string]any) {
	h.t.Helper()
	f.subject.Store(subject)
	f.email.Store(email)
	req, _ := http.NewRequest("POST", h.server.URL+"/api/v1/auth/oauth/google/connect", strings.NewReader(string(store.JSON(map[string]string{"password": password}))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := f.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if res.StatusCode != 200 {
		return res.StatusCode, out
	}
	location, _ := url.Parse(out["authorization_url"].(string))
	if between != nil {
		between()
	}
	return f.finish(h, location.Query().Get("state"), res.Cookies())
}

// Without mail delivery a copied link is the normal way in. The person signs in
// with their password and connects the provider from inside the account.
func TestConnectProviderFromInsideUnprovenAccount(t *testing.T) {
	f, configure := newProviderFixture(t)
	h := newAuthHarness(t, configure)
	owner := h.owner()
	h.grantAccess(owner, "oauth_login")
	token, id := h.member(owner, "member@example.test")
	if status, out := f.signIn(h, "member-subject", "member@example.test"); status != 403 || out["error"].(map[string]any)["code"] != "address_unconfirmed" {
		t.Fatalf("provider joined an unproven account: %d %v", status, out)
	}
	if status, _ := f.connect(h, token, "wrong password here", "member-subject", "member@example.test", nil); status != 401 {
		t.Fatal("connected without the password", status)
	}
	if status, out := f.connect(h, token, memberPassword, "elsewhere", "somebody-else@example.test", nil); status != 403 || out["error"].(map[string]any)["code"] != "provider_address_mismatch" {
		t.Fatalf("connected a provider account of another address: %d %v", status, out)
	}
	if h.emailVerified(id) {
		t.Fatal("a refused connection proved the address")
	}
	ended := h.login("member@example.test", memberPassword)
	if status, _ := f.connect(h, ended, memberPassword, "member-subject", "member@example.test", func() { h.call("POST", "/auth/logout", ended, map[string]any{}, 200) }); status != 401 {
		t.Fatal("connected after the session ended", status)
	}
	status, out := f.connect(h, token, memberPassword, "member-subject", "member@example.test", nil)
	if status != 200 || out["connected"] != true || out["token"] != nil {
		t.Fatalf("connection failed: %d %v", status, out)
	}
	if !h.emailVerified(id) || h.audits("account.provider.connect", id) != 1 {
		t.Fatal("connecting a provider with the same verified address did not prove and record it")
	}
	security := h.call("GET", "/auth/security", token, nil, 200)
	if security["address_confirmed"] != true || len(security["providers"].([]any)) != 1 {
		t.Fatal("account security does not show the connected provider", security)
	}
	status, out = f.signIn(h, "member-subject", "member@example.test")
	if status != 200 || out["user"].(map[string]any)["id"] != id {
		t.Fatalf("connected provider does not sign in: %d %v", status, out)
	}
	// A provider account belongs to one Hakopod account.
	other, _ := h.member(owner, "other@example.test")
	if status, _ = f.connect(h, other, memberPassword, "member-subject", "other@example.test", nil); status != 409 {
		t.Fatal("one provider account was connected twice", status)
	}
}

func (h *authHarness) resetByMail(received <-chan string, email, password string) {
	h.t.Helper()
	h.call("POST", "/auth/password/forgot", "", map[string]string{"email": email}, 202)
	h.call("POST", "/auth/password/reset", "", map[string]string{"token": authMailToken(h.t, received, "/login/reset"), "password": password}, 200)
}

// The first mailed reset proves the address. Nothing that could sign in before
// that may keep working, because somebody else may have set it up.
func TestFirstMailedResetEndsEarlierAccess(t *testing.T) {
	address, received := registrationSMTP(t)
	h := newAuthHarness(t, localMail(address))
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	key := h.call("POST", "/keys", owner, map[string]any{"name": "ci", "project": "demo", "environment": "development", "permissions": []string{"deployments:read"}, "expires_at": time.Now().Add(time.Hour)}, 201)["key"].(string)
	ctx := context.Background()
	if _, err := h.db.Pool.Exec(ctx, "UPDATE api_keys SET identity_id=$1 WHERE name='ci'", id); err != nil {
		t.Fatal(err)
	}
	h.call("GET", "/me", key, nil, 200)
	// An automatic deployment acts with this account's rights whenever somebody
	// pushes to its repository. The model gateway's grant is used by the server only.
	for name, scope := range map[string][3]string{"source": {"demo", "development", "web"}, "gateway": {"model-gateway", "production", "model-gateway"}} {
		if _, err := h.db.Pool.Exec(ctx, "INSERT INTO api_keys(id,identity_id,name,digest,prefix,project,environment,application,permissions,expires_at,kind) VALUES($1,$2,$1,decode(md5($1),'hex'),'internal',$3,$4,$5,ARRAY['deployments:write'],now()+interval '1 day','integration')", name, id, scope[0], scope[1], scope[2]); err != nil {
			t.Fatal(err)
		}
	}
	h.resetByMail(received, "member@example.test", "chosen by the mailbox owner")
	h.call("GET", "/me", token, nil, 401)
	h.call("GET", "/me", key, nil, 401)
	var stopped string
	if err := h.db.Pool.QueryRow(ctx, "SELECT string_agg(name,',') FROM api_keys WHERE identity_id=$1 AND kind='integration' AND revoked_at IS NOT NULL", id).Scan(&stopped); err != nil || stopped != "source" {
		t.Fatal("wrong deployment grants ended", stopped, err)
	}
	if !h.emailVerified(id) {
		t.Fatal("a mailed reset did not prove the address")
	}
	// Later resets keep API keys, as documented.
	if _, err := h.db.Pool.Exec(ctx, "UPDATE api_keys SET revoked_at=NULL WHERE name='ci'; DELETE FROM auth_mail_limits"); err != nil {
		t.Fatal(err)
	}
	h.resetByMail(received, "member@example.test", "chosen once more by them")
	h.call("GET", "/me", key, nil, 200)
}

// A passkey signs in on its own, so a mailed reset must neither leave it valid
// on a newly proven account nor remove a second factor. It is refused instead.
func TestMailedResetRefusedWhileUnprovenAccountHasPasskey(t *testing.T) {
	address, received := registrationSMTP(t)
	h := newAuthHarness(t, localMail(address))
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	h.call("POST", "/auth/password/forgot", "", map[string]string{"email": "member@example.test"}, 202)
	pending := authMailToken(t, received, "/login/reset")
	h.addPasskey(token, memberPassword)
	h.call("POST", "/auth/password/reset", "", map[string]string{"token": pending, "password": "chosen by the mailbox owner"}, 403)
	if _, err := h.db.Pool.Exec(context.Background(), "DELETE FROM auth_mail_limits"); err != nil {
		t.Fatal(err)
	}
	h.call("POST", "/auth/password/forgot", "", map[string]string{"email": "member@example.test"}, 202)
	select {
	case body := <-received:
		if strings.Contains(body, "token=") || !strings.Contains(body, "administrator") {
			t.Fatal("mail offers a reset that will be refused")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the address owner was not told why")
	}
	if h.emailVerified(id) {
		t.Fatal("refused reset proved the address")
	}
	if _, err := h.db.Pool.Exec(context.Background(), "DELETE FROM auth_mail_limits"); err != nil {
		t.Fatal(err)
	}
	h.call("POST", "/users/"+id+"/mfa/reset", owner, map[string]any{}, 200)
	h.resetByMail(received, "member@example.test", "chosen by the mailbox owner")
}

// The owner proved control of the installation itself, so their own keys and
// passkey survive the first mailed reset.
func TestOwnerMailedResetKeepsKeysAndPasskey(t *testing.T) {
	address, received := registrationSMTP(t)
	h := newAuthHarness(t, localMail(address))
	owner := h.owner()
	h.addPasskey(owner, "correct horse battery staple")
	key := h.call("POST", "/keys", owner, map[string]any{"name": "ci", "project": "demo", "environment": "development", "permissions": []string{"deployments:read"}, "expires_at": time.Now().Add(time.Hour)}, 201)["key"].(string)
	h.resetByMail(received, "owner@example.test", "another owner password")
	h.call("GET", "/me", key, nil, 200)
	if n := len(h.call("GET", "/auth/security", h.login("owner@example.test", "another owner password"), nil, 200)["passkeys"].([]any)); n != 1 {
		t.Fatal("owner passkey was removed")
	}
}

// Whoever created the invitation may have added an authenticator. The address
// owner then meets a code they never set up, and must learn what to do.
func TestAddressOwnerLearnsAboutAnUnknownAuthenticator(t *testing.T) {
	address, received := registrationSMTP(t)
	h := newAuthHarness(t, localMail(address))
	owner := h.owner()
	token, id := h.member(owner, "member@example.test")
	h.enrollTOTP(token, memberPassword)
	h.call("POST", "/auth/password/forgot", "", map[string]string{"email": "member@example.test"}, 202)
	body := <-received
	if !strings.Contains(body, "never set up an authenticator") || !strings.Contains(body, "API keys and automatic deployments") {
		t.Fatal("the reset mail does not explain what follows", body)
	}
	const chosen = "chosen by the mailbox owner"
	mailed := make(chan string, 1)
	mailed <- body
	h.call("POST", "/auth/password/reset", "", map[string]string{"token": authMailToken(t, mailed, "/login/reset"), "password": chosen}, 200)
	login := map[string]string{"email": "member@example.test", "password": chosen}
	if status, text := h.answer("POST", "/auth/login", "", login); status != 401 || !strings.Contains(text, "mfa_required") || !strings.Contains(text, "ask an administrator") {
		t.Fatal(status, text)
	}
	h.call("POST", "/users/"+id+"/mfa/reset", owner, map[string]any{}, 200)
	h.call("POST", "/auth/login", "", login, 200)
}

// Mail to an address with the Kelvin sign goes to another mailbox than mail to
// the address it becomes in lower case.
func TestLookalikeAddressDoesNotReachAnAccount(t *testing.T) {
	address, received := registrationSMTP(t)
	h := newAuthHarness(t, localMail(address))
	owner := h.owner()
	h.member(owner, "mike@example.test")
	h.call("POST", "/auth/password/forgot", "", map[string]string{"email": "mi\u212ae@example.test"}, 400)
	h.call("POST", "/projects/demo/invites", owner, map[string]any{"email": "mi\u212ae@example.test", "role": "developer"}, 400)
	select {
	case body := <-received:
		t.Fatal("mail was sent to the lookalike", body)
	case <-time.After(300 * time.Millisecond):
	}
}

// People shows the same answer as the account itself.
func TestPeopleShowsUnprovenAddresses(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	_, id := h.member(owner, "member@example.test")
	if _, err := h.db.Pool.Exec(context.Background(), "UPDATE identities SET email_verified=true,email_proof_unknown=true WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	for _, item := range h.call("GET", "/users", owner, nil, 200)["items"].([]any) {
		if user := item.(map[string]any); user["id"] == id && user["email_verified"] == true {
			t.Fatal("an unproven address is shown as confirmed")
		}
	}
}
