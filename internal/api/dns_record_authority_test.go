package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/dnsprovider"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

// zoneFake behaves like a real zone: records of any type share a name, a CNAME
// or address record keeps others away, and a wildcard answers for free names.
type zoneFake struct {
	records []dnsprovider.Record
	writes  int
	// arrives appears right before the next record is created, like a record
	// somebody adds at the same moment.
	arrives []dnsprovider.Record
}

func (z *zoneFake) Zone(context.Context, string) (dnsprovider.Zone, error) {
	return dnsprovider.Zone{ID: "zone-1", Name: "example.test"}, nil
}
func (z *zoneFake) at(name, kind string) []dnsprovider.Record {
	found := []dnsprovider.Record{}
	for _, r := range z.records {
		if r.Name == name && (kind == "" || r.Type == kind) {
			found = append(found, r)
		}
	}
	return found
}
func (z *zoneFake) Records(_ context.Context, _ dnsprovider.Zone, name, kind string) ([]dnsprovider.Record, error) {
	return z.at(name, kind), nil
}
func (z *zoneFake) Existing(_ context.Context, zone dnsprovider.Zone, hostname string) ([]dnsprovider.Record, error) {
	found := z.at(hostname, "")
	for name := hostname; len(found) == 0 && strings.HasSuffix(name, "."+zone.Name); {
		_, name, _ = strings.Cut(name, ".")
		found = z.at("*."+name, "")
	}
	return found, nil
}
func (z *zoneFake) Create(_ context.Context, _ dnsprovider.Zone, r dnsprovider.Record) error {
	z.records, z.arrives = append(z.records, z.arrives...), nil
	for _, existing := range z.at(r.Name, "") {
		if existing.Type == r.Type || r.Type == "CNAME" || existing.Type == "CNAME" {
			return dnsprovider.ErrExists
		}
	}
	z.writes++
	z.records = append(z.records, r)
	return nil
}
func (z *zoneFake) Replace(_ context.Context, _ dnsprovider.Zone, existing, r dnsprovider.Record) error {
	for i := range z.records {
		if z.records[i] == existing {
			z.writes++
			z.records[i] = r
			return nil
		}
	}
	return fmt.Errorf("%w: gone", dnsprovider.ErrInput)
}

type dnsFixture struct {
	t                *testing.T
	db               *store.Store
	zone             *zoneFake
	admin, developer string
	principal        store.Principal
	mine, other      store.Application
	provider         dnsprovider.Provider
	server           *Server
}

func newDNSFixture(t *testing.T) *dnsFixture {
	t.Helper()
	db := sourceDatabase(t)
	ctx := context.Background()
	f := &dnsFixture{t: t, db: db, zone: &zoneFake{}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var err error
	f.admin, err = db.Bootstrap(ctx, "dns-authority")
	must(err)
	f.principal, err = db.Authenticate(ctx, f.admin)
	must(err)
	member := store.NewID()
	_, err = db.Pool.Exec(ctx, "INSERT INTO identities(id,name,email,email_verified) VALUES($1,'Developer','developer@example.test',true)", member)
	must(err)
	_, err = db.Pool.Exec(ctx, "INSERT INTO project_members(project,identity_id,role) VALUES('demo',$1,'developer')", member)
	must(err)
	session, err := db.NewSession(ctx, member, "browser", "", "", nil)
	must(err)
	f.developer = session.Token
	app := func(name string) store.Application {
		next, err := spec.Normalize(spec.Application{Name: name, Services: map[string]spec.Service{"web": {Image: "python:3.13-alpine", Public: true, Port: 8080}}})
		must(err)
		d, err := db.Accept(ctx, f.principal, "demo", "development", next, 0, "dns-authority-"+name)
		must(err)
		a, err := db.Application(ctx, d.ApplicationID)
		must(err)
		return a
	}
	f.mine, f.other = app("mine"), app("other")
	key := bytes.Repeat([]byte{7}, 32)
	provider := testDNSProvider()
	provider.ID = ""
	provider.EncryptedCredentials, err = dnsprovider.SealCredentials(key, provider, dnsprovider.Credentials{Token: "cf-token-SECRET-9f3"})
	must(err)
	f.provider, err = db.PutDNSProvider(ctx, f.principal, provider, 0)
	must(err)
	f.server = &Server{Store: db, Cluster: &cluster.Client{}, Auth: AuthConfig{EncryptionKey: base64.StdEncoding.EncodeToString(key)}}
	f.server.dnsClient = func(dnsprovider.Provider, dnsprovider.Credentials) (dnsprovider.Client, error) { return f.zone, nil }
	return f
}

func (f *dnsFixture) begin(a store.Application, host string) store.DomainVerification {
	f.t.Helper()
	d, err := f.db.BeginDomainVerification(context.Background(), f.principal, a, host, "web")
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f *dnsFixture) target(a store.Application) string {
	return f.server.Cluster.ServiceHostname(cluster.Target{ApplicationID: a.ID, Spec: a.Spec}, "web")
}

func (f *dnsFixture) write(token string, a store.Application, replace bool, host string) dnsRecordResult {
	f.t.Helper()
	r := httptest.NewRequest("POST", "/api/v1/applications/"+a.ID+"/domains/dns-records", bytes.NewReader(store.JSON(map[string]any{"provider_id": f.provider.ID, "hostnames": []string{host}, "replace_existing": replace})))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Idempotency-Key", "dns-authority-"+store.NewID())
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	var out struct{ Results []dnsRecordResult }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Results) != 1 {
		f.t.Fatalf("%s: %d %s", host, w.Code, w.Body.String())
	}
	return out.Results[0]
}

func (f *dnsFixture) refused(why string, result dnsRecordResult, before []dnsprovider.Record) {
	f.t.Helper()
	if result.Status != dnsRecordConflict {
		f.t.Fatalf("%s: got %q (%s)", why, result.Status, result.Message)
	}
	if fmt.Sprint(f.zone.records) != fmt.Sprint(before) {
		f.t.Fatalf("%s: the zone changed to %v", why, f.zone.records)
	}
}

func (f *dnsFixture) seed(records ...dnsprovider.Record) []dnsprovider.Record {
	f.zone.records = records
	return append([]dnsprovider.Record{}, records...)
}

// What the documents promise a deployer: records for names of the own
// application where nothing exists, and corrections to those same records.
func TestDeployerCreatesAndReplacesOwnDNSRecords(t *testing.T) {
	f := newDNSFixture(t)
	f.begin(f.mine, "new.example.test")
	if got := f.write(f.developer, f.mine, false, "new.example.test"); got.Status != dnsRecordCreated || len(f.zone.records) != 2 {
		t.Fatal("deployer could not create records where nothing exists", got, f.zone.records)
	}
	if got := f.write(f.developer, f.mine, false, "new.example.test"); got.Status != dnsRecordExists || f.zone.writes != 2 {
		t.Fatal("a retry was not idempotent", got)
	}
	// The application's target changed since: its own old record may follow.
	stale := "old-target.example.test"
	for i := range f.zone.records {
		if f.zone.records[i].Type == "CNAME" {
			f.zone.records[i].Value = stale
		}
	}
	if _, err := f.db.Pool.Exec(context.Background(), "UPDATE dns_record_writes SET value=$1 WHERE type='CNAME'", stale); err != nil {
		t.Fatal(err)
	}
	if got := f.write(f.developer, f.mine, false, "new.example.test"); got.Status != dnsRecordConflict || !got.CanReplace {
		t.Fatal("own stale record is not offered for replacement", got)
	}
	if got := f.write(f.developer, f.mine, true, "new.example.test"); got.Status != dnsRecordCreated {
		t.Fatal("deployer could not replace the application's own record", got)
	}
	if cname := f.zone.at("new.example.test", "CNAME"); len(cname) != 1 || cname[0].Value != f.target(f.mine) {
		t.Fatal("wrong routing record", cname)
	}
	// Somebody edited the record by hand, so it is no longer this application's.
	for i := range f.zone.records {
		if f.zone.records[i].Type == "CNAME" {
			f.zone.records[i].Value = "edited-by-hand.example.test"
		}
	}
	before := append([]dnsprovider.Record{}, f.zone.records...)
	got := f.write(f.developer, f.mine, true, "new.example.test")
	f.refused("a record edited by hand", got, before)
	if got.CanReplace {
		t.Fatal("replacement offered to somebody who may not replace")
	}
}

// A hostname that already answers must not be taken over, whatever its type,
// and must not gain the ownership record that would prove it.
func TestDeployerCannotChangeForeignDNSRecords(t *testing.T) {
	f := newDNSFixture(t)
	f.begin(f.mine, "www.example.test")
	ownership := func(value string) dnsprovider.Record {
		return dnsprovider.Record{Type: "TXT", Name: "_hakopod.www.example.test", Value: value, TTL: 60}
	}
	for name, records := range map[string][]dnsprovider.Record{
		"CNAME elsewhere": {{Type: "CNAME", Name: "www.example.test", Value: "company-site.example.net", TTL: 300}},
		"address record":  {{Type: "A", Name: "www.example.test", Value: "192.0.2.10", TTL: 300}},
		"mail record":     {{Type: "MX", Name: "www.example.test", Value: "mail.example.net", TTL: 300}},
		"wildcard":        {{Type: "A", Name: "*.example.test", Value: "192.0.2.10", TTL: 300}},
		"other ownership": {ownership("hakopod-verification=somebody-else")},
	} {
		for _, replace := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s replace %v", name, replace), func(t *testing.T) {
				scoped := *f
				scoped.t = t
				before := scoped.seed(records...)
				scoped.refused(name, scoped.write(f.developer, f.mine, replace, "www.example.test"), before)
			})
		}
	}
	// Proof by other means opens the name, but not the records of others.
	if _, err := f.db.Pool.Exec(context.Background(), "UPDATE domain_verifications SET verified_at=now()"); err != nil {
		t.Fatal(err)
	}
	before := f.seed(dnsprovider.Record{Type: "TXT", Name: "_hakopod.www.example.test", Value: f.begin(f.mine, "www.example.test").Token, TTL: 60}, dnsprovider.Record{Type: "CNAME", Name: "www.example.test", Value: "company-site.example.net", TTL: 300})
	f.refused("CNAME at a proven name", f.write(f.developer, f.mine, true, "www.example.test"), before)
}

func TestDeployerCannotWriteForAnotherApplicationsHostname(t *testing.T) {
	f := newDNSFixture(t)
	ctx := context.Background()
	f.begin(f.mine, "shop.example.test")
	f.begin(f.other, "shop.example.test")
	if _, err := f.db.Pool.Exec(ctx, "INSERT INTO application_domains(hostname,application_id) VALUES('shop.example.test',$1)", f.other.ID); err != nil {
		t.Fatal(err)
	}
	f.refused("a name another application routes", f.write(f.developer, f.mine, true, "shop.example.test"), nil)
	if _, err := f.db.Pool.Exec(ctx, "DELETE FROM application_domains"); err != nil {
		t.Fatal(err)
	}
	// While the other application only prepares the name, its records hold it.
	if got := f.write(f.developer, f.other, false, "shop.example.test"); got.Status != dnsRecordCreated {
		t.Fatal(got)
	}
	before := append([]dnsprovider.Record{}, f.zone.records...)
	f.refused("a name another application prepares", f.write(f.developer, f.mine, true, "shop.example.test"), before)
}

// Whoever manages the provider keeps the documented replacement, and a record
// of another type is reported as what it is instead of as already present.
func TestAdministratorReplacesForeignDNSRecords(t *testing.T) {
	f := newDNSFixture(t)
	d := f.begin(f.mine, "www.example.test")
	f.seed(dnsprovider.Record{Type: "TXT", Name: "_hakopod.www.example.test", Value: d.Token, TTL: 60}, dnsprovider.Record{Type: "CNAME", Name: "www.example.test", Value: "company-site.example.net", TTL: 300})
	if got := f.write(f.admin, f.mine, false, "www.example.test"); got.Status != dnsRecordConflict || !got.CanReplace {
		t.Fatal(got)
	}
	if got := f.write(f.admin, f.mine, true, "www.example.test"); got.Status != dnsRecordCreated {
		t.Fatal(got)
	}
	before := f.seed(dnsprovider.Record{Type: "TXT", Name: "_hakopod.www.example.test", Value: d.Token, TTL: 60}, dnsprovider.Record{Type: "A", Name: "www.example.test", Value: "192.0.2.10", TTL: 300})
	got := f.write(f.admin, f.mine, true, "www.example.test")
	f.refused("an address record in the way of the CNAME", got, before)
	if got.CanReplace {
		t.Fatal("offered to replace a record of another type")
	}
}

func TestManagesDNSProviderNeedsItsExactScope(t *testing.T) {
	owner := store.Principal{CredentialType: "cli", Email: "owner@example.test", Permissions: []string{"admin"}, IdentityPermissions: []string{"admin"}, Project: "demo", Environment: "development", ProjectRoles: []store.ProjectRole{{Project: "demo", Role: "admin"}}}
	if !owner.CanManageDNSProviders() {
		t.Fatal("fixture is not a delegated owner")
	}
	scoped := dnsprovider.Provider{Project: "demo", Environment: "development"}
	if !owner.ManagesDNSProvider(scoped) || owner.ManagesDNSProvider(dnsprovider.Provider{}) || owner.ManagesDNSProvider(dnsprovider.Provider{Project: "demo", Environment: "production"}) {
		t.Fatal("wrong provider scope")
	}
}

// A provider may return TXT values in quotes. They are still the same records.
func TestQuotedOwnershipRecordIsRecognized(t *testing.T) {
	f := newDNSFixture(t)
	f.begin(f.mine, "new.example.test")
	if got := f.write(f.developer, f.mine, false, "new.example.test"); got.Status != dnsRecordCreated {
		t.Fatal(got)
	}
	quote := func() {
		for i := range f.zone.records {
			if f.zone.records[i].Type == "TXT" {
				f.zone.records[i].Value = `"` + strings.Trim(f.zone.records[i].Value, `"`) + `"`
			}
		}
	}
	quote()
	if got := f.write(f.developer, f.mine, false, "new.example.test"); got.Status != dnsRecordExists {
		t.Fatal("a quoted value counts as somebody else's", got)
	}
	if _, err := f.db.Pool.Exec(context.Background(), "UPDATE domain_verifications SET token='hakopod-verification=next'"); err != nil {
		t.Fatal(err)
	}
	if got := f.write(f.developer, f.mine, false, "new.example.test"); got.Status != dnsRecordConflict || !got.CanReplace {
		t.Fatal("the application's own quoted record is not offered for replacement", got)
	}
	if got := f.write(f.developer, f.mine, true, "new.example.test"); got.Status != dnsRecordCreated || len(f.zone.records) != 2 {
		t.Fatal(got, f.zone.records)
	}
}

// Somebody else takes the name after it was found free. The ownership record
// would let this application verify the name, so it must not be left behind.
func TestNameTakenMeanwhileGetsNoOwnershipRecord(t *testing.T) {
	f := newDNSFixture(t)
	f.begin(f.mine, "www.example.test")
	for _, taken := range []dnsprovider.Record{
		{Type: "CNAME", Name: "www.example.test", Value: "company-site.example.net", TTL: 300},
		{Type: "A", Name: "www.example.test", Value: "192.0.2.10", TTL: 300},
	} {
		f.zone.records, f.zone.arrives = nil, []dnsprovider.Record{taken}
		f.refused("taken meanwhile", f.write(f.developer, f.mine, true, "www.example.test"), []dnsprovider.Record{taken})
	}
}
