package main

import (
	"math"
	"slices"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	gdi32        = windows.NewLazySystemDLL("gdi32.dll")
	controls     = windows.NewLazySystemDLL("comctl32.dll")
	getWindowDPI = user32.NewProc("GetDpiForWindow")
	getMetricDPI = user32.NewProc("GetSystemMetricsForDpi")
	loadImage    = user32.NewProc("LoadImageW")
)

type colors struct {
	card, fg, sub, line, soft, accent, tint, ink, onAccent, good, danger uint32
	dark, contrast                                                       bool
}

func systemColors() colors {
	var contrast struct {
		size, flags uint32
		scheme      *uint16
	}
	contrast.size = uint32(unsafe.Sizeof(contrast))
	user32.NewProc("SystemParametersInfoW").Call(0x42, uintptr(contrast.size), uintptr(unsafe.Pointer(&contrast)), 0)
	if contrast.flags&1 != 0 {
		get := func(index uintptr) uint32 {
			value, _, _ := user32.NewProc("GetSysColor").Call(index)
			return bgr(uint32(value))
		}
		bg, fg, action, selected := get(5), get(8), get(13), get(14)
		return colors{card: bg, fg: fg, sub: fg, line: fg, soft: bg, accent: action, tint: bg, ink: fg, onAccent: selected, good: fg, danger: fg, contrast: true}
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err == nil {
		defer k.Close()
		light, _, err := k.GetIntegerValue("AppsUseLightTheme")
		if err == nil && light == 0 {
			return desktopColors(true)
		}
	}
	return desktopColors(false)
}

func desktopColors(dark bool) colors {
	if dark {
		return colors{
			card: 0x191a1f, fg: 0xf0f2f6, sub: 0xb0b4be, line: 0x35373f, soft: 0x25262d,
			accent: 0xff87b3, tint: 0x452337, ink: 0xff9ac1, onAccent: 0x29111c,
			good: 0x5acd8b, danger: 0xff7f8e, dark: true,
		}
	}
	return colors{
		card: 0xffffff, fg: 0x15181f, sub: 0x626773, line: 0xe5e7ee, soft: 0xf3f4f8,
		accent: 0xdd2e6c, tint: 0xfcebf1, ink: 0xb52258, onAccent: 0xffffff,
		good: 0x108049, danger: 0xd6293e,
	}
}

func windowDPI(hwnd uintptr) int {
	if hwnd != 0 && getWindowDPI.Find() == nil {
		if v, _, _ := getWindowDPI.Call(hwnd); v != 0 {
			return int(v)
		}
	}
	return 96
}

func metric(dpi int, index uintptr) int {
	if getMetricDPI.Find() == nil {
		v, _, _ := getMetricDPI.Call(index, uintptr(dpi))
		return int(v)
	}
	v, _, _ := user32.NewProc("GetSystemMetrics").Call(index)
	return int(v)
}

// The EXE contains one icon group. Select the closest native size per surface.
// Do not use LR_SHARED here: the first size loaded can be reused for all DPIs.
var icons = make(map[int]uintptr)

func appIcon(instance uintptr, size int) uintptr {
	if h := icons[size]; h != 0 {
		return h
	}
	h, _, _ := loadImage.Call(instance, 1, 1, uintptr(size), uintptr(size), 0) // IMAGE_ICON
	if h == 0 {
		h, _, _ = user32.NewProc("LoadIconW").Call(0, 32512)
	} else {
		icons[size] = h
	}
	return h
}

// Each GUI process owns one UI thread. Release its icons after the window
// and the notification area have stopped using them.
func releaseIcons() {
	for size, h := range icons {
		user32.NewProc("DestroyIcon").Call(h)
		delete(icons, size)
	}
}

func setWindowIcons(hwnd, instance uintptr, dpi int) {
	send := user32.NewProc("SendMessageW")
	send.Call(hwnd, 0x80, 0, appIcon(instance, metric(dpi, 49))) // WM_SETICON, SM_CXSMICON
	send.Call(hwnd, 0x80, 1, appIcon(instance, metric(dpi, 11)))
}

func bgr(rgb uint32) uint32 { return rgb&0xff00 | (rgb&0xff)<<16 | (rgb>>16)&0xff }

type drawItem struct {
	kind, id, item, action, state uint32
	window, dc                    uintptr
	rect                          windows.Rect
	data                          uintptr
}

func nativeItem(addr uintptr) drawItem {
	var item drawItem
	kernel32.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&item)), addr, unsafe.Sizeof(item))
	return item
}

// Buffer each native control in a top-down DIB so text and rounded edges
// appear in one paint, including during hover and keyboard navigation.
type canvas struct {
	dc        uintptr
	w, h, dpi int
	px        []uint32
}

func paintItem(item drawItem, dpi int, bg uint32, draw func(*canvas)) {
	w, h := int(item.rect.Right-item.rect.Left), int(item.rect.Bottom-item.rect.Top)
	withBitmap(item.dc, w, h, dpi, func(c *canvas) {
		for i := range c.px {
			c.px[i] = bg
		}
		draw(c)
		gdi32.NewProc("BitBlt").Call(item.dc, uintptr(item.rect.Left), uintptr(item.rect.Top), uintptr(w), uintptr(h), c.dc, 0, 0, 0x00cc0020)
	})
}

func withBitmap(target uintptr, w, h, dpi int, draw func(*canvas)) {
	if w <= 0 || h <= 0 || w > 16384 || h > 4096 {
		return
	}
	dc, _, _ := gdi32.NewProc("CreateCompatibleDC").Call(target)
	if dc == 0 {
		return
	}
	defer gdi32.NewProc("DeleteDC").Call(dc)
	// BITMAPINFOHEADER: negative height selects top-down, 1 plane, 32 bpp.
	header := [10]uint32{40, uint32(w), uint32(-h), 1 | 32<<16}
	var data *uint32
	bitmap, _, _ := gdi32.NewProc("CreateDIBSection").Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&data)), 0, 0)
	if bitmap == 0 {
		return
	}
	defer gdi32.NewProc("DeleteObject").Call(bitmap)
	if data == nil {
		return
	}
	old, _, _ := gdi32.NewProc("SelectObject").Call(dc, bitmap)
	defer gdi32.NewProc("SelectObject").Call(dc, old)
	c := canvas{dc, w, h, dpi, unsafe.Slice(data, w*h)}
	draw(&c)
}

func (c *canvas) dp(value int) int { return dp(c.dpi, value) }

func (c *canvas) icon(handle uintptr, x, y, size int) {
	user32.NewProc("DrawIconEx").Call(c.dc, uintptr(x), uintptr(y), handle, uintptr(size), uintptr(size), 0, 0, 3)
}

func fillRect(dc uintptr, rect windows.Rect, color uint32) {
	brush, _, _ := gdi32.NewProc("CreateSolidBrush").Call(uintptr(bgr(color)))
	if brush != 0 {
		user32.NewProc("FillRect").Call(dc, uintptr(unsafe.Pointer(&rect)), brush)
		gdi32.NewProc("DeleteObject").Call(brush)
	}
}

func (c *canvas) round(x, y, w, h, r int, fill uint32) {
	r = min(r, w/2, h/2)
	for j := max(0, y); j < min(y+h, c.h); j++ {
		dy := float64(max(y+r-j, j+1-y-h+r, 0)) - 0.5
		for i := max(0, x); i < min(x+w, c.w); i++ {
			dx := float64(max(x+r-i, i+1-x-w+r, 0)) - 0.5
			k := j*c.w + i
			if dx > 0 && dy > 0 {
				c.px[k] = blend(c.px[k], fill, float64(r)+.5-math.Hypot(dx, dy))
			} else {
				c.px[k] = fill
			}
		}
	}
}

// Each icon is drawn in a 20-unit square centered at (x,y).
func (c *canvas) glyph(name string, x, y int, color uint32) {
	s := float64(c.dpi) / 96
	stroke := func(x1, y1, x2, y2 float64) {
		ax, ay := float64(x)+(x1-10)*s, float64(y)+(y1-10)*s
		bx, by := float64(x)+(x2-10)*s, float64(y)+(y2-10)*s
		dx, dy := bx-ax, by-ay
		d := dx*dx + dy*dy
		if d == 0 {
			return
		}
		radius := .82*s + .5
		for j := max(int(min(ay, by)-radius), 0); j < min(int(max(ay, by)+radius)+1, c.h); j++ {
			for i := max(int(min(ax, bx)-radius), 0); i < min(int(max(ax, bx)+radius)+1, c.w); i++ {
				u, v := float64(i)+.5-ax, float64(j)+.5-ay
				t := min(1.0, max(0.0, (u*dx+v*dy)/d))
				k := j*c.w + i
				c.px[k] = blend(c.px[k], color, radius-math.Hypot(u-t*dx, v-t*dy))
			}
		}
	}
	path := func(points ...float64) {
		for i := 2; i < len(points); i += 2 {
			stroke(points[i-2], points[i-1], points[i], points[i+1])
		}
	}
	arc := func(cx, cy, r, from, to float64) {
		for i := 0; i < 36; i++ {
			a, b := from+(to-from)*float64(i)/36, from+(to-from)*float64(i+1)/36
			stroke(cx+r*math.Cos(a), cy+r*math.Sin(a), cx+r*math.Cos(b), cy+r*math.Sin(b))
		}
	}
	switch name {
	case "open":
		path(6, 14, 14, 6)
		path(6, 6, 14, 6, 14, 14)
	case "console":
		path(4, 3.5, 16, 3.5, 17.5, 5, 17.5, 13, 16, 14.5, 4, 14.5, 2.5, 13, 2.5, 5, 4, 3.5)
		path(10, 14.5, 10, 17)
		path(7, 17, 13, 17)
	case "copy":
		path(8, 7, 16, 7, 17, 8, 17, 16, 16, 17, 8, 17, 7, 16, 7, 8, 8, 7)
		path(4, 13, 3, 12, 3, 4, 4, 3, 12, 3, 13, 4)
	case "lan":
		path(7, 2.5, 13, 2.5, 13, 7, 7, 7, 7, 2.5)
		path(10, 7, 10, 10.5)
		path(4.5, 13.5, 4.5, 10.5, 15.5, 10.5, 15.5, 13.5)
		path(2, 13.5, 7, 13.5, 7, 17.5, 2, 17.5, 2, 13.5)
		path(13, 13.5, 18, 13.5, 18, 17.5, 13, 17.5, 13, 13.5)
	case "globe":
		arc(10, 10, 7.7, 0, 2*math.Pi)
		path(2.5, 10, 17.5, 10)
		path(10, 2.5, 7.8, 5.5, 6.9, 10, 7.8, 14.5, 10, 17.5, 12.2, 14.5, 13.1, 10, 12.2, 5.5, 10, 2.5)
	case "lock":
		arc(10, 6.8, 3.8, math.Pi, 2*math.Pi)
		path(6.2, 6.8, 6.2, 9)
		path(13.8, 6.8, 13.8, 9)
		path(5, 9, 15, 9, 16.3, 10.3, 16.3, 16, 15, 17.3, 5, 17.3, 3.7, 16, 3.7, 10.3, 5, 9)
		path(10, 12, 10, 14.3)
	case "key":
		arc(13, 7, 4.4, 0, 2*math.Pi)
		path(10, 10, 3, 17)
		path(5, 15, 7, 17)
	case "power":
		arc(10, 10.5, 6.8, -1.03, math.Pi+1.03)
		path(10, 2, 10, 9)
	case "exit":
		path(9, 3, 4, 3, 3, 4, 3, 16, 4, 17, 9, 17)
		path(8, 10, 17, 10)
		path(13, 6, 17, 10, 13, 14)
	}
}

func createUIFont(name string, height, weight int) uintptr {
	font, _, _ := gdi32.NewProc("CreateFontW").Call(uintptr(-height), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(wide(name))))
	return font
}

// GDI silently substitutes missing typefaces. Reject a substitution
// that cannot draw the requested characters, especially private-use icons.
func firstTypeface(sample string, names ...string) string {
	dc, _, _ := gdi32.NewProc("CreateCompatibleDC").Call(0)
	if dc == 0 {
		return ""
	}
	defer gdi32.NewProc("DeleteDC").Call(dc)
	text, err := windows.UTF16FromString(sample)
	if err != nil || len(text) <= 1 {
		return ""
	}
	glyphs := make([]uint16, len(text)-1)
	for _, name := range names {
		font := createUIFont(name, 14, 400)
		if font == 0 {
			continue
		}
		old, _, _ := gdi32.NewProc("SelectObject").Call(dc, font)
		count, _, _ := gdi32.NewProc("GetGlyphIndicesW").Call(dc, uintptr(unsafe.Pointer(&text[0])), uintptr(len(glyphs)), uintptr(unsafe.Pointer(&glyphs[0])), 1)
		gdi32.NewProc("SelectObject").Call(dc, old)
		gdi32.NewProc("DeleteObject").Call(font)
		if count == uintptr(len(glyphs)) && !slices.Contains(glyphs, uint16(0xffff)) {
			return name
		}
	}
	return ""
}

var uiTypeface = sync.OnceValue(func() string {
	if name := firstTypeface("G登", "Microsoft YaHei UI", "Microsoft YaHei", "Noto Sans SC", "Microsoft JhengHei UI", "SimSun"); name != "" {
		return name
	}
	return "Microsoft YaHei UI"
})

func (c *canvas) text(s string, left, right, top, bottom, size, weight int, ink uint32, center bool) {
	c.textWithFont(uiTypeface(), s, left, right, top, bottom, size, weight, ink, center)
}

func (c *canvas) textWithFont(face, s string, left, right, top, bottom, size, weight int, ink uint32, center bool) {
	if right <= left || s == "" {
		return
	}
	font := createUIFont(face, c.dp(size), weight)
	if font != 0 {
		defer gdi32.NewProc("DeleteObject").Call(font)
		old, _, _ := gdi32.NewProc("SelectObject").Call(c.dc, font)
		defer gdi32.NewProc("SelectObject").Call(c.dc, old)
	}
	gdi32.NewProc("SetBkMode").Call(c.dc, 1)
	gdi32.NewProc("SetTextColor").Call(c.dc, uintptr(bgr(ink)))
	box := windows.Rect{Left: int32(left), Top: int32(top), Right: int32(right), Bottom: int32(bottom)}
	flags := uintptr(0x8024 | 0x800) // DT_END_ELLIPSIS | DT_SINGLELINE | DT_VCENTER | DT_NOPREFIX
	if center {
		flags |= 1
	}
	user32.NewProc("DrawTextW").Call(c.dc, uintptr(unsafe.Pointer(wide(s))), ^uintptr(0), uintptr(unsafe.Pointer(&box)), flags)
}
