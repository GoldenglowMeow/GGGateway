package main

import (
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsCaptionPin(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ui := &panelUI{}
	p := &ui.caption
	if windows.NewCallback(p.buttonProc) == 0 {
		t.Fatal("caption callback")
	}
	if !graphicalSession() {
		t.Skip("requires a Windows desktop session")
	}
	defer releaseIcons()
	instance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	wc := wndClass{callback: windows.NewCallback(ui.wndProc), instance: instance, name: wide("GGGatewayTestCaption")}
	if ok, _, _ := user32.NewProc("RegisterClassW").Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		t.Fatal("register test window")
	}
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(wc.name)), instance)
	hwnd, _, _ := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(wc.name)), uintptr(unsafe.Pointer(wide("GG Gateway"))), 0x02cf0000, 100, 100, 600, 400, 0, 0, instance, 0)
	if hwnd == 0 {
		t.Fatal("create hidden panel")
	}
	ui.hwnd = hwnd
	defer ui.close()
	p.attach(hwnd, instance)
	if !p.custom || p.menu == 0 {
		t.Fatal("caption controls unavailable")
	}
	setWindowPos.Call(hwnd, 0, 0, 0, 0, 0, noMove|noSize|noActivate|noZOrder|frameChanged)
	ui.layout()
	first := p.buttons
	check := func(top, pinned bool) {
		t.Helper()
		style, _, _ := user32.NewProc("GetWindowLongW").Call(hwnd, ^uintptr(19)) // GWL_EXSTYLE
		if (style&8 != 0) != top {
			t.Fatalf("WS_EX_TOPMOST is %t, want %t", style&8 != 0, top)
		}
		flags, _, _ := user32.NewProc("GetMenuState").Call(p.menu, pinCommand, 0)
		if uint32(flags) == 0xffffffff || (flags&8 != 0) != pinned {
			t.Fatal("system menu out of sync")
		}
		for i, h := range first {
			parent, _, _ := user32.NewProc("GetParent").Call(h)
			style, _, _ := user32.NewProc("GetWindowLongW").Call(h, ^uintptr(15)) // GWL_STYLE
			if parent != hwnd || style&0x50000000 != 0x50000000 || h != p.buttons[i] {
				t.Fatalf("button %d is no longer a visible child of the panel", i)
			}
			var label [32]uint16
			user32.NewProc("GetWindowTextW").Call(h, uintptr(unsafe.Pointer(&label[0])), uintptr(len(label)))
			want, _ := captionAction(i, pinned, false)
			if windows.UTF16ToString(label[:]) != want {
				t.Fatalf("button %d missing label %q", i, want)
			}
			var rect windows.Rect
			user32.NewProc("GetWindowRect").Call(h, uintptr(unsafe.Pointer(&rect)))
			pt := point{rect.Left, rect.Top}
			user32.NewProc("ScreenToClient").Call(hwnd, uintptr(unsafe.Pointer(&pt)))
			if pt.x != int32(p.bar.left(i)) || pt.y != 0 || int(rect.Right-rect.Left) != p.bar.pitch || int(rect.Bottom-rect.Top) != p.bar.height {
				t.Fatalf("button %d misplaced: %+v, %+v", i, pt, rect)
			}
		}
	}
	click := func() {
		t.Helper()
		user32.NewProc("SendMessageW").Call(first[captionPin], 0xf5, 0, 0) // BM_CLICK
		var m message
		if ok, _, _ := user32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&m)), hwnd, 0x112, 0x112, 1); ok == 0 || m.w != pinCommand {
			t.Fatal("missing pin command")
		}
		user32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&m)))
	}
	check(false, false)
	click()
	check(true, true)
	p.apply(p.pinned, true) // temporarily yield to the sign-in window
	check(false, true)
	p.apply(p.pinned, false)
	check(true, true)
	setWindowPos.Call(hwnd, 0, 60, 30, 360, 600, noActivate|noZOrder)
	check(true, true)
	click()
	check(false, false)
	ui.close()
	for _, h := range first {
		if ok, _, _ := user32.NewProc("IsWindow").Call(h); ok != 0 {
			t.Fatal("button outlived the panel")
		}
	}
}
