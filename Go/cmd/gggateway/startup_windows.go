package main

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const runName = "GGGateway"

type windowsStartup struct{ dir string }

func desktopStartup(dir string) gateway.StartupSetting { return windowsStartup{dir: dir} }

func (s windowsStartup) command() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir, err := filepath.Abs(s.dir)
	if err != nil {
		return "", err
	}
	return windows.ComposeCommandLine([]string{exe, "--no-open", "--start", "--data", dir}), nil
}

func startupMatches(previous, expected, defaultDir string) bool {
	if previous == "" || expected == "" {
		return false
	}
	a, err := windows.DecomposeCommandLine(previous)
	if err != nil {
		return false
	}
	b, err := windows.DecomposeCommandLine(expected)
	if err != nil || len(b) != 5 || (len(a) != 3 && len(a) != 5) {
		return false
	}
	if !strings.EqualFold(filepath.Clean(a[0]), filepath.Clean(b[0])) || a[1] != "--no-open" || a[2] != "--start" {
		return false
	}
	if len(a) == 3 {
		return defaultDir != "" && strings.EqualFold(filepath.Clean(defaultDir), b[4])
	}
	return a[3] == "--data" && strings.EqualFold(filepath.Clean(a[4]), b[4])
}

func (s windowsStartup) matches(previous string) (bool, error) {
	if previous == "" {
		return false, nil
	}
	expected, err := s.command()
	if err != nil {
		return false, err
	}
	var fallback string
	if root, err := os.UserConfigDir(); err == nil {
		fallback = filepath.Join(root, "GGGateway")
	}
	return startupMatches(previous, expected, fallback), nil
}

// Reading the console must work with read-only registry access, even if the
// application has never created its startup entry.
func startupCommand() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer k.Close()
	value, _, err := k.GetStringValue(runName)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	return value, err
}

func (s windowsStartup) Enabled() (bool, error) {
	previous, err := startupCommand()
	if previous == "" || err != nil {
		return false, err
	}
	enabled, err := s.matches(previous)
	if !enabled && err == nil {
		return false, gateway.ErrStartupMismatch
	}
	return enabled, err
}

func (s windowsStartup) SetEnabled(enable bool) (func() error, error) {
	previous, err := startupCommand()
	if err != nil {
		return nil, err
	}
	current, err := s.matches(previous)
	if err != nil || enable == current {
		return nil, err
	}
	var next string
	if enable {
		next, err = s.command()
		if err != nil {
			return nil, err
		}
	}
	if err := writeStartup(next); err != nil {
		return nil, err
	}
	return func() error { return writeStartup(previous) }, nil
}

func writeStartup(command string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if command != "" {
		return k.SetStringValue(runName, command)
	}
	if err := k.DeleteValue(runName); !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}
