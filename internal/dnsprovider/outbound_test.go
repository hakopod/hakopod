package dnsprovider

import (
	"context"
	"net"
	"net/http"
	"slices"
	"testing"

	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

// The context is already cancelled, so an accepted address never leaves the machine.
func TestClientUsesTheSharedAddressRules(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dial := newBoundedClient().Transport.(*http.Transport).DialContext
	for _, raw := range slices.Concat(outboundtest.Never, outboundtest.Denied) {
		if _, err := dial(ctx, "tcp", net.JoinHostPort(raw, "443")); err != ErrUnavailable {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, raw := range outboundtest.Public {
		if _, err := dial(ctx, "tcp", net.JoinHostPort(raw, "443")); err == nil || err == ErrUnavailable {
			t.Errorf("public %s: %v", raw, err)
		}
	}
}
