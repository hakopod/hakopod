// Package requestlog decodes the platform's privacy-limited ingress access log.
package requestlog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Base is HAProxy's host + path fetch, without the query string. Never log %r,
// %HU, headers, cookies or bodies. Hex encoding keeps hostile paths out of log syntax.
const Format = "HAKOPOD_REQUEST_V1|%pid|%rt|%HM|%HV|%ST|%B|%TR|%Tw|%Tc|%Tr|%Ta|%tsc|%rc|%bc|%ft|%b|%s|%[var(txn.base),hex]|%[ssl_fc_protocol]|%[src,ipmask(24,48)]"
const Syslog = "address:stdout, format:raw, facility:daemon, level:info, length:8192"

const (
	maxMethod  = 24
	maxHost    = 255
	maxPath    = 2048
	fieldCount = 21
	pathField  = 18
	// HAProxy cuts a record at the syslog length, so a very long path costs it
	// part of the fields that follow. In such a record no other field comes near
	// longField: the client's request line is captured up to 1 KiB, and names in
	// the configuration are shorter.
	cutLength = 8000
	longField = 2048
)

// The client chooses the method, the host and the path. text makes them safe to
// store and to show: bytes that are not UTF-8 and control characters are percent
// encoded, and text that is too long is cut.
func text(s string, limit int) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() <= limit; {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 || unicode.IsControl(r) {
			for _, c := range []byte(s[i : i+size]) {
				fmt.Fprintf(&b, "%%%02X", c)
			}
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	out := b.String()
	if len(out) <= limit {
		return out
	}
	end := limit - len("…")
	for !utf8.RuneStart(out[end]) {
		end--
	}
	return out[:end] + "…"
}

type Entry struct {
	ID            string    `json:"id"`
	Timestamp     time.Time `json:"timestamp"`
	ApplicationID string    `json:"application_id"`
	Application   string    `json:"application"`
	Project       string    `json:"project"`
	Environment   string    `json:"environment"`
	Service       string    `json:"service"`
	Method        string    `json:"method"`
	Host          string    `json:"host"`
	Path          string    `json:"path"`
	Protocol      string    `json:"protocol"`
	Status        int       `json:"status"`
	Bytes         int64     `json:"bytes"`
	RequestMS     int64     `json:"request_ms"`
	QueueMS       int64     `json:"queue_ms"`
	ConnectMS     int64     `json:"connect_ms"`
	ResponseMS    int64     `json:"response_ms"`
	DurationMS    int64     `json:"duration_ms"`
	Termination   string    `json:"termination"`
	Retries       int64     `json:"retries"`
	Connections   int64     `json:"connections"`
	Frontend      string    `json:"frontend"`
	Backend       string    `json:"backend"`
	Server        string    `json:"server"`
	TLS           string    `json:"tls"`
	ClientNetwork string    `json:"client_network"`
	IngressPod    string    `json:"ingress_pod"`
}

// completeFields finds the path of a record that was possibly cut, by its
// length, and adds the fields that are missing behind it. A field at the very
// end can be cut itself, so only the TLS version before another field is used; a
// network that was cut is no address.
func completeFields(fields []string) []string {
	path := slices.IndexFunc(fields, func(field string) bool { return len(field) > longField })
	if path < pathField {
		return fields
	}
	switch len(fields) - path {
	case 1:
		fields[path] = fields[path][:len(fields[path])&^1]
		return append(fields, "-", "")
	case 2:
		return append(fields[:path+1], "-", "")
	}
	return fields
}

func Parse(line, source, pod string) (Entry, error) {
	e := Entry{IngressPod: pod}
	stamp, rest, ok := strings.Cut(line, " ")
	if !ok || len(line) > 16384 {
		return e, fmt.Errorf("invalid access record")
	}
	var err error
	e.Timestamp, err = time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return e, err
	}
	// stdout can have a syslog prefix, but only our exact marker is accepted.
	at := strings.Index(rest, "HAKOPOD_REQUEST_V1|")
	if at < 0 {
		return e, fmt.Errorf("not a request record")
	}
	fields := strings.Split(rest[at:], "|")
	if len(rest[at:]) >= cutLength {
		fields = completeFields(fields)
	}
	if len(fields) < fieldCount {
		return e, fmt.Errorf("incomplete access record")
	}
	// The method is the only field before the encoded path that a client can put
	// a separator in. HAProxy captures at most 1 KiB of the request line, so the
	// method cannot push the other fields out of the record.
	extra := len(fields) - fieldCount
	e.Method = text(strings.Join(fields[3:4+extra], "|"), maxMethod)
	fields = append(fields[:3:3], fields[3+extra:]...)
	for i, field := range fields {
		if i != 3 && (!utf8.ValidString(field) || strings.IndexFunc(field, unicode.IsControl) >= 0) {
			return e, fmt.Errorf("invalid field")
		}
	}
	e.Protocol, e.Termination = fields[4], fields[12]
	if len(e.Protocol) > 16 || len(e.Termination) > 16 {
		return e, fmt.Errorf("invalid protocol or termination")
	}
	numbers := []*int64{&e.Bytes, &e.RequestMS, &e.QueueMS, &e.ConnectMS, &e.ResponseMS, &e.DurationMS, &e.Retries, &e.Connections}
	for i, index := range []int{6, 7, 8, 9, 10, 11, 13, 14} {
		*numbers[i], err = strconv.ParseInt(strings.TrimPrefix(fields[index], "+"), 10, 64)
		if err != nil || *numbers[i] < -1 || *numbers[i] > 1<<50 {
			return e, fmt.Errorf("invalid measurement")
		}
	}
	e.Status, err = strconv.Atoi(fields[5])
	if err != nil || e.Status < 0 || e.Status > 599 {
		return e, fmt.Errorf("invalid status")
	}
	e.Frontend, e.Backend, e.Server = fields[15], fields[16], fields[17]
	for _, v := range []string{e.Frontend, e.Backend, e.Server} {
		if len(v) > 256 {
			return e, fmt.Errorf("invalid route")
		}
	}
	base, err := hex.DecodeString(fields[pathField])
	if fields[pathField] == "-" {
		base = []byte{}
		err = nil
	}
	if err != nil {
		return e, fmt.Errorf("invalid request path")
	}
	clean := strings.SplitN(strings.SplitN(string(base), "?", 2)[0], "#", 2)[0]
	host, path, found := strings.Cut(clean, "/")
	if found {
		e.Path = text("/"+path, maxPath)
	}
	if u, err := url.Parse("http://" + host); err == nil && u.User == nil {
		e.Host = text(u.Host, maxHost)
	}
	e.TLS = fields[19]
	if e.TLS == "-" {
		e.TLS = ""
	}
	if len(e.TLS) > 32 {
		return e, fmt.Errorf("invalid TLS version")
	}
	if ip := net.ParseIP(fields[20]); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			e.ClientNetwork = v4.Mask(net.CIDRMask(24, 32)).String() + "/24"
		} else {
			e.ClientNetwork = ip.Mask(net.CIDRMask(48, 128)).String() + "/48"
		}
	}
	sum := sha256.Sum256([]byte(source + "\n" + line))
	e.ID = hex.EncodeToString(sum[:])
	return e, nil
}
func (e Entry) JSON() []byte { b, _ := json.Marshal(e); return b }
