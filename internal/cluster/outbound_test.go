package cluster

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

// The context is already cancelled, so an accepted address never leaves the machine.
func TestRegistryAndDatabaseCopyShareTheAddressRules(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	lookup := databaseCopyLookup
	t.Cleanup(func() { databaseCopyLookup = lookup })
	copyFrom := func(raw string) error {
		databaseCopyLookup = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(raw)}, nil
		}
		_, err := parseCopySource(ctx, "postgresql", "postgres://user:pass@db.example.com/app")
		return err
	}
	dial := registryTransport().DialContext
	for _, raw := range slices.Concat(outboundtest.Never, outboundtest.Denied) {
		if _, err := dial(ctx, "tcp", net.JoinHostPort(raw, "443")); err == nil || !strings.Contains(err.Error(), "must use public IP addresses") {
			t.Errorf("registry at %s: %v", raw, err)
		}
		if copyFrom(raw) == nil {
			t.Errorf("database copy from %s was accepted", raw)
		}
	}
	for _, raw := range outboundtest.Public {
		if _, err := dial(ctx, "tcp", net.JoinHostPort(raw, "443")); err == nil || strings.Contains(err.Error(), "must use public IP addresses") {
			t.Errorf("registry at public %s: %v", raw, err)
		}
		if err := copyFrom(raw); err != nil {
			t.Errorf("database copy from public %s: %v", raw, err)
		}
	}
}
