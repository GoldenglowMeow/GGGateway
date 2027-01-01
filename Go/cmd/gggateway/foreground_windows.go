package main

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	setForeground   = user32.NewProc("SetForegroundWindow")
	grantForeground = user32.NewProc("AllowSetForegroundWindow")
	setWindowPos    = user32.NewProc("SetWindowPos")
)

const (
	topmost, normal = ^uintptr(0), ^uintptr(1) // HWND_TOPMOST, HWND_NOTOPMOST
	noSize          = 0x0001
	noMove          = 0x0002
	noZOrder        = 0x0004
	noActivate      = 0x0010
)

// Raise a newly opened desktop or sign-in window once, without stealing
// keyboard input or leaving the window pinned on top.
func showAppWindow(hwnd uintptr) {
	show := user32.NewProc("ShowWindow")
	show.Call(hwnd, 0) // The job launcher gives the helper STARTF_USESHOWWINDOW | SW_HIDE.
	show.Call(hwnd, windows.SW_SHOW)
	if ok, _, _ := setForeground.Call(hwnd); ok == 0 {
		const flags = noMove | noSize | noActivate
		setWindowPos.Call(hwnd, topmost, 0, 0, 0, 0, flags)
		setWindowPos.Call(hwnd, normal, 0, 0, 0, 0, flags)
	}
}

func allowLoginForeground(pid int) {
	grantForeground.Call(uintptr(pid))
}

type shellExecuteInfo struct {
	size, mask                        uint32
	owner                             uintptr
	verb, file, parameters, directory *uint16
	show                              int32
	instance, list                    uintptr
	class                             *uint16
	classKey                          uintptr
	hotkey                            uint32
	icon                              uintptr
	process                           windows.Handle
}

// Hand off to the user's registered browser, including an already running
// instance. Do not select an arbitrary Edge window by title or executable.
func openURL(url string) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil || err == windows.Errno(1) {
		defer windows.CoUninitialize()
	}
	const noAsync, returnProcess = 0x100, 0x40
	info := shellExecuteInfo{mask: noAsync | returnProcess, verb: wide("open"), file: wide(url), show: windows.SW_SHOWNORMAL}
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, _ := shell32.NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info)))
	if ok != 0 && info.process != 0 {
		defer windows.CloseHandle(info.process)
		if pid, err := windows.GetProcessId(info.process); err == nil {
			grantForeground.Call(uintptr(pid))
		}
	}
}
