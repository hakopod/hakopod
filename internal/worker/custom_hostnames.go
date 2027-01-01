package worker

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

type hostnameResolver interface {
	LookupCNAME(context.Context, string) (string, error)
	LookupHost(context.Context, string) ([]string, error)
	LookupTXT(context.Context, string) ([]string, error)
}

// The pure Go resolver asks the configured name servers for every CNAME,
// address and TXT check and keeps no cache, so an early miss cannot stick
// until a negative TTL expires.
var hostnameDNS hostnameResolver = &net.Resolver{PreferGo: true}

type customHostnameRuntime interface {
	ServiceHostname(cluster.Target, string) string
	ReconcileCustomHostnames(context.Context, cluster.Target, string, []string) error
	CustomHostnameCertificates(context.Context, cluster.Target, string) (map[string]cluster.CustomHostnameCertificate, bool, error)
}

// hasCNAME reports whether host's CNAME chain leads to one of names. net.Resolver
// sends several queries and answers with the first name of the chain or with its
// end, whichever response comes first, so the chain is followed from each answer.
// An answer can skip a name that is a CNAME itself; a later check then finds it.
func hasCNAME(ctx context.Context, r hostnameResolver, host string, names ...string) bool {
	for range 8 {
		next, err := r.LookupCNAME(ctx, host)
		next = strings.TrimSuffix(next, ".")
		if err != nil || strings.EqualFold(next, host) {
			return false // The end of the chain.
		}
		if slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(next, name) }) {
			return true
		}
		host = next
	}
	return false
}

// verifyHostnameDNS accepts a hostname whose CNAME chain leads to a name that is
// known to belong to this service: its generated hostname, or its custom target
// when targetOwned says that target is a verified domain of the application.
// Where the chain goes after that name does not matter: whoever owns the
// hostname, or a name they pointed it at, chose a name of this application.
// The deployer writes the target, so a chain that leads to any other target, or
// a hostname that is itself the target, proves nothing about who the domain's
// owner chose. Neither does an address (an apex ALIAS or flattened CNAME),
// because every service on the installation shares it. Those need the
// per-hostname token in a TXT record; without it, any application could claim
// a domain aimed at another.
func verifyHostnameDNS(ctx context.Context, r hostnameResolver, host, target, generated, token string, targetOwned bool) (bool, string) {
	own := []string{generated}
	if targetOwned {
		own = append(own, target)
	}
	if hasCNAME(ctx, r, host, own...) {
		return true, ""
	}
	name := store.HostnameChallengeName(host)
	txt := fmt.Sprintf("Add the TXT record %s with the value %s.", name, token)
	if token == "" { // Added before Hakopod issued these values.
		txt = "Remove this hostname and add it again to get the TXT record it needs."
	}
	addresses, err := r.LookupHost(ctx, host)
	if err != nil || len(addresses) == 0 {
		reason := fmt.Sprintf("%s does not resolve yet. Add a CNAME record pointing at %s.", host, target)
		if !targetOwned && !strings.EqualFold(target, generated) && !hasCNAME(ctx, r, target, generated) {
			reason += " " + txt
		}
		return false, reason
	}
	expected, err := r.LookupHost(ctx, target)
	if err != nil {
		return false, fmt.Sprintf("The target %s does not resolve.", target)
	}
	if !slices.ContainsFunc(addresses, func(a string) bool { return slices.Contains(expected, a) }) {
		return false, fmt.Sprintf("%s does not point at %s. Replace its records with a CNAME record pointing at %s.", host, target, target)
	}
	records, err := r.LookupTXT(ctx, name)
	if err == nil && token != "" {
		for _, value := range records {
			if subtle.ConstantTimeCompare([]byte(value), []byte(token)) == 1 {
				return true, ""
			}
		}
	}
	// The record to add comes first: a long reason is cut at the end.
	found := "was not found"
	if err == nil && len(records) > 0 {
		found = "does not hold this hostname's verification value"
	}
	why := fmt.Sprintf("%s reaches %s by address but not through a CNAME to %s", host, target, generated)
	if hasCNAME(ctx, r, host, target) {
		why = fmt.Sprintf("the CNAME target %s is not a verified domain of this application", target)
	}
	reason := fmt.Sprintf("%s The record is needed because %s, and it %s.", txt, why, found)
	// Where the installation's own domain is a CNAME, a check can miss it.
	if end, err := r.LookupCNAME(ctx, generated); err == nil && strings.EqualFold(strings.TrimSuffix(end, "."), generated) {
		reason += fmt.Sprintf(" A CNAME record pointing at %s works without it.", generated)
	}
	return false, reason
}

// runCustomHostnames advances one batch of due hostnames: DNS checks with
// backoff, routing and certificates, and removal.
func (w *Worker) runCustomHostnames(ctx context.Context) {
	runtime, ok := w.background().(customHostnameRuntime)
	if !ok {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	claimed, err := w.Store.ClaimCustomHostnames(bounded, 100)
	if err != nil || len(claimed) == 0 {
		return
	}
	type key struct{ app, service string }
	groups := map[key][]store.CustomHostname{}
	order := []key{}
	for _, h := range claimed {
		k := key{h.ApplicationID, h.Service}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], h)
	}
	for _, k := range order {
		if bounded.Err() != nil {
			return
		}
		w.customHostnameService(bounded, runtime, k.app, k.service, groups[k])
	}
}

// ownsDomain reports whether host is a domain the application routes now and
// has proved to own. Reservations outlive their route for the sake of
// rollbacks, so a reservation alone is not enough.
func (w *Worker) ownsDomain(ctx context.Context, a store.Application, host string) (bool, error) {
	if _, configured := a.Spec.Domains[host]; !configured {
		return false, nil
	}
	approved, err := w.Store.ApprovedDomains(ctx, a.ID)
	return approved[host], err
}

// customHostnameService handles the claimed hostnames of one service. Any
// error leaves them leased; they are tried again when the lease expires.
func (w *Worker) customHostnameService(ctx context.Context, runtime customHostnameRuntime, appID, service string, items []store.CustomHostname) {
	a, err := w.Store.Application(ctx, appID)
	if err != nil {
		return
	}
	if a.Spec, err = w.Store.ObservedSpec(ctx, a); err != nil {
		return
	}
	target := cluster.Target{Project: a.Project, Environment: a.Environment, ApplicationID: a.ID, Revision: a.Revision, Spec: a.Spec}
	svc := a.Spec.Services[service]
	generated := runtime.ServiceHostname(target, service)
	dnsTarget := generated
	if svc.CustomHostnames != nil && svc.CustomHostnames.Target != "" {
		dnsTarget = svc.CustomHostnames.Target
	}
	targetOwned := dnsTarget == generated
	if !targetOwned && slices.ContainsFunc(items, func(h store.CustomHostname) bool { return h.Status == store.HostnamePendingDNS }) {
		// Checked now rather than when the target was saved: the domain may have
		// been removed or never verified since.
		if targetOwned, err = w.ownsDomain(ctx, a, dnsTarget); err != nil {
			return
		}
	}
	reconcile := false
	issuing := []store.CustomHostname{}
	for _, h := range items {
		switch h.Status {
		case store.HostnamePendingDNS:
			if !spec.CustomHostnamesEnabled(svc) {
				continue // The release that turns the feature on has not run yet.
			}
			lookup, cancel := context.WithTimeout(ctx, 10*time.Second)
			matched, reason := verifyHostnameDNS(lookup, hostnameDNS, h.Hostname, dnsTarget, generated, h.Verification.Value, targetOwned)
			cancel()
			next := store.HostnameAfterDNS(h, matched, reason, time.Now())
			if err := w.Store.SaveCustomHostnameState(ctx, h.Status, next); err != nil {
				continue
			}
			if next.Status == store.HostnameIssuing {
				issuing = append(issuing, next)
			}
		case store.HostnameIssuing:
			issuing = append(issuing, h)
		case store.HostnameDeleting:
			reconcile = true
		}
	}
	if !reconcile && len(issuing) == 0 {
		return
	}
	hosts, asOf, err := w.Store.RoutedCustomHostnames(ctx, appID, service)
	if err != nil {
		return
	}
	var refused *cluster.KubernetesPatchError
	if err := runtime.ReconcileCustomHostnames(ctx, target, service, hosts); err != nil {
		slog.Warn("custom hostname routing deferred", "application", appID, "service", service, "error", err)
		if !errors.As(err, &refused) {
			return
		}
	}
	// A refused patch holds back new hostnames only; removed ones are gone.
	if err := w.Store.PurgeDeletedCustomHostnames(ctx, appID, service, asOf); err != nil {
		return
	}
	if len(issuing) == 0 || refused != nil {
		return
	}
	certificates, tls, err := runtime.CustomHostnameCertificates(ctx, target, service)
	if err != nil {
		return
	}
	for _, h := range issuing {
		state, found := certificates[h.Hostname]
		if tls && !found {
			state.Reason = "Waiting for the certificate request."
		}
		_ = w.Store.SaveCustomHostnameState(ctx, store.HostnameIssuing, store.HostnameAfterIssue(h, tls, state.Ready, state.Reason, time.Now()))
	}
}
