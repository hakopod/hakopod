package externaldatabase

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

func TestProberUsesTheSharedAddressRules(t *testing.T) {
	dialed := func(raw string) bool {
		called := false
		p := NewProber()
		p.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(raw)}, nil
		}
		p.dial = func(context.Context, string, string) (net.Conn, error) { called = true; return nil, net.ErrClosed }
		_, _, _ = p.safeDial(context.Background(), "db.example.com", 5432)
		return called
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
