package backup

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
func TestWorkspaceStorageUsesTheSharedAddressRules(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dial := publicBackupDial(nil)
	for _, raw := range slices.Concat(outboundtest.Never, outboundtest.Denied) {
		if _, err := dial(ctx, "tcp", net.JoinHostPort(raw, "443")); err == nil || !strings.Contains(err.Error(), "must use public addresses") {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, raw := range outboundtest.Public {
		if _, err := dial(ctx, "tcp", net.JoinHostPort(raw, "443")); err == nil || strings.Contains(err.Error(), "must use public addresses") {
			t.Errorf("public %s: %v", raw, err)
		}
	}
	if blocked := netip.MustParsePrefix("8.8.8.0/24"); PublicIP(netip.MustParseAddr("64:ff9b::808:808"), blocked) || PublicIP(netip.MustParseAddr("8.8.8.8"), blocked) {
		t.Error("a blocked network was accepted")
	}
	// An installation administrator's own destination may be private storage.
	if private := NewS3(Destination{Endpoint: "https://10.0.0.1"}, Credentials{}); private.transport.DialContext == nil {
		t.Error("installation storage has no dialer")
	} else if _, err := private.transport.DialContext(ctx, "tcp", "10.0.0.1:9000"); err == nil || strings.Contains(err.Error(), "must use public addresses") {
		t.Errorf("installation storage on a private address: %v", err)
	}
}
