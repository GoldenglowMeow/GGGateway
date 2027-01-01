package web

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/httpencoding"
	"github.com/GoldenglowMeow/GGGateway/shared"
)

//go:embed index.html *.js *.css fonts
var assets embed.FS

func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /icon.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(shared.Icon)
	})
	mux.Handle("GET /", fileServer(assets))
	return mux
}

// Release builds replace text files with gzip data at their original paths.
// Normal go builds embed the sources directly. Neither form needs a startup
// scan or an unpack directory.
func fileServer(files fs.FS) http.Handler {
	standard := http.FileServerFS(files)
	var originals sync.Map
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		contentType := httpencoding.TextType(name)
		if contentType == "" || strings.HasSuffix(r.URL.Path, "/index.html") {
			// Binary files, directories and the canonical index redirect.
			standard.ServeHTTP(w, r)
			return
		}
		f, err := files.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		// Regular files in embed.FS implement both interfaces. Directories do not.
		src, ok := f.(interface {
			io.ReadSeeker
			io.ReaderAt
		})
		if !ok {
			standard.ServeHTTP(w, r)
			return
		}
		// Avoid sniffing compressed bytes or depending on Windows file associations.
		h := w.Header()
		h.Set("Content-Type", contentType)
		var header [3]byte
		if _, err := src.ReadAt(header[:], 0); err != nil || header != [3]byte{0x1f, 0x8b, 8} {
			http.ServeContent(w, r, name, time.Time{}, src)
			return
		}
		h.Set("Vary", "Accept-Encoding")
		if httpencoding.AcceptsGzip(r) {
			info, err := f.Stat()
			if err != nil {
				http.Error(w, "asset unavailable", http.StatusInternalServerError)
				return
			}
			h.Set("Content-Encoding", "gzip")
			h.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
			http.ServeContent(w, r, name, time.Time{}, src)
			return
		}
		// Some proxies remove Accept-Encoding. Share one decode across their
		// requests, retaining only requested files and only for a short time.
		entry, ok := originals.Load(name)
		if !ok {
			// Don't retain the request URI or its query string in the cache.
			key := strings.Clone(name)
			var loaded bool
			entry, loaded = originals.LoadOrStore(key, new(original))
			if !loaded {
				time.AfterFunc(time.Minute, func() { originals.Delete(key) })
			}
		}
		plain, err := entry.(*original).read(src)
		if err != nil {
			http.Error(w, "invalid asset", http.StatusInternalServerError)
			return
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(plain))
	})
}

type original struct {
	once sync.Once
	data []byte
	err  error
}

func (o *original) read(src io.Reader) ([]byte, error) {
	o.once.Do(func() {
		z, err := gzip.NewReader(src)
		if err != nil {
			o.err = err
			return
		}
		defer z.Close()
		o.data, o.err = io.ReadAll(z)
	})
	return o.data, o.err
}
