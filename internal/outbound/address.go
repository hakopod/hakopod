// Package outbound decides which addresses the management server may connect to
// when a user or an administrator chose the destination. Every outbound client
// uses it, so a range that one of them must refuse is refused by all of them.
// Resolve the name once, check every answer and dial the checked address.
package outbound

import "net/netip"

// Cloud services that answer the server they run on. They hand out credentials
// or configuration, so no private-network grant ever covers them. The other
// well-known one, 169.254.169.254, is link-local.
var metadata = map[netip.Addr]bool{
	netip.MustParseAddr("100.100.100.200"): true, // Alibaba Cloud
	netip.MustParseAddr("168.63.129.16"):   true, // Azure
	netip.MustParseAddr("fd00:ec2::254"):   true, // AWS
}

var (
	// A DNS64 resolver returns the IPv4 address of a name inside this range.
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
	// Only this block holds other public IPv6 addresses. Networks' own NAT64
	// ranges (64:ff9b:1::/48), IPv4-compatible, unique local and old site-local
	// addresses are all outside it.
	publicIPv6 = netip.MustParsePrefix("2000::/3")
	siteLocal  = netip.MustParsePrefix("fec0::/10")
	reserved   = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
		netip.MustParsePrefix("192.0.0.0/24"),    // protocol assignments
		netip.MustParsePrefix("192.0.2.0/24"),    // documentation
		netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relays
		netip.MustParsePrefix("198.18.0.0/15"),   // benchmarks
		netip.MustParsePrefix("198.51.100.0/24"), // documentation
		netip.MustParsePrefix("203.0.113.0/24"),  // documentation
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("2001::/23"),     // protocol assignments, including Teredo
		netip.MustParsePrefix("2001:db8::/32"), // documentation
		netip.MustParsePrefix("2002::/16"),     // 6to4, which can carry a private IPv4 address
		netip.MustParsePrefix("3fff::/20"),     // documentation
	}
)

// destination is the address that finally receives the connection: a translator
// forwards the well-known NAT64 range to the IPv4 address inside it.
func destination(ip netip.Addr) netip.Addr {
	ip = ip.Unmap()
	if nat64.Contains(ip) {
		raw := ip.As16()
		return netip.AddrFrom4([4]byte(raw[12:]))
	}
	return ip
}

// Within reports whether prefix covers ip or the IPv4 address inside it. Use it
// for lists of denied networks, never for lists of allowed ones.
func Within(prefix netip.Prefix, ip netip.Addr) bool {
	return prefix.Contains(ip.Unmap()) || prefix.Contains(destination(ip))
}

// Public reports whether ip is an ordinary internet address. An IPv4 address
// inside an IPv6 address, mapped or NAT64, is judged as the IPv4 address.
func Public(ip netip.Addr) bool {
	ip = destination(ip)
	if !Grantable(ip) || ip.IsPrivate() || ip.Is6() && !publicIPv6.Contains(ip) {
		return false
	}
	for _, prefix := range reserved {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// Grantable reports whether an administrator's private-network list may allow
// ip at all. This server, its local link and cloud metadata never qualify.
func Grantable(ip netip.Addr) bool {
	ip = destination(ip)
	return ip.Zone() == "" && ip.IsGlobalUnicast() && !siteLocal.Contains(ip) && !metadata[ip]
}
