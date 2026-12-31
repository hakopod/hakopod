package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/requestlog"
	"k8s.io/client-go/rest"
)

// One collection must work through a backlog of several parts, so a burst does
// not leave the newest requests minutes behind.
func TestRequestCollectionCatchesUp(t *testing.T) {
	const count = 12000
	start := time.Now().Add(-50 * time.Second)
	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			since, _ := time.Parse(time.RFC3339, r.URL.Query().Get("sinceTime"))
			for i := range count {
				if at := start.Add(time.Duration(i) * time.Millisecond); !at.Before(since) {
					fmt.Fprintf(w, "%s HAKOPOD_REQUEST_V1|11|42|GET|HTTP/2.0|200|123|1|2|3|4|10|----|0|2|https~|other|SRV_1|%s|TLSv1.3|203.0.113.0\n", at.UTC().Format(time.RFC3339Nano), hex.EncodeToString(fmt.Appendf(nil, "app.example.com/%d", i)))
				}
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/configmaps/haproxy") {
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "ConfigMap", "apiVersion": "v1", "metadata": map[string]any{"name": "haproxy", "namespace": "proxy",
				"labels":      map[string]string{"app.kubernetes.io/instance": "haproxy", "app.kubernetes.io/name": "kubernetes-ingress"},
				"annotations": map[string]string{"meta.helm.sh/release-name": "haproxy", "meta.helm.sh/release-namespace": "proxy"}},
				"data": map[string]string{"log-format": requestlog.Format, "syslog-server": requestlog.Syslog, "logasap": "false"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{map[string]any{
			"metadata": map[string]any{"name": "ingress-1", "namespace": "proxy", "uid": "pod-uid"},
			"spec":     map[string]any{"containers": []any{map[string]any{"name": "controller", "args": []any{"--ingress.class=haproxy"}}}},
			"status":   map[string]any{"phase": "Running"},
		}}})
	}))
	defer kube.Close()
	runtime, err := cluster.NewWithConfig(&rest.Config{Host: kube.URL}, cluster.Options{ProxyNamespace: "proxy", ProxyRelease: "haproxy", ProxyConfigMap: "haproxy", IngressClass: "haproxy"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: notificationTestDB(t), Cluster: runtime}
	if err = s.Store.SaveRequests(context.Background(), nil, map[string]time.Time{"pod-uid": start}, "collecting", "", 0); err != nil {
		t.Fatal(err)
	}
	s.collectRequests(context.Background())
	var found int
	var state string
	if err = s.Store.Pool.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM request_entries),state FROM request_collection WHERE singleton").Scan(&found, &state); err != nil {
		t.Fatal(err)
	}
	if found != count || state != "collecting" {
		t.Fatalf("one collection found %d of %d requests (%s)", found, count, state)
	}
}
