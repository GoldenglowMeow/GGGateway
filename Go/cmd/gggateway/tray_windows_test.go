package main

import (
	"runtime"
	"slices"
	"testing"
	"unsafe"
)

func TestTrayIconRegistrationRecovery(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(wide("STATIC"))), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer user32.NewProc("DestroyWindow").Call(hwnd)

	var registration trayRegistration
	var messages []string
	report := func(level, text string) { messages = append(messages, level) }
	var operations []uintptr
	unavailable := func(op uintptr) bool {
		operations = append(operations, op)
		// Nested TaskbarCreated must not issue another registration.
		registration.restore(hwnd, func(uintptr) bool { t.Fatal("recursive registration"); return false }, report)
		return false
	}
	registration.restore(hwnd, unavailable, report)
	registration.restore(hwnd, unavailable, report)
	if !registration.retrying || !slices.Equal(messages, []string{"WARN"}) || !slices.Equal(operations, []uintptr{0, 1, 0, 1}) {
		t.Fatalf("failed registration: retrying=%t, messages=%v, operations=%v", registration.retrying, messages, operations)
	}

	// A duplicate add can fail when the icon survived a DPI change.
	registration.restore(hwnd, func(op uintptr) bool { return op == 1 }, report)
	if registration.retrying || !slices.Equal(messages, []string{"WARN", "INFO"}) {
		t.Fatalf("did not recover by updating the icon: %+v, %v", registration, messages)
	}
	if ok, _, _ := user32.NewProc("KillTimer").Call(hwnd, trayRetryTimer); ok != 0 {
		t.Fatal("retry timer still active after recovery")
	}
	registration.restore(hwnd, func(op uintptr) bool {
		if op != 0 {
			t.Fatal("modified an icon that was just added")
		}
		return true
	}, report)
	if registration.retrying || len(messages) != 2 {
		t.Fatal("successful add started a retry or repeated the recovery log")
	}
}
