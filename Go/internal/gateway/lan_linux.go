package gateway

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

type lanRoute struct {
	gateway netip.Addr
	metric  uint32
}

func defaultLANRoutes(r io.Reader) map[string]lanRoute {
	routes := make(map[string]lanRoute)
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		row := strings.Fields(scan.Text())
		if len(row) < 8 || row[1] != "00000000" || row[7] != "00000000" {
			continue
		}
		flags, e1 := strconv.ParseUint(row[3], 16, 32)
		via, e2 := strconv.ParseUint(row[2], 16, 32)
		metric, e3 := strconv.ParseUint(row[6], 10, 32)
		if e1 != nil || e2 != nil || e3 != nil || flags&3 != 3 || via == 0 {
			continue
		}
		if old, ok := routes[row[0]]; ok && old.metric <= uint32(metric) {
			continue
		}
		var ip [4]byte
		binary.NativeEndian.PutUint32(ip[:], uint32(via))
		routes[row[0]] = lanRoute{netip.AddrFrom4(ip), uint32(metric)}
	}
	return routes
}

func findLANAddress(best *lanAddress) {
	var routes map[string]lanRoute
	if file, err := os.Open("/proc/net/route"); err == nil {
		routes = defaultLANRoutes(file)
		_ = file.Close()
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		const active = net.FlagUp | net.FlagRunning
		if iface.Flags&active != active || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 || nonLANInterface(iface.Name) {
			continue
		}
		addrs, _ := iface.Addrs()
		route := routes[iface.Name]
		_, err := os.Stat("/sys/class/net/" + iface.Name + "/device")
		for _, addr := range addrs {
			local, e := netip.ParsePrefix(addr.String())
			if e != nil {
				continue
			}
			best.consider(lanAddress{prefixBits: local.Bits(), ip: local.Addr(), physical: err == nil, gateway: local.Contains(route.gateway), metric: route.metric, index: iface.Index})
		}
	}
}
