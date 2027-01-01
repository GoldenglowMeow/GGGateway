package gateway

import (
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

func findLANAddress(best *lanAddress) {
	// Fetch all unicast addresses and gateways together. Calling net.Interface.Addrs
	// per adapter would re-enumerate the entire Windows adapter list each time.
	const flags = windows.GAA_FLAG_INCLUDE_GATEWAYS | windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_SKIP_DNS_SERVER
	size := uint32(15 << 10)
	for tries := 0; tries < 3; tries++ {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, flags, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW && size > uint32(len(buf)) {
			continue
		}
		if err != nil || size == 0 {
			return
		}
		for adapter := first; adapter != nil; adapter = adapter.Next {
			if adapter.OperStatus != windows.IfOperStatusUp ||
				(adapter.IfType != windows.IF_TYPE_IEEE80211 && adapter.IfType != windows.IF_TYPE_ETHERNET_CSMACD) {
				continue
			}
			if nonLANInterface(windows.UTF16PtrToString(adapter.FriendlyName)) || nonLANInterface(windows.UTF16PtrToString(adapter.Description)) {
				continue
			}
			physical := adapter.IfType == windows.IF_TYPE_IEEE80211
			if !physical {
				row := windows.MibIfRow2{InterfaceLuid: adapter.Luid, InterfaceIndex: adapter.IfIndex}
				if windows.GetIfEntry2Ex(windows.MibIfEntryNormalWithoutStatistics, &row) == nil {
					const hardwareInterface = 1 // MIB_IF_ROW2.InterfaceAndOperStatusFlags.HardwareInterface
					physical = row.InterfaceAndOperStatusFlags&hardwareInterface != 0
				}
			}
			for u := adapter.FirstUnicastAddress; u != nil; u = u.Next {
				if u.DadState != windows.IpDadStatePreferred {
					continue
				}
				ip, ok := netip.AddrFromSlice(u.Address.IP())
				if !ok || !ip.Is4() || !ip.IsPrivate() {
					continue
				}
				local := netip.PrefixFrom(ip, int(u.OnLinkPrefixLength))
				addr := lanAddress{prefixBits: local.Bits(), ip: ip, physical: physical, index: int(adapter.IfIndex), metric: adapter.Ipv4Metric}
				for gw := adapter.FirstGatewayAddress; gw != nil; gw = gw.Next {
					next, ok := netip.AddrFromSlice(gw.Address.IP())
					if ok && !next.IsUnspecified() && local.Contains(next) {
						addr.gateway = true
						break
					}
				}
				best.consider(addr)
			}
		}
		return
	}
}
