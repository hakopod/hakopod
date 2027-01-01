package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/access"
	"github.com/hakopod/hakopod/internal/store"
)

// startDashboard runs the released entrypoint, installer/serve.mjs, in front of
// the API. Its application only asks the API for the sign-in status.
func startDashboard(t *testing.T, api string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	modules, _ := filepath.Abs("../../web/node_modules")
	if _, statErr := os.Stat(filepath.Join(modules, "srvx")); err != nil || statErr != nil {
		t.Skip("needs Node and the installed dashboard packages")
	}
	dir := t.TempDir()
	entry, err := os.ReadFile("../../installer/serve.mjs")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"serve.mjs":             string(entry),
		"package.json":          `{"type":"module"}`,
		"dist/client/empty.txt": "",
		"dist/server/server.js": `export default { secure: (response) => response, fetch: async () => {
			const answer = await fetch(process.env.HAKOPOD_API_URL + '/api/v1/auth/status')
			return new Response(await answer.text(), { status: answer.status })
		} }`,
	} {
		if err = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Symlink(modules, filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, node, filepath.Join(dir, "serve.mjs"))
	command.Env = append(os.Environ(), "HAKOPOD_API_URL="+api, "HAKOPOD_SESSION_SECRET="+strings.Repeat("s", 32), fmt.Sprint("PORT=", port), "HOST=127.0.0.1")
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = command.Wait() })
	address := fmt.Sprint("127.0.0.1:", port)
	for range 100 {
		if connection, err := net.DialTimeout("tcp", address, time.Second); err == nil {
			connection.Close()
			return address
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	_ = command.Wait()
	t.Fatal("the dashboard did not start: ", output.String())
	return ""
}

// ask sends the header lines exactly as given, like a proxy in front.
func ask(t *testing.T, address string, lines ...string) int {
	t.Helper()
	connection, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(connection, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n%s\r\n", address, strings.Join(append(lines, ""), "\r\n"))
	response, err := http.ReadResponse(bufio.NewReader(connection), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

func (f *limitsFixture) policy(p access.Policy) {
	f.Helper()
	if _, err := f.s.Store.Pool.Exec(context.Background(), "INSERT INTO installation_access_policy(revision,policy) VALUES(1,$1) ON CONFLICT(singleton) DO UPDATE SET policy=EXCLUDED.policy", store.JSON(p)); err != nil {
		f.Fatal(err)
	}
	f.s.forgetAccessPolicy()
}

func TestDashboardKeepsTheAddressThatTheProxyAdded(t *testing.T) {
	f := newLimitsFixture(t)
	const stranger, colleague = "198.51.100.9", "203.0.113.9"
	policy := access.Policy{Enabled: true, AllowCIDRs: []string{"203.0.113.0/24"}, ClientIPSource: access.SourceTrustedProxy, TrustedProxyCIDRs: []string{"127.0.0.0/8", "192.0.2.0/24"}, ClientIPHeader: "X-Forwarded-For"}
	f.policy(policy)
	api := httptest.NewServer(f.h)
	defer api.Close()
	dashboard := startDashboard(t, api.URL)
	// The first 2,048 characters of this list end exactly after an address.
	forged := "8.8.8.8, " + strings.Repeat("203.0.113.5, ", 400)
	for name, c := range map[string]struct {
		want  int
		lines []string
	}{
		"allowed":                        {200, []string{"X-Forwarded-For: " + colleague}},
		"not allowed":                    {403, []string{"X-Forwarded-For: " + stranger}},
		"short forged list":              {403, []string{"X-Forwarded-For: 203.0.113.5, " + stranger}},
		"long forged list":               {403, []string{"X-Forwarded-For: " + forged + stranger}},
		"long list, second proxy":        {403, []string{"X-Forwarded-For: " + forged + stranger + ", 192.0.2.8"}},
		"long list, allowed":             {200, []string{"X-Forwarded-For: " + strings.Repeat("junk, ", 800) + colleague}},
		"long forged line, proxy's line": {403, []string{"X-Forwarded-For: " + forged[:len(forged)-2], "X-Forwarded-For: " + stranger}},
		"long value without a list":      {403, []string{"X-Forwarded-For: x" + strings.Repeat(" ", 3000) + "203.0.113.5"}},
		"other headers do not count":     {403, []string{"X-Forwarded-For: " + stranger, "X-Real-IP: 203.0.113.5", "Forwarded: for=203.0.113.5", "X-Hakopod-Peer-IP: 203.0.113.5", "X-Hakopod-Peer-X-Forwarded-For: 203.0.113.5"}},
	} {
		if code := ask(t, dashboard, c.lines...); code != c.want {
			t.Errorf("%s: got %d, want %d", name, code, c.want)
		}
	}
	// A new forged start does not make a new client.
	limited := false
	for i := range 90 {
		start := strings.Repeat(fmt.Sprintf("203.0.113.%d, ", i), 300)
		limited = ask(t, dashboard, "X-Forwarded-For: "+start+"203.0.113.77") == 429 || limited
	}
	if !limited {
		t.Error("a long header gives a client a new limit for every request")
	}
	if code := ask(t, dashboard, "X-Forwarded-For: 203.0.113.78"); code != 200 {
		t.Error("another client got", code)
	}

	policy.ClientIPHeader = "X-Real-IP"
	f.policy(policy)
	for name, c := range map[string]struct {
		want  int
		lines []string
	}{
		"single":         {200, []string{"X-Real-IP: 203.0.113.60"}},
		"two lines":      {403, []string{"X-Real-IP: 203.0.113.61", "X-Real-IP: " + stranger}},
		"long value":     {403, []string{"X-Real-IP: 203.0.113.62" + strings.Repeat(" ", 3000) + "x"}},
		"wrong header":   {200, []string{"X-Real-IP: 203.0.113.63", "X-Forwarded-For: " + stranger}},
		"not an address": {403, []string{"X-Real-IP: unknown"}},
	} {
		if code := ask(t, dashboard, c.lines...); code != c.want {
			t.Errorf("X-Real-IP, %s: got %d, want %d", name, code, c.want)
		}
	}
}

// The API reads all lines of a header itself when a proxy reaches it directly.
func TestEveryForwardedLineCounts(t *testing.T) {
	policy := access.Policy{Enabled: true, AllowCIDRs: []string{"203.0.113.0/24"}, ClientIPSource: access.SourceTrustedProxy, TrustedProxyCIDRs: []string{"192.0.2.0/24"}}
	for name, prefix := range map[string]string{"192.0.2.10:4000": "", "127.0.0.1:4000": access.PeerHeaderPrefix} {
		for _, header := range access.ClientIPHeaders {
			policy.ClientIPHeader = header
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = name
			if prefix != "" {
				r.Header.Set(access.PeerIPHeader, "192.0.2.10")
			}
			r.Header.Add(prefix+header, "203.0.113.5")
			r.Header.Add(prefix+header, "198.51.100.9")
			if client, ok := clientAddress(r, policy); ok && policy.Allows(client, nil) {
				t.Errorf("%s from %s: the client chose %s", header, name, client)
			}
		}
	}
}
