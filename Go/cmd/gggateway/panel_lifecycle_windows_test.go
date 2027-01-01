package main

import (
	"runtime"
	"slices"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Use a real message-only HWND and a controller that synchronously sends
// WM_CLOSE during both get_CoreWebView2 and Close. No installed WebView2 or
// interactive desktop is needed to exercise the two reentrancy paths.
func TestPanelControllerCloseReentry(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ui := &panelUI{ctx: t.Context(), generation: 1, pending: make(map[*loginCallback]uintptr)}
	inst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	wc := wndClass{callback: windows.NewCallback(ui.wndProc), instance: inst, name: wide("GGGatewayControllerTest")}
	if ok, _, err := user32.NewProc("RegisterClassW").Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		t.Fatal(err)
	}
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(wc.name)), inst)
	hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(wc.name)), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, inst, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	ui.hwnd, ui.tray = hwnd, hwnd
	defer ui.close()

	var events []string
	sendClose := func() { user32.NewProc("SendMessageW").Call(hwnd, 0x10, 0, 0) }
	ctrl := &webInterface[controllerTable]{&controllerTable{}}
	view := &webInterface[viewTable]{&viewTable{}}
	ctrl.vtbl.addRef = webMethod(windows.NewCallback(func(uintptr) uintptr { return 2 }))
	ctrl.vtbl.getView = webMethod(windows.NewCallback(func(_ uintptr, out **webInterface[viewTable]) uintptr {
		sendClose()
		nestedWindowFrames(16)
		*out = view
		events = append(events, "getView")
		return 0
	}))
	view.vtbl.getSettings = webMethod(windows.NewCallback(func(uintptr, uintptr) uintptr {
		return 0x80004005 // End initialization immediately after getView.
	}))
	ctrl.vtbl.close = webMethod(windows.NewCallback(func(uintptr) uintptr {
		sendClose()
		if ok, _, _ := user32.NewProc("IsWindow").Call(hwnd); ok == 0 {
			events = append(events, "parent destroyed during Close")
		}
		events = append(events, "close")
		return 0
	}))
	view.vtbl.release = webMethod(windows.NewCallback(func(uintptr) uintptr {
		events = append(events, "release view")
		return 0
	}))
	ctrl.vtbl.release = webMethod(windows.NewCallback(func(uintptr) uintptr {
		events = append(events, "release controller")
		return 1
	}))
	cb := webCallback(&ui.callbacks, "6c4819f3-c9b7-4260-8127-c9f5bde7f68c", ui.created)
	ui.pending[cb] = ui.generation
	webMethod(cb.table[3]).call(uintptr(unsafe.Pointer(cb)), 0, uintptr(unsafe.Pointer(ctrl)))
	if ui.hwnd != hwnd || ui.view != view || !slices.Equal(events, []string{"getView"}) {
		t.Fatalf("premature teardown during controller callback: %v", events)
	}
	var m message
	if ok, _, _ := user32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&m)), hwnd, panelRequestClose, panelRequestClose, 1); ok == 0 {
		t.Fatal("lost close request")
	}
	m.dispatch()
	if ui.hwnd != 0 || ui.view != nil || ui.controller != nil || ui.generation != 2 ||
		!slices.Equal(events, []string{"getView", "close", "release view", "release controller"}) {
		t.Fatalf("incomplete or recursive teardown: generation %d, %v", ui.generation, events)
	}
}

func TestPanelAbandonedCallbacks(t *testing.T) {
	abandoned, delayed := &loginCallback{}, &loginCallback{}
	abandoned.refs.Store(1) // COM released this callback without Invoke.
	delayed.refs.Store(2)
	ui := &panelUI{generation: 2, pending: map[*loginCallback]uintptr{abandoned: 2, delayed: 2}}
	ui.close()
	if len(ui.pending) != 1 || ui.pending[delayed] != 2 {
		t.Fatal("closed window retained an abandoned callback or dropped a live one")
	}
	// A stale completion only lends us a controller for the call. It must
	// neither be adopted nor closed from inside the completion callback.
	ctrl := &webInterface[controllerTable]{&controllerTable{}}
	closed := false
	ctrl.vtbl.close = webMethod(windows.NewCallback(func(uintptr) uintptr { closed = true; return 0 }))
	ui.created(delayed, 0, ctrl)
	if closed || ui.controller != nil {
		t.Fatal("used a stale controller")
	}
	delayed.refs.Store(1)
	ui.pruneCallbacks()
	if len(ui.pending) != 0 {
		t.Fatal("callback outlived its final COM release")
	}
}

func TestLoginControllerDetachedBeforeRelease(t *testing.T) {
	ui := &loginWindow{controller: &webInterface[controllerTable]{&controllerTable{}}, web: &webInterface[viewTable]{&viewTable{}}}
	var calls int
	release := webMethod(windows.NewCallback(func(uintptr) uintptr {
		if ui.controller == nil && ui.web == nil {
			calls++
		}
		return 0
	}))
	ui.controller.vtbl.close, ui.controller.vtbl.release, ui.web.vtbl.release = release, release, release
	ui.releaseController()
	ui.releaseController()
	if calls != 3 {
		t.Fatalf("expected one close and two releases on detached objects, got %d", calls)
	}
}
