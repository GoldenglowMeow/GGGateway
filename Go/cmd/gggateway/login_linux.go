package main

import (
	"context"
	_ "embed"
	"os"
	"os/exec"
	"strings"
	"time"
)

//go:embed login_gtk.py
var gtkLogin string

func graphicalSession() bool {
	display := os.Getenv("DISPLAY")
	wayland := os.Getenv("WAYLAND_DISPLAY")
	return os.Geteuid() != 0 && (strings.HasPrefix(display, ":") || strings.HasPrefix(display, "unix:") || wayland != "" && !strings.Contains(wayland, ":"))
}

const desktopPython = "/usr/bin/python3"

func loginAvailable(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	// Verify the optional typelibs and the display without opening a window.
	cmd := exec.CommandContext(ctx, desktopPython, "-I", "-c", gtkLogin, "check")
	cmd.Env = loginEnvironment()
	return cmd.Run() == nil
}

func allowLoginForeground(int) {}

func loginCommand() (*exec.Cmd, error) {
	return exec.Command(desktopPython, "-I", "-c", gtkLogin, "login", studioLoginURL, regionalSuffixes), nil
}
