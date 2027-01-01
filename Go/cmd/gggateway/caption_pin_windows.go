package main

import (
	"context"
	"unsafe"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
	"golang.org/x/sys/windows"
)

const (
	pinCommand   = 0x1d10 // custom WM_SYSCOMMAND, below SC_SIZE
	captionID    = 0x1d20 // first child control ID
	frameChanged = 0x20   // SWP_FRAMECHANGED
)

// The four controls belong to the client area of the panel itself. They
// always move, minimize and change Z order with their parent. Only the
// WebView below this strip hosts HTML.
type panelCaption struct {
	owner, instance, menu, tip, subclass uintptr
	buttons                              [captionCount]uintptr
	labels                               [captionCount]*uint16
	bar                                  captionLayout
	palette                              colors
	bg                                   uint32
	masks                                [captionCount]captionMask
	hot                                  uintptr
	custom, pinned, suspended            bool
}

func (p *panelCaption) attach(owner, instance uintptr) {
	p.owner, p.instance = owner, instance
	p.menu, _, _ = user32.NewProc("GetSystemMenu").Call(owner, 0)
	if p.menu != 0 {
		user32.NewProc("InsertMenuW").Call(p.menu, 0xf060, 0, pinCommand, uintptr(unsafe.Pointer(wide("窗口置顶(&P)"))))
	}
	initControls := [2]uint32{8, 4} // ICC_BAR_CLASSES includes tooltips
	controls.NewProc("InitCommonControlsEx").Call(uintptr(unsafe.Pointer(&initControls)))
	add := controls.NewProc("SetWindowSubclass")
	if add.Find() != nil {
		return
	}
	if p.subclass == 0 {
		p.subclass = windows.NewCallback(p.buttonProc)
	}
	// Keep the native system caption and the Alt+Space command if even
	// one button cannot be created. Never leave a partial title bar.
	const buttonStyle = 0x40000000 | 0x10000000 | 0x0b // WS_CHILD | WS_VISIBLE | BS_OWNERDRAW
	for i := range p.buttons {
		h, _, _ := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(wide("BUTTON"))), 0, buttonStyle, 0, 0, 1, 1, owner, uintptr(captionID+i), instance, 0)
		p.buttons[i] = h
		if h == 0 {
			p.releaseButtons()
			return
		}
		if ok, _, _ := add.Call(h, p.subclass, 1, 0); ok == 0 {
			p.releaseButtons()
			return
		}
	}
	p.tip, _, _ = user32.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(wide("tooltips_class32"))), 0, 0x80000003, 0, 0, 0, 0, owner, 0, instance, 0)
	for i := range p.buttons {
		p.label(i, true)
	}
	p.custom = true
}

func (p *panelCaption) releaseButtons() {
	for i, h := range p.buttons {
		if h != 0 {
			user32.NewProc("DestroyWindow").Call(h)
			p.buttons[i] = 0
		}
	}
}

func (p *panelCaption) close() {
	if p.tip != 0 {
		user32.NewProc("DestroyWindow").Call(p.tip)
	}
	p.releaseButtons()
	// Go callbacks are process scoped. Reuse this one across panel opens.
	*p = panelCaption{subclass: p.subclass, suspended: p.suspended}
}

func (p *panelCaption) color(dark bool, bg uint32) {
	p.palette, p.bg = desktopColors(dark), bg
	if system := systemColors(); system.contrast {
		p.palette, p.bg = system, system.card
	}
	p.redraw()
}

func (p *panelCaption) redraw() {
	if p.custom {
		bar := windows.Rect{Right: int32(p.bar.width), Bottom: int32(p.bar.height)}
		const invalidate, erase, children = 1, 4, 0x80
		user32.NewProc("RedrawWindow").Call(p.owner, uintptr(unsafe.Pointer(&bar)), 0, invalidate|erase|children)
	}
}

func (p *panelCaption) label(index int, add bool) {
	h := p.buttons[index]
	if h == 0 {
		return
	}
	label, _ := captionAction(index, p.pinned, p.bar.zoomed)
	p.labels[index] = wide(label)
	user32.NewProc("SetWindowTextW").Call(h, uintptr(unsafe.Pointer(p.labels[index])))
	user32.NewProc("InvalidateRect").Call(h, 0, 0)
	if p.tip == 0 {
		return
	}
	var tool struct {
		size, flags    uint32
		owner, id      uintptr
		rect           windows.Rect
		instance       uintptr
		text           *uint16
		data, reserved uintptr
	}
	tool.size, tool.flags = uint32(unsafe.Sizeof(tool)), 0x11 // TTF_IDISHWND | TTF_SUBCLASS
	tool.owner, tool.id, tool.text = p.owner, h, p.labels[index]
	message := uintptr(0x439) // TTM_UPDATETIPTEXTW
	if add {
		message = 0x432 // TTM_ADDTOOLW
	}
	user32.NewProc("SendMessageW").Call(p.tip, message, 0, uintptr(unsafe.Pointer(&tool)))
}

func (p *panelCaption) apply(pinned, suspended bool) bool {
	if p.owner != 0 && (pinned && !suspended) != (p.pinned && !p.suspended) {
		order := normal
		if pinned && !suspended {
			order = topmost
		}
		if ok, _, _ := setWindowPos.Call(p.owner, order, 0, 0, 0, 0, noMove|noSize|noActivate); ok == 0 {
			return false
		}
	}
	p.pinned, p.suspended = pinned, suspended
	if p.menu != 0 {
		var check uintptr
		if pinned {
			check = 8
		}
		user32.NewProc("CheckMenuItem").Call(p.menu, pinCommand, check)
	}
	p.label(captionPin, false)
	return true
}

func (p *panelCaption) layout(width int) int {
	if !p.custom {
		return 0
	}
	zoomed, _, _ := user32.NewProc("IsZoomed").Call(p.owner)
	b := layoutCaption(width, windowDPI(p.owner), zoomed != 0)
	if b != p.bar {
		changed := b.zoomed != p.bar.zoomed
		p.bar = b
		if changed {
			p.label(captionMax, false)
		}
		for i, h := range p.buttons {
			user32.NewProc("MoveWindow").Call(h, uintptr(b.left(i)), 0, uintptr(b.pitch), uintptr(b.height), 0)
		}
		p.redraw()
	}
	return b.height
}

func (p *panelCaption) paintTitle(dc uintptr) {
	b := p.bar
	if !p.custom || b.height == 0 {
		return
	}
	item := drawItem{dc: dc, rect: windows.Rect{Right: int32(b.left(captionPin)), Bottom: int32(b.height)}}
	paintItem(item, b.dpi, p.bg, func(c *canvas) {
		size := c.dp(16)
		c.icon(appIcon(p.instance, size), c.dp(8), (c.h-size)/2, size)
		c.textWithFont("Segoe UI", "GG Gateway", c.dp(31), c.w-c.dp(8), 0, c.h, 12, 400, p.palette.fg, false)
	})
}

func (p *panelCaption) paintButton(item drawItem, index int) {
	bg, ink := p.bg, p.palette.fg
	if index == captionPin && p.pinned && !p.palette.contrast {
		ink = p.palette.accent
	}
	pressed := item.state&1 != 0 // ODS_SELECTED
	if p.hot == item.window || pressed {
		switch {
		case p.palette.contrast:
			bg, ink = p.palette.accent, p.palette.onAccent
		case index == captionClose:
			bg, ink = 0xc42b1c, 0xffffff
			if pressed {
				bg = blend(bg, p.bg, .18)
			}
		case pressed:
			bg = blend(bg, p.palette.fg, .13)
		default:
			bg = blend(bg, p.palette.fg, .075)
		}
	}
	_, icon := captionAction(index, p.pinned, p.bar.zoomed)
	paintItem(item, p.bar.dpi, bg, func(c *canvas) {
		p.masks[index].draw(c.px, c.w, c.h, c.dpi, icon, ink)
	})
}

func captionPoint(hwnd, l uintptr) point {
	pt := point{int32(int16(l)), int32(int16(l >> 16))}
	user32.NewProc("ScreenToClient").Call(hwnd, uintptr(unsafe.Pointer(&pt)))
	return pt
}

func (p *panelCaption) hover(button, target, flags uintptr) {
	if button == p.hot {
		return
	}
	if button != 0 {
		var track struct {
			size, flags uint32
			window      uintptr
			time        uint32
		}
		track.size, track.flags, track.window = uint32(unsafe.Sizeof(track)), uint32(flags)|2, target // TME_LEAVE
		if ok, _, _ := user32.NewProc("TrackMouseEvent").Call(uintptr(unsafe.Pointer(&track))); ok == 0 {
			return
		}
	}
	previous := p.hot
	p.hot = button
	for _, h := range []uintptr{previous, button} {
		if h != 0 {
			user32.NewProc("InvalidateRect").Call(h, 0, 0)
		}
	}
}

func (p *panelCaption) buttonProc(hwnd uintptr, id uint32, w, l, _, _ uintptr) uintptr {
	switch id {
	case 0x84: // Let the parent identify the top resize strip and maximize button.
		pt := captionPoint(p.owner, l)
		if hit := p.bar.hit(int(pt.x), int(pt.y)); hit != hitClient && hit != hitDefault {
			return ^uintptr(0) // HTTRANSPARENT
		}
	case 0x200: // WM_MOUSEMOVE
		if hwnd != p.buttons[captionMax] {
			p.hover(hwnd, hwnd, 0)
		}
	case 0x2a3: // WM_MOUSELEAVE
		if hwnd == p.hot {
			p.hover(0, 0, 0)
		}
	}
	result, _, _ := controls.NewProc("DefSubclassProc").Call(hwnd, uintptr(id), w, l)
	return result
}

// Keep the system's real resize frame at the sides and bottom. At the top,
// replace the caption with client space. The maximized frame extends outside
// the monitor, so inset the client by that invisible border on all four sides.
func (p *panelCaption) clientRect(w, l uintptr) {
	var outer, client windows.Rect
	copyMemory := kernel32.NewProc("RtlMoveMemory")
	copyMemory.Call(uintptr(unsafe.Pointer(&outer)), l, unsafe.Sizeof(outer))
	user32.NewProc("DefWindowProcW").Call(p.owner, 0x83, w, l)
	copyMemory.Call(uintptr(unsafe.Pointer(&client)), l, unsafe.Sizeof(client))
	client.Top = outer.Top
	if zoomed, _, _ := user32.NewProc("IsZoomed").Call(p.owner); zoomed != 0 {
		client.Top += max(0, outer.Bottom-client.Bottom)
	}
	copyMemory.Call(l, uintptr(unsafe.Pointer(&client)), unsafe.Sizeof(client))
}

func (p *panelCaption) handle(id uint32, w, l uintptr) (uintptr, bool) {
	switch id {
	case 0x83: // WM_NCCALCSIZE, first member of NCCALCSIZE_PARAMS is a RECT
		if l != 0 {
			p.clientRect(w, l)
			return 0, true
		}
	case 0x86: // WM_NCACTIVATE, suppress painting the old system caption
		result, _, _ := user32.NewProc("DefWindowProcW").Call(p.owner, uintptr(id), w, ^uintptr(0))
		return result, true
	case 0x84: // WM_NCHITTEST
		pt := captionPoint(p.owner, l)
		if hit := p.bar.hit(int(pt.x), int(pt.y)); hit != hitDefault {
			return hit, true
		}
	case 0xa0: // WM_NCMOUSEMOVE
		if w == hitMax {
			p.hover(p.buttons[captionMax], p.owner, 0x10) // TME_NONCLIENT
		} else if p.hot == p.buttons[captionMax] {
			p.hover(0, 0, 0)
		}
	case 0x2a2: // WM_NCMOUSELEAVE
		if p.hot == p.buttons[captionMax] {
			p.hover(0, 0, 0)
		}
	case 0xa1, 0xa3: // WM_NCLBUTTONDOWN / WM_NCLBUTTONDBLCLK
		if w == hitMax {
			// HTMAXBUTTON enables Snap Layouts. Forward the press to the
			// actual button so Windows handles capture and drag-off cancellation.
			h := p.buttons[captionMax]
			pt := captionPoint(h, l)
			user32.NewProc("SendMessageW").Call(h, 0x201, 1, uintptr(uint16(pt.x))|uintptr(uint16(pt.y))<<16)
			return 0, true
		}
	case 0x2b: // WM_DRAWITEM
		index := int(w) - captionID
		if index >= 0 && index < captionCount && l != 0 {
			if item := nativeItem(l); item.window == p.buttons[index] {
				p.paintButton(item, index)
				return 1, true
			}
		}
	case 0x111: // WM_COMMAND, BN_CLICKED or BN_DOUBLECLICKED
		index := int(w&0xffff) - captionID
		if index < 0 || index >= captionCount || l != p.buttons[index] || (w>>16 != 0 && w>>16 != 5) {
			break
		}
		command := [...]uintptr{pinCommand, 0xf020, 0xf030, 0xf060}[index]
		if index == captionMax && p.bar.zoomed {
			command = 0xf120 // SC_RESTORE
		}
		// A mouse click on a native BUTTON moves focus to it. Return it via
		// WM_SETFOCUS so the next Space goes to the WebView, not the caption.
		if focus, _, _ := user32.NewProc("GetFocus").Call(); focus == l {
			user32.NewProc("SetFocus").Call(p.owner)
		}
		// In particular, SC_CLOSE still follows the unsaved-changes flow.
		postPanelMessage.Call(p.owner, 0x112, command, 0)
		return 0, true
	}
	return 0, false
}

// The separate sign-in window must be able to come to the front even if
// the panel covers the full screen. Restore the user's pin after it exits.
func (ui *panelUI) login(ctx context.Context, report func(string, string)) (gateway.DesktopSession, error) {
	select {
	case <-ui.ready:
	case <-ctx.Done():
		return gateway.DesktopSession{}, ctx.Err()
	}
	postPanelMessage.Call(ui.tray, panelLogin, 1, 0)
	defer postPanelMessage.Call(ui.tray, panelLogin, 0, 0)
	return nativeLogin(ctx, report)
}
