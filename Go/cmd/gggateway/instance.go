package main

import (
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// A local, current-user-only pipe. Do not mount the full panel, accept
// parameters, or allow the pipe to launch login windows.
func serveInstance(ln net.Listener, handler http.Handler, open func()) func() {
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, MaxHeaderBytes: 8192,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			switch r.URL.Path {
			case "/admin/ping":
			case "/admin/open":
				if open == nil {
					http.NotFound(w, r)
					return
				}
				open()
			case "/admin/status", "/admin/diagnose", "/admin/start", "/admin/stop":
				r.Body = io.NopCloser(strings.NewReader("{}"))
				r.Header = http.Header{"Content-Type": {"application/json"}}
				handler.ServeHTTP(w, r)
			default:
				http.NotFound(w, r)
			}
		})}
	go func() { _ = srv.Serve(ln) }()
	return func() { _ = srv.Close() }
}
