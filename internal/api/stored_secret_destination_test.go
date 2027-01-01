package api_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/hakopod/hakopod/internal/api"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

// installationAgent is an administrator key that may change settings, with or
// without the separate credentials grant.
func (h *authHarness) installationAgent(owner string, permissions ...string) string {
	h.t.Helper()
	p, err := h.db.Authenticate(context.Background(), owner)
	if err != nil {
		h.t.Fatal(err)
	}
	_, token, err := h.db.CreateKey(context.Background(), p, store.KeyInput{Name: "settings-agent-" + store.NewID()[:8], Permissions: append([]string{"admin", "agent:admin"}, permissions...), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		h.t.Fatal(err)
	}
	return token
}

// status returns the response status of one call without asserting it.
func (h *authHarness) status(method, path, token string, body any) (int, string) {
	h.t.Helper()
	r, _ := http.NewRequest(method, h.server.URL+"/api/v1"+path, strings.NewReader(string(store.JSON(body))))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	response, err := h.server.Client().Do(r)
	if err != nil {
		h.t.Fatal(err)
	}
	defer response.Body.Close()
	var out struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.NewDecoder(response.Body).Decode(&out)
	return response.StatusCode, out.Message + out.Error.Message
}

func with(base map[string]any, changes map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range changes {
		out[k] = v
	}
	return out
}

func TestSavedSMTPPasswordStaysWithItsServer(t *testing.T) {
	const password = "saved-destination-password"
	for _, source := range []string{"settings", "operator"} {
		t.Run(source, func(t *testing.T) {
			trusted, other := settingsSMTP(t, "starttls"), settingsSMTP(t, "starttls")
			h := newAuthHarness(t, func(c *api.AuthConfig) {
				c.SMTPRootCAs = trusted.roots
				if source == "operator" {
					c.SMTPAllowDelivery, c.SMTPAddress, c.SMTPUsername, c.SMTPPassword, c.SMTPFrom = true, trusted.address, "fixture-user", password, "settings@example.test"
				}
			})
			owner := h.owner()
			revision := int64(0)
			if source == "settings" {
				saved := smtpInput(trusted.address, "starttls", 0)
				saved["password"] = password
				h.call("PUT", "/installation/smtp", owner, saved, 200)
				revision = 1
			}
			for name, token := range map[string]string{"agent": h.installationAgent(owner), "agent with credentials": h.installationAgent(owner, "agent:credentials"), "owner": owner} {
				moved := smtpInput(other.address, "starttls", revision)
				code, message := h.status("PUT", "/installation/smtp", token, moved)
				if code == 200 {
					h.status("POST", "/installation/smtp/test", owner, map[string]any{"expected_revision": revision + 1})
					select {
					case m := <-other.messages:
						t.Fatalf("%s: a changed host received the saved password (%t)", name, m.password == password)
					case <-time.After(3 * time.Second):
						t.Fatalf("%s: changed host accepted without the password", name)
					}
				}
				want, word := 400, "password"
				if name == "agent" {
					want, word = 403, "agent:credentials"
				}
				if code != want || !strings.Contains(message, word) || strings.Contains(message, password) {
					t.Fatalf("%s: changed host = %d %q", name, code, message)
				}
			}
			// Every part of the destination counts, also while delivery is off.
			base := smtpInput(trusted.address, "starttls", revision)
			for field, value := range map[string]any{"port": 2525, "security": "tls", "username": "someone-else", "host": "smtp.example.test"} {
				if code, _ := h.status("PUT", "/installation/smtp", owner, with(base, map[string]any{field: value, "enabled": false})); code != 400 {
					t.Fatalf("changed %s kept the password: %d", field, code)
				}
			}
			// The rest of the form can still be edited without the password.
			h.call("PUT", "/installation/smtp", h.installationAgent(owner, "agent:credentials"), with(base, map[string]any{"from_email": "renamed@example.test"}), 200)
			h.call("POST", "/installation/smtp/test", owner, map[string]any{"expected_revision": revision + 1}, 200)
			if m := nextSMTP(t, trusted); m.password != password {
				t.Fatal("the unchanged server lost its password")
			}
			// Moving works with a new password, or with none at all.
			moved := smtpInput(other.address, "starttls", revision+1)
			h.call("PUT", "/installation/smtp", h.installationAgent(owner), with(moved, map[string]any{"password": "second-password"}), 403)
			h.call("PUT", "/installation/smtp", h.installationAgent(owner, "agent:credentials"), with(moved, map[string]any{"password": "second-password"}), 200)
			h.call("POST", "/installation/smtp/test", owner, map[string]any{"expected_revision": revision + 2}, 200)
			if m := nextSMTP(t, other); m.password != "second-password" {
				t.Fatal("moved server did not get the new password")
			}
			h.call("PUT", "/installation/smtp", owner, with(smtpInput("smtp.example.test:587", "starttls", revision+2), map[string]any{"clear_password": true}), 200)
		})
	}
}

// oidcFixture is a loopback OpenID Connect provider that asserts one email and
// records the client secrets it is sent.
type oidcFixture struct {
	*httptest.Server
	mu             sync.Mutex
	nonce, client  string
	subject, email string
	secrets        []string
}

func newOIDCFixture(t *testing.T, subject, email string) *oidcFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "fixture"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &oidcFixture{subject: subject, email: email}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": f.URL, "authorization_endpoint": f.URL + "/authorize", "token_endpoint": f.URL + "/token", "jwks_uri": f.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "fixture", Algorithm: "RS256", Use: "sig"}}})
		case "/token":
			_ = r.ParseForm()
			f.mu.Lock()
			defer f.mu.Unlock()
			secret := r.PostForm.Get("client_secret")
			if _, basic, ok := r.BasicAuth(); ok {
				secret = basic
			}
			f.secrets = append(f.secrets, secret)
			signed, _ := signer.Sign(store.JSON(map[string]any{"iss": f.URL, "aud": f.client, "sub": f.subject, "exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(), "nonce": f.nonce, "email": f.email, "email_verified": true, "name": "Fixture"}))
			raw, _ := signed.CompactSerialize()
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture", "token_type": "Bearer", "id_token": raw})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// signIn runs the browser flow against the configured issuer and returns the
// callback status and body.
func (f *oidcFixture) signIn(h *authHarness) (int, map[string]any) {
	h.t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	start, err := client.Get(h.server.URL + "/api/v1/auth/oauth/oidc/start")
	if err != nil {
		h.t.Fatal(err)
	}
	start.Body.Close()
	if start.StatusCode != 302 {
		h.t.Fatalf("OIDC start = %d", start.StatusCode)
	}
	u, _ := url.Parse(start.Header.Get("Location"))
	f.mu.Lock()
	f.nonce, f.client = u.Query().Get("nonce"), u.Query().Get("client_id")
	f.mu.Unlock()
	r, _ := http.NewRequest("GET", h.server.URL+"/api/v1/auth/oauth/oidc/callback?"+url.Values{"state": {u.Query().Get("state")}, "code": {"code"}}.Encode(), nil)
	for _, cookie := range start.Cookies() {
		r.AddCookie(cookie)
	}
	response, err := client.Do(r)
	if err != nil {
		h.t.Fatal(err)
	}
	defer response.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(response.Body).Decode(&out)
	return response.StatusCode, out
}

func trustLoopbackTLS(t *testing.T, servers ...*oidcFixture) {
	t.Helper()
	roots := x509.NewCertPool()
	for _, s := range servers {
		roots.AddCert(s.Certificate())
	}
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	http.DefaultTransport = transport
	t.Cleanup(func() { transport.CloseIdleConnections(); http.DefaultTransport = previous })
}

func TestSavedLoginClientSecretStaysWithItsIssuer(t *testing.T) {
	const secret = "saved-client-secret"
	path := "/installation/login-providers/oidc"
	for _, source := range []string{"settings", "operator"} {
		t.Run(source, func(t *testing.T) {
			trusted, other := newOIDCFixture(t, "owner-subject", "owner@example.test"), newOIDCFixture(t, "other-subject", "owner@example.test")
			trustLoopbackTLS(t, trusted, other)
			h := newAuthHarness(t, func(c *api.AuthConfig) {
				if source == "operator" {
					c.OIDCClientID, c.OIDCClientSecret, c.OIDCIssuerURL = "client", secret, trusted.URL
				}
			})
			owner := h.owner()
			if _, err := h.db.Pool.Exec(t.Context(), "UPDATE identities SET email_verified=true,email_proof_unknown=false WHERE email='owner@example.test'"); err != nil {
				t.Fatal(err)
			}
			base := map[string]any{"enabled": true, "client_id": "client", "issuer_url": trusted.URL, "expected_revision": 0}
			revision := 0
			if source == "settings" {
				h.call("PUT", path, owner, with(base, map[string]any{"client_secret": secret}), 200)
				revision = 1
			}
			base["expected_revision"] = revision
			for name, token := range map[string]string{"agent": h.installationAgent(owner), "agent with credentials": h.installationAgent(owner, "agent:credentials"), "owner": owner} {
				code, message := h.status("PUT", path, token, with(base, map[string]any{"issuer_url": other.URL}))
				if code == 200 {
					signedIn, session := other.signIn(h)
					user, _ := session["user"].(map[string]any)
					t.Fatalf("%s: a changed issuer received the saved client secret (%t) and signed in as the owner (%d, %t)", name, len(other.secrets) == 1 && other.secrets[0] == secret, signedIn, user["owner"] == true)
				}
				want, word := 400, "client secret"
				if name == "agent" {
					want, word = 403, "agent:credentials"
				}
				if code != want || !strings.Contains(message, word) {
					t.Fatalf("%s: changed issuer = %d %q", name, code, message)
				}
			}
			for field, value := range map[string]any{"issuer_url": other.URL, "client_id": "another"} {
				if code, _ := h.status("PUT", path, owner, with(base, map[string]any{field: value, "enabled": false})); code != 400 {
					t.Fatalf("changed %s kept the client secret: %d", field, code)
				}
			}
			// The same issuer keeps its secret, also for an agent.
			h.call("PUT", path, h.installationAgent(owner), base, 200)
			if code, body := trusted.signIn(h); code != 200 || trusted.secrets[len(trusted.secrets)-1] != secret {
				t.Fatalf("unchanged issuer lost its secret: %d %v", code, body)
			}
			moved := with(base, map[string]any{"issuer_url": other.URL, "client_secret": "second-secret", "expected_revision": revision + 1})
			h.call("PUT", path, h.installationAgent(owner), moved, 403)
			h.call("PUT", path, owner, moved, 200)
			if code, body := other.signIn(h); code != 200 || other.secrets[len(other.secrets)-1] != "second-secret" {
				t.Fatalf("moved issuer: %d %v", code, body)
			}
			// Removing the provider needs no secret.
			h.call("PUT", path, owner, map[string]any{"enabled": false, "client_id": "", "issuer_url": "", "clear_secret": true, "expected_revision": revision + 2}, 200)
		})
	}
}

func TestSavedConnectorSecretsStayWithTheirServer(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	grantPrivateAccess(t, h)
	revision := 0
	put := func(connector, secrets map[string]any) int {
		t.Helper()
		policy := with(map[string]any{"enabled": false, "client_ip_source": "connection", "trusted_proxy_cidrs": []string{}, "client_ip_header": "", "allow_cidrs": []string{}}, connector)
		body := map[string]any{"expected_revision": revision, "policy": policy}
		if secrets != nil {
			body["connector_secrets"] = secrets
		}
		code, _ := h.accessCall("PUT", "/api/v1/installation/access", owner, "", body)
		if code == 200 {
			revision++
		}
		return code
	}
	tailscale := func(login, hostname string) map[string]any {
		return map[string]any{"tailscale": map[string]any{"hostname": hostname, "tags": []string{}, "login_server": login}}
	}
	key := map[string]any{"tailscale_auth_key": "tskey-auth-0123456789abcdef"}
	if code := put(tailscale("https://headscale.example.test", "hakopod"), key); code != 200 {
		t.Fatalf("save = %d", code)
	}
	if code := put(tailscale("https://headscale.example.test", "renamed"), nil); code != 200 {
		t.Fatalf("rename = %d", code)
	}
	for _, login := range []string{"https://other.example.test", ""} {
		if code := put(tailscale(login, "renamed"), nil); code != 400 {
			t.Fatalf("auth key kept for login server %q: %d", login, code)
		}
	}
	if code := put(tailscale("https://other.example.test", "renamed"), key); code != 200 {
		t.Fatalf("move with key = %d", code)
	}
	ipsec := func(address, remote string) map[string]any {
		return map[string]any{"ipsec": map[string]any{"remote_address": address, "local_id": "hakopod", "remote_id": remote, "remote_networks": []string{"10.20.0.0/16"}}}
	}
	psk := map[string]any{"ipsec_psk": strings.Repeat("k", 32)}
	if code := put(ipsec("vpn.example.com", "vpn.example.com"), psk); code != 200 {
		t.Fatalf("IPsec save = %d", code)
	}
	if code := put(ipsec("vpn.example.com", "vpn.example.com"), nil); code != 200 {
		t.Fatalf("IPsec resave = %d", code)
	}
	if code := put(ipsec("other.example.com", "vpn.example.com"), nil); code != 400 {
		t.Fatalf("pre-shared key kept for a new address: %d", code)
	}
	if code := put(ipsec("vpn.example.com", "other"), nil); code != 400 {
		t.Fatalf("pre-shared key kept for a new peer: %d", code)
	}
}

func TestSavedWebhookSigningSecretStaysWithItsURL(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	p, err := h.db.Authenticate(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := spec.Parse([]byte("name='hooks'\n[services.api]\nimage='nginx:alpine'"))
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := h.db.Accept(context.Background(), p, "demo", "development", parsed, 0, "webhook-secret")
	if err != nil {
		t.Fatal(err)
	}
	path := "/applications/" + accepted.ApplicationID + "/notifications"
	in := map[string]any{"name": "Receiver", "kind": "webhook", "enabled": true, "events": []string{"failed"}, "destination": "https://one.example.com/hook", "signing_secret": strings.Repeat("s", 32), "expected_revision": 0}
	target := h.call("POST", path, owner, in, 201)
	path += "/" + target["id"].(string)
	in["signing_secret"], in["expected_revision"] = "", 1
	h.call("PUT", path, owner, in, 200)
	h.call("PUT", path, owner, with(in, map[string]any{"destination": "", "expected_revision": 2}), 200)
	in["expected_revision"] = 3
	if code, message := h.status("PUT", path, owner, with(in, map[string]any{"destination": "https://two.example.com/hook"})); code != 400 || !strings.Contains(message, "signing secret") {
		t.Fatalf("signing secret kept for a new URL: %d %q", code, message)
	}
	h.call("PUT", path, owner, with(in, map[string]any{"destination": "https://two.example.com/hook", "signing_secret": strings.Repeat("n", 32)}), 200)
}

// Password resets go wherever the mail settings point, also when the server
// takes mail without a password.
func TestMailDestinationNeedsCredentialsGrant(t *testing.T) {
	trusted, other := settingsSMTP(t, "starttls"), settingsSMTP(t, "starttls")
	h := newAuthHarness(t, func(c *api.AuthConfig) { c.SMTPRootCAs = trusted.roots })
	owner := h.owner()
	agent, trustedAgent := h.installationAgent(owner), h.installationAgent(owner, "agent:credentials")
	relay := func(address string, revision int64) map[string]any {
		return with(smtpInput(address, "starttls", revision), map[string]any{"username": ""})
	}
	// Choosing the first server decides it as much as replacing one.
	if code, _ := h.status("PUT", "/installation/smtp", agent, relay(other.address, 0)); code != 403 {
		t.Fatalf("an agent without the credentials grant chose the first mail server: %d", code)
	}
	h.call("PUT", "/installation/smtp", owner, relay(trusted.address, 0), 200)
	if code, _ := h.status("PUT", "/installation/smtp", agent, relay(other.address, 1)); code == 200 {
		h.call("POST", "/auth/password/forgot", "", map[string]string{"email": "owner@example.test"}, 202)
		token := regexp.MustCompile(`token=(\S+)`).FindStringSubmatch(nextSMTP(t, other).body)
		if token == nil {
			t.Fatal("an agent without the credentials grant moved the mail server")
		}
		raw, _ := url.QueryUnescape(token[1])
		code, _ = h.status("POST", "/auth/password/reset", "", map[string]string{"token": raw, "password": "chosen-by-the-agent"})
		t.Fatalf("an agent without the credentials grant received the owner's reset link and used it: %d", code)
	} else if code != 403 {
		t.Fatalf("moved relay = %d", code)
	}
	base := relay(trusted.address, 1)
	for field, value := range map[string]any{"port": 2525, "security": "tls", "username": "someone", "from_email": "else@example.test"} {
		if code, message := h.status("PUT", "/installation/smtp", agent, with(base, map[string]any{field: value, "enabled": false})); code != 403 || !strings.Contains(message, "agent:credentials") {
			t.Fatalf("changed %s without the credentials grant: %d %q", field, code, message)
		}
	}
	// Turning delivery off and on keeps the destination.
	h.call("PUT", "/installation/smtp", agent, with(base, map[string]any{"enabled": false}), 200)
	h.call("PUT", "/installation/smtp", agent, with(base, map[string]any{"expected_revision": 2}), 200)
	h.call("PUT", "/installation/smtp", trustedAgent, relay(other.address, 3), 200)
}

// A provider without a stored secret still decides who is asked for one next,
// and who can sign in afterwards.
func TestLoginProviderIssuerNeedsCredentialsGrant(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	agent, trustedAgent := h.installationAgent(owner), h.installationAgent(owner, "agent:credentials")
	path := "/installation/login-providers/oidc"
	in := map[string]any{"enabled": false, "client_id": "client", "issuer_url": "https://issuer.example.test", "expected_revision": 0}
	if code, message := h.status("PUT", path, agent, in); code != 403 || !strings.Contains(message, "agent:credentials") {
		t.Fatalf("an agent without the credentials grant chose the issuer: %d %q", code, message)
	}
	h.call("PUT", path, trustedAgent, in, 200)
	h.call("PUT", path, agent, with(in, map[string]any{"expected_revision": 1}), 200)
}

// An invitation is a way to sign in, and an administrator in a browser is not
// held to an agent's grants.
func TestAgentNeedsCredentialsGrantToCreateSignIns(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	testProLicense(t, h.db)
	agent, trustedAgent := h.installationAgent(owner), h.installationAgent(owner, "agent:credentials")
	invite := map[string]string{"email": "invited@example.test", "role": "viewer"}
	accept := func(created map[string]any) map[string]any {
		t.Helper()
		u, err := url.Parse(created["invite_url"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return h.call("POST", "/auth/invites/accept", "", map[string]string{"token": u.Query().Get("token"), "name": "Invited", "password": "correct-horse-battery-staple"}, 200)
	}
	code, message := h.status("POST", "/projects/demo/invites", agent, invite)
	if code == 201 {
		session := accept(h.call("POST", "/projects/demo/invites", agent, map[string]string{"email": "second@example.test", "role": "viewer"}, 201))
		user := session["user"].(map[string]any)["id"].(string)
		promoted, _ := h.status("PATCH", "/users/"+user, agent, map[string]any{"admin": true, "disabled": false})
		moved, _ := h.status("PUT", "/installation/smtp", session["token"].(string), smtpInput("other.example.test:587", "starttls", 0))
		t.Fatalf("an agent without the credentials grant invited itself; promotion = %d, mail server changed in its browser session = %d", promoted, moved)
	}
	if code != 403 || !strings.Contains(message, "agent:credentials") {
		t.Fatalf("invitation = %d %q", code, message)
	}
	team := h.call("POST", "/teams", agent, map[string]string{"name": "Agents"}, 201)
	h.call("POST", "/teams/"+team["id"].(string)+"/invites", agent, map[string]string{"email": "team@example.test", "role": "member"}, 403)

	session := accept(h.call("POST", "/projects/demo/invites", trustedAgent, invite, 201))
	path := "/users/" + session["user"].(map[string]any)["id"].(string)
	update := func(token string, admin, disabled bool, want int) {
		t.Helper()
		if code, message := h.status("PATCH", path, token, map[string]any{"admin": admin, "disabled": disabled}); code != want {
			t.Fatalf("admin=%t disabled=%t = %d %q, want %d", admin, disabled, code, message, want)
		}
	}
	update(agent, true, false, 403)
	update(agent, true, true, 403)
	update(agent, false, true, 200)
	update(agent, false, false, 200)
	update(trustedAgent, true, false, 200)
	// An administrator who stays one is no new sign-in; a disabled one is.
	update(agent, true, false, 200)
	update(agent, true, true, 200)
	update(agent, true, false, 403)
	update(owner, true, false, 200)
	update(agent, false, false, 200)

	id, teamID := session["user"].(map[string]any)["id"].(string), team["id"].(string)
	for _, step := range []struct {
		path, token string
		in          map[string]string
		want        int
	}{
		{"/projects/demo/members", agent, map[string]string{"identity_id": id, "role": "developer"}, 200},
		{"/projects/demo/members", agent, map[string]string{"identity_id": id, "role": "admin"}, 403},
		{"/projects/demo/members", trustedAgent, map[string]string{"identity_id": id, "role": "admin"}, 200},
		{"/teams/" + teamID + "/members/" + id, agent, map[string]string{"role": "admin"}, 403},
		{"/teams/" + teamID + "/members/" + id, agent, map[string]string{"role": "member"}, 200},
		{"/teams/" + teamID + "/members/" + id, agent, map[string]string{"role": ""}, 200},
		{"/projects/demo/members", agent, map[string]string{"team_id": teamID, "role": "admin"}, 403},
		{"/projects/demo/members", owner, map[string]string{"team_id": teamID, "role": "admin"}, 200},
		{"/teams/" + teamID + "/members/" + id, agent, map[string]string{"role": "member"}, 403},
		{"/teams/" + teamID + "/members/" + id, trustedAgent, map[string]string{"role": "member"}, 200},
	} {
		if code, message := h.status("PUT", step.path, step.token, step.in); code != step.want {
			t.Errorf("%s %v = %d %q, want %d", step.path, step.in, code, message, step.want)
		}
	}
}

// A policy that nobody confirms goes back together with the secrets it was
// saved with, so a key never ends up at the previous server.
func TestRevertedAccessPolicyRestoresItsSecrets(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	grantPrivateAccess(t, h)
	ctx := context.Background()
	revision := 0
	put := func(connector, secrets map[string]any, enabled bool) {
		t.Helper()
		policy := with(map[string]any{"enabled": enabled, "client_ip_source": "connection", "trusted_proxy_cidrs": []string{}, "client_ip_header": "", "allow_cidrs": []string{"203.0.113.0/24", "127.0.0.0/8"}}, connector)
		if code, body := h.accessCall("PUT", "/api/v1/installation/access", owner, "", map[string]any{"expected_revision": revision, "confirm_from_elsewhere": true, "policy": policy, "connector_secrets": secrets}); code != 200 {
			t.Fatalf("save = %d %v", code, body)
		}
		revision++
	}
	secrets := func() api.AccessSecrets {
		t.Helper()
		sealed, err := h.db.AccessConnectorSecrets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out, err := api.OpenAccessSecrets(h.config.EncryptionKey, sealed)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	tailscale := func(login string) map[string]any {
		return map[string]any{"tailscale": map[string]any{"hostname": "hakopod", "tags": []string{}, "login_server": login}}
	}
	ipsec := func(address string) map[string]any {
		return map[string]any{"ipsec": map[string]any{"remote_address": address, "local_id": "hakopod", "remote_id": address, "remote_networks": []string{"10.20.0.0/16"}}}
	}
	openvpn := map[string]any{"openvpn": map[string]any{"routes": []string{"10.20.0.0/16"}}}
	profile := func(server string) map[string]any {
		return map[string]any{"openvpn_profile": "client\nremote " + server + " 1194\n<ca>\nfixture\n</ca>\n"}
	}
	key := func(c string) map[string]any {
		return map[string]any{"tailscale_auth_key": "tskey-auth-" + strings.Repeat(c, 16)}
	}
	psk := func(c string) map[string]any { return map[string]any{"ipsec_psk": strings.Repeat(c, 32)} }
	for name, c := range map[string]struct{ policy, secret, nextPolicy, nextSecret map[string]any }{
		"Tailscale":         {tailscale("https://old.example.test"), key("a"), tailscale("https://new.example.test"), key("b")},
		"IPsec":             {ipsec("old.example.com"), psk("a"), ipsec("new.example.com"), psk("b")},
		"OpenVPN":           {openvpn, profile("old.example.com"), openvpn, profile("new.example.com")},
		"another connector": {tailscale("https://old.example.test"), key("a"), openvpn, profile("new.example.com")},
	} {
		put(c.policy, c.secret, false)
		before := secrets()
		put(c.nextPolicy, c.nextSecret, true)
		if secrets() == before {
			t.Fatalf("%s: the new secret is not used while the policy is on trial", name)
		}
		if _, err := h.db.Pool.Exec(ctx, "UPDATE installation_access_policy SET pending_until=now()-interval '1 second'"); err != nil {
			t.Fatal(err)
		}
		if _, err := h.db.AccessPolicy(ctx); err != nil {
			t.Fatal(err)
		}
		revision++
		if secrets() != before {
			t.Fatalf("%s: the previous policy came back with the secrets of the other one", name)
		}
		// A confirmed policy keeps its own secrets, and nothing older stays.
		put(c.nextPolicy, c.nextSecret, true)
		if code, body := h.accessCall("POST", "/api/v1/installation/access/confirm", owner, "", map[string]any{"revision": revision}); code != 200 {
			t.Fatalf("%s: confirm = %d %v", name, code, body)
		}
		if secrets() == before {
			t.Fatalf("%s: a confirmed policy lost its secret", name)
		}
		var kept bool
		if err := h.db.Pool.QueryRow(ctx, "SELECT previous_secrets IS NOT NULL FROM installation_access_policy").Scan(&kept); err != nil || kept {
			t.Fatalf("%s: the replaced secret is still stored: %t %v", name, kept, err)
		}
	}
}
