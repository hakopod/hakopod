package cluster

import (
	"fmt"
	"net"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// The ingress controller copies most annotation values as they are into one
// HAProxy configuration that every application shares. HAProxy refuses that
// configuration as a whole, so one wrong value blocks later routing changes for
// everyone, and an expression can read or set what routes other applications.
// Every annotation a patch may set therefore has a type, and a value must be
// one that HAProxy accepts for that type. The ranges were checked against the
// pinned controller; TestLiveHAProxyAnnotations repeats that check.

// haproxyType is the kind of value an annotation takes. check returns why a
// value is refused, or "".
type haproxyType struct {
	name  string
	check func(value string) string
	// An empty value normally means unset. Here it would hide the controller's
	// default and leave HAProxy with a configuration it refuses.
	required bool
	// lines marks a value of one entry per line. Every other value is one line.
	lines bool
}

var (
	haproxyBool = haproxyType{name: "boolean", check: checkHAProxyBool}
	// The controller compares these with the word true and ignores the rest.
	haproxyTrueFalse    = haproxyType{name: "true or false", check: haproxyOneOf("true", "false")}
	haproxyTimeout      = haproxyType{name: "duration", check: haproxyDuration(0)}
	haproxyInterval     = haproxyType{name: "duration above zero", check: haproxyDuration(1)}
	haproxyPeriod       = haproxyType{name: "duration above zero", check: haproxyDuration(1), required: true}
	haproxyAccessList   = haproxyType{name: "address list", check: haproxyAddresses(0)}
	haproxyInlineList   = haproxyType{name: "address list of at most 40", check: haproxyAddresses(40)}
	haproxyCookie       = haproxyType{name: "cookie name", check: checkHAProxyCookie}
	haproxyRedirectCode = haproxyType{name: "redirect status", check: haproxyOneOf("301", "302", "303", "307", "308"), required: true}
	// The controller reads these only from its own ConfigMap, so the value is
	// never used. They are listed so that patches carrying them keep working.
	haproxyIgnored = haproxyType{name: "ignored", check: func(string) string { return "" }}
)

// haproxyAnnotations lists the annotations a patch may set, on the Ingress or on
// the Service: every one the pinned controller documents that does not inject
// configuration, read a Secret or custom resource, or change what Hakopod Edge
// sees before its policy runs. A name the controller adds in an upgrade is
// refused until it is reviewed and given a type here.
var haproxyAnnotations = map[string]haproxyType{
	"abortonclose":                  haproxyBool,
	"allow-list":                    haproxyAccessList,
	"blacklist":                     haproxyAccessList,
	"check":                         haproxyBool,
	"check-http":                    {name: "health check request", check: checkHAProxyHealthRequest},
	"check-interval":                haproxyInterval,
	"cookie-persistence":            haproxyCookie,
	"cookie-persistence-no-dynamic": haproxyCookie,
	"cors-allow-credentials":        haproxyTrueFalse,
	"cors-allow-headers":            {name: "header names", check: checkHAProxyHeaderNames},
	"cors-allow-methods":            {name: "HTTP methods", check: checkHAProxyMethods},
	"cors-allow-origin":             {name: "regular expression", check: checkHAProxyOrigin},
	"cors-enable":                   haproxyBool,
	"cors-max-age":                  {name: "duration or -1s", check: checkHAProxyMaxAge},
	"cors-respond-to-options":       haproxyTrueFalse,
	"deny-list":                     haproxyAccessList,
	"forwarded-for":                 haproxyBool,
	"load-balance":                  {name: "balance algorithm", check: checkHAProxyBalance},
	"pod-maxconn":                   {name: "number", check: haproxyNumber(0, haproxyMaximum)},
	"rate-limit-period":             haproxyPeriod,
	"rate-limit-requests":           {name: "number", check: haproxyNumber(0, haproxyMaximum)},
	"rate-limit-size":               {name: "table size", check: checkHAProxyTableSize},
	"rate-limit-status-code":        {name: "deny status", check: haproxyOneOf("200", "400", "401", "403", "404", "405", "407", "408", "410", "413", "421", "422", "425", "429", "500", "501", "502", "503", "504")},
	"rate-limit-whitelist":          haproxyInlineList,
	"request-capture":               {name: "expression per line", check: checkHAProxyCapture, lines: true},
	"request-capture-len":           {name: "number", check: haproxyNumber(1, 8192), required: true},
	"request-redirect":              {name: "redirect target", check: checkHAProxyRedirect},
	"request-redirect-code":         haproxyRedirectCode,
	"request-set-header":            {name: "request header per line", check: checkHAProxyRequestHeaders, lines: true},
	"response-set-header":           {name: "response header per line", check: checkHAProxyResponseHeaders, lines: true},
	// Every slot takes memory in the shared proxy.
	"scale-server-slots":  {name: "number", check: haproxyNumber(1, 1000)},
	"send-proxy-protocol": {name: "PROXY protocol version", check: checkHAProxyProxyProtocol},
	"server-proto":        {name: "HTTP version", check: haproxyOneOf("h1", "h2")},
	"server-ssl":          haproxyBool,
	"ssl-redirect":        haproxyBool,
	"ssl-redirect-code":   haproxyRedirectCode,
	"ssl-redirect-port":   {name: "port", check: haproxyNumber(1, 65535), required: true},
	"timeout-check":       haproxyTimeout,
	"timeout-server":      haproxyTimeout,
	"whitelist":           haproxyAccessList,

	"clean-certs":             haproxyIgnored,
	"client-strict-sni":       haproxyIgnored,
	"dontlognull":             haproxyIgnored,
	"hard-stop-after":         haproxyIgnored,
	"http-connection-mode":    haproxyIgnored,
	"http-keep-alive":         haproxyIgnored,
	"http-server-close":       haproxyIgnored,
	"log-format":              haproxyIgnored,
	"log-format-tcp":          haproxyIgnored,
	"logasap":                 haproxyIgnored,
	"maxconn":                 haproxyIgnored,
	"nbthread":                haproxyIgnored,
	"proxy-protocol":          haproxyIgnored,
	"quic-alt-svc-max-age":    haproxyIgnored,
	"syslog-server":           haproxyIgnored,
	"timeout-client":          haproxyIgnored,
	"timeout-client-fin":      haproxyIgnored,
	"timeout-connect":         haproxyIgnored,
	"timeout-http-keep-alive": haproxyIgnored,
	"timeout-http-request":    haproxyIgnored,
	"timeout-queue":           haproxyIgnored,
	"timeout-server-fin":      haproxyIgnored,
	"timeout-tunnel":          haproxyIgnored,
	"tls-alpn":                haproxyIgnored,
}

// The other names the controller reads. The list above already refuses them;
// they are named here to recognise them on a Service without a prefix.
var refusedHAProxyAnnotations = []string{"auth-type", "auth-secret", "auth-realm", "server-ca", "server-crt", "client-ca", "client-crt-optional", "ssl-certificate", "ssl-passthrough", "src-ip-header", "route-acl", "path-rewrite", "set-host", "standalone-backend", "generate-certificates-signer", "prometheus-endpoint-auth-secret", "default-backend-service", "servers-increment", "server-slots", "ingress.class"}

func injectsHAProxyConfig(name string) bool {
	return strings.Contains(name, "snippet") || strings.HasPrefix(name, "cr-") || slices.Contains(refusedHAProxyAnnotations, name)
}

// haproxyAnnotation says why a patch may not set one HAProxy annotation, named
// without its prefix, or returns "".
func haproxyAnnotation(name, value string) string {
	if injectsHAProxyConfig(name) {
		return "is not available to patches; it injects HAProxy configuration, reads a Secret or bypasses Hakopod Edge"
	}
	kind, ok := haproxyAnnotations[name]
	if !ok {
		return "is not an HAProxy annotation available to patches"
	}
	if value == "" {
		if kind.required {
			return "cannot be empty"
		}
		return ""
	}
	// The controller answers a line break in an address list with 403 for
	// everybody, and replaces other values that have one with its default.
	if !kind.lines && kind.name != haproxyIgnored.name {
		if i := strings.IndexFunc(value, func(c rune) bool { return c < ' ' || c > '~' }); i >= 0 {
			return fmt.Sprintf("has a value HAProxy cannot use: %q contains a line break or a character other than printable ASCII; in YAML, write the value on one line", value)
		}
	}
	if reason := kind.check(value); reason != "" {
		return "has a value HAProxy cannot use: " + reason
	}
	return ""
}

// haproxyCookieRule refuses both cookie annotations on one object, because the
// controller then sets neither cookie.
func haproxyCookieRule(annotations map[string]string) error {
	set := func(name string) bool {
		return annotations["haproxy.org/"+name] != "" || annotations["haproxy.com/"+name] != "" || annotations[name] != ""
	}
	if set("cookie-persistence") && set("cookie-persistence-no-dynamic") {
		return fmt.Errorf("metadata.annotations cannot set both cookie-persistence and cookie-persistence-no-dynamic; HAProxy would set no cookie")
	}
	return nil
}

// haproxyIngressRules checks annotations that are only valid together.
func haproxyIngressRules(annotations map[string]string) error {
	if annotations["haproxy.org/rate-limit-requests"] != "" && annotations["haproxy.org/rate-limit-period"] == "" {
		return fmt.Errorf(`metadata.annotations["haproxy.org/rate-limit-requests"] also needs haproxy.org/rate-limit-period`)
	}
	return haproxyCookieRule(annotations)
}

const (
	haproxyMaximum = 1<<31 - 1 // HAProxy's largest number and, in milliseconds, its longest time.
	haproxyLine    = 1 << 10
)

func haproxyOneOf(values ...string) func(string) string {
	return func(value string) string {
		if !slices.Contains(values, value) {
			return fmt.Sprintf("%q is not one of %s", value, strings.Join(values, ", "))
		}
		return ""
	}
}

func checkHAProxyBool(value string) string {
	if _, err := strconv.ParseBool(value); err != nil && !slices.Contains([]string{"on", "off", "enabled", "disabled"}, strings.ToLower(value)) {
		return fmt.Sprintf("%q is not true or false", value)
	}
	return ""
}

func checkHAProxyProxyProtocol(value string) string {
	return haproxyOneOf("proxy", "proxy-v1", "proxy-v2", "proxy-v2-ssl", "proxy-v2-ssl-cn")(strings.ToLower(value))
}

var haproxyDigits = regexp.MustCompile(`^[0-9]{1,10}$`)

func haproxyNumber(low, high int64) func(string) string {
	return func(value string) string {
		if n, err := strconv.ParseInt(value, 10, 64); err != nil || !haproxyDigits.MatchString(value) || n < low || n > high {
			return fmt.Sprintf("%q is not a number from %d to %d", value, low, high)
		}
		return ""
	}
}

var haproxyUnits = map[string]int64{"": 1, "ms": 1, "s": 1000, "m": 60 * 1000, "h": 60 * 60 * 1000, "d": 24 * 60 * 60 * 1000}

func haproxyDuration(low int64) func(string) string {
	return func(value string) string {
		digits := strings.TrimRight(value, "mshd")
		unit, known := haproxyUnits[strings.TrimPrefix(value, digits)]
		n, err := strconv.ParseInt(digits, 10, 64)
		if err != nil || !known || !haproxyDigits.MatchString(digits) || n*unit < low || n*unit > haproxyMaximum {
			return fmt.Sprintf("%q is not a time from %d ms to %d ms (about 24 days), such as 500ms, 30s, 5m, 1h or 2d", value, low, haproxyMaximum)
		}
		return ""
	}
}

func checkHAProxyMaxAge(value string) string {
	if value == "-1s" { // Tells browsers not to cache the answer.
		return ""
	}
	return haproxyDuration(0)(value)
}

// checkHAProxyTableSize bounds the table in both directions: applications with
// the same rate-limit-period share one table, which takes memory in the shared
// proxy, and a small one would forget the clients of the others.
func checkHAProxyTableSize(value string) string {
	digits, unit := strings.TrimRight(value, "km"), int64(1)
	switch strings.TrimPrefix(value, digits) {
	case "k":
		unit = 1 << 10
	case "m":
		unit = 1 << 20
	case "":
	default:
		unit = 0
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || !haproxyDigits.MatchString(digits) || n*unit < 100_000 || n*unit > 1<<20 {
		return fmt.Sprintf("%q is not a size from 100k to 1m", value)
	}
	return ""
}

// haproxyAddresses takes at most limit addresses, or any number when limit is 0.
// Few fit where the controller writes them on one line; HAProxy reads at most 64
// words there. Otherwise they are in a file.
func haproxyAddresses(limit int) func(string) string {
	return func(value string) string {
		found := 0
		for _, entry := range strings.Split(value, ",") {
			if entry = strings.TrimSpace(entry); entry == "" {
				continue
			}
			found++
			if strings.HasPrefix(entry, "patterns/") {
				return fmt.Sprintf("%q is a pattern file, and Hakopod installs none; list the addresses", entry)
			}
			if _, _, err := net.ParseCIDR(entry); err != nil && net.ParseIP(entry) == nil {
				return fmt.Sprintf("%q is not an IP address or CIDR range", entry)
			}
		}
		if found == 0 {
			return "it lists no address"
		}
		if limit > 0 && found > limit {
			return fmt.Sprintf("it lists %d addresses; at most %d fit", found, limit)
		}
		return ""
	}
}

var (
	haproxyName       = regexp.MustCompile(`^[0-9A-Za-z_.-]{1,64}$`)
	haproxyHeaderName = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]{0,127}$`)
	haproxyMethods    = []string{"GET", "POST", "PUT", "DELETE", "HEAD", "CONNECT", "OPTIONS", "TRACE", "PATCH"}
	haproxyCheckPath  = regexp.MustCompile(`^(/[0-9A-Za-z._~:/?@!&*+,;=%()-]*|\*)$`)
	haproxyBalance    = regexp.MustCompile(`^(roundrobin|static-rr|leastconn|first|source|random|random\([1-9][0-9]{0,2}\)|rdp-cookie|rdp-cookie\([0-9A-Za-z_.-]{1,64}\)|hdr\([0-9A-Za-z_-]{1,64}\)( use_domain_only)?|uri( whole| path-only| (len|depth) [1-9][0-9]{0,5})*|url_param [0-9A-Za-z_.-]{1,64}( check_post [0-9]{1,6})?)$`)
)

// checkHAProxyCookie allows further words, which the controller ignores.
func checkHAProxyCookie(value string) string {
	for _, word := range strings.Fields(value) {
		if !haproxyName.MatchString(word) {
			return fmt.Sprintf("%q is not a cookie name of letters, digits, dots, hyphens and underscores", word)
		}
	}
	return ""
}

func checkHAProxyBalance(value string) string {
	if !haproxyBalance.MatchString(strings.Join(strings.Fields(value), " ")) {
		return fmt.Sprintf("%q is not a balance algorithm the controller supports, such as leastconn, source, uri depth 2, url_param id, hdr(X-Tenant) or random(2)", value)
	}
	return ""
}

func checkHAProxyHealthRequest(value string) string {
	words := strings.Fields(value)
	path := ""
	switch len(words) {
	case 1:
		path = words[0]
	case 2, 3:
		if !slices.Contains(haproxyMethods, words[0]) {
			return fmt.Sprintf("%q is not an HTTP method", words[0])
		}
		path = words[1]
	default:
		return "write a path, or a method, a path and optionally HTTP/1.0 or HTTP/1.1"
	}
	if len(path) > haproxyLine || !haproxyCheckPath.MatchString(path) {
		return fmt.Sprintf("%q is not a path that starts with /", path)
	}
	if len(words) == 3 && words[2] != "HTTP/1.0" && words[2] != "HTTP/1.1" {
		return fmt.Sprintf("%q is not HTTP/1.0 or HTTP/1.1", words[2])
	}
	return ""
}

func checkHAProxyMethods(value string) string {
	if value == "*" {
		return ""
	}
	for _, method := range strings.Split(strings.Join(strings.Fields(value), ""), ",") {
		if !slices.Contains(haproxyMethods, strings.ToUpper(method)) {
			return fmt.Sprintf("%q is not an HTTP method", method)
		}
	}
	return ""
}

func checkHAProxyHeaderNames(value string) string {
	if len(value) > haproxyLine {
		return "it is longer than 1 KiB"
	}
	for _, name := range strings.Split(strings.Join(strings.Fields(value), ""), ",") {
		if name != "*" && !haproxyHeaderName.MatchString(name) {
			return fmt.Sprintf("%q is not a header name", name)
		}
	}
	return ""
}

// What a regular expression may contain so that it means the same to Go, which
// checks it, and to PCRE, which HAProxy uses: printable ASCII without spaces,
// quotes or #, escapes of punctuation and of \d \w \s \b, plain groups, and
// braces and dollar signs only where they are operators.
var haproxyRegex = regexp.MustCompile(`^(` +
	`[0-9A-Za-z!%&,/:;<=>@_~.^*+?|)-]` + // Literals and operators; syntax.Parse checks their use.
	`|\((\?:|\?i:|\?i\))?` +
	`|\\[dwsbDWSB./?+*()\[\]{}|^:@_-]` +
	`|\{[0-9]{1,4}(,[0-9]{0,4})?\}` +
	`|\$` +
	`|\[\^?(\\[dwsDWS./?+*()\[\]{}|^:@_-]|[0-9A-Za-z!%&,/:;<=>@_~.*+?|(){}$-])+\]` +
	`)+$`)

// What the parts above still allow but the two read differently: a $ inside a
// branch, a group other than those above, a range that starts with a class, a
// class that looks like the POSIX [:name:], and a repeated ^, $, \b, \B or (?i).
var haproxyRegexUnclear = regexp.MustCompile(`\$[^|)]|\(\?([^:i]|i[^:)])|\\[dwsDWS]-[^\]]|\[[:.=][^\]]*[:.=]\]|(\^|\\[bB]|\(\?i\))[*+?{]`)

func checkHAProxyOrigin(value string) string {
	switch {
	case value == "*":
		return ""
	case len(value) > haproxyLine:
		return "it is longer than 1 KiB"
	case value[0] == '-':
		return "it cannot start with -"
	case strings.Count(value, "(") > 50:
		return "it has more than 50 groups" // PCRE stops at 250 nested ones.
	case slices.Contains([]string{"if", "unless", "or", "||"}, value):
		return fmt.Sprintf("%q is a word of HAProxy's own conditions", value)
	}
	if _, err := syntax.Parse(value, syntax.Perl); err != nil {
		return err.Error()
	}
	if !haproxyRegex.MatchString(value) || haproxyRegexUnclear.MatchString(value) {
		return fmt.Sprintf(`%q is not * or a simple regular expression, such as ^https://[a-z0-9-]+\.example\.com$`, value)
	}
	return ""
}

// The controller's own list of words that reach outside the request. It looks
// for them in the whole value, also in plain text.
var haproxyRestricted = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.])(?:(?:env|map(?:_[a-z]+)*|set-var|unset-var)\(|dump_all_vars)`)

// haproxyDropped names what makes the controller drop the whole annotation, and
// with it every other line, without an error that reaches the user.
func haproxyDropped(text string) string {
	if strings.Contains(text, "#") {
		return fmt.Sprintf("%q contains #, which is not allowed", text)
	}
	if word := haproxyRestricted.FindString(text); word != "" {
		return fmt.Sprintf("%q contains %q, which is not allowed, not even in plain text", text, word)
	}
	return ""
}

func checkHAProxyLines(value string, check func(line string) string) string {
	for _, line := range strings.Split(value, "\n") {
		if line == "" {
			continue // The controller skips it.
		}
		if len(line) > haproxyLine {
			return fmt.Sprintf("the line %q... is longer than 1 KiB", line[:32])
		}
		if strings.ContainsFunc(line, unicode.IsControl) {
			return fmt.Sprintf("the line %q contains a control character", line)
		}
		if reason := check(line); reason != "" {
			return reason
		}
		if reason := haproxyDropped(line); reason != "" {
			return reason
		}
	}
	return ""
}

func checkHAProxyCapture(value string) string {
	return checkHAProxyLines(value, func(line string) string { return haproxyExpression(line, false) })
}

func checkHAProxyRequestHeaders(value string) string {
	return checkHAProxyLines(value, func(line string) string { return haproxyHeader(line, false) })
}

func checkHAProxyResponseHeaders(value string) string {
	return checkHAProxyLines(value, func(line string) string { return haproxyHeader(line, true) })
}

// Request headers Hakopod Edge reads. The controller sets headers before the
// Edge rules run, so changing one of these would avoid them, as set-host does.
var haproxyEdgeHeaders = []string{"host", "cf-connecting-ip", "x-real-ip", "cf-ipcountry", "cloudfront-viewer-country"}

func haproxyHeader(line string, response bool) string {
	name, text, _ := strings.Cut(line, " ")
	if !haproxyHeaderName.MatchString(name) {
		return fmt.Sprintf("%q is not a header name; write each line as a name, a space and the text", name)
	}
	if !response && slices.Contains(haproxyEdgeHeaders, strings.ToLower(name)) {
		return fmt.Sprintf("the header %q is read by Hakopod Edge and cannot be set", name)
	}
	// The controller quotes the text unless it already is.
	if inner, ok := strings.CutPrefix(text, `"`); ok && strings.HasSuffix(inner, `"`) {
		text = strings.TrimSuffix(inner, `"`)
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Sprintf("the header %q has no text", name)
	}
	if i := strings.IndexAny(text, `"\$`); i >= 0 {
		return fmt.Sprintf("the text of %q contains %s, which is not allowed", name, text[i:i+1])
	}
	_, reason := haproxyFormat(text, response)
	return reason
}

var haproxyRedirectText = regexp.MustCompile(`^[0-9A-Za-z._~:/?@!&*+,;=\[\]-]*$`)

func checkHAProxyRedirect(value string) string {
	if len(value) > haproxyLine {
		return "it is longer than 1 KiB"
	}
	target := strings.TrimPrefix(value, "https://")
	if target == value {
		target = strings.TrimPrefix(value, "http://")
	}
	if target == "" || strings.ContainsAny(target[:1], "/?:,;=&-") {
		return fmt.Sprintf("%q does not name a host", value)
	}
	plain, reason := haproxyFormat(target, false)
	if reason != "" {
		return reason
	}
	// The controller does not quote a redirect, so a # would end the line before
	// its condition and redirect the visitors of every application.
	if !haproxyRedirectText.MatchString(plain) {
		return fmt.Sprintf("%q contains a character that is not allowed in a redirect", plain)
	}
	return haproxyDropped(value)
}

var haproxyInterpolation = regexp.MustCompile(`%\[[^\]]*\]`)

// haproxyFormat checks text in HAProxy's log format, where % starts an alias, a
// flag or an expression. Only %% and %[expression] are allowed. It returns all
// the other text, for callers that allow only some characters there. A second
// way to take the expressions out could read %%[...] differently.
func haproxyFormat(text string, response bool) (plain, reason string) {
	for {
		i := strings.IndexByte(text, '%')
		if i < 0 {
			return plain + text, ""
		}
		plain, text = plain+text[:i], text[i:]
		if strings.HasPrefix(text, "%%") {
			text = text[2:]
			continue
		}
		at := haproxyInterpolation.FindStringIndex(text)
		if at == nil || at[0] != 0 {
			return "", fmt.Sprintf("%q is not an expression in the form %%[...]; write %%%% for a percent sign", text[:min(len(text), 16)])
		}
		if reason := haproxyExpression(text[2:at[1]-1], response); reason != "" {
			return "", reason
		}
		text = text[at[1]:]
	}
}

// haproxyFunction is a fetch or a converter. args matches what follows the name.
type haproxyFunction struct {
	args *regexp.Regexp
	// only names the side of the exchange a fetch needs; HAProxy refuses it on
	// the other one.
	only string
	// after names the fetches whose type a converter needs directly before it.
	after []string
}

var (
	haproxyNoArgs    = regexp.MustCompile(`^$`)
	haproxyHeaderArg = regexp.MustCompile(`^\([0-9A-Za-z_-]{1,64}(,(-10|-?[1-9]|[1-9][0-9]))?\)$`)
	haproxyNameArg   = regexp.MustCompile(`^\([0-9A-Za-z_.-]{1,64}\)$`)
	haproxyDNArg     = regexp.MustCompile(`^(\([A-Za-z]{1,32}(,-?[1-9])?\))?$`)
	haproxyFieldArgs = regexp.MustCompile(`^\(-?[1-9][0-9]?,[:;./_=@&?|+~*!-]{1,16}(,[0-9]{1,2})?\)$`)
)

// haproxyFetches and haproxyConverters only read the request, the response or
// the connection at hand. Anything that sets or reads variables, or reads the
// environment, files, maps or other proxies, must never be added.
var haproxyFetches = map[string]haproxyFunction{
	"capture.req.method": {args: haproxyNoArgs},
	"capture.req.uri":    {args: haproxyNoArgs},
	"capture.req.ver":    {args: haproxyNoArgs},
	"cookie":             {args: haproxyNameArg},
	"date":               {args: haproxyNoArgs},
	"dst":                {args: haproxyNoArgs},
	"dst_port":           {args: haproxyNoArgs},
	"hdr":                {args: haproxyHeaderArg},
	"method":             {args: haproxyNoArgs},
	"src":                {args: haproxyNoArgs},
	"src_port":           {args: haproxyNoArgs},
	"ssl_c_i_dn":         {args: haproxyDNArg},
	"ssl_c_s_dn":         {args: haproxyDNArg},
	"ssl_c_used":         {args: haproxyNoArgs},
	"ssl_c_verify":       {args: haproxyNoArgs},
	"ssl_fc":             {args: haproxyNoArgs},
	"ssl_fc_cipher":      {args: haproxyNoArgs},
	"ssl_fc_protocol":    {args: haproxyNoArgs},
	"ssl_fc_sni":         {args: haproxyNoArgs},
	"unique-id":          {args: haproxyNoArgs},
	"uuid":               {args: regexp.MustCompile(`^(\([47]?\))?$`)},

	"base":      {args: haproxyNoArgs, only: "request"},
	"cook":      {args: haproxyNameArg, only: "request"},
	"path":      {args: haproxyNoArgs, only: "request"},
	"pathq":     {args: haproxyNoArgs, only: "request"},
	"query":     {args: haproxyNoArgs, only: "request"},
	"req.cook":  {args: haproxyNameArg, only: "request"},
	"req.fhdr":  {args: haproxyHeaderArg, only: "request"},
	"req.hdr":   {args: haproxyHeaderArg, only: "request"},
	"req.ver":   {args: haproxyNoArgs, only: "request"},
	"url":       {args: haproxyNoArgs, only: "request"},
	"url_param": {args: haproxyNameArg, only: "request"},
	"urlp":      {args: haproxyNameArg, only: "request"},

	"res.cook": {args: haproxyNameArg, only: "response"},
	"res.fhdr": {args: haproxyHeaderArg, only: "response"},
	"res.hdr":  {args: haproxyHeaderArg, only: "response"},
	"status":   {args: haproxyNoArgs, only: "response"},
}

var haproxyConverters = map[string]haproxyFunction{
	"base64":    {args: haproxyNoArgs},
	"bytes":     {args: regexp.MustCompile(`^\([0-9]{1,4}(,[0-9]{1,4})?\)$`)},
	"field":     {args: haproxyFieldArgs},
	"hex":       {args: haproxyNoArgs},
	"http_date": {args: regexp.MustCompile(`^(\(-?[0-9]{1,8}\))?$`), after: []string{"date"}},
	"iif":       {args: regexp.MustCompile(`^\([0-9A-Za-z_.-]{1,64},[0-9A-Za-z_.-]{1,64}\)$`), after: []string{"ssl_fc", "ssl_c_used"}},
	"ipmask":    {args: regexp.MustCompile(`^\(([0-9]|[12][0-9]|3[0-2])(,([0-9]|[1-9][0-9]|1[01][0-9]|12[0-8]))?\)$`), after: []string{"src", "dst"}},
	"length":    {args: haproxyNoArgs},
	"lower":     {args: haproxyNoArgs},
	"upper":     {args: haproxyNoArgs},
	"url_enc":   {args: haproxyNoArgs},
	"word":      {args: haproxyFieldArgs},
}

var haproxyCall = regexp.MustCompile(`^([0-9A-Za-z_.-]+)(\([^()]*\))?(,|$)`)

// haproxyExpression checks a fetch followed by converters, such as
// req.hdr(X-Id),lower.
func haproxyExpression(text string, response bool) string {
	side := "request"
	if response {
		side = "response"
	}
	functions, kind, previous := haproxyFetches, "fetch", ""
	for {
		call := haproxyCall.FindStringSubmatch(text)
		if call == nil {
			return fmt.Sprintf("%q is not a valid part of an expression", text)
		}
		name, args := call[1], call[2]
		function, ok := functions[name]
		switch {
		case !ok:
			return fmt.Sprintf("the %s %q is not available to patches", kind, name)
		case !function.args.MatchString(args):
			return fmt.Sprintf("the %s %q does not take the arguments %q", kind, name, args)
		case function.only != "" && function.only != side:
			return fmt.Sprintf("the fetch %q is available only in a %s", name, function.only)
		case function.after != nil && !slices.Contains(function.after, previous):
			return fmt.Sprintf("the converter %q works only directly after %s", name, strings.Join(function.after, " or "))
		}
		if call[3] == "" {
			return ""
		}
		text, functions, kind, previous = text[len(call[0]):], haproxyConverters, "converter", name
	}
}
