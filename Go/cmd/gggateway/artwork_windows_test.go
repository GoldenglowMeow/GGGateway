package main

import (
	"testing"
	"unsafe"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
	"golang.org/x/sys/windows"
)

func TestWindowsDesktopCallbacks(t *testing.T) {
	ui := &loginWindow{}
	if windows.NewCallback(ui.buttonProc) == 0 {
		t.Fatal("failed to register toolbar callback")
	}
	if unsafe.Sizeof(uintptr(0)) == 8 {
		for _, abi := range []struct {
			name      string
			got, want uintptr
		}{
			{"DRAWITEMSTRUCT", unsafe.Sizeof(drawItem{}), 64},
			{"MEASUREITEMSTRUCT", unsafe.Sizeof(measureItem{}), 32},
			{"SHELLEXECUTEINFOW", unsafe.Sizeof(shellExecuteInfo{}), 112},
		} {
			if abi.got != abi.want {
				t.Errorf("%s size = %d, want %d", abi.name, abi.got, abi.want)
			}
		}
	}
}

func TestLoginToolbarScaling(t *testing.T) {
	for _, dpi := range []int{96, 120, 144, 168, 192, 240, 288} {
		for _, width := range []int{338, 360, 382, 399, 400, 480, 615, 616, 740, 930, 1470} {
			w := dp(dpi, width)
			bar := layoutForWidth(w, dpi)
			for _, r := range []windows.Rect{bar.status, bar.studio, bar.cancel, bar.save} {
				if r.Left < 0 || r.Right > int32(w) || r.Top < 0 || int(r.Bottom) >= bar.height || int(r.Bottom-r.Top) < dp(dpi, 32) {
					t.Fatalf("clipped control at %d dpi width %d: %+v", dpi, width, bar)
				}
			}
			if bar.status.Bottom > bar.studio.Top && bar.status.Right > bar.studio.Left ||
				bar.studio.Right >= bar.cancel.Left || bar.cancel.Right >= bar.save.Left || int(bar.studio.Right-bar.studio.Left) < dp(dpi, 112) {
				t.Fatalf("overlapping or truncated controls at %d dpi width %d: %+v", dpi, width, bar)
			}
		}
	}
}

func TestTrayStatusAndActions(t *testing.T) {
	for _, test := range []struct {
		status        gateway.DesktopStatus
		label, action string
	}{
		{gateway.DesktopStatus{}, "未运行", "启动服务"},
		{gateway.DesktopStatus{Running: true, Starting: true}, "启动中", "停止服务"},
		{gateway.DesktopStatus{Running: true, HasKey: true}, "运行中", "停止服务"},
		{gateway.DesktopStatus{Running: true, Starting: true, Paused: true}, "已暂停", "停止服务"},
	} {
		m := trayMenu{status: test.status, rows: menuRows(test.status)}
		if s, _ := m.stateText(); s != test.label {
			t.Fatalf("status = %q, want %q", s, test.label)
		}
		if !m.rows[trayHeader-1].disabled || m.rows[trayPower-1].label != test.action || m.rows[trayCopyKey-1].disabled == test.status.HasKey {
			t.Fatal(m.rows)
		}
		for i, r := range m.rows {
			if int(r.command) != i+1 {
				t.Fatalf("row %d does not match command %d", i, r.command)
			}
		}
	}
}
