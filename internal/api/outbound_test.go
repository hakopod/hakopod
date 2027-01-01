package api

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"testing"

	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

// The context is already cancelled, so an accepted address never leaves the machine.
func TestNotificationAndSiteCheckDialsShareTheAddressRules(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var answer netip.Addr
	site := &Server{CheckPrivateCIDRs: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fc00::/7")}, siteCheckTest: siteCheckOverrides{lookup: func(context.Context, string, string) ([]netip.Addr, error) { return []netip.Addr{answer}, nil }}}
	open := &Server{siteCheckTest: site.siteCheckTest}
	webhook := notificationClient().Transport.(*http.Transport).DialContext
	for _, raw := range slices.Concat(outboundtest.Never, outboundtest.Denied) {
		if _, err := webhook(ctx, "tcp", net.JoinHostPort(raw, "443")); err == nil || err.Error() != "private webhook address rejected" {
			t.Errorf("notification to %s: %v", raw, err)
		}
		answer = netip.MustParseAddr(raw)
		if _, err := open.dialSite(ctx, "tcp", "shop.example.com:443"); err != siteErrorPrivate {
			t.Errorf("site check of %s: %v", raw, err)
		}
	}
	for _, raw := range outboundtest.Never {
		answer = netip.MustParseAddr(raw)
		if _, err := site.dialSite(ctx, "tcp", "shop.example.com:443"); err != siteErrorPrivate {
			t.Errorf("site check of %s with private networks allowed: %v", raw, err)
		}
	}
	for _, raw := range outboundtest.Public {
		if _, err := webhook(ctx, "tcp", net.JoinHostPort(raw, "443")); err == nil || err.Error() == "private webhook address rejected" {
			t.Errorf("notification to public %s: %v", raw, err)
		}
		answer = netip.MustParseAddr(raw)
		if _, err := open.dialSite(ctx, "tcp", "shop.example.com:443"); err == nil || err == siteErrorPrivate {
			t.Errorf("site check of public %s: %v", raw, err)
		}
	}
}
