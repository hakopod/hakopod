package backup

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/hakopod/hakopod/internal/outbound"
)

// PublicIP reports whether ip is an ordinary internet address outside blocked.
// Use it before connecting anywhere a user chose.
func PublicIP(ip netip.Addr, blocked ...netip.Prefix) bool {
	ip = ip.Unmap()
	if !outbound.Public(ip) {
		return false
	}
	for _, prefix := range blocked {
		if outbound.Within(prefix, ip) {
			return false
		}
	}
	return true
}

// Resolve for each connection and dial the validated address itself, preventing
// DNS rebinding. Scoped destinations never use environment proxies or metadata.
func publicBackupDial(blocked []netip.Prefix) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if port != "443" {
			return nil, fmt.Errorf("workspace backup storage requires HTTPS on port 443")
		}
		addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("backup endpoint resolution failed")
		}
		if len(addresses) == 0 {
			return nil, fmt.Errorf("backup endpoint has no address")
		}
		for _, ip := range addresses {
			if !PublicIP(ip, blocked...) {
				return nil, fmt.Errorf("workspace backup storage must use public addresses")
			}
		}
		dialer := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		return dialer.DialContext(ctx, network, net.JoinHostPort(addresses[0].String(), port))
	}
}
