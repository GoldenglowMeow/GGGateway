package web

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/fstest"
)

func TestPrecompressedAssets(t *testing.T) {
	plain := bytes.Repeat([]byte("console.log('测试');\n"), 200)
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	z.Name = "preserve-this-header.js" // A second pass through gzip would change these bytes.
	if _, err := z.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	h := fileServer(fstest.MapFS{
		"index.html":    {Data: packed.Bytes()},
		"records.js":    {Data: packed.Bytes()},
		"dev.js":        {Data: plain},
		"fonts/a.woff2": {Data: []byte("font")},
	})
	for _, tc := range []struct {
		name, method, path, accept, interval string
		status                               int
		gzip                                 bool
		want                                 []byte
	}{
		{"browser", "GET", "/records.js", "br, gzip, deflate", "", 200, true, packed.Bytes()},
		{"root", "GET", "/", "GZip; q=0.5", "", 200, true, packed.Bytes()},
		{"head", "HEAD", "/", "gzip", "", 200, true, packed.Bytes()},
		{"headIdentity", "HEAD", "/", "", "", 200, false, plain},
		{"identity", "GET", "/records.js", "", "", 200, false, plain},
		{"refused", "GET", "/", "gzip;q=0, br", "", 200, false, plain},
		{"other", "GET", "/", "br", "", 200, false, plain},
		{"range", "GET", "/records.js", "gzip", "bytes=3-24", 206, false, plain[3:25]},
		{"development", "GET", "/dev.js", "gzip", "", 200, false, plain},
		{"font", "GET", "/fonts/a.woff2", "gzip", "", 200, false, []byte("font")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Accept-Encoding", tc.accept)
			if tc.interval != "" {
				req.Header.Set("Range", tc.interval)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status || (w.Header().Get("Content-Encoding") == "gzip") != tc.gzip ||
				w.Header().Get("Content-Length") != strconv.Itoa(len(tc.want)) {
				t.Fatalf("status %d headers %v", w.Code, w.Header())
			}
			if tc.path == "/records.js" && (w.Header().Get("Content-Type") != "text/javascript; charset=utf-8" ||
				w.Header().Get("Vary") != "Accept-Encoding") {
				t.Fatalf("invalid script headers %v", w.Header())
			}
			if tc.method == http.MethodHead {
				if w.Body.Len() != 0 {
					t.Fatal("body on HEAD")
				}
			} else if !bytes.Equal(w.Body.Bytes(), tc.want) {
				t.Fatal("response does not match the selected representation")
			}
		})
	}
}

func TestAssetPaths(t *testing.T) {
	h := Handler()
	for name, status := range map[string]int{
		"/": 200, "/index.html": 301, "/app.js": 200, "/records.js": 200,
		"/style.css": 200, "/fonts/SC.woff2": 200, "/icon.png": 200,
		"/app.js.gz": 404, "/assets.go": 404, "/internal/pack/main.go": 404,
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", name, nil))
		if w.Code != status {
			t.Errorf("%s returned %d, want %d", name, w.Code, status)
		}
	}
}
