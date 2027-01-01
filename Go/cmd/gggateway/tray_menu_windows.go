package main

import (
	"strconv"
	"unsafe"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
)

type trayMenu struct {
	instance uintptr
	pos      point
	dpi      int
	palette  colors
	status   gateway.DesktopStatus
	rows     []menuRow
}

func newTrayMenu(hwnd, instance uintptr, status gateway.DesktopStatus) *trayMenu {
	var pos point
	user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pos)))
	// Move only the hidden owner so a menu opened on another display uses its DPI.
	setWindowPos.Call(hwnd, 0, uintptr(pos.x), uintptr(pos.y), 0, 0, noSize|noActivate|noZOrder)
	return &trayMenu{instance: instance, pos: pos, dpi: windowDPI(hwnd), palette: systemColors(), status: status, rows: menuRows(status)}
}

func runTrayCommand(id uintptr, status gateway.DesktopStatus, hwnd uintptr, g *gateway.Gateway, open, stop func(), password func() string) {
	switch id {
	case trayOpen:
		go open()
	case trayCopyURL:
		copyClipboard(hwnd, g.BaseURL())
	case trayCopyMDNS:
		copyClipboard(hwnd, g.DesktopStatus().MDNSURL)
	case trayCopyLAN:
		copyClipboard(hwnd, g.DesktopStatus().LANURL)
	case trayCopyTunnel:
		copyClipboard(hwnd, g.DesktopStatus().PublicURL)
	case trayCopyPassword:
		copyClipboard(hwnd, password())
	case trayCopyKey:
		copyClipboard(hwnd, g.DefaultKey())
	case trayPower:
		go func() {
			if status.Running {
				g.Stop()
			} else if e := g.Start(); e != nil {
				showActionError(e.Error())
			}
		}()
	case trayQuit:
		stop()
	}
}

type measureItem struct {
	kind, id, item, width, height uint32
	data                          uintptr
}

func (m *trayMenu) size(row menuRow) (int, int) {
	h := 40
	switch {
	case row.command == trayHeader:
		h = 66
	case row.divider:
		h += 10
	}
	return dp(m.dpi, 244), dp(m.dpi, h)
}

// Pass numeric command IDs through the menu, never Go pointers.
func (m *trayMenu) handleMessage(id uint32, l uintptr) bool {
	if l == 0 {
		return false
	}
	switch id {
	case 0x2c:
		var mi measureItem
		copyMemory := kernel32.NewProc("RtlMoveMemory")
		copyMemory.Call(uintptr(unsafe.Pointer(&mi)), l, unsafe.Sizeof(mi))
		if mi.kind != 1 || mi.item == 0 || int(mi.item) > len(m.rows) {
			return false
		}
		w, h := m.size(m.rows[mi.item-1])
		mi.width, mi.height = uint32(w), uint32(h)
		copyMemory.Call(l, uintptr(unsafe.Pointer(&mi)), unsafe.Sizeof(mi))
		return true
	case 0x2b:
		item := nativeItem(l)
		if item.kind != 1 || item.item == 0 || int(item.item) > len(m.rows) {
			return false
		}
		paintItem(item, m.dpi, m.palette.card, func(c *canvas) {
			m.draw(c, m.rows[item.item-1], item.state&1 != 0)
		})
		return true
	}
	return false
}

func (m *trayMenu) stateText() (string, uint32) {
	p := m.palette
	switch {
	case m.status.Paused:
		return "已暂停", p.danger
	case m.status.Starting:
		return "启动中", p.accent
	case m.status.Running:
		return "运行中", p.good
	default:
		return "未运行", p.sub
	}
}

func (m *trayMenu) draw(c *canvas, row menuRow, selected bool) {
	p := m.palette
	d := c.dp
	if row.command == trayHeader {
		state, dot := m.stateText()
		label := state + "  ·  127.0.0.1:" + strconv.Itoa(m.status.Port)
		c.round(d(15), c.h-1, c.w-d(30), 1, 0, p.line)
		c.round(d(63), d(40), d(7), d(7), d(4), dot)
		c.icon(appIcon(m.instance, d(36)), d(16), d(14), d(36))
		c.text(row.label, d(62), c.w-d(8), d(9), d(33), 16, 600, p.fg, false)
		c.text(label, d(76), c.w-d(8), d(31), d(55), 12, 400, p.sub, false)
		return
	}
	top := 0
	if row.divider {
		top = d(10)
		c.round(d(15), top/2, c.w-d(30), 1, 0, p.line)
	}
	cy := (top + c.h) / 2
	fg, ink := p.fg, p.sub
	if row.command == trayOpen {
		ink = p.ink
	}
	if row.command == trayQuit {
		fg, ink = p.danger, p.danger
	}
	if row.disabled {
		fg = blend(p.sub, p.card, .35)
		ink = fg
	} else if selected {
		bg := p.tint
		fg, ink = p.ink, p.ink
		if row.command == trayQuit {
			bg, fg, ink = blend(p.card, p.danger, .1), p.danger, p.danger
		}
		if p.contrast {
			bg, fg, ink = p.accent, p.onAccent, p.onAccent
		}
		c.round(d(6), top+d(2), c.w-d(12), c.h-top-d(4), d(9), bg)
	}
	c.glyph(row.glyph, d(26), cy, ink)
	if row.command == trayOpen {
		c.glyph("open", c.w-d(24), cy, ink)
	}
	c.text(row.label, d(48), c.w-d(50), top, c.h, 14, 400, fg, false)
}

// TrackPopupMenu owns focus, keyboard navigation, hit testing, Escape and
// outside-click dismissal. Only measurement and painting are customized.
func (m *trayMenu) show(hwnd uintptr) uintptr {
	menu, _, _ := user32.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return 0
	}
	brush, _, _ := gdi32.NewProc("CreateSolidBrush").Call(uintptr(bgr(m.palette.card)))
	defer gdi32.NewProc("DeleteObject").Call(brush)
	defer user32.NewProc("DestroyMenu").Call(menu)
	var info struct {
		size, mask, style, maxHeight uint32
		brush                        uintptr
		contextHelp                  uint32
		data                         uintptr
	}
	info.size = uint32(unsafe.Sizeof(info))
	info.mask, info.style, info.brush = 0x12, 0x80000000, brush // MIM_BACKGROUND | MIM_STYLE, MNS_NOCHECK
	user32.NewProc("SetMenuInfo").Call(menu, uintptr(unsafe.Pointer(&info)))
	for i, row := range m.rows {
		var item struct {
			size, mask, kind, state, id       uint32
			submenu, checked, unchecked, data uintptr
			text                              *uint16
			length                            uint32
			bitmap                            uintptr
		}
		item.size = uint32(unsafe.Sizeof(item))
		item.mask = 0x100 | 0x40 | 2 | 1 // MIIM_FTYPE | MIIM_STRING | MIIM_ID | MIIM_STATE
		item.kind = 0x100                // MFT_OWNERDRAW
		item.text = wide(row.label)
		// Owner-draw messages address rows by position, even when optional
		// addresses change the number and order of native items.
		item.id = uint32(i + 1)
		if row.disabled {
			item.state = 3
		}
		if ok, _, _ := user32.NewProc("InsertMenuItemW").Call(menu, ^uintptr(0), 1, uintptr(unsafe.Pointer(&item))); ok == 0 {
			return 0
		}
	}
	setForeground.Call(hwnd)
	command, _, _ := user32.NewProc("TrackPopupMenu").Call(menu, 0x102, uintptr(m.pos.x), uintptr(m.pos.y), 0, hwnd, 0)
	user32.NewProc("PostMessageW").Call(hwnd, 0, 0, 0) // WM_NULL for subsequent invocations from the notification area.
	return menuCommand(m.rows, command)
}
