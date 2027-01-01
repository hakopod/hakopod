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
	pods []string // UIDs and names; one pod named pod-uid when empty
}

func (l *ingressLog) add(at time.Time, line string) {
	l.at, l.line = append(l.at, at), append(l.line, line)
}

func (l *ingressLog) request(at time.Time, path string) {
	l.add(at, "HAKOPOD_REQUEST_V1|11|42|GET|HTTP/2.0|200|123|1|2|3|4|10|----|0|2|https~|hp-abc_api_service|SRV_1|"+hex.EncodeToString([]byte("app.example.com"+path))+"|TLSv1.3|203.0.113.0")
}

func (l *ingressLog) client(t *testing.T) *Client {
	t.Helper()
	names := l.pods
	if len(names) == 0 {
		names = []string{"pod-uid"}
	}
	pods := []any{}
	for _, name := range names {
		pods = append(pods, map[string]any{
			"metadata": map[string]any{"name": name, "namespace": "proxy", "uid": name},
			"spec":     map[string]any{"containers": []any{map[string]any{"name": "controller", "args": []any{"--ingress.class=haproxy"}}}},
			"status":   map[string]any{"phase": "Running"},
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/log") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": pods})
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

// One client can send more requests than one collection takes. The requests of
// others between them must still be found, and collection must catch up.
func TestRequestCollectionKeepsEveryRequestOfABurst(t *testing.T) {
	for name, step := range map[string]time.Duration{"over a few seconds": 500 * time.Microsecond, "inside one second": 100 * time.Microsecond} {
		t.Run(name, func(t *testing.T) {
			start := time.Now().Add(-time.Minute).Truncate(time.Second)
			var log ingressLog
			const flood = 9000
			for i := range flood {
				log.request(start.Add(step*time.Duration(i)), fmt.Sprintf("/flood/%d", i))
				if i == 5500 {
					log.request(start.Add(step*time.Duration(i)+time.Microsecond), "/victim")
				}
			}
			log.request(start.Add(20*time.Second), "/later")
			paths, gaps := collect(t, log.client(t), start, 3)
			if !paths["/victim"] || !paths["/later"] || len(paths) != flood+2 {
				t.Fatalf("found %d of %d requests, victim %t, later %t", len(paths), flood+2, paths["/victim"], paths["/later"])
			}
			if gaps != 0 {
				t.Fatalf("%d gaps reported although nothing was lost", gaps)
			}
		})
	}
}

// A busy ingress pod must not keep the others waiting.
func TestRequestCollectionTakesPodsInTurn(t *testing.T) {
	start := time.Now().Add(-time.Minute).Truncate(time.Second)
	log := ingressLog{pods: []string{"pod-a", "pod-b"}}
	for i := range 12000 {
		log.request(start.Add(time.Duration(i)*time.Millisecond), fmt.Sprintf("/%d", i))
	}
	c := log.client(t)
	cursors, seen := map[string]time.Time{"pod-a": start, "pod-b": start}, map[string]map[string]bool{"pod-a": {}, "pod-b": {}}
	for round := range 8 {
		batch, err := c.CollectRequests(context.Background(), cursors)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch.Entries) > 5000 {
			t.Fatalf("%d records in one collection", len(batch.Entries))
		}
		for _, e := range batch.Entries {
			seen[e.IngressPod][e.Path] = true
		}
		for source, at := range batch.Cursors {
			if at.After(cursors[source]) {
				cursors[source] = at
			}
		}
		if round == 1 && (len(seen["pod-a"]) == 0 || len(seen["pod-b"]) == 0) {
			t.Fatalf("one pod waits for the other: %d and %d requests", len(seen["pod-a"]), len(seen["pod-b"]))
		}
		if !batch.More {
			break
		}
	}
	if len(seen["pod-a"]) != 12000 || len(seen["pod-b"]) != 12000 {
		t.Fatalf("found %d and %d of 12000 requests", len(seen["pod-a"]), len(seen["pod-b"]))
	}
}

// A byte limit can end a read inside a line. That part must not be stored as a
// record of its own, because the next read returns the whole line.
func TestRequestLinesLeaveOutACutLine(t *testing.T) {
	for input, want := range map[string]int{"": 0, "one\ntwo\n": 2, "one\ntwo": 1, "one": 0, strings.Repeat("x", 2*requestLogLine) + "\n": 1, "one\n" + strings.Repeat("x", 2*requestLogLine): 1} {
		got := 0
		if err := requestLines(strings.NewReader(input), func(string, bool) bool { got++; return true }); err != nil || got != want {
			t.Errorf("%d bytes gave %d lines, want %d: %v", len(input), got, want, err)
		}
	}
}
