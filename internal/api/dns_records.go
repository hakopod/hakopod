package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/dnsprovider"
	"github.com/hakopod/hakopod/internal/store"
)

const (
	// Twenty hostnames is the bulk this endpoint accepts, matching the other
	// bounded multi-item requests.
	maxDNSRecordHostnames = 20
	// One hostname costs a zone lookup plus a read and a write per record. Six
	// seconds is comfortable for that and short enough that one unresponsive
	// hostname cannot eat the whole request.
	dnsRecordHostnameBudget = 6 * time.Second
	// The whole request is bounded too, because twenty hostnames run one after
	// another: the provider client holds a single connection, so running them in
	// parallel would queue on the same socket and buy nothing. Hostnames left
	// when the budget is gone are reported as skipped, which is safe because a
	// retry sees the records that landed as existing.
	dnsRecordsBudget = 60 * time.Second
	// A short TTL on the ownership record keeps a corrected value from waiting
	// out a long cache.
	dnsRecordTTL = 60
)

const (
	dnsRecordCreated  = "created"
	dnsRecordExists   = "exists"
	dnsRecordConflict = "conflict"
	dnsRecordFailed   = "failed"
	dnsRecordSkipped  = "skipped"
)

// A hostname carries two records but one status, so the worst outcome wins.
var dnsRecordRank = map[string]int{dnsRecordSkipped: 0, dnsRecordExists: 1, dnsRecordCreated: 2, dnsRecordConflict: 3, dnsRecordFailed: 4}

// Every message a caller can see is one of these constants. Nothing formats a
// provider's response into a result, so there is no provider text to cap.
var dnsRecordMessages = map[string]string{
	dnsRecordCreated:  "The records were created at the provider. DNS still has to propagate, and this domain stays awaiting verification until the verify step confirms it.",
	dnsRecordExists:   "The records were already present at the provider, unchanged.",
	dnsRecordConflict: "A different record already occupies this name. Check it, then retry with replace_existing to overwrite it.",
}

const (
	dnsConflictForeign  = "A record that this application did not create already occupies this name. Ask an administrator to replace it, or change it at your DNS provider."
	dnsConflictType     = "A record of another type, such as an address record, already uses this name. Remove it at your DNS provider first."
	dnsHostnameInUse    = "This hostname already has DNS records that this application did not create, or a wildcard record answers for it. Ask an administrator to create the records, or enter them at your DNS provider."
	dnsHostnameReserved = "Another application uses this hostname."
)

// dnsAuthority is what this request may do at the provider. Managing the
// provider allows replacing any record in its zones. Without that permission a
// deployer may only create records where nothing exists and replace records
// this application wrote itself.
type dnsAuthority struct {
	manage   bool
	reserved map[string]bool   // hostnames another application uses
	proven   map[string]bool   // hostnames this application holds or has just verified
	written  map[string]string // values this application wrote, by dnsRecordKey
	record   func(context.Context, dnsprovider.Record) error
}

func dnsRecordKey(kind, name string) string { return kind + " " + name }

func (a dnsAuthority) mayReplace(existing dnsprovider.Record) bool {
	value, ours := a.written[dnsRecordKey(existing.Type, existing.Name)]
	return a.manage || (ours && sameDNSValue(existing.Type, existing.Value, value))
}

// sameDNSValue compares what a provider returned with a value Hakopod wrote or
// wants. A provider may return a TXT value in the quotes of a zone file.
func sameDNSValue(kind, returned, value string) bool {
	if kind == "TXT" && len(returned) >= 2 && returned[0] == '"' && returned[len(returned)-1] == '"' {
		returned = returned[1 : len(returned)-1]
	}
	return returned == value
}

type dnsRecordView struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type dnsRecordResult struct {
	Hostname string `json:"hostname"`
	Status   string `json:"status"`
	Message  string `json:"message"`
	// CanReplace says whether repeating the request with replace_existing would
	// be allowed to overwrite what is in the way.
	CanReplace bool            `json:"can_replace"`
	Records    []dnsRecordView `json:"records"`
}

func (s *Server) registerDNSRecordRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/applications/{id}/domains/dns-providers", s.applicationDNSProviders)
	m.HandleFunc("POST /api/v1/applications/{id}/domains/dns-records", s.createApplicationDNSRecords)
}

// desiredDNSRecords is the same pair of records the Domains page tells a user to
// enter by hand, read from the one place that builds them. No address record is
// ever written: hakopod publishes a service hostname, not an ingress address.
func (s *Server) desiredDNSRecords(a store.Application, d store.DomainVerification, approved map[string]bool) []dnsprovider.Record {
	view := s.domainView(a, d, approved)
	records := []dnsprovider.Record{{Type: "TXT", Name: view.VerificationName, Value: view.VerificationValue, TTL: dnsRecordTTL}}
	if view.Target != "" {
		records = append(records, dnsprovider.Record{Type: "CNAME", Name: d.Hostname, Value: view.Target, TTL: dnsRecordTTL})
	}
	return records
}

func dnsRecordViews(records []dnsprovider.Record) []dnsRecordView {
	views := make([]dnsRecordView, 0, len(records))
	for _, record := range records {
		views = append(views, dnsRecordView{Type: record.Type, Name: record.Name, Value: record.Value})
	}
	return views
}

// dnsFailureMessage turns a sentinel into fixed prose. It never prints
// err.Error() for a provider failure, because internal/dnsprovider collapses
// those to one opaque value precisely so no provider wording, and no token a
// provider quoted back, can reach a response.
func dnsFailureMessage(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "The provider did not answer within the time allowed for this hostname. Retry."
	case errors.Is(err, dnsprovider.ErrInput):
		return "This provider has no zone that can hold this hostname, or the hostname is outside the provider's permitted zones."
	default:
		return "The DNS provider did not accept this change. Check the provider's access and permissions, then retry."
	}
}

// createDNSRecords writes the records for each hostname and reports each one
// separately. It returns no error for a per-hostname failure on purpose: no
// transaction spans a third party, so a request that created eight records and
// was refused on the ninth has to say exactly that. The only error it returns is
// a refusal to use this provider at all.
func createDNSRecords(ctx context.Context, client dnsprovider.Client, provider dnsprovider.Provider, project, environment string, desired map[string][]dnsprovider.Record, hostnames []string, replace bool, authority dnsAuthority) ([]dnsRecordResult, error) {
	if !provider.Allows(project, environment) {
		return nil, fmt.Errorf("%w: this DNS provider is not available to this application", store.ErrForbidden)
	}
	results := make([]dnsRecordResult, 0, len(hostnames))
	for _, hostname := range hostnames {
		hostname = strings.ToLower(strings.TrimSpace(hostname))
		records, known := desired[hostname]
		switch {
		case !known:
			// Only a hostname this application is already awaiting or holding
			// verification for can be written, so a provider credential cannot be
			// pointed at a name nobody claimed here.
			results = append(results, dnsRecordResult{Hostname: hostname, Status: dnsRecordSkipped, Message: "This hostname is not awaiting or holding verification for this application. Add the domain first.", Records: []dnsRecordView{}})
		case !authority.manage && authority.reserved[hostname]:
			results = append(results, dnsRecordResult{Hostname: hostname, Status: dnsRecordConflict, Message: dnsHostnameReserved, Records: dnsRecordViews(records)})
		case ctx.Err() != nil:
			results = append(results, dnsRecordResult{Hostname: hostname, Status: dnsRecordSkipped, Message: "The request ran out of time before this hostname. Retry to continue; records that already landed are reported as existing.", Records: dnsRecordViews(records)})
		default:
			result := createDNSRecordSet(ctx, client, hostname, records, replace, authority)
			result.Hostname, result.Records = hostname, dnsRecordViews(records)
			results = append(results, result)
		}
	}
	return results, nil
}

func createDNSRecordSet(ctx context.Context, client dnsprovider.Client, hostname string, records []dnsprovider.Record, replace bool, authority dnsAuthority) dnsRecordResult {
	ctx, cancel := context.WithTimeout(ctx, dnsRecordHostnameBudget)
	defer cancel()
	zone, err := client.Zone(ctx, hostname)
	if err != nil {
		return dnsRecordResult{Status: dnsRecordFailed, Message: dnsFailureMessage(err)}
	}
	if !authority.manage {
		if !authority.proven[hostname] {
			obstacle, err := dnsHostnameObstacle(ctx, client, zone, hostname, records, replace, authority)
			if err != nil {
				return dnsRecordResult{Status: dnsRecordFailed, Message: dnsFailureMessage(err)}
			}
			if obstacle != nil {
				return *obstacle
			}
		}
		// The routing record goes first. The provider refuses it when somebody
		// else took the name since the check above, and then the ownership record,
		// which would prove the name, is not written.
		records = slices.Clone(records)
		slices.SortStableFunc(records, func(a, b dnsprovider.Record) int { return strings.Compare(a.Type, b.Type) })
	}
	result := dnsRecordResult{Status: dnsRecordExists, Message: dnsRecordMessages[dnsRecordExists]}
	for _, record := range records {
		next := applyDNSRecord(ctx, client, zone, record, replace, authority)
		if next.Status == result.Status && !next.CanReplace {
			result.Message, result.CanReplace = next.Message, false
		}
		if dnsRecordRank[next.Status] > dnsRecordRank[result.Status] {
			result = next
		}
		if !authority.manage && dnsRecordRank[next.Status] >= dnsRecordRank[dnsRecordConflict] {
			break
		}
	}
	return result
}

// dnsHostnameObstacle says why a hostname nobody has proven yet may not be set
// up through the provider, or nil. Writing its ownership record is what proves
// it, so a name that already answers for something else must be proven by other
// means. Records that already name this application were put there by it or by
// somebody who controls the zone.
func dnsHostnameObstacle(ctx context.Context, client dnsprovider.Client, zone dnsprovider.Zone, hostname string, records []dnsprovider.Record, replace bool, authority dnsAuthority) (*dnsRecordResult, error) {
	inUse := &dnsRecordResult{Status: dnsRecordConflict, Message: dnsHostnameInUse}
	for _, record := range records {
		if record.Type != "TXT" {
			continue
		}
		present, err := client.Records(ctx, zone, record.Name, record.Type)
		if err != nil {
			return nil, err
		}
		ours := len(present) == 0
		for _, item := range present {
			if sameDNSValue(item.Type, item.Value, record.Value) {
				return nil, nil
			}
			ours = ours || authority.mayReplace(item)
		}
		if !ours {
			return inUse, nil
		}
		if len(present) > 0 && !replace {
			return &dnsRecordResult{Status: dnsRecordConflict, Message: dnsRecordMessages[dnsRecordConflict], CanReplace: true}, nil
		}
	}
	existing, err := client.Existing(ctx, zone, hostname)
	if err != nil {
		return nil, err
	}
	for _, item := range existing {
		ours := item.Name == hostname && authority.mayReplace(item)
		for _, record := range records {
			ours = ours || (record.Type == item.Type && record.Name == item.Name && sameDNSValue(item.Type, item.Value, record.Value))
		}
		if !ours {
			return inUse, nil
		}
	}
	return nil, nil
}

// applyDNSRecord reads before it writes, so nothing is ever blind-written: an
// identical record is left alone, a different one is a conflict unless the caller
// asked for a replacement and may make it, and only the record that was read is
// replaced.
func applyDNSRecord(ctx context.Context, client dnsprovider.Client, zone dnsprovider.Zone, record dnsprovider.Record, replace bool, authority dnsAuthority) dnsRecordResult {
	answer := func(status string) dnsRecordResult {
		return dnsRecordResult{Status: status, Message: dnsRecordMessages[status]}
	}
	failed := func(err error) dnsRecordResult {
		return dnsRecordResult{Status: dnsRecordFailed, Message: dnsFailureMessage(err)}
	}
	created := func() dnsRecordResult {
		// Without this note the record still works, but replacing it later takes
		// somebody who manages the provider.
		if authority.record != nil {
			if err := authority.record(ctx, record); err != nil {
				slog.Warn("a created DNS record was not noted", "error", err)
			}
		}
		return answer(dnsRecordCreated)
	}
	// review compares what is there with what is wanted. It returns the record to
	// replace, or the answer when there is nothing to do or nothing allowed.
	review := func(existing []dnsprovider.Record) (*dnsprovider.Record, *dnsRecordResult) {
		var candidate *dnsprovider.Record
		for i, item := range existing {
			if sameDNSValue(item.Type, item.Value, record.Value) {
				out := answer(dnsRecordExists)
				return nil, &out
			}
			if candidate == nil && authority.mayReplace(item) {
				candidate = &existing[i]
			}
		}
		if candidate == nil && len(existing) > 0 {
			return nil, &dnsRecordResult{Status: dnsRecordConflict, Message: dnsConflictForeign}
		}
		return candidate, nil
	}
	existing, err := client.Records(ctx, zone, record.Name, record.Type)
	if err != nil {
		return failed(err)
	}
	candidate, done := review(existing)
	if done != nil {
		return *done
	}
	if candidate != nil {
		if !replace {
			out := answer(dnsRecordConflict)
			out.CanReplace = true
			return out
		}
		if err = client.Replace(ctx, zone, *candidate, record); err != nil {
			return failed(err)
		}
		return created()
	}
	err = client.Create(ctx, zone, record)
	if errors.Is(err, dnsprovider.ErrExists) {
		// Something appeared since the read, or a record of another type holds the
		// name. Only the wanted value counts as existing.
		if existing, err = client.Records(ctx, zone, record.Name, record.Type); err != nil {
			return failed(err)
		}
		candidate, done = review(existing)
		switch {
		case done != nil:
			return *done
		case candidate != nil:
			out := answer(dnsRecordConflict)
			out.CanReplace = true
			return out
		}
		return dnsRecordResult{Status: dnsRecordConflict, Message: dnsConflictType}
	}
	if err != nil {
		return failed(err)
	}
	return created()
}

func (s *Server) createApplicationDNSRecords(w http.ResponseWriter, r *http.Request) {
	a, ok := s.authorizedApp(w, r, r.PathValue("id"), "deployments:write")
	if !ok {
		return
	}
	if _, ok = backupIdempotency(w, r); !ok {
		return
	}
	var in struct {
		ProviderID      string   `json:"provider_id"`
		Hostnames       []string `json:"hostnames"`
		ReplaceExisting bool     `json:"replace_existing"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Hostnames) == 0 || len(in.Hostnames) > maxDNSRecordHostnames {
		problem(w, 400, "invalid_request", fmt.Sprintf("List between 1 and %d hostnames.", maxDNSRecordHostnames))
		return
	}
	key, ok := s.dnsEncryptionKey(w)
	if !ok {
		return
	}
	provider, err := s.Store.DNSProviderCredential(r.Context(), in.ProviderID)
	if err != nil {
		failure(w, err)
		return
	}
	// The scope is checked before the credential is opened, so a provider this
	// application may not use is never decrypted.
	if !provider.Allows(a.Project, a.Environment) {
		problem(w, 403, "forbidden", "This DNS provider is not available to this application.")
		return
	}
	credentials, err := dnsprovider.OpenCredentials(key, provider)
	if err != nil {
		problem(w, 503, "unavailable", "The stored provider credential cannot be opened with the configured authentication encryption key. Save the provider again.")
		return
	}
	newClient := dnsprovider.NewCloudflare
	if s.dnsClient != nil {
		newClient = s.dnsClient
	}
	client, err := newClient(provider, credentials)
	if err != nil {
		dnsProviderFailure(w, err)
		return
	}
	domains, err := s.Store.DomainVerifications(r.Context(), a.ID)
	if err != nil {
		failure(w, err)
		return
	}
	approved, err := s.Store.ApprovedDomains(r.Context(), a.ID)
	if err != nil {
		failure(w, err)
		return
	}
	authority := dnsAuthority{manage: who(r).ManagesDNSProvider(provider), proven: map[string]bool{}}
	desired := map[string][]dnsprovider.Record{}
	hostnames := []string{}
	for _, d := range domains {
		desired[d.Hostname] = s.desiredDNSRecords(a, d, approved)
		authority.proven[d.Hostname] = approved[d.Hostname] || (d.VerifiedAt != nil && time.Since(*d.VerifiedAt) < time.Hour)
		hostnames = append(hostnames, d.Hostname)
	}
	if authority.reserved, err = s.Store.HostnamesUsedElsewhere(r.Context(), a.ID, hostnames); err != nil {
		failure(w, err)
		return
	}
	if authority.written, err = s.Store.DNSRecordWrites(r.Context(), a.ID, provider.ID); err != nil {
		failure(w, err)
		return
	}
	authority.record = func(ctx context.Context, record dnsprovider.Record) error {
		return s.Store.NoteDNSRecordWrite(ctx, a.ID, provider.ID, record)
	}
	ctx, cancel := context.WithTimeout(r.Context(), dnsRecordsBudget)
	defer cancel()
	// Writing a record is not verifying it. Nothing here calls the verification
	// path and no result reports a domain as verified: a provider accepting a
	// record means it reached that provider's edge, not that hakopod's resolver
	// can see it. Verifying here would also cache a negative answer and break the
	// user's next retry.
	results, err := createDNSRecords(ctx, client, provider, a.Project, a.Environment, desired, in.Hostnames, in.ReplaceExisting, authority)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]any{"results": results})
}
