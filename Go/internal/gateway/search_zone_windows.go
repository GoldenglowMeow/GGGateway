package gateway

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Go's time.Local reports "Local" on Windows. The system ICU library can
// resolve the IANA identifier, including zones that share a UTC offset.
func systemSearchZone() string {
	for _, dll := range []string{"icu.dll", "icuin.dll"} {
		proc := windows.NewLazySystemDLL(dll).NewProc("ucal_getDefaultTimeZone")
		if proc.Find() != nil {
			continue
		}
		var id [128]uint16
		var status int32
		n, _, _ := proc.Call(uintptr(unsafe.Pointer(&id[0])), uintptr(len(id)), uintptr(unsafe.Pointer(&status)))
		if status > 0 || n == 0 || n >= uintptr(len(id)) {
			continue
		}
		name := windows.UTF16ToString(id[:n])
		if _, err := time.LoadLocation(name); name != "" && name != "Local" && err == nil {
			return name
		}
	}
	return ""
}
