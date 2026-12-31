package cluster

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// ingressLog serves one ingress pod's log the way the kubelet does: from
// sinceTime, which has whole seconds, and at most limitBytes.
type ingressLog struct {
	at   []time.Time
	line []string
}

func (l *ingressLog) add(at time.Time, line string) {
	l.at, l.line = append(l.at, at), append(l.line, line)
}

func (l *ingressLog) request(at time.Time, path string) {
	l.add(at, "HAKOPOD_REQUEST_V1|11|42|GET|HTTP/2.0|200|123|1|2|3|4|10|----|0|2|https~|hp-abc_api_service|SRV_1|"+hex.EncodeToString([]byte("app.example.com"+path))+"|TLSv1.3|203.0.113.0")
}

func (l *ingressLog) client(t *testing.T) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/log") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{map[string]any{
				"metadata": map[string]any{"name": "ingress-1", "namespace": "proxy", "uid": "pod-uid"},
				"spec":     map[string]any{"containers": []any{map[string]any{"name": "controller", "args": []any{"--ingress.class=haproxy"}}}},
				"status":   map[string]any{"phase": "Running"},
			}}})
			return
		}
		since, err := time.Parse(time.RFC3339, r.URL.Query().Get("sinceTime"))
		if err != nil {
			t.Error(err)
		}
		left, _ := strconv.Atoi(r.URL.Query().Get("limitBytes"))
		for i, at := range l.at {
			if at.Before(since) {
				continue
			}
			line := at.UTC().Format(time.RFC3339Nano) + " " + l.line[i] + "\n"
			_, _ = w.Write([]byte(line[:min(left, len(line))]))
			if left -= len(line); left <= 0 {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	kube, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	return &Client{kube: kube, options: Options{ProxyNamespace: "proxy", ProxyRelease: "haproxy", IngressClass: "haproxy"}}
}

// collect repeats the collection like the management process does and returns
// the paths it found.
func collect(t *testing.T, c *Client, start time.Time, rounds int) (paths map[string]bool, gaps int) {
	t.Helper()
	cursors, paths := map[string]time.Time{"pod-uid": start}, map[string]bool{}
	for range rounds {
		batch, err := c.CollectRequests(context.Background(), cursors)
		if err != nil {
			t.Fatal(err)
		}
		gaps += batch.Gaps
		for _, e := range batch.Entries {
			paths[e.Path] = true
		}
		for source, at := range batch.Cursors {
			if at.After(cursors[source]) {
				cursors[source] = at
			}
		}
	}
	return paths, gaps
}

func TestRequestCollectionPassesAnOverlongLine(t *testing.T) {
	start := time.Now().Add(-time.Minute).Truncate(time.Second)
	var log ingressLog
	log.request(start, "/before")
	log.add(start.Add(time.Second), "controller message "+strings.Repeat("x", 40000))
	log.request(start.Add(2*time.Second), "/after")
	log.request(start.Add(20*time.Second), "/later")
	paths, gaps := collect(t, log.client(t), start, 2)
	if !paths["/before"] || !paths["/after"] || !paths["/later"] {
		t.Fatalf("collection stopped at the long line: %v", paths)
	}
	if gaps == 0 {
		t.Fatal("the skipped line is not reported")
	}
}

func TestRequestCollectionPassesABurst(t *testing.T) {
	for name, spread := range map[string]time.Duration{"over a few seconds": 3 * time.Second, "inside one second": 900 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			start := time.Now().Add(-time.Minute).Truncate(time.Second)
			var log ingressLog
			// 1,200 requests with a long path are more than the 4 MiB one
			// collection reads.
			const count = 1200
			for i := range count {
				log.request(start.Add(spread*time.Duration(i)/count), fmt.Sprintf("/%d/%s", i, strings.Repeat("a", 1990)))
			}
			log.request(start.Add(20*time.Second), "/later")
			paths, gaps := collect(t, log.client(t), start, 6)
			if !paths["/later"] {
				t.Fatalf("collection never got past the burst; it found %d paths", len(paths))
			}
			if gaps == 0 {
				t.Fatal("the limited read is not reported")
			}
			if spread > time.Second && len(paths) != count+1 {
				t.Fatalf("found %d of %d requests", len(paths), count+1)
			}
		})
	}
}
