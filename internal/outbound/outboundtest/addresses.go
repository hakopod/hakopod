// Package outboundtest holds the addresses that every outbound client must
// refuse or accept, so each client is tested against the same table.
package outboundtest

// Never are refused even when an administrator allows private networks.
var Never = []string{
	"0.0.0.0", "127.0.0.1", "::1", "::", "::ffff:127.0.0.1",
	"169.254.169.254", "::ffff:169.254.169.254", "fe80::1", "fe80::1%eth0", "fec0::1",
	"224.0.0.1", "ff02::1", "255.255.255.255",
	"168.63.129.16", "::ffff:168.63.129.16", "100.100.100.200", "::ffff:100.100.100.200", "fd00:ec2::254",
	// NAT64 forms of the same addresses.
	"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b::a83f:8110", "64:ff9b::6464:64c8", "64:ff9b::e000:1", "64:ff9b::",
}

// Denied are refused unless an administrator allows them for that client.
var Denied = []string{
	"0.1.2.3", "10.0.0.1", "172.16.0.1", "192.168.1.1", "::ffff:10.0.0.1", "fc00::1", "fd00::1", "100.64.0.1",
	"192.0.0.192", "192.0.2.1", "192.88.99.1", "198.18.0.1", "198.19.255.255", "198.51.100.1", "203.0.113.1", "240.0.0.1",
	"::127.0.0.1", "::ffff:0:7f00:1", "64:ff9b::a00:1", "64:ff9b::c0a8:101", "64:ff9b::6440:1", "64:ff9b:1::808:808", "64:ff9b:0:0:1::808:808",
	"2002:a9fe:a9fe::1", "2002:7f00:1::", "2001::1", "2001:db8::1", "3fff::1", "100::1", "4000::1",
}

// Public must stay reachable, including the neighbours of refused ranges.
var Public = []string{
	"1.1.1.1", "8.8.8.8", "::ffff:8.8.8.8", "100.63.255.255", "100.128.0.1", "168.63.129.15", "168.63.129.17",
	"172.15.0.1", "172.32.0.1", "192.0.1.1", "198.17.0.1", "198.20.0.1", "2001:200::1", "2001:4860:4860::8888", "2606:4700::1111", "2a00:1450::1",
	// What a DNS64 resolver returns for 8.8.8.8.
	"64:ff9b::808:808",
}
