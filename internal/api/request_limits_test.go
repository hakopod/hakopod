package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/access"
	"github.com/hakopod/hakopod/internal/store"
)

// limitsFixture is a server whose callers reach it like the dashboard's
// visitors: from loopback, with the visitor's address in the peer header.
type limitsFixture struct {
	*testing.T
	s      *Server
	h      http.Handler
	secret []byte
}

func newLimitsFixture(t *testing.T) *limitsFixture {
	t.Helper()
	secret := bytes.Repeat([]byte("w"), 32)
	credentials := func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"token": []byte("fixture-token"), "webhook-secret": secret}, nil
	}
	s := &Server{Store: sourceDatabase(t), Auth: AuthConfig{EncryptionKey: strings.Repeat("17", 32), PublicURL: "http://localhost:4173"}, githubTestCredentials: credentials, gitlabTestCredentials: credentials}
	return &limitsFixture{t, s, s.Handler(), secret}
}

func (f *limitsFixture) send(method, path, peer string, headers map[string]string, body []byte) int {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("Content-Type", "application/json")
	if peer != "" {
		r.Header.Set(access.PeerIPHeader, peer)
	}
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w.Code
}

func githubSignature(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (f *limitsFixture) login(peer string, headers map[string]string) int {
	return f.send("POST", "/api/v1/auth/login", peer, headers, []byte(`{"email":"nobody@example.test","password":"not the password"}`))
}

func TestWebhookLimitOnlyCountsFailedDeliveries(t *testing.T) {
	f := newLimitsFixture(t)
	const provider, stranger = "192.0.2.10", "203.0.113.9"
	connection := gitConnectionCall(t, f.h, f.admin(), "POST", "/git/connections", map[string]any{"name": "named", "provider": "github", "auth_kind": "token", "token": "private"}, 201)
	if _, err := f.s.Store.Pool.Exec(context.Background(), "UPDATE git_connections SET github_app_id=42,installation_id=71 WHERE id=$1", connection["id"]); err != nil {
		t.Fatal(err)
	}
	named := []byte(connection["webhook_secret"].(string))
	push := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) + `","installation":{"id":71},"repository":{"full_name":"example/repo"}}`)
	pushGitLab := []byte(`{"object_kind":"push","ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) + `","project":{"path_with_namespace":"example/repo"}}`)
	routes := []struct {
		path string
		body []byte
		good map[string]string
	}{
		{"/api/v1/webhooks/github", push, map[string]string{"X-GitHub-Event": "push", "X-GitHub-Delivery": "delivery-0001", "X-Hub-Signature-256": githubSignature(f.secret, push)}},
		{"/api/v1/webhooks/git/" + connection["id"].(string), push, map[string]string{"X-GitHub-Event": "push", "X-GitHub-Delivery": "delivery-0002", "X-Hub-Signature-256": githubSignature(named, push)}},
		{"/api/v1/webhooks/github-app/42", push, map[string]string{"X-GitHub-Event": "push", "X-GitHub-Delivery": "delivery-0003", "X-Hub-Signature-256": githubSignature(named, push)}},
		{"/api/v1/webhooks/gitlab", pushGitLab, map[string]string{"X-Gitlab-Event": "Push Hook", "X-Gitlab-Event-UUID": "delivery-0004", "X-Gitlab-Token": string(f.secret)}},
	}
	for _, route := range routes {
		t.Run(route.path[len("/api/v1/webhooks/"):], func(t *testing.T) {
			// A stranger sends more bad deliveries than one address may.
			limited := false
			for i := range 80 {
				bad := map[string]string{"X-GitHub-Event": "push", "X-Hub-Signature-256": "sha256=" + strings.Repeat("0", 64), "X-Gitlab-Event": "Push Hook", "X-Gitlab-Token": fmt.Sprint(i)}
				code := f.send("POST", route.path, stranger, bad, route.body)
				limited = limited || code == 429
				if code != 401 && code != 429 {
					t.Fatalf("a bad delivery got %d", code)
				}
			}
			if !limited {
				t.Fatal("bad deliveries have no limit")
			}
			if code := f.send("POST", route.path, provider, route.good, route.body); code != 202 {
				t.Fatalf("the provider's delivery got %d after a stranger's failures", code)
			}
			// Some proxies give every visitor the same address. The signature still
			// tells the provider and the stranger apart.
			if code := f.send("POST", route.path, stranger, route.good, route.body); code != 202 {
				t.Fatalf("a signed delivery from the stranger's address got %d", code)
			}
		})
	}
	// Signed deliveries come in bursts, for example one for every job of a run.
	for i := range 200 {
		headers := map[string]string{"X-GitHub-Event": "ping", "X-Hub-Signature-256": githubSignature(f.secret, push)}
		if code := f.send("POST", "/api/v1/webhooks/github", provider, headers, push); code != 200 {
			t.Fatalf("signed delivery %d got %d", i, code)
		}
	}
}

func TestUnknownWebhookTargetsAreLimited(t *testing.T) {
	f := newLimitsFixture(t)
	for _, path := range []string{"/api/v1/webhooks/git/missing", "/api/v1/webhooks/github-app/7"} {
		limited := false
		for range 200 {
			limited = f.send("POST", path, "203.0.113.20", nil, []byte(`{"installation":{"id":1}}`)) == 429 || limited
		}
		if !limited {
			t.Fatal(path, "answers without a limit")
		}
	}
}

func TestSignInLimitKeepsRoomForNewVisitors(t *testing.T) {
	f := newLimitsFixture(t)
	for i := range 1100 {
		f.send("GET", "/api/v1/auth/status", fmt.Sprintf("2001:db8:%x::1", i+1), nil, nil)
	}
	if code := f.login("192.0.2.77", nil); code == 429 {
		t.Fatal("a new visitor cannot sign in after 1100 other addresses")
	}
	if code := f.send("GET", "/api/v1/me", "192.0.2.78", nil, nil); code != 401 {
		t.Fatalf("a new API caller got %d after 1100 other addresses", code)
	}
}

func TestSignInLimitCountsAnIPv6NetworkOnce(t *testing.T) {
	f := newLimitsFixture(t)
	limited := false
	for i := range 80 {
		limited = f.send("GET", "/api/v1/auth/status", fmt.Sprintf("2001:db8:1:2::%x", i+1), nil, nil) == 429 || limited
	}
	if !limited {
		t.Fatal("every address of one IPv6 network has its own limit")
	}
	if code := f.send("GET", "/api/v1/auth/status", "2001:db8:1:3::1", nil, nil); code != 200 {
		t.Fatalf("another network got %d", code)
	}
}

func TestSignInLimitUsesTheClientBehindATrustedProxy(t *testing.T) {
	f := newLimitsFixture(t)
	policy := store.JSON(access.Policy{ClientIPSource: access.SourceTrustedProxy, ClientIPHeader: "X-Forwarded-For", TrustedProxyCIDRs: []string{"198.51.100.0/24"}})
	if _, err := f.s.Store.Pool.Exec(context.Background(), "INSERT INTO installation_access_policy(revision,policy) VALUES(1,$1)", policy); err != nil {
		t.Fatal(err)
	}
	f.s.forgetAccessPolicy()
	from := func(client string) map[string]string {
		return map[string]string{access.PeerHeaderPrefix + "X-Forwarded-For": client}
	}
	for range 80 {
		f.send("GET", "/api/v1/auth/status", "198.51.100.7", from("203.0.113.30"), nil)
	}
	if code := f.send("GET", "/api/v1/auth/status", "198.51.100.7", from("203.0.113.30"), nil); code != 429 {
		t.Fatalf("the noisy client got %d", code)
	}
	if code := f.send("GET", "/api/v1/auth/status", "198.51.100.7", from("203.0.113.31"), nil); code != 200 {
		t.Fatalf("another client of the same proxy got %d", code)
	}
}

func TestEmptyPeerHeaderIsNotALocalProcess(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	if _, _, _, ok := accessPeer(r); !ok {
		t.Fatal("a local process is refused")
	}
	r.Header.Set(access.PeerIPHeader, "")
	if _, _, _, ok := accessPeer(r); ok {
		t.Fatal("a visitor without an address counts as a local process")
	}
	r.RemoteAddr = "203.0.113.5:40000"
	r.Header.Set(access.PeerIPHeader, "127.0.0.1")
	if peer, _, _, ok := accessPeer(r); !ok || peer.String() != "203.0.113.5" {
		t.Fatal("a remote caller chose its own address", peer)
	}
}

func (f *limitsFixture) admin() string {
	f.Helper()
	raw, err := f.s.Store.Bootstrap(context.Background(), "limits")
	if err != nil {
		f.Fatal(err)
	}
	return explicitCredentialFixture(f.T, f.s.Store, raw)
}
