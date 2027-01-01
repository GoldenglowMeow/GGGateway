package gateway

import (
	"net/netip"
	"testing"
)

func TestLANAdapterSelection(t *testing.T) {
	for _, name := range []string{"singbox_tun", "xray_tun", "v2rayN-Tun", "Wintun Userspace Tunnel", "TAP-Windows Adapter V9", "WireGuard Tunnel", "tun0", "wg0", "docker0", "veth1234567", "br-1bc123abc123", "vEthernet (WSL)", "vEthernet (Default Switch)", "VirtualBox Host-Only Ethernet Adapter", "VMware Network Adapter VMnet8"} {
		if !nonLANInterface(name) {
			t.Errorf("virtual link accepted: %s", name)
		}
	}
	for _, name := range []string{"以太网", "WLAN", "Wi-Fi 2", "Intel(R) Wi-Fi 6", "Ethernet 2", "vEthernet (External)", "enp0s3", "eth0", "br0", "wlan0", "VMware VMXNET3 Ethernet Adapter"} {
		if nonLANInterface(name) {
			t.Errorf("LAN link rejected: %s", name)
		}
	}
}

func TestLANAddressRanking(t *testing.T) {
	wifi := lanAddress{ip: netip.MustParseAddr("192.168.31.101"), physical: true, gateway: true, index: 9, metric: 55}
	for _, candidate := range []lanAddress{
		{ip: netip.MustParseAddr("172.18.0.1"), gateway: true, index: 1, metric: 1},
		{ip: netip.MustParseAddr("192.168.56.1"), index: 4},
		{ip: netip.MustParseAddr("10.13.0.2"), physical: true, index: 9, metric: 55},
		{ip: netip.MustParseAddr("192.168.22.1"), physical: true, gateway: true, index: 8, metric: 70},
	} {
		for _, order := range [][]lanAddress{{wifi, candidate}, {candidate, wifi}} {
			var best lanAddress
			for _, a := range order {
				best.consider(a)
			}
			if best != wifi {
				t.Errorf("wrong LAN address %s for %v", best.ip, order)
			}
		}
	}
	var best lanAddress
	for _, s := range []string{"::1", "fd00::1", "127.0.0.1", "169.254.1.1", "198.18.0.1", "0.0.0.0", "203.0.113.1"} {
		best.consider(lanAddress{ip: netip.MustParseAddr(s), physical: true, gateway: true})
	}
	if best.ip.IsValid() {
		t.Fatalf("advertised %v", best.ip)
	}
	// A real LAN can use exactly the same IP as the default v2rayN TUN.
	for _, s := range []string{"172.18.0.1", "10.0.0.10", "192.168.137.1"} {
		var single lanAddress
		a := lanAddress{ip: netip.MustParseAddr(s), physical: true}
		single.consider(a)
		if single != a {
			t.Fatal("offline LAN or hotspot rejected", s)
		}
	}
}
