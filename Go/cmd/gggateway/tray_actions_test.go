package main

import (
	"slices"
	"testing"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
)

func TestTrayCopyActions(t *testing.T) {
	for _, tc := range []struct {
		status gateway.DesktopStatus
		want   []uintptr
	}{
		{gateway.DesktopStatus{}, []uintptr{trayOpen, trayCopyURL, trayCopyPassword, trayPower, trayQuit}},
		{gateway.DesktopStatus{LANEnabled: true, LANURL: "http://192.168.1.1:18080"}, []uintptr{trayOpen, trayCopyURL, trayCopyLAN, trayCopyPassword, trayPower, trayQuit}},
		{gateway.DesktopStatus{LANEnabled: true, MDNSEnabled: true, LANURL: "http://10.1.1.1:18080", MDNSURL: "http://gg-test.local:18080"}, []uintptr{trayOpen, trayCopyURL, trayCopyMDNS, trayCopyLAN, trayCopyPassword, trayPower, trayQuit}},
		{gateway.DesktopStatus{LANEnabled: true, MDNSEnabled: true, LANURL: "http://10.1.1.1:18080"}, []uintptr{trayOpen, trayCopyURL, trayCopyLAN, trayCopyPassword, trayPower, trayQuit}},
		{gateway.DesktopStatus{TunnelEnabled: true, PublicURL: "https://api.example.org"}, []uintptr{trayOpen, trayCopyURL, trayCopyTunnel, trayCopyPassword, trayPower, trayQuit}},
		{gateway.DesktopStatus{HasKey: true, LANEnabled: true, TunnelEnabled: true, LANURL: "http://192.168.1.1:18080", PublicURL: "https://api.example.org"}, []uintptr{trayOpen, trayCopyURL, trayCopyLAN, trayCopyTunnel, trayCopyKey, trayCopyPassword, trayPower, trayQuit}},
		{gateway.DesktopStatus{LANEnabled: true, TunnelEnabled: true}, []uintptr{trayOpen, trayCopyURL, trayCopyPassword, trayPower, trayQuit}},
	} {
		rows := menuRows(tc.status)
		var actual []uintptr
		var lan, tunnel bool
		for i, r := range rows {
			if id := menuCommand(rows, uintptr(i+1)); id != 0 {
				actual = append(actual, id)
			}
			if r.command == trayCopyLAN {
				lan = true
			}
			if r.command == trayCopyTunnel {
				tunnel = true
			}
		}
		if lan != tc.status.LANEnabled || tunnel != tc.status.TunnelEnabled || !slices.Equal(actual, tc.want) {
			t.Fatalf("wrong tray actions: %v", actual)
		}
		if menuCommand(rows, 0) != 0 || menuCommand(rows, uintptr(len(rows)+1)) != 0 {
			t.Fatal("handled invalid or dismissed command")
		}
	}
}
