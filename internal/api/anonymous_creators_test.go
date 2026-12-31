package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/access"
	"github.com/hakopod/hakopod/internal/store"
)

func (f *limitsFixture) post(path, token, peer string, in any) (int, map[string]any) {
	r := httptest.NewRequest("POST", "/api/v1"+path, strings.NewReader(string(store.JSON(in))))
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(access.PeerIPHeader, peer)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// flood fills an anonymous table past its bound from twenty addresses.
func (f *limitsFixture) flood(path string, in any) {
	f.Helper()
	for sender := range 20 {
		for range 55 {
			if code, out := f.post(path, "", fmt.Sprintf("203.0.113.%d", sender+1), in); code >= 400 && code != 429 {
				f.Fatalf("%s got %d: %v", path, code, out)
			}
		}
	}
}

func TestCrowdedDeviceCodesKeepRoomForOthers(t *testing.T) {
	f := newLimitsFixture(t)
	code, waiting := f.post("/auth/device/start", "", "192.0.2.1", map[string]any{})
	if code != 200 {
		t.Fatal(code, waiting)
	}
	f.flood("/auth/device/start", map[string]any{})
	if code, out := f.post("/auth/device/start", "", "192.0.2.2", map[string]any{}); code != 200 {
		t.Fatalf("a new CLI sign-in got %d: %v", code, out)
	}
	if code, out := f.post("/auth/device/token", "", "192.0.2.1", map[string]any{"device_code": waiting["device_code"]}); code != 400 || out["error"].(map[string]any)["code"] != "authorization_pending" {
		t.Fatalf("a waiting CLI sign-in was dropped: %d %v", code, out)
	}
	f.atMost("device_codes", 1000)
}

// One customer usually has a whole IPv6 /48 and a provider a /32. Rented IPv4
// addresses come from a few networks. None of them may push out other people.
func TestLargeNetworksOnlyPushOutTheirOwnEntries(t *testing.T) {
	for name, address := range map[string]func(int) string{
		"IPv6 /48":           func(i int) string { return fmt.Sprintf("2001:db8:1:%x::1", i) },
		"IPv6 /32":           func(i int) string { return fmt.Sprintf("2001:db9:%x::1", i) },
		"IPv4 addresses":     func(i int) string { return fmt.Sprintf("198.%d.%d.%d", 18+i%8, i/8%4, i/32%16+1) },
		"IPv6 /48s of a /32": func(i int) string { return fmt.Sprintf("2001:db8:%x:%x::1", i%16+1, i) },
		"IPv4 and an IPv6 32": func(i int) string {
			return []string{fmt.Sprintf("2001:db9:%x::1", i), fmt.Sprintf("198.18.%d.%d", i/250, i%250+1)}[i%2]
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLimitsFixture(t)
			// One of them has a neighbour in the crowd's own /32.
			people := []string{"192.0.2.1", "2001:db8:ffff::1", "2001:dba::1"}
			waiting := map[string]any{}
			for _, peer := range people {
				code, out := f.post("/auth/device/start", "", peer, map[string]any{})
				if code != 200 {
					t.Fatal(code, out)
				}
				waiting[peer] = out["device_code"]
			}
			for i := range 2200 {
				if code, out := f.post("/auth/device/start", "", address(i), map[string]any{}); code != 200 && code != 429 {
					t.Fatal(code, out)
				}
			}
			for _, peer := range people {
				if _, out := f.post("/auth/device/token", "", peer, map[string]any{"device_code": waiting[peer]}); out["error"].(map[string]any)["code"] != "authorization_pending" {
					t.Errorf("the waiting sign-in of %s was dropped: %v", peer, out)
				}
			}
			f.atMost("device_codes", 1000)
		})
	}
}

func TestCrowdedSignInChallengesKeepRoomForOthers(t *testing.T) {
	f := newLimitsFixture(t)
	code, waiting := f.post("/auth/passkeys/login/start", "", "192.0.2.1", map[string]any{})
	if code != 200 {
		t.Fatal(code, waiting)
	}
	f.flood("/auth/passkeys/login/start", map[string]any{})
	if code, out := f.post("/auth/passkeys/login/start", "", "192.0.2.2", map[string]any{}); code != 200 {
		t.Fatalf("a new passkey sign-in got %d: %v", code, out)
	}
	id, _, _ := strings.Cut(waiting["challenge"].(string), ".")
	var kept bool
	if err := f.s.Store.Pool.QueryRow(context.Background(), "SELECT EXISTS(SELECT 1 FROM auth_challenges WHERE id=$1)", id).Scan(&kept); err != nil || !kept {
		t.Fatal("a waiting passkey sign-in was dropped", err)
	}
	f.atMost("auth_challenges", 1000)
}

func TestCrowdedOAuthRegistrationKeepsRoomForOthers(t *testing.T) {
	f := newLimitsFixture(t)
	ctx := context.Background()
	const redirect = "http://127.0.0.1:9000/callback"
	client := map[string]any{"client_name": "Assistant", "redirect_uris": []string{redirect}}
	register := func(peer string) string {
		t.Helper()
		code, out := f.post("/oauth/register", "", peer, client)
		if code != 201 {
			t.Fatalf("registration got %d: %v", code, out)
		}
		return out["client_id"].(string)
	}
	exists := func(id string) (found bool) {
		t.Helper()
		if err := f.s.Store.Pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM oauth_clients WHERE id=$1)", id).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	f.admin() // creates the demo project
	owner := store.NewID()
	if _, err := f.s.Store.Pool.Exec(ctx, "INSERT INTO identities(id,name,email,admin,permissions,email_verified) VALUES($1,'Client fixture','client@example.test',true,ARRAY['admin'],true)", owner); err != nil {
		t.Fatal(err)
	}
	browser, err := f.s.Store.NewSession(ctx, owner, "browser", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Store.Pool.Exec(ctx, "INSERT INTO projects(name) VALUES('demo') ON CONFLICT DO NOTHING; INSERT INTO environments(project,name) VALUES('demo','development') ON CONFLICT DO NOTHING"); err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte(verifier))
	authorize := map[string]any{"redirect_uri": redirect, "response_type": "code", "code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method": "S256", "resource": f.s.oauthIssuer() + "/api/v1/mcp?project=demo&environment=development"}

	connected := register("192.0.2.1")
	authorize["client_id"] = connected
	code, grant := f.post("/oauth/authorize", browser.Token, "192.0.2.1", authorize)
	if code != 200 {
		t.Fatal(code, grant)
	}
	if code, out := f.post("/auth/device/approve", browser.Token, "192.0.2.1", map[string]any{"user_code": grant["user_code"], "approve": true, "project": "demo", "environment": "development"}); code != 200 {
		t.Fatal(code, out)
	}
	if code, out := f.post("/oauth/token", "", "192.0.2.1", map[string]any{"grant_type": "authorization_code", "code": grant["device_code"], "code_verifier": verifier, "client_id": connected, "redirect_uri": redirect}); code != 200 {
		t.Fatal(code, out)
	}
	waiting := register("192.0.2.3")

	f.flood("/oauth/register", client)
	fresh := register("192.0.2.2")
	if !exists(connected) || !exists(waiting) || !exists(fresh) {
		t.Fatal("the crowd removed a client of another sender")
	}
	f.atMost("oauth_clients", 1001)

	// A client that nobody approved goes after an hour. An approved one stays.
	if _, err := f.s.Store.Pool.Exec(ctx, "UPDATE oauth_clients SET created_at=now()-interval '2 hours',last_used_at=now()-interval '2 hours'"); err != nil {
		t.Fatal(err)
	}
	last := register("192.0.2.4")
	if !exists(connected) || exists(waiting) || !exists(last) {
		t.Fatal("unused clients must go after an hour and approved ones must stay")
	}
	f.atMost("oauth_clients", 2)
}

func (f *limitsFixture) atMost(table string, most int) {
	f.Helper()
	var n int
	if err := f.s.Store.Pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil || n > most {
		f.Fatalf("%s holds %d rows (%v)", table, n, err)
	}
}
