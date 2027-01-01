package outbound

import (
	"net/netip"
	"testing"

	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

func TestPublicAndGrantableAddresses(t *testing.T) {
	for _, raw := range outboundtest.Never {
		if ip := netip.MustParseAddr(raw); Public(ip) || Grantable(ip) {
			t.Errorf("%s must always be refused", raw)
		}
	}
	for _, raw := range outboundtest.Denied {
		if Public(netip.MustParseAddr(raw)) {
			t.Errorf("%s is not a public address", raw)
		}
	}
	for _, raw := range outboundtest.Public {
		if ip := netip.MustParseAddr(raw); !Public(ip) || !Grantable(ip) {
			t.Errorf("%s is a public address", raw)
		}
	}
	for _, raw := range []string{"10.0.0.1", "192.168.1.1", "100.64.0.1", "fd00::1"} {
		if !Grantable(netip.MustParseAddr(raw)) {
			t.Errorf("an administrator can allow %s", raw)
		}
	}
	denied := netip.MustParsePrefix("8.8.8.0/24")
	for raw, within := range map[string]bool{"8.8.8.8": true, "::ffff:8.8.8.8": true, "64:ff9b::808:808": true, "64:ff9b::909:909": false, "2001:4860:4860::8888": false} {
		if Within(denied, netip.MustParseAddr(raw)) != within {
			t.Errorf("%s within %s: want %v", raw, denied, within)
		}
	}
	if Public(netip.Addr{}) || Grantable(netip.Addr{}) {
		t.Error("the zero address was accepted")
	}
}
