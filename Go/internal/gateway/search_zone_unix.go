//go:build !windows

package gateway

import (
	"os"
	"strings"
	"time"
)

func systemSearchZone() string {
	if name := time.Local.String(); name == "UTC" || strings.Contains(name, "/") && !strings.HasPrefix(name, "/") {
		return name
	}
	if path, err := os.Readlink("/etc/localtime"); err == nil {
		if _, name, found := strings.Cut(path, "zoneinfo/"); found && name != "" && !strings.Contains(name, "..") {
			return name
		}
	}
	return ""
}
