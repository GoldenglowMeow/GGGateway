package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDesktopRunNotesOnlyInterruptedShutdown(t *testing.T) {
	dir := t.TempDir()
	warnings := 0
	report := func(level, message string) {
		if level == "WARN" {
			warnings++
		}
	}
	first := beginDesktopRun(dir, report)
	first.stopping("shutdown")
	current := beginDesktopRun(dir, report)
	if warnings != 1 {
		t.Fatal("interruption wasn't detected")
	}
	current.stopping("tray")
	current.stopping("signal")
	closed := current.finishing(nil, report)
	closed()
	b, e := os.ReadFile(current.path)
	if e != nil {
		t.Fatal(e)
	}
	var stamp desktopRun
	if json.Unmarshal(b, &stamp) != nil || stamp.State != "stopped" || stamp.Code == nil || *stamp.Code != 0 || stamp.Reason != "tray" {
		t.Fatalf("%+v", stamp)
	}
	beginDesktopRun(dir, report)
	if warnings != 1 {
		t.Fatal("clean exit flagged")
	}
}
