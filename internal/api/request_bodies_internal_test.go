package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/hakopod/hakopod/internal/backup"
	"github.com/hakopod/hakopod/internal/sandbox"
	"github.com/hakopod/hakopod/internal/store"
)

func bodyServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewUnstartedServer(new(Server).limitRequests(handler))
	server.Config.ReadTimeout = 15 * time.Second
	server.Start()
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	return server.Listener.Addr().String()
}

func partial(t *testing.T, address, method, sender string, declared, sent int) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "%s / HTTP/1.1\r\nHost: api.test\r\nSender: %s\r\nContent-Length: %d\r\n\r\n%s", method, sender, declared, strings.Repeat(" ", sent))
	return conn
}

func statusOf(conn net.Conn, wait time.Duration) string {
	conn.SetReadDeadline(time.Now().Add(wait))
	text := make([]byte, 1024)
	n, _ := conn.Read(text)
	if n < 12 {
		return ""
	}
	return string(text[:n])
}

func TestSlowBodiesGiveWayFairly(t *testing.T) {
	address := bodyServer(t, func(w http.ResponseWriter, r *http.Request) {
		identity, key, _ := strings.Cut(r.Header.Get("Sender"), "/")
		arrivingBody(r).from(identity, key)
		var in struct{ Name string }
		if decode(w, r, &in) {
			write(w, 200, in)
		}
	})
	slow := partial(t, address, "POST", "honest", 1000, 10)
	time.Sleep(50 * time.Millisecond)
	// One sender fills every place. Its own oldest uploads give way, not the
	// older upload of somebody else.
	held := make([]net.Conn, maxArrivingBodies+3)
	for i := range held {
		held[i] = partial(t, address, "POST", "greedy", 1000, 10)
		time.Sleep(5 * time.Millisecond)
	}
	for i := range 4 {
		text := statusOf(held[i], time.Second)
		if !strings.HasPrefix(text, "HTTP/1.1 408 ") || !strings.Contains(text, `"code":"body_timeout"`) {
			t.Fatalf("upload %d was not dropped with a clear answer: %q", i, text)
		}
		if strings.Contains(text, "127.0.0.1") || strings.Contains(text, "tcp") {
			t.Fatalf("answer shows internal addresses: %q", text)
		}
	}
	if text := statusOf(held[4], 100*time.Millisecond); text != "" {
		t.Fatalf("an upload within the limit was dropped: %q", text)
	}
	response, err := http.Post("http://"+address, "application/json", bytes.NewReader([]byte(`{"Name":"third"}`)))
	if err != nil || response.StatusCode != 200 {
		t.Fatal("a new upload was refused:", err, response)
	}
	fmt.Fprint(slow, `{"Name":"honest"}`+strings.Repeat(" ", 1000-10-len(`{"Name":"honest"}`)))
	if text := statusOf(slow, time.Second); !strings.HasPrefix(text, "HTTP/1.1 200 ") {
		t.Fatalf("the slow upload of another sender was dropped: %q", text)
	}
}

// A busy machine key must not push out its creator's other uploads.
func TestBusyKeyGivesWayBeforeOtherKeysOfThePerson(t *testing.T) {
	address := bodyServer(t, func(w http.ResponseWriter, r *http.Request) {
		identity, key, _ := strings.Cut(r.Header.Get("Sender"), "/")
		arrivingBody(r).from(identity, key)
		_, err := io.ReadAll(r.Body)
		slowBody(w, err)
	})
	session := partial(t, address, "POST", "owner/session", 1000, 10)
	time.Sleep(50 * time.Millisecond)
	for range maxArrivingBodies + 3 {
		partial(t, address, "POST", "owner/machine", 1000, 10)
	}
	if text := statusOf(session, 300*time.Millisecond); text != "" {
		t.Fatalf("the upload from the session was dropped: %q", text)
	}
}

// Session calls and database imports have their own small number of places and
// their own time, so a crowd of other uploads must not end them.
func TestCallsAndImportsSurviveACrowdOfUploads(t *testing.T) {
	s, p, d, in, fake := sessionAPIFixture(t)
	ctx := context.Background()
	s.databaseImports = make(chan struct{}, 2)
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	s.Backups = &backup.Service{Repo: s.Store, CredentialKey: bytes.Repeat([]byte{7}, 32)}
	destination := backup.Destination{ID: store.NewID(), Name: "imports", Endpoint: "https://8.8.8.8", Region: "us-east-1", Bucket: "imports", EncryptionRecipient: identity.Recipient().String()}
	if destination.EncryptedCredentials, err = backup.SealCredentials(s.Backups.CredentialKey, destination.ID, backup.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture", EncryptionIdentity: identity.String()}); err != nil {
		t.Fatal(err)
	}
	var ownerKey string
	if err = s.Store.Pool.QueryRow(ctx, "SELECT id FROM api_keys WHERE id<>$1", p.KeyID).Scan(&ownerKey); err != nil {
		t.Fatal(err)
	}
	owner, err := s.Store.KeyPrincipal(ctx, ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	if destination, err = s.Store.PutBackupDestination(ctx, owner, destination, 0); err != nil {
		t.Fatal(err)
	}
	review, err := s.Store.PrepareBackupImport(ctx, owner, backup.ImportSpec{DestinationID: destination.ID, SourceName: "orders", Engine: "postgresql", SourceVersion: "17", CapturedAt: time.Now().Add(-time.Hour), Bytes: 1000, SHA256: strings.Repeat("a", 64)}, "import-crowd")
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	s.registerSessionRoutes(mux)
	s.registerBackupRoutes(mux)
	address := bodyServer(t, func(w http.ResponseWriter, r *http.Request) {
		user := p
		if strings.Contains(r.URL.Path, "backup-imports") {
			user = owner
		}
		arrivingBody(r).from(user.ID, "key")
		if r.URL.Path == "/" {
			_, err := io.ReadAll(r.Body)
			slowBody(w, err)
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, user)))
	})
	base := "/api/v1/applications/" + d.ApplicationID + "/services/worker/sessions"
	body, _ := json.Marshal(in)
	request, _ := http.NewRequest("POST", "http://"+address+base, bytes.NewReader(body))
	request.Header.Set("X-Hakopod-Owner-Scope", "tenant")
	request.Header.Set("Idempotency-Key", "create-once")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var created sandbox.Record
	if err = json.NewDecoder(response.Body).Decode(&created); err != nil || response.StatusCode != 202 {
		t.Fatal(response.StatusCode, err)
	}
	lease, err := s.Store.ClaimSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.reconcileSession(ctx, lease, fake)

	start := func(method, path, headers string) net.Conn {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: api.test\r\n%sContent-Type: application/octet-stream\r\nContent-Length: 1000\r\n\r\n0123456789", method, path, headers)
		return conn
	}
	uploads := map[string]net.Conn{
		"200": start("POST", base+"/"+created.ID+"/call", "X-Hakopod-Owner-Scope: tenant\r\nIdempotency-Key: call-1\r\nX-Hakopod-Session-Generation: "+created.Generation+"\r\n"),
		// This is no archive. The handler finds out after it has read the start.
		"400": start("PUT", "/api/v1/backup-imports/"+review.ID+"/archive", ""),
	}
	time.Sleep(300 * time.Millisecond)
	for range maxArrivingBodies + 8 {
		partial(t, address, "POST", "", 1000, 10)
	}
	for _, conn := range uploads {
		if text := statusOf(conn, 300*time.Millisecond); text != "" {
			t.Fatalf("the upload ended early: %q", text)
		}
	}
	for status, conn := range uploads {
		fmt.Fprint(conn, strings.Repeat("x", 990))
		if text := statusOf(conn, 5*time.Second); !strings.HasPrefix(text, "HTTP/1.1 "+status+" ") {
			t.Errorf("want %s: %q", status, text)
		}
	}
}

// A handler that answers without reading the body must not keep its place until
// the sender finishes.
func TestUnusedBodiesLeavePlacesFree(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"large answer": func(w http.ResponseWriter, r *http.Request) { w.Write(bytes.Repeat([]byte("x"), 100000)) },
		"flushed answer": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "x")
			http.NewResponseController(w).Flush()
		},
		"small answer": func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "x") },
	} {
		t.Run(name, func(t *testing.T) {
			address := bodyServer(t, handler)
			for range 80 {
				partial(t, address, "GET", "", 200000, 10)
			}
			time.Sleep(200 * time.Millisecond)
			if text := statusOf(partial(t, address, "GET", "", 2, 2), 2*time.Second); !strings.HasPrefix(text, "HTTP/1.1 200 ") {
				t.Fatalf("%q", text)
			}
		})
	}
}

// Answers sent before the body was read must not break the next request on the
// same connection.
func TestConnectionSurvivesAnUnusedBody(t *testing.T) {
	address := bodyServer(t, func(w http.ResponseWriter, r *http.Request) { problem(w, 403, "forbidden", "no") })
	client := &http.Client{Transport: &http.Transport{MaxConnsPerHost: 1}}
	for range 200 {
		response, err := client.Post("http://"+address, "application/json", strings.NewReader(`{"name":"unused"}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, response.Body)
		response.Body.Close()
	}
}

// A signed-in sender gets longer than the server's own read timeout.
func TestSlowConnectionCanFinishAnUpload(t *testing.T) {
	server := httptest.NewUnstartedServer(new(Server).limitRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrivingBody(r).from("identity", "key")
		body, err := io.ReadAll(r.Body)
		if slowBody(w, err) {
			return
		}
		fmt.Fprint(w, len(body), err)
	})))
	server.Config.ReadTimeout = 300 * time.Millisecond
	server.Start()
	defer server.Close()
	conn := partial(t, server.Listener.Addr().String(), "POST", "", 20, 10)
	time.Sleep(600 * time.Millisecond)
	fmt.Fprint(conn, strings.Repeat(" ", 10))
	if text := statusOf(conn, time.Second); !strings.HasPrefix(text, "HTTP/1.1 200 ") {
		t.Fatalf("%q", text)
	}
}

func TestDecodeOneNeedsExactlyOneValue(t *testing.T) {
	for body, valid := range map[string]bool{"{}": true, " {} ": true, "": false, "{": false, "{}{}": false, "{} x": false, `{"a":1}`: false} {
		decoder := json.NewDecoder(strings.NewReader(body))
		decoder.DisallowUnknownFields()
		if err := decodeOne(decoder, &struct{}{}); (err == nil) != valid {
			t.Errorf("%q: %v", body, err)
		}
	}
}
