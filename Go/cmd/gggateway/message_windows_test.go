package main

import (
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Keep real frames live across a callback, even in an optimized test binary.
//
//go:noinline
func nestedWindowFrames(depth int) {
	var frame [4096]byte
	frame[0] = byte(depth)
	if depth > 0 {
		nestedWindowFrames(depth - 1)
	} else {
		runtime.GC()
	}
	runtime.KeepAlive(&frame)
}

func TestMessageAcrossWindowCallback(t *testing.T) {
	// GetMessageW handles cross-thread sends before returning a queued
	// message. Exercise that path without a desktop, WebView2 or a network.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const sent, posted, timeout = 0x8041, 0x8042, 0x8043
	inst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	wc := wndClass{name: wide("GGGatewayMessageTest"), instance: inst}
	wc.callback = windows.NewCallback(func(hwnd uintptr, id uint32, w, l uintptr) uintptr {
		if id == sent {
			nestedWindowFrames(64)
			return 42
		}
		r, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(id), w, l)
		return r
	})
	if ok, _, err := user32.NewProc("RegisterClassW").Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		t.Fatal(err)
	}
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(wc.name)), inst)
	const messageOnly = ^uintptr(2) // HWND_MESSAGE
	hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(wc.name)), 0, 0, 0, 0, 0, 0, messageOnly, 0, inst, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer user32.NewProc("DestroyWindow").Call(hwnd)
	watchdog := time.AfterFunc(10*time.Second, func() { postPanelMessage.Call(hwnd, timeout, 0, 0) })
	defer watchdog.Stop()
	go func() {
		var reply uintptr
		ok, _, _ := user32.NewProc("SendMessageTimeoutW").Call(hwnd, sent, 0, 0, 3, 5000, uintptr(unsafe.Pointer(&reply)))
		postPanelMessage.Call(hwnd, posted, reply, ok)
	}()
	var m message
	for m.next() > 0 {
		if m.window == hwnd && m.id == timeout {
			t.Fatal("lost the message queued after the nested callback")
		}
		if m.window == hwnd && m.id == posted {
			if m.w != 42 || m.l == 0 {
				t.Fatal("cross-thread callback failed", m.w, m.l)
			}
			return
		}
		m.dispatch()
	}
	t.Fatal("message loop terminated before the reply")
}
