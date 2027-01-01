package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	studioLabel = "前往 AI Studio"
	cancelLabel = "取消"
	saveLabel   = "完成并保存"
)

func loginWorkArea() windows.Rect {
	var cursor point
	user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&cursor)))
	// POINT is passed by value on Windows x64.
	arg := uint64(uint32(cursor.x)) | uint64(uint32(cursor.y))<<32
	monitor, _, _ := user32.NewProc("MonitorFromPoint").Call(uintptr(arg), 2)
	var info struct {
		size       uint32
		rect, work windows.Rect
		flags      uint32
	}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, _ := user32.NewProc("GetMonitorInfoW").Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
		return info.work
	}
	var area windows.Rect
	user32.NewProc("SystemParametersInfoW").Call(0x30, 0, uintptr(unsafe.Pointer(&area)), 0)
	return area
}

func (ui *loginWindow) center(area windows.Rect) {
	width, height := int(area.Right-area.Left), int(area.Bottom-area.Top)
	w, h := min(width*9/10, dp(ui.dpi, 930)), min(height*9/10, dp(ui.dpi, 770))
	x, y := int(area.Left)+(width-w)/2, int(area.Top)+(height-h)/2
	setWindowPos.Call(ui.hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), noZOrder|noActivate)
}

func (ui *loginWindow) applyTheme() {
	var dark int32
	if ui.palette.dark {
		dark = 1
	}
	_ = windows.DwmSetWindowAttribute(windows.HWND(ui.hwnd), 20, unsafe.Pointer(&dark), 4)
}

type toolbarLayout struct {
	status, studio, cancel, save windows.Rect
	height                       int
}

func layoutForWidth(width, dpi int) toolbarLayout {
	p := func(n int) int { return dp(dpi, n) }
	margin, gap, h := p(16), p(8), p(36)
	left, top, right := margin, p(12), width-margin
	studio, cancel, save := p(146), p(72), p(116)
	var layout toolbarLayout
	box := func(x, y, w int) windows.Rect {
		return windows.Rect{Left: int32(x), Top: int32(y), Right: int32(x + max(0, w)), Bottom: int32(y + h)}
	}
	if width < p(616) {
		layout.status = box(left, p(2), right-left)
		top = p(41)
		if width < p(400) {
			margin = p(10)
			gap = p(6)
			right = width - margin
		}
		available := right - margin - 2*gap
		if studio+cancel+save > available {
			cancel, save = p(56), p(102)
			studio = available - cancel - save
		}
	} else {
		layout.status = box(left, top, right-left-studio-cancel-save-3*gap)
	}
	layout.save = box(right-save, top, save)
	layout.cancel = box(int(layout.save.Left)-gap-cancel, top, cancel)
	layout.studio = box(int(layout.cancel.Left)-gap-studio, top, studio)
	layout.height = top + h + p(12) + 1
	return layout
}

func (ui *loginWindow) placeToolbar(width int) int {
	layout := layoutForWidth(width, ui.dpi)
	move := func(child uintptr, rect windows.Rect) {
		user32.NewProc("MoveWindow").Call(child, uintptr(rect.Left), uintptr(rect.Top), uintptr(rect.Right-rect.Left), uintptr(rect.Bottom-rect.Top), 0)
	}
	move(ui.site, layout.status)
	move(ui.studio, layout.studio)
	move(ui.cancel, layout.cancel)
	move(ui.save, layout.save)
	bar := windows.Rect{Right: int32(width), Bottom: int32(max(ui.toolbarHeight, layout.height))}
	ui.toolbarHeight = layout.height
	// Redraw the full child controls together. A partial static-control paint
	// can otherwise keep the old text pixels after width or DPI changes.
	const invalidate, erase, allChildren = 1, 4, 0x80
	user32.NewProc("RedrawWindow").Call(ui.hwnd, uintptr(unsafe.Pointer(&bar)), 0, invalidate|erase|allChildren)
	return layout.height
}

func (ui *loginWindow) repaintToolbar() {
	for _, h := range []uintptr{ui.site, ui.studio, ui.cancel, ui.save} {
		if h != 0 {
			user32.NewProc("InvalidateRect").Call(h, 0, 0)
		}
	}
}

func (ui *loginWindow) toolbarMessage(hwnd uintptr, id uint32, w, l uintptr) (uintptr, bool) {
	switch id {
	case 0x24: // WM_GETMINMAXINFO
		var mm [5]point
		copyMemory := kernel32.NewProc("RtlMoveMemory")
		copyMemory.Call(uintptr(unsafe.Pointer(&mm)), l, unsafe.Sizeof(mm))
		mm[3] = point{int32(dp(ui.dpi, 360)), int32(dp(ui.dpi, 320))}
		copyMemory.Call(l, uintptr(unsafe.Pointer(&mm)), unsafe.Sizeof(mm))
		return 0, true
	case 0x02e0: // WM_DPICHANGED
		ui.dpi = int(w & 0xffff)
		var rect windows.Rect
		kernel32.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&rect)), l, unsafe.Sizeof(rect))
		setWindowIcons(hwnd, ui.instance, ui.dpi)
		setWindowPos.Call(hwnd, 0, uintptr(rect.Left), uintptr(rect.Top), uintptr(rect.Right-rect.Left), uintptr(rect.Bottom-rect.Top), noActivate|noZOrder)
		ui.layout()
		ui.repaintToolbar()
		return 0, true
	case 0x15, 0x1a, 0x031a: // System colors, preferences or theme changed.
		if next := systemColors(); next != ui.palette && ui.hwnd != 0 {
			ui.palette = next
			ui.applyTheme()
			user32.NewProc("InvalidateRect").Call(hwnd, 0, 1)
			ui.repaintToolbar()
		}
	case 0x14: // WM_ERASEBKGND
		var rect windows.Rect
		user32.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&rect)))
		fillRect(w, rect, ui.palette.card)
		rect.Top = int32(layoutForWidth(int(rect.Right), ui.dpi).height - 1)
		rect.Bottom = rect.Top + 1
		fillRect(w, rect, ui.palette.line)
		return 1, true
	case 0x2b: // WM_DRAWITEM
		item := nativeItem(l)
		if item.window == ui.site || item.window == ui.studio || item.window == ui.cancel || item.window == ui.save {
			paintItem(item, ui.dpi, ui.palette.card, func(c *canvas) { ui.drawToolbarItem(c, item) })
			return 1, true
		}
	}
	return 0, false
}

func (ui *loginWindow) drawToolbarItem(c *canvas, item drawItem) {
	p := ui.palette
	if item.window == ui.site {
		dot := p.accent
		if ui.statusFailed {
			dot = p.danger
		} else if ui.navigation.canSave() && ui.saving == "" {
			dot = p.good
		}
		diameter := c.dp(8)
		c.round(c.dp(3), (c.h-diameter)/2, diameter, diameter, diameter/2, dot)
		c.text(ui.statusText, c.dp(21), c.w, 0, c.h, 14, 400, p.fg, false)
		return
	}
	const selected, disabled, focus, noFocusRect = 1, 4, 0x10, 0x200
	label, fill, ink := cancelLabel, p.soft, p.fg
	if item.window == ui.save {
		label, fill, ink = saveLabel, p.accent, p.onAccent
	} else if item.window == ui.studio {
		label, fill, ink = studioLabel, p.tint, p.ink
	}
	pressed, enabled := item.state&selected != 0, item.state&disabled == 0
	if !enabled {
		fill, ink = p.soft, blend(p.sub, p.card, .24)
	} else if pressed {
		fill = blend(fill, ink, .18)
	} else if ui.hovered == item.window {
		fill = blend(fill, ink, .08)
	}
	if p.contrast {
		if !enabled {
			ink = p.sub
		}
		if enabled && (pressed || ui.hovered == item.window) {
			fill, ink = p.accent, p.onAccent
		}
	}
	border := 0
	if item.state&(focus|noFocusRect) == focus || p.contrast {
		border = c.dp(2)
		c.round(0, 0, c.w, c.h, c.dp(10), p.fg)
	}
	c.round(border, border, c.w-2*border, c.h-2*border, c.dp(10)-border, fill)
	x, y := 0, 0
	if enabled && pressed {
		y = c.dp(1)
	}
	if item.window == ui.studio && c.w >= c.dp(129) {
		c.glyph("open", c.w-c.dp(21), c.h/2+y, ink)
		x = c.dp(19)
	}
	c.text(label, 0, c.w-x, y, c.h+y, 14, 500, ink, true)
}

// Subclassing observes hover only. Windows still handles mouse capture, space,
// accessibility and BN_CLICKED on the native BUTTON controls.
func (ui *loginWindow) trackButtons() {
	add := controls.NewProc("SetWindowSubclass")
	if add.Find() != nil {
		return
	}
	callback := windows.NewCallback(ui.buttonProc)
	for _, h := range []uintptr{ui.studio, ui.cancel, ui.save} {
		add.Call(h, callback, 1, 0)
	}
}

func (ui *loginWindow) buttonProc(hwnd uintptr, id uint32, w, l, _, _ uintptr) uintptr {
	switch id {
	case 0x200: // WM_MOUSEMOVE
		if ui.hovered != hwnd {
			var track struct {
				size, flags uint32
				window      uintptr
				time        uint32
			}
			track.size, track.flags, track.window = uint32(unsafe.Sizeof(track)), 2, hwnd
			if ok, _, _ := user32.NewProc("TrackMouseEvent").Call(uintptr(unsafe.Pointer(&track))); ok != 0 {
				ui.hovered = hwnd
				user32.NewProc("InvalidateRect").Call(hwnd, 0, 0)
			}
		}
	case 0x2a3, 0xa: // WM_MOUSELEAVE, WM_ENABLE
		if ui.hovered == hwnd {
			ui.hovered = 0
		}
		user32.NewProc("InvalidateRect").Call(hwnd, 0, 0)
	}
	v, _, _ := controls.NewProc("DefSubclassProc").Call(hwnd, uintptr(id), w, l)
	return v
}

func (ui *loginWindow) buttonKey(m message) bool {
	if m.id != 0x100 || (m.window != ui.hwnd && m.window != ui.studio && m.window != ui.cancel && m.window != ui.save) {
		return false
	}
	switch m.w {
	case 9: // Tab / Shift+Tab
		shift, _, _ := user32.NewProc("GetKeyState").Call(0x10)
		from := m.window
		if from == ui.hwnd {
			from = 0
		}
		next, _, _ := user32.NewProc("GetNextDlgTabItem").Call(ui.hwnd, from, (shift>>15)&1)
		if next != 0 {
			user32.NewProc("SetFocus").Call(next)
			return true
		}
	case 13:
		if m.window != ui.hwnd {
			user32.NewProc("SendMessageW").Call(m.window, 0xf5, 0, 0)
			return true
		}
	}
	return false
}
