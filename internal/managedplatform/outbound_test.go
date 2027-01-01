package managedplatform

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

func TestObjectStorageUsesTheSharedAddressRules(t *testing.T) {
	c, err := NewObjectStorageClient("https://storage.example.com")
	if err != nil {
		t.Fatal(err)
	}
	dialed := func(raw string) bool {
		called := false
		c.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(raw)}, nil
		}
		c.dial = func(context.Context, string, string) (net.Conn, error) { called = true; return nil, net.ErrClosed }
		_, _ = c.dialContext(context.Background(), "tcp", "storage.example.com:443")
		return called
	}
	for _, raw := range slices.Concat(outboundtest.Never, outboundtest.Denied) {
		if dialed(raw) {
			t.Errorf("%s was dialed", raw)
		}
		if ip := net.ParseIP(raw); ip != nil && publicEgressIP(ip) {
			t.Errorf("platform egress to %s was accepted", raw)
		}
	}
	for _, raw := range outboundtest.Public {
		if !dialed(raw) || !publicEgressIP(net.ParseIP(raw)) {
			t.Errorf("public %s was refused", raw)
		}
	}
}
