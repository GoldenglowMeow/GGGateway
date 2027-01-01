package gateway

import (
	"net/netip"
	"strings"
	"unicode"
)

// The LAN URL and mDNS must use the same adapter. The listener and
// request access checks do not depend on the order of the machine's adapters.
type lanAddress struct {
	ip                netip.Addr
	prefixBits        int
	physical, gateway bool
	metric            uint32
	index             int
}

func localIP() string {
	var best lanAddress
	findLANAddress(&best)
	if !best.ip.IsValid() {
		return ""
	}
	return best.ip.String()
}

func (best *lanAddress) consider(a lanAddress) {
	if !a.ip.Is4() || !a.ip.IsPrivate() {
		return
	}
	if !best.ip.IsValid() || a.preferredTo(*best) {
		*best = a
	}
}

func (a lanAddress) preferredTo(b lanAddress) bool {
	// A VPN can install a cheaper default route than the actual LAN.
	if a.physical != b.physical {
		return a.physical
	}
	if a.gateway != b.gateway {
		return a.gateway
	}
	if a.metric != b.metric {
		return a.metric < b.metric
	}
	if a.index != b.index {
		return a.index < b.index
	}
	return a.ip.Less(b.ip)
}

// Also catch virtual adapters that present themselves as Ethernet. Match
// interface names, not private address ranges that real routers may use.
func nonLANInterface(name string) bool {
	name = strings.ToLower(name)
	if (strings.HasPrefix(name, "veth") && !strings.HasPrefix(name, "vethernet")) || (strings.HasPrefix(name, "br-") && len(name) == 15) ||
		strings.Contains(name, "host-only") || strings.Contains(name, "vethernet (default switch)") {
		return true
	}
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		switch strings.TrimRight(part, "0123456789") {
		case "tun", "utun", "tap", "wintun", "wireguard", "wg", "tailscale", "openvpn", "vpn", "zerotier", "docker", "dockernat", "vmnet", "virbr", "wsl":
			return true
		}
	}
	return false
}
