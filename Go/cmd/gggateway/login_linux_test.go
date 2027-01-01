package main

import (
	"os"
	"strings"
	"testing"
)

func TestDesktopLoginEnvironment(t *testing.T) {
	for _, name := range []string{"DISPLAY", "WAYLAND_DISPLAY", "SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY", "GG_CONTAINER", "GG_RENDERER_SOCKET"} {
		t.Setenv(name, "")
	}
	if desktopEnvironment() {
		t.Fatal("headless process reported a desktop")
	}
	t.Setenv("DISPLAY", "other-host:1")
	if desktopEnvironment() {
		t.Fatal("remote display accepted")
	}
	t.Setenv("DISPLAY", ":0")
	if os.Geteuid() != 0 && !desktopEnvironment() {
		t.Fatal("local display rejected")
	}
	for _, name := range []string{"SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY", "GG_CONTAINER", "GG_RENDERER_SOCKET"} {
		t.Setenv(name, "1")
		if desktopEnvironment() {
			t.Errorf("%s allowed native login", name)
		}
		t.Setenv(name, "")
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if os.Geteuid() != 0 && !desktopEnvironment() {
		t.Fatal("Wayland display rejected")
	}
	t.Setenv("GG_ADMIN_KEY", "not-for-child")
	t.Setenv("WEBVIEW2_USER_DATA_FOLDER", "unrelated-profile")
	t.Setenv("WEBKIT_INSPECTOR_SERVER", "not-for-child")
	for _, entry := range loginEnvironment() {
		if strings.HasPrefix(entry, "GG_") || strings.HasPrefix(entry, "WEBVIEW2_") || strings.HasPrefix(entry, "WEBKIT_INSPECTOR_") {
			t.Error("private configuration passed into login helper")
		}
	}
}
