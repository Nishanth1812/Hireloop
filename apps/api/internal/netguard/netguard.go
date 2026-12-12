// Package netguard decides whether an outbound fetch may reach an address.
// Discovery sources and job-posting URLs both use it, so one list of blocked
// ranges protects every server-side fetch from reaching internal hosts.
package netguard

import (
	"net"
	"strings"
)

// blocked lists special-purpose ranges that the net.IP predicates do not
// already reject. IPv4-compatible, NAT64 and 6to4 forms are included because
// they can route to private IPv4 hosts.
var blocked = func() []*net.IPNet {
	const cidrs = "0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 " +
		"192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 192.168.0.0/16 198.18.0.0/15 198.51.100.0/24 " +
		"203.0.113.0/24 224.0.0.0/4 240.0.0.0/4 " +
		"::/96 ::ffff:0:0/96 64:ff9b::/96 64:ff9b:1::/48 100::/64 2001::/23 2001:db8::/32 " +
		"2002::/16 3fff::/20 fc00::/7 fe80::/10 ff00::/8"
	var out []*net.IPNet
	for _, cidr := range strings.Fields(cidrs) {
		_, prefix, err := net.ParseCIDR(cidr)
		if err != nil {
			panic("netguard: bad CIDR " + cidr)
		}
		out = append(out, prefix)
	}
	return out
}()

// PublicIP reports whether ip is a globally routable unicast address that is
// safe to connect to. IPv4-mapped IPv6 addresses are judged as IPv4.
func PublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	bits := 128
	if v4 := ip.To4(); v4 != nil {
		ip, bits = v4, 32
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, prefix := range blocked {
		if _, size := prefix.Mask.Size(); size == bits && prefix.Contains(ip) {
			return false
		}
	}
	return true
}
