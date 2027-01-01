package cluster

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/spec"
)

// haproxySample holds the type of one annotation and values for it. The live
// test gives every accepted value, including the limits, to the pinned
// controller, so add a value here when a type changes.
type haproxySample struct {
	kind            string
	accept, refuse  []string
	with            map[string]string // Other annotations it needs to have an effect.
	emptyIsRefused  bool
	conflictsWithin string // Shares an effect with this annotation.
}

func addressList(n int) string {
	list := make([]string, n)
	for i := range list {
		list[i] = fmt.Sprintf("203.0.%d.%d/32", 100+i/100, 100+i%100)
	}
	return strings.Join(list, ", ")
}

var (
	boolAccept     = []string{"true", "false", "TRUE", "1", "on", "Disabled"}
	boolRefuse     = []string{"yes", "2", "true ", " "}
	durationRefuse = []string{"-1", "-5s", "+5s", "5 s", "1.5s", "5us", "5sm", "s", "abc", "99999999d", "25d", "2147483648", "99999999999s", "30s\n  http-request deny"}
	listRefuse     = []string{"patterns/none", "10.0.0.0/8, patterns/office", "patterns/../certs/frontend", "10.0.0.0/33", "10.0.0", "example.com", ",", " ", "::1%eth0", "10.0.0.1 10.0.0.2", "10.0.0.1 }\n  http-request deny"}
	codeAccept     = []string{"301", "302", "303", "307", "308"}
	codeRefuse     = []string{"0", "200", "300", "304", "404", "-301", "abc"}

	// Refused in every expression: whatever sets or reads variables, or reads
	// the environment, files, maps or other proxies, and what HAProxy cannot parse.
	expressionRefuse = []string{
		"str(b_svc_web_http),set-var(txn.path_match)", "src,set-var(txn.path_match)", "src,unset-var(txn.path_match)", "src,set-var-fmt(txn.x)",
		"var(txn.path_match)", "env(HOME)", "str(x),map_str(/etc/passwd)", "src,map(/etc/haproxy/maps/host.map)", "src,map_beg(/x)", "src,lua.x", "lua.x",
		"nbsrv(other)", "srv_is_up(other/SRV_1)", "be_conn(other)", "table_http_req_rate(other)", "src,table_http_req_rate(other)", "sc0_http_req_rate(other)", "src,in_table(other)",
		"src,concat(,txn.path,)", "src,add(txn.x)", "src,debug", "req.body", "src,jwt_verify(x,/key)", "src,b64dec", "src,url_dec", "src,regsub(a,b)",
		"", " src", "src ", "src,", ",src", "src,,lower", "src lower", "srcx", "SRC", "lower", "src,src", "src()", "req.hdr", "req.hdr()", "req.hdr(X A)", "req.hdr(X-A", "req.hdr(X-A)x", "req.hdr(X-A,-11)", "req.hdr((X))", `req.hdr("X")`,
		"src,field(0,:)", "src,field(1)", "src,field(1,x)", "src,word(0,:)", "src,bytes(-1)", "src,ipmask(33)", "src,ipmask(24,129)", "path,ipmask(8)", "src,http_date", "date,lower,http_date", "src,iif(a,b)", "ssl_fc,iif(a)", "uuid(1)",
		"res.hdr(X-A)", "status",
	}
	expressionAccept = []string{
		"src", "src_port", "dst", "dst_port", "method", "path", "pathq", "url", "query", "base", "req.ver", "date", "uuid", "uuid()", "uuid(4)", "uuid(7)", "unique-id",
		"ssl_fc", "ssl_fc_sni", "ssl_fc_protocol", "ssl_fc_cipher", "ssl_c_used", "ssl_c_verify", "ssl_c_s_dn", "ssl_c_s_dn(CN)", "ssl_c_i_dn(O,-1)",
		"capture.req.uri", "capture.req.method", "capture.req.ver", "hdr(host)", "hdr(X-A,-10)", "req.hdr(X-A)", "req.hdr(X_A,99)", "req.fhdr(User-Agent)", "cookie(my-cookie)", "cook(a.b)", "req.cook(sid)", "urlp(q)", "url_param(q.r)",
		"req.hdr(User-Agent),lower", "req.hdr(X-A),upper,length", "req.hdr(host),field(1,:),lower", "path,field(-99,/,2)", "path,word(2,:;./_=@&?|+~*!)", "path,word(99,-)", "src,bytes(0)", "path,bytes(9999,9999)", "src,hex", "src,base64", "path,url_enc",
		"src,ipmask(0)", "src,ipmask(32,128)", "dst,ipmask(24)", "date,http_date", "date,http_date(-99999999)", "ssl_fc,iif(https,http)", "ssl_c_used,iif(yes,no)",
	}
)

func wrap(format string, values []string, more ...string) []string {
	out := slices.Clone(more)
	for _, value := range values {
		out = append(out, fmt.Sprintf(format, value))
	}
	return out
}

// haproxySamples names the type of every annotation a patch may set.
var haproxySamples = map[string]haproxySample{
	"abortonclose":  {kind: "boolean", accept: boolAccept, refuse: boolRefuse},
	"check":         {kind: "boolean", accept: boolAccept, refuse: boolRefuse},
	"forwarded-for": {kind: "boolean", accept: boolAccept, refuse: boolRefuse},
	"server-ssl":    {kind: "boolean", accept: boolAccept, refuse: boolRefuse},
	"ssl-redirect":  {kind: "boolean", accept: boolAccept, refuse: boolRefuse},
	"cors-enable":   {kind: "boolean", accept: boolAccept, refuse: boolRefuse},

	"cors-allow-credentials":  {kind: "true or false", accept: []string{"true", "false"}, refuse: []string{"on", "TRUE", "1", "yes", "true "}, with: map[string]string{"cors-enable": "true"}},
	"cors-respond-to-options": {kind: "true or false", accept: []string{"true", "false"}, refuse: []string{"on", "TRUE", "1", "yes", "true "}, with: map[string]string{"cors-enable": "true"}},
	"cors-max-age":            {kind: "duration or -1s", accept: []string{"-1s", "0", "5s", "24d"}, refuse: append([]string{"-2s", "-1m"}, durationRefuse[2:]...), with: map[string]string{"cors-enable": "true"}},
	"cors-allow-methods":      {kind: "HTTP methods", accept: []string{"*", "GET", "get, Post ,OPTIONS"}, refuse: []string{"BREW", "GET,", "GET;POST", `"GET"`, "GET #"}, with: map[string]string{"cors-enable": "true"}},
	"cors-allow-headers":      {kind: "header names", accept: []string{"*", "X-A, X-B", "Authorization, *", strings.Repeat("X-A,", 255) + "X-A"}, refuse: []string{`"X-A, X-B"`, `X-A"#`, `"X-A`, `X-A"`, "X-A,", "X-A:", "%[src]", "$HOME", strings.Repeat("X-A,", 256) + "X-A"}, with: map[string]string{"cors-enable": "true"}},
	"cors-allow-origin": {kind: "regular expression", with: map[string]string{"cors-enable": "true"}, accept: []string{
		"*", `^https?://(www\.)?example[0-9]{1,2}\.com$`, `(?i)^https://[a-z0-9-]+\.example\.(com|org)(:[0-9]+)?$`, "https://example.com", `^https://([a-z0-9_-]+\.)*example[.]com$`, `^null$|^https://a\.b$`, `^https://[\w.-]{1,1000}$`, `^.*$`, strings.Repeat("a", 1024),
	}, refuse: []string{
		"([", "-f", "--", "-i", "if", "||", "a b", `a\`, `a\\`, "a#", "'a'", `"a"`, "a$b", "${HOME}", "$HOME", "a**", "a++", "a{2}{3}", "a{1001}", "a{,3}", "{", "}", "a)", "[[.a.]]", "[[=a=]]", "[[:nope:]]", "[[:alpha:]]", "[:a:]", "[.a.]", "^*", "a$+", "a(?i)*", `\b{2}`, `\x41`, `\x{41}`, `\pL`, `\Qa\E`, `[a-\d]`, `[\d-a]`, "(?=a)", "(?P<n>a)", "é", strings.Repeat("(", 251) + "a" + strings.Repeat(")", 251),
		"x }\n  http-request deny", "x } or { always_true", strings.Repeat("a", 1025),
	}},

	"timeout-check":       {kind: "duration", accept: []string{"0", "500ms", "5s", "5m", "1h", "24d", "2147483647"}, refuse: durationRefuse},
	"timeout-server":      {kind: "duration", accept: []string{"0", "500ms", "300s", "5m", "1h", "24d", "2147483647"}, refuse: durationRefuse},
	"check-interval":      {kind: "duration above zero", accept: []string{"1ms", "2s", "24d", "2147483647"}, refuse: append([]string{"0", "0s"}, durationRefuse...)},
	"pod-maxconn":         {kind: "number", accept: []string{"0", "1", "128", "2147483647"}, refuse: []string{"-1", "+1", "1k", "1.5", "2147483648", " 1", "abc"}},
	"scale-server-slots":  {kind: "number", accept: []string{"1", "42", "1000"}, refuse: []string{"0", "-1", "1001", "100000000", "abc"}},
	"server-proto":        {kind: "HTTP version", accept: []string{"h1", "h2"}, refuse: []string{"H2", "h3", "quic"}},
	"send-proxy-protocol": {kind: "PROXY protocol version", accept: []string{"proxy", "PROXY-v1", "proxy-v2", "proxy-v2-ssl", "proxy-v2-ssl-cn"}, refuse: []string{"v2", "proxy-v3", "true"}},
	"check-http": {kind: "health check request", accept: []string{"/", "/livez", "/a%20b?c=d&e=f", "HEAD /livez", "GET /livez HTTP/1.0", "HEAD /livez HTTP/1.1", "OPTIONS *", "/" + strings.Repeat("a", 1023)},
		refuse: []string{" ", "livez", "BREW /", "/ HTTP/1.1", "GET", "GET /${", "GET /$HOME", "GET / HTTP/9 x y", "GET / HTTP/9", `GET / HTTP/1.1\r\nHost:\ a`, "GET /a#b", `GET /"a`, "GET /'a", "https://example.com/", "/" + strings.Repeat("a", 1024)}},
	"cookie-persistence":            {kind: "cookie name", accept: []string{"SRV", "my-cookie.v1_a", "SRV insert"}, refuse: []string{"name#", "a=b", "a;b", "$a", strings.Repeat("a", 65)}},
	"cookie-persistence-no-dynamic": {kind: "cookie name", accept: []string{"SRV", "my-cookie.v1_a", "SRV insert"}, refuse: []string{"name#", "a=b", "a;b", "$a", strings.Repeat("a", 65)}, conflictsWithin: "cookie-persistence"},
	"load-balance": {kind: "balance algorithm", accept: []string{"roundrobin", "static-rr", "leastconn", "first", "source", "random", "random(1)", "random(999)", "rdp-cookie", "rdp-cookie(mstshash)", "hdr(X-Tenant)", "hdr(host) use_domain_only", "uri", "uri whole path-only", "uri  len 999999 depth 1", "url_param id", "url_param a.b check_post 0", "url_param id check_post 999999"},
		refuse: []string{" ", "sticky", "hash", "hash src", "random(0)", "random(1000000000000)", "hdr", "hdr()", "hdr(a b)", "rdp-cookie()", "uri len 0", "uri depth -1", "uri len", "url_param", "url_param a#b", "url_param id max_wait 10", "roundrobin len 4", "leastconn #"}},

	"allow-list": {kind: "address list", accept: []string{"10.0.0.0/8", "10.1.2.3/8, ::1,, 2001:db8::/32,", "0.0.0.0/0,::/0", "::ffff:192.0.2.1", addressList(300)}, refuse: listRefuse},
	"deny-list":  {kind: "address list", accept: []string{"10.0.0.0/8", "10.1.2.3/8, ::1,, 2001:db8::/32,", "::ffff:192.0.2.0/120", addressList(300)}, refuse: listRefuse},
	"whitelist":  {kind: "address list", accept: []string{"10.0.0.0/8", "192.0.2.1"}, refuse: listRefuse, conflictsWithin: "allow-list"},
	"blacklist":  {kind: "address list", accept: []string{"10.0.0.0/8", "192.0.2.1"}, refuse: listRefuse, conflictsWithin: "deny-list"},

	"rate-limit-requests":    {kind: "number", accept: []string{"0", "1", "100", "2147483647"}, refuse: []string{"-5", "1k", "abc", "2147483648"}, with: map[string]string{"rate-limit-period": "10s"}},
	"rate-limit-period":      {kind: "duration above zero", accept: []string{"1", "10s", "1h", "2147483647"}, refuse: append([]string{"0", "9999999999s"}, durationRefuse...), with: map[string]string{"rate-limit-requests": "100"}, emptyIsRefused: true},
	"rate-limit-size":        {kind: "table size", accept: []string{"100000", "100k", "1m", "1024k"}, refuse: []string{"0", "1", "-1", "97k", "2m", "1g", "100000g", "1km", "k", "abc"}, with: map[string]string{"rate-limit-requests": "100", "rate-limit-period": "11s"}},
	"rate-limit-status-code": {kind: "deny status", accept: []string{"200", "400", "401", "403", "404", "405", "407", "408", "410", "413", "421", "422", "425", "429", "500", "501", "502", "503", "504"}, refuse: []string{"0", "100", "204", "301", "418", "499", "599", "600", "-1", "abc"}, with: map[string]string{"rate-limit-requests": "100", "rate-limit-period": "12s"}},
	"rate-limit-whitelist":   {kind: "address list of at most 40", accept: []string{"10.0.0.0/8", "192.0.2.1, ::1", addressList(40)}, refuse: append([]string{addressList(41)}, listRefuse...), with: map[string]string{"rate-limit-requests": "100", "rate-limit-period": "13s"}},

	"request-redirect":      {kind: "redirect target", accept: []string{"example.com", "https://example.com", "http://example.com:8080/a/b?c=d", "https://www.%[hdr(host)]", "https://%[req.hdr(host),field(1,:),lower]/%[method]", "[2001:db8::1]:8443", "example.com/a%%20b"}, refuse: append(wrap("https://%%[%s]", expressionRefuse), "https://", "/path", "-x", "example.com #", "a b", "example.com\nhttp-request deny", "$HOME", "a\\", "a'b", `a"b`, "a%20b", "a%s", "x/dump_all_vars", "x/%%[#]", "x/%%[a #]", "x/%%[a b]", "x/%%%%[#]", "x/%%[\\]", "%ci", "%[src", "%{+Q}[src]", strings.Repeat("a", 1025))},
	"request-redirect-code": {kind: "redirect status", accept: codeAccept, refuse: codeRefuse, with: map[string]string{"request-redirect": "example.com"}, emptyIsRefused: true},
	"ssl-redirect-code":     {kind: "redirect status", accept: codeAccept, refuse: codeRefuse, with: map[string]string{"ssl-redirect": "true"}, emptyIsRefused: true},
	"ssl-redirect-port":     {kind: "port", accept: []string{"1", "443", "65535"}, refuse: []string{"0", "-1", "65536", "https"}, with: map[string]string{"ssl-redirect": "true"}, emptyIsRefused: true},
	"request-capture":       {kind: "expression per line", accept: []string{strings.Join(expressionAccept, "\n"), "src\n\nmethod\n"}, refuse: append(slices.DeleteFunc(slices.Clone(expressionRefuse), func(s string) bool { return s == "" }), "src len 128 #", "src\nvar(txn.x)", "src\r\nmethod", "$HOME", strings.Repeat("src,lower", 200))},
	"request-capture-len":   {kind: "number", accept: []string{"1", "128", "8192"}, refuse: []string{"0", "-1", "8193", "2147483648", "abc"}, with: map[string]string{"request-capture": "src"}, emptyIsRefused: true},
	"request-set-header": {kind: "request header per line", accept: []string{
		strings.Join(wrap("X-Sample %%[%s]", expressionAccept), "\n"),
		"X-A 12345\n\nX-Color fff\nX-Words remap(1) my.env(2) map-(3) set-var env\nX-Percent 100%% sure %%[src] 50%%\nX-Mixed a %[src]:%[src_port] b\n",
		`X-Quoted "no-store, private"` + "\nX-Words a if b unless { c } or || d\nX-Signs ;:,./<>?|[]{}()&^*@!~`'=+-_\nX-Unicode é ü 日本\nX-Forwarded-Host example.com",
		"X-Long " + strings.Repeat("a", 1017),
	}, refuse: append(wrap("X-A %%[%s]", expressionRefuse),
		"X-Color #fff", "X-B b\nX-A a#", "X-A env(HOME)", "X-A see map(1)", "X-A map_str_int(x)", "X-A (set-var(x))", "X-A unset-var(x)", "X-A dump_all_vars", "X-A %[req.hdr(dump_all_vars)]",
		"X-A", "X-A ", "X-A  ", `X-A ""`, "X-A: b", " X-A b", "X-A# abc", "X-É a", "X-A 100% sure", "X-A 100%", "X-A %s", "X-A %ci", "X-A %{+Q}[src]", "X-A %[src", "X-A %%%", "X-A $HOME", "X-A ${HOME}", "X-A 5$", `X-A 1" #`, `X-A "1" #"`, `X-A abc\`, "X-A a\rb", "X-A a\tb", "X-A abc\n if",
		"Host other.example.com", "host %[src]", "X-Real-IP %[src]", "CF-Connecting-IP 192.0.2.1", "CF-IPCountry DE", "CloudFront-Viewer-Country DE", "X-Long "+strings.Repeat("a", 1018))},
	"response-set-header": {kind: "response header per line", accept: []string{
		"X-A %[res.hdr(X-B),lower]\nX-B %[res.fhdr(X-B,1)]\nX-C %[res.cook(sid)]\nX-D %[status]\nX-E %[src]\nX-F %[hdr(X-B)]\nX-G %[cookie(sid)]\nX-H %[capture.req.uri]",
		`Cache-Control "no-store,no-cache,private"` + "\nContent-Security-Policy default-src 'self'; img-src *\nExpires %[date,http_date(3600)]\nHost a",
	}, refuse: []string{"X-A 100% sure", "X-A %[path]", "X-A %[req.hdr(X-B)]", "X-A %[var(txn.path_match)]", "X-A %[src,set-var(txn.x)]", "X-A %[env(HOME)]", "X-A $HOME", "X-A #1", "X-A call env(x)", "X-A", "X-Long " + strings.Repeat("a", 15000)}},
}

func TestHAProxyAnnotationTypes(t *testing.T) {
	c := &Client{options: Options{AppDomain: "apps.example.test", IngressClass: "haproxy"}}
	target, svc := patchedTarget(t, spec.KubernetesPatches{})
	generated, err := c.ingressObject(context.Background(), target, "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	// Both objects go through the whole guard, as a release does.
	ingress := func(annotations map[string]string) error {
		svc.Kubernetes = &spec.KubernetesPatches{Ingress: annotationPatch(t, annotations)}
		_, err := patchIngress("web", svc, generated)
		return err
	}
	service := func(annotations map[string]string) error {
		svc.Kubernetes = &spec.KubernetesPatches{Service: annotationPatch(t, annotations)}
		_, err := patchService("web", svc, serviceObject(target, "web", svc))
		return err
	}
	for name := range haproxySamples {
		if _, ok := haproxyAnnotations[name]; !ok {
			t.Errorf("%s has samples but patches cannot set it", name)
		}
	}
	for name, kind := range haproxyAnnotations {
		sample, ok := haproxySamples[name]
		if kind.name == haproxyIgnored.name {
			if ok {
				t.Errorf("%s has samples but the controller ignores it", name)
			}
			sample = haproxySample{kind: "ignored", accept: []string{"any # value"}}
		} else if len(sample.accept) == 0 || len(sample.refuse) == 0 {
			t.Errorf("%s has no samples; add its type and values the pinned controller accepts and refuses", name)
			continue
		}
		if kind.check == nil || kind.name == "" || kind.name != sample.kind {
			t.Errorf("%s has the type %q, want %q", name, kind.name, sample.kind)
			continue
		}
		check := func(value string, want bool) {
			annotations := map[string]string{"haproxy.org/" + name: value}
			for other, text := range sample.with {
				annotations["haproxy.org/"+other] = text
			}
			for object, apply := range map[string]func(map[string]string) error{"Ingress": ingress, "Service": service} {
				err := apply(annotations)
				if (err == nil) != want {
					t.Errorf("%s %s=%.200q accepted=%t: %v", object, name, value, err == nil, err)
				} else if err != nil && !strings.Contains(err.Error(), name) {
					t.Errorf("the error for %s does not name it: %v", name, err)
				}
			}
		}
		for _, value := range sample.accept {
			check(value, true)
		}
		for _, value := range sample.refuse {
			check(value, false)
		}
		// The controller reads only these as one entry per line. In any other it
		// answers a line break with its default or with 403 for everybody.
		if kind.name != haproxyIgnored.name {
			lines := slices.Contains([]string{"request-capture", "request-set-header", "response-set-header"}, name)
			for _, value := range sample.accept {
				check(value+"\n", lines)
				for _, hidden := range []string{"\r", "\t", "\x00", "\x7f", "\u0085"} {
					if haproxyAnnotation(name, value+hidden) == "" {
						t.Errorf("%s accepted %.200q", name, value+hidden)
					}
				}
			}
		}
	}
}

func TestHAProxyAnnotationErrorsNameTheRefusedPart(t *testing.T) {
	for _, c := range []struct{ name, value, want string }{
		{"request-set-header", "X-A %[src,set-var(txn.path_match)]", `the converter "set-var" is not available to patches`},
		{"request-capture", "env(HOME)", `the fetch "env" is not available to patches`},
		{"request-redirect", "%[map_str(/x)]", `the fetch "map_str" is not available`},
		{"response-set-header", "X-A 100% sure", "write %% for a percent sign"},
		{"response-set-header", "X-A %[path]", `the fetch "path" is available only in a request`},
		{"timeout-server", "25d", `"25d" is not a time`},
		{"allow-list", "patterns/none", `"patterns/none" is a pattern file`},
	} {
		if got := haproxyAnnotation(c.name, c.value); !strings.Contains(got, c.want) {
			t.Errorf("%s=%q: %q does not contain %q", c.name, c.value, got, c.want)
		}
	}
	// Alone, the limit cannot work: the controller writes a rule without its table.
	err := haproxyIngressRules(map[string]string{"haproxy.org/rate-limit-requests": "0"})
	if err == nil || !strings.Contains(err.Error(), "rate-limit-period") {
		t.Errorf("a rate limit without a period: %v", err)
	}
	// Together, the controller sets neither cookie.
	for _, prefix := range []string{"haproxy.org/", "haproxy.com/", ""} {
		both := map[string]string{prefix + "cookie-persistence": "A", "haproxy.org/cookie-persistence-no-dynamic": "B"}
		target, svc := patchedTarget(t, spec.KubernetesPatches{Service: annotationPatch(t, both)})
		if _, err := patchService("web", svc, serviceObject(target, "web", svc)); err == nil || !strings.Contains(err.Error(), "cannot set both") {
			t.Errorf("both cookies on a Service with the prefix %q: %v", prefix, err)
		}
	}
	if err := haproxyIngressRules(map[string]string{"haproxy.org/cookie-persistence": "A", "haproxy.org/cookie-persistence-no-dynamic": "B"}); err == nil {
		t.Error("both cookies on an Ingress")
	}
}

// The controller writes a redirect without quotes. No accepted value may contain
// a character that ends the word or the line there, wherever it stands.
func TestHAProxyRedirectHasNoHiddenCharacters(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	parts := []string{"%", "%%", "%[", "]", "[", "src", "method", "hdr(host)", "(", ")", ",", "a", "/", "#", " ", "\t", "'", `"`, `\`, "$", "{", "\n"}
	accepted := 0
	for range 300_000 {
		value := "x"
		for range 1 + random.IntN(7) {
			value += parts[random.IntN(len(parts))]
		}
		if checkHAProxyRedirect(value) != "" {
			continue
		}
		accepted++
		if strings.ContainsAny(value, "# \t\n'\"\\${}") {
			t.Fatalf("%q was accepted", value)
		}
	}
	if accepted < 1000 {
		t.Fatalf("only %d values were accepted", accepted)
	}
}

// Nothing here may reach variables, files, the environment or other proxies.
func TestHAProxyExpressionsStayReadOnly(t *testing.T) {
	for _, name := range append(slices.Collect(maps.Keys(haproxyFetches)), slices.Collect(maps.Keys(haproxyConverters))...) {
		for _, part := range []string{"var", "env", "map", "lua", "str", "table", "sc0", "be_", "fe_", "srv", "file", "concat", "debug"} {
			if strings.Contains(name, part) {
				t.Errorf("%s must be reviewed before patches may use it", name)
			}
		}
	}
}
