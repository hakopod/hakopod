package secretprovider

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

func TestProviderDialUsesTheSharedAddressRules(t *testing.T) {
	dialed := func(raw string, cidrs ...string) bool {
		called := false
		_, _ = safeDial(context.Background(), "tcp", "vault.example.com:443", cidrs, func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(raw)}, nil
		}, func(context.Context, string, string) (net.Conn, error) { called = true; return nil, net.ErrClosed })
		return called
	}
	for _, raw := range outboundtest.Never {
		if dialed(raw, "10.0.0.0/8", "100.64.0.0/10", "168.0.0.0/8", "fd00::/8") {
			t.Errorf("%s was dialed with private networks allowed", raw)
		}
	}
	for _, raw := range slices.Concat(outboundtest.Never, outboundtest.Denied) {
		if dialed(raw) {
			t.Errorf("%s was dialed", raw)
		}
	}
	for _, raw := range outboundtest.Public {
		if !dialed(raw) {
			t.Errorf("public %s was refused", raw)
		}
	}
}
