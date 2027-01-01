// Package httpencoding shares content negotiation between the console and its API.
package httpencoding

import (
	"net/http"
	"path"
	"strconv"
	"strings"
)

// TextType is the shared allowlist for the build-time packer and file server.
func TextType(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	}
	return ""
}

// AcceptsGzip requires an explicit gzip offer. Byte ranges always use the
// original representation so their offsets match the uncompressed resource.
func AcceptsGzip(r *http.Request) bool {
	if r.Header.Get("Range") != "" {
		return false
	}
	for _, line := range r.Header.Values("Accept-Encoding") {
		for part := range strings.SplitSeq(line, ",") {
			name, rest, _ := strings.Cut(part, ";")
			if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
				continue
			}
			for param := range strings.SplitSeq(rest, ";") {
				k, v, ok := strings.Cut(param, "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
					return err == nil && q > 0 && q <= 1
				}
			}
			return true
		}
	}
	return false
}
