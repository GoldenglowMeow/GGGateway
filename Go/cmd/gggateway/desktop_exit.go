package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
)

// A single status file survives even when the process cannot run its
// shutdown handlers. Never persist raw Win32 errors, window or account data.
type desktopExit struct {
	mu     sync.Mutex
	path   string
	reason string
}

type desktopRun struct {
	Version string    `json:"version"`
	Time    time.Time `json:"time"`
	State   string    `json:"state"`
	Reason  string    `json:"reason,omitempty"`
	Code    *int      `json:"exitCode,omitempty"`
}

func beginDesktopRun(dir string, report func(string, string)) *desktopExit {
	t := &desktopExit{path: filepath.Join(dir, "last-run.json")}
	if f, err := os.Open(t.path); err == nil {
		var prev desktopRun
		err = json.NewDecoder(io.LimitReader(f, 2048)).Decode(&prev)
		_ = f.Close()
		if err == nil && (prev.State == "running" || prev.State == "stopping") {
			report("WARN", "上次运行未记录到完整退出，可能发生了异常退出或系统关机")
		}
	}
	if !t.save("running", nil) {
		report("WARN", "无法记录本次运行状态")
	}
	return t
}

func (t *desktopExit) save(state string, code *int) bool {
	data, err := json.Marshal(desktopRun{gateway.Version, time.Now(), state, t.reason, code})
	if err != nil {
		return false
	}
	return os.WriteFile(t.path, data, 0600) == nil
}

func (t *desktopExit) stopping(reason string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reason != "" {
		return
	}
	t.reason = reason
	t.save("stopping", nil)
}

func (t *desktopExit) finishing(err error, report func(string, string)) func() {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	code, level := 0, "INFO"
	if err != nil {
		code, level = 1, "WARN"
	}
	if t.reason == "" {
		t.reason = "收到系统停止信号"
	}
	report(level, "正在退出 GG Gateway，"+t.reason)
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.save("stopped", &code)
	}
}
