package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
	"github.com/jackc/pgx/v5"
)

type fakeResolver struct {
	cnames map[string]string
	hosts  map[string][]string
	txt    map[string][]string
}

func (f fakeResolver) LookupCNAME(_ context.Context, host string) (string, error) {
	if cname, ok := f.cnames[host]; ok {
		return cname, nil
	}
	if _, ok := f.hosts[host]; ok {
		return host + ".", nil // As net.Resolver answers for a name without a CNAME.
	}
	return "", errors.New("no such host")
}

func (f fakeResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	if addresses, ok := f.hosts[host]; ok {
		return addresses, nil
	}
	return nil, errors.New("no such host")
}

func (f fakeResolver) LookupTXT(_ context.Context, name string) ([]string, error) {
	if records, ok := f.txt[name]; ok {
		return records, nil
	}
	return nil, errors.New("no such host")
}

func TestVerifyHostnameDNS(t *testing.T) {
	const target = "web-0123456789ab.apps.example.test"
	const token = "4f9c2a7e0b13d58c6a1e9f20b7d4c3e18a5f6b2c9d0e7f1a3b4c5d6e7f8a9b0c"
	r := fakeResolver{
		cnames: map[string]string{
			"direct.customer.com": target + ".",
			// A chain whose end is the target, which is itself an A record.
			"chained.customer.com": target + ".",
			"wrong.customer.com":   "elsewhere.example.",
			// Ends past the target at its load balancer: only addresses match.
			"past.customer.com": "lb.cloud.example.",
		},
		hosts: map[string][]string{
			target:                      {"192.0.2.10", "192.0.2.11"},
			"direct.customer.com":       {"192.0.2.10", "192.0.2.11"},
			"chained.customer.com":      {"192.0.2.10", "192.0.2.11"},
			"past.customer.com":         {"192.0.2.11"},
			"apex.customer.com":         {"192.0.2.10"},
			"apex-no-txt.customer.com":  {"192.0.2.10"},
			"apex-bad-txt.customer.com": {"192.0.2.10"},
			"wrong.customer.com":        {"198.51.100.7"},
			"other-ip.customer.com":     {"198.51.100.8"},
		},
		txt: map[string][]string{
			"_hakopod-challenge.apex.customer.com":         {"unrelated", token},
			"_hakopod-challenge.past.customer.com":         {token},
			"_hakopod-challenge.apex-bad-txt.customer.com": {"another-tenant-token"},
			"_hakopod-challenge.wrong.customer.com":        {token},
		},
	}
	for host, want := range map[string]struct {
		ok     bool
		reason string
	}{
		"direct.customer.com":       {true, ""},
		"chained.customer.com":      {true, ""},
		"apex.customer.com":         {true, ""},
		"past.customer.com":         {true, ""},
		"apex-no-txt.customer.com":  {false, "was not found"},
		"apex-bad-txt.customer.com": {false, "does not hold this hostname's verification value"},
		"wrong.customer.com":        {false, "does not point at"},
		"other-ip.customer.com":     {false, "does not point at"},
		"missing.customer.com":      {false, "does not resolve yet"},
	} {
		ok, reason := verifyHostnameDNS(context.Background(), r, host, target, target, token, false)
		if ok != want.ok || !strings.Contains(reason, want.reason) {
			t.Errorf("%s: matched=%v reason=%q, want %v and %q", host, ok, reason, want.ok, want.reason)
		}
		if !ok && !strings.Contains(reason, target) {
			t.Errorf("%s: the reason must name the CNAME target: %q", host, reason)
		}
	}
	if ok, reason := verifyHostnameDNS(context.Background(), r, "apex-no-txt.customer.com", target, target, token, false); ok || !strings.Contains(reason, "_hakopod-challenge.apex-no-txt.customer.com") {
		t.Fatal("the reason must name the missing TXT record", reason)
	}
	// With a custom target that CNAMEs to the generated hostname, the chain the
	// resolver reports ends at the generated hostname; both belong to the service.
	if ok, reason := verifyHostnameDNS(context.Background(), r, "direct.customer.com", "stores.acme-cdn.example", target, token, false); !ok {
		t.Fatal("a chain through a custom target must verify", reason)
	}
	// A row without a token (created before tokens existed) verifies only by CNAME.
	if ok, _ := verifyHostnameDNS(context.Background(), fakeResolver{hosts: r.hosts, txt: map[string][]string{"_hakopod-challenge.apex.customer.com": {""}}}, "apex.customer.com", target, target, "", false); ok {
		t.Fatal("an empty token must never match")
	}
	if ok, reason := verifyHostnameDNS(context.Background(), fakeResolver{hosts: map[string][]string{"a.customer.com": {"192.0.2.10"}}}, "a.customer.com", target, target, token, false); ok || !strings.Contains(reason, "target") {
		t.Fatal("an unresolvable target must not verify anything", reason)
	}
}

// The deployer writes the custom target, so it proves nothing by itself.
func TestVerifyHostnameDNSCustomTarget(t *testing.T) {
	const generated = "web-0123456789ab.apps.example.test"
	const foreign = "web-ba9876543210.apps.example.test"
	const token = "4f9c2a7e0b13d58c6a1e9f20b7d4c3e18a5f6b2c9d0e7f1a3b4c5d6e7f8a9b0c"
	shared := []string{"192.0.2.10"}
	r := fakeResolver{
		cnames: map[string]string{
			"www.other.example":       foreign + ".",
			"shop.customer.com":       "stores.acme.example.",
			"signed.customer.com":     "stores.acme.example.",
			"via-alias.customer.com":  generated + ".",
			"alias.acme.example":      generated + ".",
			"elsewhere.customer.com":  "cdn.elsewhere.example.",
			"mixed-case.customer.com": "Stores.ACME.example.",
		},
		hosts: map[string][]string{
			generated: shared, foreign: shared, "stores.acme.example": shared, "address.example": shared,
			"alias.acme.example": shared, "www.other.example": shared, "shop.customer.com": shared, "signed.customer.com": shared,
			"via-alias.customer.com": shared, "mixed-case.customer.com": shared, "elsewhere.customer.com": {"198.51.100.7"},
		},
		txt: map[string][]string{"_hakopod-challenge.signed.customer.com": {token}},
	}
	for name, c := range map[string]struct {
		host, target string
		owned, want  bool
	}{
		"the target is the hostname itself":           {"address.example", "address.example", false, false},
		"even when the target is owned":               {"address.example", "address.example", true, false},
		"the target is another service's hostname":    {"www.other.example", foreign, false, false},
		"the target is not proven":                    {"shop.customer.com", "stores.acme.example", false, false},
		"the target is not proven but the token is":   {"signed.customer.com", "stores.acme.example", false, true},
		"the target is a verified domain":             {"shop.customer.com", "stores.acme.example", true, true},
		"the case of a DNS answer does not matter":    {"mixed-case.customer.com", "stores.acme.example", true, true},
		"the target leads to the generated hostname":  {"via-alias.customer.com", "alias.acme.example", false, true},
		"an owned target does not cover another name": {"elsewhere.customer.com", "stores.acme.example", true, false},
	} {
		ok, reason := verifyHostnameDNS(context.Background(), r, c.host, c.target, generated, token, c.owned)
		if ok != c.want {
			t.Errorf("%s: matched=%v %q", name, ok, reason)
		}
	}
	// What to add is spelled out, and first, because long reasons are cut.
	record := "Add the TXT record _hakopod-challenge.shop.customer.com with the value " + token + "."
	_, reason := verifyHostnameDNS(context.Background(), r, "shop.customer.com", "stores.acme.example", generated, token, false)
	if !strings.HasPrefix(reason, record) || !strings.Contains(reason, "not a verified domain") || !strings.Contains(reason, "pointing at "+generated) {
		t.Error(reason)
	}
	_, reason = verifyHostnameDNS(context.Background(), r, "new.customer.com", "stores.acme.example", generated, token, false)
	if !strings.Contains(reason, "CNAME record pointing at stores.acme.example") || !strings.Contains(reason, "_hakopod-challenge.new.customer.com") {
		t.Error("both records must be named before either exists:", reason)
	}
	for _, target := range []string{generated, "alias.acme.example"} {
		if _, reason = verifyHostnameDNS(context.Background(), r, "new.customer.com", target, generated, token, false); strings.Contains(reason, "TXT") {
			t.Error("no TXT record is needed for a CNAME to", target, reason)
		}
	}
	if _, reason = verifyHostnameDNS(context.Background(), r, "shop.customer.com", "stores.acme.example", generated, "", false); !strings.Contains(reason, "add it again") {
		t.Error("a hostname without a token must say how to get one:", reason)
	}
}

// chainResolver answers like net.Resolver: with the first name of a CNAME chain
// or with its end. The bits of answers decide which, one per lookup.
type chainResolver struct {
	fakeResolver
	answers *uint
}

func (c chainResolver) LookupCNAME(ctx context.Context, host string) (string, error) {
	first, ok := c.cnames[host]
	if !ok {
		return c.fakeResolver.LookupCNAME(ctx, host)
	}
	useEnd := *c.answers&1 == 1
	*c.answers >>= 1
	end := first
	for range 20 {
		next, ok := c.cnames[strings.TrimSuffix(end, ".")]
		if !ok {
			if useEnd {
				return end, nil
			}
			return first, nil
		}
		end = next
	}
	return "", errors.New("too many CNAMEs") // A loop has no address.
}

func TestVerifyHostnameDNSWithEitherAnswer(t *testing.T) {
	const generated = "web-0123456789ab.apps.example.test"
	const foreign = "web-ba9876543210.apps.example.test"
	const target = "stores.acme.example"
	const token = "4f9c2a7e0b13d58c6a1e9f20b7d4c3e18a5f6b2c9d0e7f1a3b4c5d6e7f8a9b0c"
	type records = map[string]string
	for name, c := range map[string]struct {
		cnames      records
		owned       bool
		always, any bool // Accepted whatever the answers are, or for some.
	}{
		"straight to the generated hostname":           {records{"host": generated}, false, true, true},
		"through a target that leads there":            {records{"host": target, target: generated}, false, true, true},
		"through more names":                           {records{"host": "a.example", "a.example": target, target: "b.example", "b.example": generated}, false, true, true},
		"to a verified target":                         {records{"host": "a.example", "a.example": target}, true, true, true},
		"to a target nobody verified":                  {records{"host": target}, false, false, false},
		"to another service":                           {records{"host": foreign}, true, false, false},
		"through an unverified target to another one":  {records{"host": target, target: foreign}, false, false, false},
		"the target leads there but the host does not": {records{"host": "a.example", target: generated}, true, false, false},
		"no CNAME": {records{target: generated}, true, false, false},
		"a loop":   {records{"host": "a.example", "a.example": "host"}, true, false, false},
		"past the generated hostname to a load balancer": {records{"host": generated, generated: "lb.example"}, false, false, true},
		"past a verified target to a load balancer":      {records{"host": target, target: "lb.example"}, true, false, true},
	} {
		r := chainResolver{fakeResolver: fakeResolver{cnames: map[string]string{}, hosts: map[string][]string{}}}
		for from, to := range c.cnames {
			r.cnames[from] = to + "."
		}
		for _, host := range []string{"host", "a.example", "b.example", "lb.example", target, generated, foreign} {
			r.hosts[host] = []string{"192.0.2.10"}
		}
		accepted := 0
		for answers := range uint(256) {
			left := answers
			r.answers = &left
			if ok, _ := verifyHostnameDNS(context.Background(), r, "host", target, generated, token, c.owned); ok {
				accepted++
			}
		}
		if (accepted == 256) != c.always || (accepted > 0) != c.any {
			t.Errorf("%s: accepted for %d of 256 combinations of answers", name, accepted)
		}
	}
}

type hostnameRuntime struct {
	*cluster.Client
	routed []string
	err    error
}

func (h *hostnameRuntime) ServiceHostname(cluster.Target, string) string {
	return "web-0123456789ab.apps.example.test"
}
func (h *hostnameRuntime) ReconcileCustomHostnames(_ context.Context, _ cluster.Target, _ string, hosts []string) error {
	h.routed = hosts
	return h.err
}
func (h *hostnameRuntime) CustomHostnameCertificates(context.Context, cluster.Target, string) (map[string]cluster.CustomHostnameCertificate, bool, error) {
	return nil, false, nil
}

func TestCustomTargetMustBeVerifiedWhenItIsUsed(t *testing.T) {
	db, p := workerDatabase(t)
	ctx := context.Background()
	const target = "stores.acme.example"
	shared := []string{"192.0.2.10"}
	previous := hostnameDNS
	t.Cleanup(func() { hostnameDNS = previous })
	names := []string{"a.customer.com", "b.customer.com", "c.customer.com", "d.customer.com"}
	resolver := fakeResolver{cnames: map[string]string{}, hosts: map[string][]string{target: shared, "web-0123456789ab.apps.example.test": shared}}
	for _, name := range names {
		resolver.cnames[name], resolver.hosts[name] = target+".", shared
	}
	hostnameDNS = resolver

	app := spec.Application{Name: "storefront", Services: map[string]spec.Service{"web": {Image: "python@sha256:" + strings.Repeat("a", 64), Port: 8080, Public: true, CustomHostnames: &spec.CustomHostnames{Enabled: true, Target: target}}}}
	revision := 0
	accept := func(domains map[string]string) store.Application {
		t.Helper()
		app.Domains = domains
		normalized, err := spec.Normalize(app)
		if err != nil {
			t.Fatal(err)
		}
		d, err := db.Accept(ctx, p, "demo", "development", normalized, int64(revision), fmt.Sprintf("target-%d", revision))
		if err != nil {
			t.Fatal(err)
		}
		revision++
		a, err := db.Application(ctx, d.ApplicationID)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	runtime := &hostnameRuntime{}
	w := Worker{Store: db, Cluster: &fixtureRuntime{}}
	check := func(a store.Application, name string) store.CustomHostname {
		t.Helper()
		if _, _, err := db.CreateCustomHostname(ctx, p, a, "web", name); err != nil {
			t.Fatal(err)
		}
		h, err := db.CustomHostname(ctx, a.ID, "web", name)
		if err != nil {
			t.Fatal(err)
		}
		w.customHostnameService(ctx, runtime, a.ID, "web", []store.CustomHostname{h})
		if h, err = db.CustomHostname(ctx, a.ID, "web", name); err != nil {
			t.Fatal(err)
		}
		return h
	}

	a := accept(nil)
	if h := check(a, names[0]); h.Status != store.HostnamePendingDNS || !strings.Contains(h.StatusReason, h.Verification.Value) {
		t.Fatal("a target nobody verified was accepted", h.Status, h.StatusReason)
	}
	a = accept(map[string]string{target: "web"})
	if h := check(a, names[1]); h.Status != store.HostnamePendingDNS {
		t.Fatal("a pending domain was accepted as a target", h.Status)
	}
	if _, err := db.Pool.Exec(ctx, "INSERT INTO application_domains(hostname,application_id) VALUES($1,$2)", target, a.ID); err != nil {
		t.Fatal(err)
	}
	if h := check(a, names[2]); h.Status != store.HostnameActive || !slices.Contains(runtime.routed, names[2]) {
		t.Fatal("a verified domain was not accepted as a target", h.Status, h.StatusReason)
	}
	// Removing the domain keeps its reservation, but ends its use as proof.
	a = accept(nil)
	if h := check(a, names[3]); h.Status != store.HostnamePendingDNS {
		t.Fatal("a removed domain was accepted as a target", h.Status)
	}
	if h, err := db.CustomHostname(ctx, a.ID, "web", names[2]); err != nil || h.Status != store.HostnameActive {
		t.Fatal("a hostname that was verified before must stay", h.Status, err)
	}
	// Adding a failed hostname again checks it by the same rules.
	if _, err := db.Pool.Exec(ctx, "UPDATE custom_hostnames SET status='failed' WHERE hostname=$1", names[2]); err != nil {
		t.Fatal(err)
	}
	if h := check(a, names[2]); h.Status != store.HostnamePendingDNS || h.VerifiedAt != nil {
		t.Fatal("a retry reused an old verification", h.Status)
	}
}

// A patch that is refused after an upgrade holds back new hostnames, but a
// removed one must not stay in the list or routed.
func TestRefusedPatchStillRemovesHostnames(t *testing.T) {
	db, p := workerDatabase(t)
	ctx := context.Background()
	app, err := spec.Normalize(spec.Application{Name: "storefront", Services: map[string]spec.Service{"web": {Image: "python@sha256:" + strings.Repeat("a", 64), Port: 8080, Public: true, CustomHostnames: &spec.CustomHostnames{Enabled: true}}}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Accept(ctx, p, "demo", "development", app, 0, "refused-patch")
	if err != nil {
		t.Fatal(err)
	}
	a, err := db.Application(ctx, d.ApplicationID)
	if err != nil {
		t.Fatal(err)
	}
	items := []store.CustomHostname{}
	for name, status := range map[string]string{"gone.customer.com": store.HostnameDeleting, "new.customer.com": store.HostnameIssuing} {
		if _, _, err := db.CreateCustomHostname(ctx, p, a, "web", name); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, "UPDATE custom_hostnames SET status=$2 WHERE hostname=$1", name, status); err != nil {
			t.Fatal(err)
		}
		h, err := db.CustomHostname(ctx, a.ID, "web", name)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, h)
	}
	runtime := &hostnameRuntime{err: errors.New("the cluster is unavailable")}
	w := Worker{Store: db, Cluster: &fixtureRuntime{}}
	w.customHostnameService(ctx, runtime, a.ID, "web", items)
	if _, err := db.CustomHostname(ctx, a.ID, "web", "gone.customer.com"); err != nil {
		t.Fatal("a hostname was forgotten while it may still be routed", err)
	}
	runtime.err = fmt.Errorf("reconcile: %w", &cluster.KubernetesPatchError{Service: "web", Object: "ingress", Reason: "refused"})
	w.customHostnameService(ctx, runtime, a.ID, "web", items)
	if h, err := db.CustomHostname(ctx, a.ID, "web", "gone.customer.com"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("a removed hostname stayed", h.Status, err)
	}
	if h, err := db.CustomHostname(ctx, a.ID, "web", "new.customer.com"); err != nil || h.Status != store.HostnameIssuing {
		t.Fatal("a hostname that is not routed must keep waiting", h.Status, err)
	}
}
