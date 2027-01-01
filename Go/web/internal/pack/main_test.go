package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestOverlayIsReproducibleAndLossless(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"index.html", "app.js", "records.js", "style.css", "pages.css", "fonts/SC.woff2"}
	build := func() map[string]string {
		t.Helper()
		dir := t.TempDir()
		if err := pack(dir, root, files); err != nil {
			t.Fatal(err)
		}
		var overlay struct{ Replace map[string]string }
		if err := json.Unmarshal(readFile(t, filepath.Join(dir, "overlay.json")), &overlay); err != nil {
			t.Fatal(err)
		}
		return overlay.Replace
	}
	first, second := build(), build()
	for _, name := range files {
		src := filepath.Join(root, name)
		if name == "fonts/SC.woff2" {
			if first[src] != "" || second[src] != "" {
				t.Fatal("compressed an already encoded font")
			}
			continue
		}
		plain, packed := readFile(t, src), readFile(t, first[src])
		if len(packed) >= len(plain) || !bytes.Equal(packed, readFile(t, second[src])) {
			t.Fatalf("%s: ineffective or nondeterministic compression", name)
		}
		z, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(z)
		if err != nil || z.Close() != nil || !bytes.Equal(plain, got) {
			t.Fatalf("%s: decompressed bytes differ", name)
		}
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
