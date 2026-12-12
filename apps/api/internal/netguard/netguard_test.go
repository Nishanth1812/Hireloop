package netguard

import (
	"net"
	"testing"
)

func TestPublicIPRejectsInternalReservedAndEmbeddedAddresses(t *testing.T) {
	for _, raw := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1",
		"0.1.2.3", "240.0.0.1", "224.0.0.1", "192.0.2.1", "198.18.0.1", "255.255.255.255",
		"::1", "::", "fc00::1", "fe80::1", "ff02::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::a00:1", "64:ff9b:1::1", "2002:a00:1::1", "::a00:1", "100::1", "2001:db8::1", "3fff::1",
	} {
		if PublicIP(net.ParseIP(raw)) {
			t.Errorf("PublicIP(%s) = true, want false", raw)
		}
	}
	if PublicIP(nil) {
		t.Error("nil address accepted")
	}
}

func TestPublicIPAcceptsGlobalAddresses(t *testing.T) {
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "::ffff:8.8.8.8", "2606:4700:4700::1111", "2a00:1450:4001::200e"} {
		if !PublicIP(net.ParseIP(raw)) {
			t.Errorf("PublicIP(%s) = false, want true", raw)
		}
	}
}
