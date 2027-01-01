package api_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/api"
	"github.com/hakopod/hakopod/internal/store"
)

// stalledRequest declares a body, sends the start of it and then nothing.
func stalledRequest(t *testing.T, address, method, path, key string, declared, sent int) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: api.test\r\nContent-Type: application/json\r\n", method, path)
	if key != "" {
		fmt.Fprintf(conn, "Authorization: Bearer %s\r\n", key)
	}
	fmt.Fprintf(conn, "Content-Length: %d\r\n\r\n%s", declared, strings.Repeat(" ", sent))
	return conn
}

// Slow uploads of a few keys must leave room for sign-in, status, signed-in
// pages and the uploads of other people, also without the dashboard in front.
func TestSlowUploadsLeaveTheAPIAvailable(t *testing.T) {
	db, _ := database(t)
	ctx := context.Background()
	bootstrap, err := db.Bootstrap(ctx, "operator")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := db.Authenticate(ctx, bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.SetupOwner(ctx, "Owner", "owner@example.test", "Fixture-password-1234", owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Pool.Exec(ctx, "INSERT INTO projects(name) VALUES('demo') ON CONFLICT DO NOTHING"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Pool.Exec(ctx, "INSERT INTO environments(project,name) VALUES('demo','production') ON CONFLICT DO NOTHING"); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 9)
	for i := range keys {
		if _, keys[i], err = db.CreateKey(ctx, owner, store.KeyInput{Name: fmt.Sprintf("reader-%d", i), Project: "demo", Environment: "production", Permissions: []string{"deployments:read"}, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewUnstartedServer((&api.Server{Store: db}).Handler())
	server.Config.ReadTimeout = 15 * time.Second
	server.Start()
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	address := server.Listener.Addr().String()

	// The request rate per address allows a burst of 60, so eight keys open their
	// 64 uploads in two steps.
	open := func(count int) {
		for i := range count {
			stalledRequest(t, address, "POST", "/api/v1/plan", keys[i%8], 400000, 70000)
		}
	}
	open(58)
	time.Sleep(5 * time.Second)
	open(10)
	time.Sleep(500 * time.Millisecond)

	client := &http.Client{Timeout: 5 * time.Second}
	send := func(method, path, key, body string) (int, string) {
		request, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("Authorization", "Bearer "+key)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		text, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(text)
	}
	if status, text := send("GET", "/healthz", "", ""); status != 200 {
		t.Errorf("health: %d %s", status, text)
	}
	if status, text := send("POST", "/api/v1/auth/login", "", `{"email":"owner@example.test","password":"Fixture-password-1234"}`); status != 200 {
		t.Errorf("sign-in: %d %s", status, text)
	}
	if status, text := send("GET", "/api/v1/projects", keys[8], ""); status != 200 {
		t.Errorf("signed-in page: %d %s", status, text)
	}
	// 300 KB is a real upload: it needs several reads to arrive.
	body := `{"project":"demo","environment":"production","toml":"` + strings.Repeat("x", 300000) + `"}`
	if status, text := send("POST", "/api/v1/plan", keys[8], body); status == 503 || status == 408 {
		t.Errorf("upload of another key: %d %s", status, text)
	}
}

// One person with many keys must not push out the slow upload of somebody else,
// and a valid credential gets longer than the server's own read timeout.
func TestManyKeysOfOnePersonCountAsOneSender(t *testing.T) {
	db, _ := database(t)
	ctx := context.Background()
	bootstrap, err := db.Bootstrap(ctx, "operator")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := db.Authenticate(ctx, bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	other := store.NewID()
	if _, err = db.Pool.Exec(ctx, "INSERT INTO identities(id,name,admin) VALUES($1,'other',true)", other); err != nil {
		t.Fatal(err)
	}
	second := owner
	second.ID = other
	key := func(p store.Principal, name string) string {
		_, raw, err := db.CreateKey(ctx, p, store.KeyInput{Name: name, Permissions: []string{"admin"}, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	honest := key(second, "honest")
	server := httptest.NewUnstartedServer((&api.Server{Store: db}).Handler())
	server.Config.ReadTimeout = 2 * time.Second
	server.Start()
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	address := server.Listener.Addr().String()

	slow := stalledRequest(t, address, "POST", "/api/v1/plan", honest, 20000, 10)
	time.Sleep(200 * time.Millisecond)
	for i := range 40 {
		stalledRequest(t, address, "POST", "/api/v1/plan", key(owner, fmt.Sprintf("many-%d", i)), 400000, 70000)
	}
	time.Sleep(2500 * time.Millisecond)
	fmt.Fprint(slow, "{}"+strings.Repeat(" ", 20000-10-2))
	slow.SetReadDeadline(time.Now().Add(5 * time.Second))
	text := make([]byte, 1024)
	n, _ := slow.Read(text)
	// The empty plan is refused, but only after the whole body was read.
	if answer := string(text[:n]); !strings.HasPrefix(answer, "HTTP/1.1 ") || strings.HasPrefix(answer, "HTTP/1.1 408 ") || strings.HasPrefix(answer, "HTTP/1.1 503 ") {
		t.Fatalf("the slow upload of another person was dropped: %q", answer)
	}
}
