//go:build windows

package main

import (
	"context"
	"os"
	"runtime"
	"unsafe"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
	"golang.org/x/sys/windows"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	shell32          = windows.NewLazySystemDLL("shell32.dll")
	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	notify           = shell32.NewProc("Shell_NotifyIconW")
	getMessage       = user32.NewProc("GetMessageW")
	translateMessage = user32.NewProc("TranslateMessage")
	dispatchMessage  = user32.NewProc("DispatchMessageW")
)

func wide(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }

func showError(s string) {
	if len(os.Args) == 1 {
		showActionError(s)
	}
}

// A manual tray action always has an interactive user, including after
// startup with --no-open. Leave unattended startup failures in the logs.
func showActionError(s string) {
	windows.MessageBox(0, wide(s), wide("GG Gateway"), windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}

type point struct{ x, y int32 }
type message struct {
	window   uintptr
	id       uint32
	w, l     uintptr
	time     uint32
	pos      point
	reserved uint32
}

// GetMessageW can dispatch a sent message before it writes to m. A nested
// window callback can grow the Go stack, so never pass a saved uintptr here.
func (m *message) next() int32 {
	n, _, _ := getMessage.Call(uintptr(unsafe.Pointer(m)), 0, 0, 0)
	return int32(n)
}

func (m *message) dispatch() {
	translateMessage.Call(uintptr(unsafe.Pointer(m)))
	dispatchMessage.Call(uintptr(unsafe.Pointer(m)))
}

type wndClass struct {
	style                              uint32
	callback                           uintptr
	extra, windowExtra                 int32
	instance, icon, cursor, background uintptr
	menu, name                         *uint16
}
type notifyData struct {
	size               uint32
	window             uintptr
	id, flags, message uint32
	icon               uintptr
	tip                [128]uint16
	state, mask        uint32
	info               [256]uint16
	version            uint32
	title              [64]uint16
	infoFlags          uint32
	guid               windows.GUID
	balloon            uintptr
}

func (d *notifyData) submit(operation uintptr) bool {
	ok, _, _ := notify.Call(operation, uintptr(unsafe.Pointer(d)))
	return ok != 0
}

const trayRetryTimer = 1 // The tray owns a separate HWND from the panel.

type trayRegistration struct {
	updating, retrying bool
}

func (r *trayRegistration) restore(hwnd uintptr, submit func(uintptr) bool, report func(string, string)) {
	if r.updating {
		return
	}
	r.updating = true
	defer func() { r.updating = false }()

	// TaskbarCreated can also mean a DPI change with the icon still present.
	if submit(0) || submit(1) { // NIM_ADD, NIM_MODIFY
		if r.retrying {
			r.retrying = false
			user32.NewProc("KillTimer").Call(hwnd, trayRetryTimer)
			report("INFO", "已恢复托盘图标")
		}
		return
	}
	if r.retrying {
		return
	}
	if ok, _, _ := user32.NewProc("SetTimer").Call(hwnd, trayRetryTimer, 10000, 0); ok == 0 {
		report("WARN", "无法添加托盘图标或启动重试，重新打开程序可唤起面板")
		return
	}
	r.retrying = true
	report("WARN", "暂时无法添加托盘图标，将自动重试")
}

func copyClipboard(hwnd uintptr, text string) {
	if text == "" {
		return
	}
	p, err := windows.UTF16FromString(text)
	if err != nil {
		return
	}
	size := uintptr(len(p) * 2)
	h, _, _ := kernel32.NewProc("GlobalAlloc").Call(2, size)
	if h == 0 {
		return
	}
	defer func() {
		if h != 0 {
			kernel32.NewProc("GlobalFree").Call(h)
		}
	}()
	data, _, _ := kernel32.NewProc("GlobalLock").Call(h)
	if data == 0 {
		return
	}
	kernel32.NewProc("RtlMoveMemory").Call(data, uintptr(unsafe.Pointer(&p[0])), size)
	kernel32.NewProc("GlobalUnlock").Call(h)
	ok, _, _ := user32.NewProc("OpenClipboard").Call(hwnd)
	if ok == 0 {
		return
	}
	defer user32.NewProc("CloseClipboard").Call()
	user32.NewProc("EmptyClipboard").Call()
	if v, _, _ := user32.NewProc("SetClipboardData").Call(13, h); v != 0 {
		h = 0
	}
}
func tray(ctx context.Context, g *gateway.Gateway, open func(), stop func(string), password func() string, panel *panelUI) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	reason := "托盘消息循环意外结束"
	defer func() {
		if ctx.Err() == nil {
			stop(reason)
		}
	}()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil || err == windows.Errno(1) {
		defer windows.CoUninitialize()
		panel.comReady = true
	} else {
		panel.comErr = err
	}
	panel.report = g.PanelLog
	const shutdown, ev = 0x8000, 0x8001
	var data notifyData
	var registration trayRegistration
	var menu *trayMenu
	defer releaseIcons()
	recreated, _, _ := user32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(wide("TaskbarCreated"))))
	inst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	restoreIcon := func() {
		if data.window != 0 && ctx.Err() == nil {
			data.icon = appIcon(inst, metric(windowDPI(data.window), 49))
			registration.restore(data.window, data.submit, g.PanelLog)
		}
	}
	removeIcon := func() {
		if data.window != 0 {
			data.submit(2) // NIM_DELETE while the HWND is still valid.
			data.window = 0
		}
	}
	name := wide("GGGatewayTray")
	proc := windows.NewCallback(func(hwnd uintptr, id uint32, w, l uintptr) uintptr {
		if recreated != 0 && id == uint32(recreated) {
			restoreIcon()
			return 0
		}
		switch id {
		case 0x113: // WM_TIMER
			if w == trayRetryTimer && registration.retrying {
				restoreIcon()
			}
			return 0
		case panelLogin:
			panel.caption.apply(panel.caption.pinned, w != 0)
			return 0
		case panelOpen:
			panel.show()
			return 0
		case panelReady:
			if w == panel.generation && panel.hwnd != 0 && panel.shown {
				if c := panel.controller; c != nil {
					if foreground, _, _ := user32.NewProc("GetForegroundWindow").Call(); foreground == panel.hwnd {
						c.vtbl.moveFocus.call(c.addr(), 0)
					}
				}
			}
			return 0
		case panelRetry:
			if w == panel.generation && panel.hwnd != 0 {
				panel.mapAndRetry()
			}
			return 0
		case panelReply:
			panel.deliver()
			return 0
		case panelError:
			if w == panel.generation && w != 0 {
				panel.fallback()
			}
			return 0
		case 0x2c, 0x2b: // WM_MEASUREITEM, WM_DRAWITEM
			if menu != nil && menu.handleMessage(id, l) {
				return 1
			}
		case ev:
			switch l {
			case 0x0202:
				setForeground.Call(hwnd)
				go open()
			case 0x0205:
				if menu == nil {
					menu = newTrayMenu(hwnd, inst, g.DesktopStatus())
					command := menu.show(hwnd)
					snapshot := menu.status
					menu = nil
					runTrayCommand(command, snapshot, hwnd, g, open, func() {
						panel.requestClose(func() { stop("用户在托盘选择退出") })
					}, password)
				}
			}
			return 0
		case 0x16: // WM_ENDSESSION
			if w != 0 {
				stop("Windows 会话结束")
			}
			return 0
		case 0x10:
			if ctx.Err() == nil {
				stop("托盘窗口收到关闭消息")
			}
			// A synchronous WM_CLOSE may have interrupted a WebView2 call.
			// The context watcher posts shutdown once that stack can unwind.
			return 0
		case shutdown:
			if ctx.Err() == nil {
				return 0
			}
			panel.shutdown()
			removeIcon()
			user32.NewProc("DestroyWindow").Call(hwnd)
			return 0
		case 2:
			user32.NewProc("PostQuitMessage").Call(0)
			return 0
		}
		v, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(id), w, l)
		return v
	})
	cls := wndClass{callback: proc, instance: inst, name: name}
	if v, _, _ := user32.NewProc("RegisterClassW").Call(uintptr(unsafe.Pointer(&cls))); v == 0 {
		reason = "无法注册托盘窗口"
		return
	}
	hwnd, _, _ := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, inst, 0)
	if hwnd == 0 {
		reason = "无法创建托盘窗口"
		return
	}
	data = notifyData{size: uint32(unsafe.Sizeof(data)), window: hwnd, id: 1, flags: 7, message: ev}
	copy(data.tip[:], windows.StringToUTF16("GG Gateway"))
	restoreIcon()
	defer removeIcon()
	panel.attach(hwnd, inst)
	defer panel.shutdown()
	go func() { <-ctx.Done(); postPanelMessage.Call(hwnd, shutdown, 0, 0) }()
	var m message
	for {
		if v := m.next(); v <= 0 {
			if v < 0 {
				reason = "托盘读取 Windows 消息失败"
			}
			break
		}
		m.dispatch()
	}
}
