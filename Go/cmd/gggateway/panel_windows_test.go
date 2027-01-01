package main

import (
	"net/http"
	"runtime"
	"testing"
	"unsafe"

	"github.com/GoldenglowMeow/GGGateway/Go/web"
	"golang.org/x/sys/windows"
)

func TestPanelCallbackABI(t *testing.T) {
	ui := &panelUI{}
	if windows.NewCallback(ui.wndProc) == 0 {
		t.Fatal("registration failed")
	}
	for _, handler := range []any{ui.created, ui.probed, ui.starting, ui.completed, ui.popup, ui.resource, ui.message, ui.failed} {
		if webCallback(&ui.callbacks, "00000000-0000-0000-C000-000000000046", handler) == nil {
			t.Fatalf("invalid callback %T", handler)
		}
	}
	for slot, offset := range map[uintptr]uintptr{
		25: unsafe.Offsetof(viewTable{}.addProcessFailed),
		29: unsafe.Offsetof(viewTable{}.executeScript),
		32: unsafe.Offsetof(viewTable{}.postWebMessageAsJSON),
		34: unsafe.Offsetof(viewTable{}.addWebMessageReceived),
		55: unsafe.Offsetof(viewTable{}.addWebResourceRequested),
		57: unsafe.Offsetof(viewTable{}.addResourceFilter),
		58: unsafe.Offsetof(viewTable{}.removeResourceFilter),
		71: unsafe.Offsetof(web3Table{}.setVirtualHostMapping),
		12: unsafe.Offsetof(controllerTable{}.moveFocus),
		23: unsafe.Offsetof(controllerTable{}.notifyPosition),
		27: unsafe.Offsetof(controller2Table{}.putBackground),
		4:  unsafe.Offsetof(panelEnvironmentTable{}.createResponse),
		5:  unsafe.Offsetof(resourceArgsTable{}.putResponse),
	} {
		if offset != slot*unsafe.Sizeof(uintptr(0)) {
			t.Fatalf("WebView2 slot %d is at %d", slot, offset)
		}
	}
}

func TestInstanceOpenByDataDirectory(t *testing.T) {
	dir := t.TempDir()
	ln, handled, err := localInstance(dir, "", true, false)
	if err != nil || handled {
		t.Fatal(err)
	}
	defer ln.Close()
	opened := make(chan struct{}, 1)
	defer serveInstance(ln, http.NotFoundHandler(), func() { opened <- struct{}{} })()
	if _, handled, e := localInstance(dir, "", true, false); !handled || e != nil {
		t.Fatal("duplicate did not activate original", e)
	}
	select {
	case <-opened:
	default:
		t.Fatal("no open command")
	}
	res, e := instanceCommand(dir, "settings")
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatal("unexpected access to settings")
	}
}

// Run against the installed COM runtime when a Windows session is available.
// The test has its own user-data folder, never shows the window, and never
// starts an HTTP server or contacts an upstream account.
func TestPanelInstalledWebView(t *testing.T) {
	if !graphicalSession() || !loginAvailable(t.Context()) {
		t.Skip("requires an interactive Windows session with WebView2")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != windows.Errno(1) {
		t.Fatal(err)
	}
	defer windows.CoUninitialize()
	defer releaseIcons()
	instance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	// The test intercepts the private messages before dispatching them to
	// this ordinary hidden window. No real tray or error dialogs are created.
	host, _, _ := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(wide("STATIC"))), uintptr(unsafe.Pointer(wide("GG Test"))), 0, 0, 0, 1, 1, 0, 0, instance, 0)
	if host == 0 {
		t.Fatal("failed to create test host")
	}
	defer user32.NewProc("DestroyWindow").Call(host)
	dir := t.TempDir()
	ui := newPanel(t.Context(), dir, web.Handler(), func() string { return "" })
	ui.attach(host, instance)
	ui.comReady = true
	ui.testHidden = true
	if !ui.register() {
		t.Fatal("register panel window")
	}
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(wide(panelClass))), instance)
	defer ui.shutdown()
	user32.NewProc("SetTimer").Call(host, 2, 30000, 0)
	defer user32.NewProc("KillTimer").Call(host, 2)
	ui.show()
	var quit bool
	var m message
	for {
		if m.next() <= 0 {
			t.Fatal("message loop ended before ready")
		}
		if m.window == host {
			switch m.id {
			case panelError, 0x113:
				t.Fatal("WebView2 failed to load the embedded UI", ui.boot.attempt, ui.boot.detail())
			case panelRetry:
				ui.mapAndRetry()
				continue
			case panelReply:
				ui.deliver()
				continue
			case panelReady:
				if ui.view == nil || !ui.shown {
					t.Fatal("missing web document")
				}
				if !systemColors().contrast {
					for _, dark := range []bool{false, true} {
						ui.setTheme(dark, "")
						for _, id := range []uint32{34, 35} {
							var color uint32
							if err := windows.DwmGetWindowAttribute(windows.HWND(ui.hwnd), id, unsafe.Pointer(&color), 4); err == nil && color != bgr(ui.bg) {
								t.Fatalf("DWM attribute %d: %x, expected %x", id, color, bgr(ui.bg))
							}
						}
					}
				}
				ui.requestClose(func() { quit = true })
				if quit || !ui.exitCheck.pending {
					t.Fatal("quit did not wait for the page to report its draft state")
				}
				continue
			}
		}
		// Avoid opening a blocking system dialog if the document fails to respond.
		if m.window == ui.hwnd && ((m.id == 0x113 && ui.exitCheck.waiting(m.w)) || (m.id == panelConfirmClose && m.w != 0)) {
			t.Fatal("the clean page did not approve the current quit query")
		}
		m.dispatch()
		if quit {
			ui.close()
			if ui.controller != nil || ui.view != nil || ui.env != nil || ui.bridge != nil || ui.hwnd != 0 {
				t.Fatal("live WebView after close")
			}
			return
		}
	}
}

func TestPanelRuntimeChangesBetweenOpens(t *testing.T) {
	ui := &panelUI{}
	for _, step := range []struct {
		version        string
		err            error
		ready, missing bool
	}{
		{"120.0.0.1", nil, true, false},
		{"", nil, false, true},
		{"121.0.0.1", nil, true, false},
		{"0.0.0.0", nil, false, true},
		{"", windows.ERROR_ACCESS_DENIED, false, false},
	} {
		missing := ui.recordRuntimeVersion(step.version, step.err)
		if missing != step.missing || ui.canLogin() != step.ready {
			t.Fatalf("probe %+v: missing=%v, available=%v", step, missing, ui.canLogin())
		}
	}
}

func TestTaskDialogPackedLayout(t *testing.T) {
	const ptr = unsafe.Sizeof(uintptr(0))
	var c taskConfig
	if unsafe.Sizeof(c) != 32+16*ptr || unsafe.Offsetof(c.parent) != 4 ||
		unsafe.Offsetof(c.buttons) != 16+6*ptr || unsafe.Sizeof(taskButton{}) != 4+ptr ||
		unsafe.Offsetof(taskButton{}.text) != 4 {
		t.Fatal("incorrect commctrl.h packed task dialog layout")
	}
}
