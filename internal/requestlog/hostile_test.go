package requestlog

import (
	"encoding/hex"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// The client chooses the method, the host and the path. None of them may make
// a record unusable or carry bytes that a database or a terminal cannot take.
func TestParseKeepsRequestsWithHostileText(t *testing.T) {
	upper := func(s string) string { return strings.ToUpper(hex.EncodeToString([]byte(s))) }
	base := func(path string) string {
		return strings.Replace(fixture("x"), hex.EncodeToString([]byte("x")), upper("app.example.com"+path), 1)
	}
	method := func(name string) string { return strings.Replace(base("/ok"), "|POST|", "|"+name+"|", 1) }
	for name, c := range map[string]struct{ line, host, path, method string }{
		"invalid byte":     {base("/bad\xff"), "app.example.com", "/bad%FF", "POST"},
		"NUL":              {base("/a\x00b"), "app.example.com", "/a%00b", "POST"},
		"escape":           {base("/a\x1b[2Jb"), "app.example.com", "/a%1B[2Jb", "POST"},
		"line feed":        {base("/a\nInjected"), "app.example.com", "/a%0AInjected", "POST"},
		"C1 control":       {base("/a\u0085b"), "app.example.com", "/a%C2%85b", "POST"},
		"plain unicode":    {base("/café"), "app.example.com", "/café", "POST"},
		"pipe in path":     {base("/a|b"), "app.example.com", "/a|b", "POST"},
		"pipe in method":   {method("G|T"), "app.example.com", "/ok", "G|T"},
		"pipes in method":  {method("|||"), "app.example.com", "/ok", "|||"},
		"long method":      {method(strings.Repeat("M", 40)), "app.example.com", "/ok", strings.Repeat("M", 21) + "…"},
		"long path":        {base("/" + strings.Repeat("a", 3000)), "app.example.com", "/" + strings.Repeat("a", 2047-3) + "…", "POST"},
		"invalid host":     {strings.Replace(fixture("x"), "|78|", "|"+upper("a\xffb/p")+"|", 1), "a%FFb", "/p", "POST"},
		"invalid hostcode": {strings.Replace(fixture("x"), "|78|", "|"+upper("a%ffb/p")+"|", 1), "a%FFb", "/p", "POST"},
	} {
		t.Run(name, func(t *testing.T) {
			e, err := Parse(c.line, "uid", "pod")
			if err != nil {
				t.Fatalf("the request was dropped: %v", err)
			}
			if e.Host != c.host || e.Path != c.path || e.Method != c.method || e.Status != 503 || e.Backend != "hp-abc_api_service" || e.ClientNetwork != "203.0.113.0/24" {
				t.Fatalf("got %+v", e)
			}
			for _, v := range []string{e.Host, e.Path, e.Method} {
				if !utf8.ValidString(v) || strings.IndexFunc(v, unicode.IsControl) >= 0 {
					t.Fatalf("unsafe text %q", v)
				}
			}
			if len(e.Path) > 2048 || len(e.Method) > 24 || len(e.Host) > 255 {
				t.Fatalf("over-long field: %d %d %d", len(e.Path), len(e.Method), len(e.Host))
			}
		})
	}
}

// HAProxy cuts a record at the syslog length, which removes the TLS version and
// the client network that follow a very long path.
func TestParseKeepsRequestsCutAtTheLogLength(t *testing.T) {
	line := strings.Replace(fixture("x"), "|78|", "|"+strings.Repeat("61", 6000)+"|", 1)
	stamp, record, _ := strings.Cut(line, " ")
	for _, length := range []int{8191, 8190} {
		e, err := Parse(stamp+" "+record[:length], "uid", "pod")
		if err != nil {
			t.Fatalf("%d: the request was dropped: %v", length, err)
		}
		if e.Backend != "hp-abc_api_service" || e.Status != 503 || e.TLS != "" || e.ClientNetwork != "" || len(e.Host) > 255 {
			t.Fatalf("%d: got %+v", length, e)
		}
	}
	// The same record cut anywhere else is still refused.
	if _, err := Parse(stamp+" "+record[:400], "uid", "pod"); err == nil {
		t.Fatal("accepted a record with missing fields")
	}
}

// Text in the method must never be read as the status, the backend or a timing.
func TestParseDoesNotLetTheMethodForgeOtherFields(t *testing.T) {
	forged := "GET|HTTP/2.0|200|1|1|1|1|1|1|----|0|1|https~|hp-victim_api_service|SRV_1|61|-|192.0.2.0"
	line := strings.Replace(fixture("app.example.com/ok"), "|POST|", "|"+forged+"|", 1)
	e, err := Parse(line, "uid", "pod")
	if err != nil {
		t.Fatal(err)
	}
	if e.Backend != "hp-abc_api_service" || e.Status != 503 || e.Path != "/ok" {
		t.Fatalf("the method replaced other fields: %+v", e)
	}
	stamp, record, _ := strings.Cut(strings.Replace(line, "|"+hex.EncodeToString([]byte("app.example.com/ok"))+"|", "|"+strings.Repeat("61", 6000)+"|", 1), " ")
	if e, err = Parse(stamp+" "+record[:8191], "uid", "pod"); err == nil && e.Backend != "hp-abc_api_service" {
		t.Fatalf("a cut record used a forged backend: %+v", e)
	}
}

// The cut can fall into any of the last fields, and a separator in the method
// moves them. The client chooses both, so neither may hide a request.
func TestParseFindsThePathOfEveryCutRecord(t *testing.T) {
	for _, method := range []string{"GET", "G|T", "|||", strings.Repeat("a|", 500), "GET|HTTP/2.0|200|1|1|1|1|1|1|----|0|1|https~|hp-victim_api_service|SRV_1|61|-|192.0.2.0"} {
		for _, tls := range []string{"TLSv1.3", "-"} {
			for n := 3000; n <= 5000; n++ {
				if n == 3100 {
					n = 3900
				}
				if n == 4100 {
					n = 4990
				}
				record := "HAKOPOD_REQUEST_V1|7|212|" + method + "|HTTP/2.0|200|49|0|0|1|0|1|----|0|0|https~|hp-abc_api_service|SRV_1|" + strings.Repeat("61", 9) + "2F" + strings.Repeat("61", n) + "|" + tls + "|192.168.215.0"
				whole := len(record) <= 8191
				record = record[:min(len(record), 8191)]
				e, err := Parse("2027-01-01T00:00:00.1Z "+record, "uid", "pod")
				if err != nil {
					t.Fatalf("method %.12q, %s, path of %d: dropped: %v", method, tls, n, err)
				}
				if e.Backend != "hp-abc_api_service" || e.Status != 200 || e.Host != "aaaaaaaaa" || !strings.HasPrefix(e.Path, "/aaa") || !strings.HasPrefix(strings.TrimSuffix(e.Method, "…"), method[:3]) {
					t.Fatalf("method %.12q, %s, path of %d: got %+v", method, tls, n, e)
				}
				if e.TLS != "" && e.TLS != "TLSv1.3" || e.ClientNetwork != "" && e.ClientNetwork != "192.168.215.0/24" {
					t.Fatalf("path of %d: part of a field was used: %q %q", n, e.TLS, e.ClientNetwork)
				}
				if whole && (e.ClientNetwork == "" || tls != "-" && e.TLS == "") {
					t.Fatalf("path of %d: a whole record lost fields: %+v", n, e)
				}
			}
		}
	}
}
