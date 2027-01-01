package browser

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestManagedBrowserTimeoutDoesNotChangeDockerOrDesktop(t *testing.T) {
	t.Setenv("GG_CONTAINER", "")
	t.Setenv("GG_RENDERER_SOCKET", "")
	t.Setenv("GG_MANAGED", "1")
	if StartupTimeout() != 35*time.Second {
		t.Fatal("expected a longer managed cold start")
	}
	t.Setenv("GG_CONTAINER", "1")
	if StartupTimeout() != 15*time.Second {
		t.Fatal("container should use original deadline")
	}
	t.Setenv("GG_CONTAINER", "")
	t.Setenv("GG_MANAGED", "")
	if StartupTimeout() != 15*time.Second {
		t.Fatal("desktop should use original deadline")
	}
}

func TestLinuxBrowserCandidates(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("GG_MANAGED", "1")
	t.Setenv("GG_CONTAINER", "")
	t.Setenv("GG_RENDERER_SOCKET", "")
	t.Setenv("GG_BROWSER", "")
	install := func(name, script string) string {
		bin := filepath.Join(dir, name)
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
		return bin
	}
	snap := install("chromium-browser", "exec /snap/bin/chromium \"$@\"")
	if !isSnapBrowser("/snap/bin/chromium") || !isSnapBrowser(snap) || Find() != "" {
		t.Fatal("Snap shim is not a usable managed browser")
	}
	chrome := install("google-chrome-stable", "exit 1")
	alias := filepath.Join(dir, "google-chrome")
	if err := os.Symlink(chrome, alias); err != nil {
		t.Fatal(err)
	}
	shell := install("chromium-headless-shell", "exit 2")
	if got := candidates(false); !slices.Equal(got, []string{shell, alias}) || Find() != shell {
		t.Fatalf("want two distinct native candidates, got %v", got)
	}
	t.Setenv("GG_MANAGED", "")
	if got := candidates(false); !slices.Equal(got, []string{shell, alias, snap}) {
		t.Fatalf("desktop fallback %v", got)
	}
	t.Setenv("GG_BROWSER", snap)
	if got := candidates(false); !slices.Equal(got, []string{snap}) {
		t.Fatal("ignored explicit path", got)
	}
}

func TestSnapDiagnosticDoesNotIncludeUserOrHome(t *testing.T) {
	for _, raw := range []string{
		"The user private-user cannot run snap applications on this system",
		"cannot update snap namespace: cannot use invalid home directory /var/lib/private-user",
	} {
		var log startupLog
		log.Write([]byte(raw))
		if got := log.failure().Error(); !strings.Contains(got, "Snap") || strings.Contains(got, "private-user") {
			t.Fatal(got)
		}
	}
}
