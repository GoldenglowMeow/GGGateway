package main

import "github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"

const (
	trayHeader = iota + 1
	trayOpen
	trayCopyURL
	trayCopyKey
	trayCopyPassword
	trayPower
	trayQuit
	trayCopyLAN
	trayCopyTunnel
	trayCopyMDNS
)

type menuRow struct {
	command           uintptr
	label, glyph      string
	disabled, divider bool
}

func menuRows(status gateway.DesktopStatus) []menuRow {
	power := "启动服务"
	if status.Running {
		power = "停止服务"
	}
	rows := []menuRow{
		{command: trayHeader, label: "GG Gateway", disabled: true},
		{command: trayOpen, label: "打开管理面板", glyph: "console"},
		{command: trayCopyURL, label: "复制 Base URL", glyph: "copy"},
	}
	if status.LANEnabled {
		label := "复制局域网地址"
		if status.MDNSEnabled {
			rows = append(rows, menuRow{command: trayCopyMDNS, label: "复制局域网域名地址", glyph: "lan", disabled: status.MDNSURL == ""})
			label = "复制局域网 IP 地址"
		}
		rows = append(rows, menuRow{command: trayCopyLAN, label: label, glyph: "lan", disabled: status.LANURL == ""})
	}
	if status.TunnelEnabled {
		rows = append(rows, menuRow{command: trayCopyTunnel, label: "复制公网地址", glyph: "globe", disabled: status.PublicURL == ""})
	}
	return append(rows,
		menuRow{command: trayCopyKey, label: "复制 API Key", glyph: "key", disabled: !status.HasKey},
		menuRow{command: trayCopyPassword, label: "复制管理密码", glyph: "lock"},
		menuRow{command: trayPower, label: power, glyph: "power", divider: true},
		menuRow{command: trayQuit, label: "退出 GG Gateway", glyph: "exit", divider: true},
	)
}

func menuCommand(rows []menuRow, item uintptr) uintptr {
	if item == 0 || item > uintptr(len(rows)) || rows[item-1].disabled {
		return 0
	}
	return rows[item-1].command
}
