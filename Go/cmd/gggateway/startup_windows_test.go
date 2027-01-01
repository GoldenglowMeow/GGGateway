package main

import (
	"golang.org/x/sys/windows"
	"testing"
)

func TestStartupMatchesExecutableAndDataDirectory(t *testing.T) {
	exe := `C:\App Dir\GG Gateway.exe`
	def := `C:\Users\Test\AppData\Roaming\GGGateway`
	dir := `D:\My Data\网关`
	build := func(path, d string) string {
		a := []string{path, "--no-open", "--start"}
		if d != "" {
			a = append(a, "--data", d)
		}
		return windows.ComposeCommandLine(a)
	}
	for _, tc := range []struct {
		path, d, expected string
		ok                bool
	}{
		{exe, dir, dir, true}, {exe, "", def, true}, {exe, "", dir, false},
		{exe, def, dir, false}, {`C:\Old\GG Gateway.exe`, dir, dir, false},
		{`c:\app dir\GG Gateway.exe`, dir, dir, true},
	} {
		if startupMatches(build(tc.path, tc.d), build(exe, tc.expected), def) != tc.ok {
			t.Fatal(tc)
		}
	}
}
