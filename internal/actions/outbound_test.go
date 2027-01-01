package actions

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

func TestProviderTransportUsesTheSharedAddressRules(t *testing.T) {
	granted := gitlabTransportPolicy{allowed: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fc00::/7")}}
	for _, raw := range outboundtest.Never {
		if granted.allows(netip.MustParseAddr(raw)) {
			t.Errorf("%s was accepted with private networks allowed", raw)
		}
	}
	for _, raw := range slices.Concat(outboundtest.Never, outboundtest.Denied) {
		if (gitlabTransportPolicy{}).allows(netip.MustParseAddr(raw)) {
			t.Errorf("%s was accepted", raw)
		}
	}
	if denied := (gitlabTransportPolicy{denied: []netip.Prefix{netip.MustParsePrefix("8.8.8.0/24")}}); denied.allows(netip.MustParseAddr("64:ff9b::808:808")) {
		t.Error("a denied network was accepted through NAT64")
	}
	for _, raw := range outboundtest.Public {
		if !(gitlabTransportPolicy{}).allows(netip.MustParseAddr(raw)) {
			t.Errorf("public %s was refused", raw)
		}
	}
}
