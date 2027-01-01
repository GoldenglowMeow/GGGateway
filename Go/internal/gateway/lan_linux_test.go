package gateway

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

func TestLANDefaultRoutes(t *testing.T) {
	gateway := binary.NativeEndian.Uint32([]byte{192, 168, 31, 1})
	input := fmt.Sprintf("Iface Destination Gateway Flags RefCnt Use Metric Mask\n"+
		"eth0 00000000 00000000 0001 0 0 0 00000000\n"+
		"eth0 00000000 0100000A 0002 0 0 1 00000000\n"+
		"eth0 00000000 00000000 0001 0 0 0 00000080\n"+
		"wlan0 00000000 %08X 0003 0 0 30 00000000\n"+
		"wlan0 00000000 0100000A 0003 0 0 90 00000000\n", gateway)
	routes := defaultLANRoutes(strings.NewReader(input))
	if len(routes) != 1 || routes["wlan0"] != (lanRoute{netip.MustParseAddr("192.168.31.1"), 30}) {
		t.Fatal(routes)
	}
}
