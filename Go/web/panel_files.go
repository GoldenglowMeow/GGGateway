package web

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/GoldenglowMeow/GGGateway/shared"
)

// Only used if WebView2 cannot load the in-memory responses. The mapping
// must never include the profile, application settings, or an earlier copy
// of the UI. Write only the executable's embedded public assets.
func TemporaryPanelFiles() (string, error) {
	root, err := os.MkdirTemp("", "gggateway-panel-")
	if err != nil {
		return "", err
	}
	err = fs.WalkDir(assets, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		dst := filepath.Join(root, filepath.FromSlash(name))
		if entry.IsDir() {
			return os.Mkdir(dst, 0700)
		}
		data, err := assets.ReadFile(name)
		if err != nil {
			return err
		}
		if bytes.HasPrefix(data, []byte{0x1f, 0x8b, 8}) {
			reader, e := gzip.NewReader(bytes.NewReader(data))
			if e != nil {
				return e
			}
			data, e = io.ReadAll(reader)
			reader.Close()
			if e != nil {
				return e
			}
		}
		if name == "index.html" {
			head := []byte("<head>")
			if !bytes.Contains(data, head) {
				return fmt.Errorf("panel document has no head")
			}
			data = bytes.Replace(data, head, []byte(`<head><meta http-equiv="Content-Security-Policy" content="`+PanelPolicy+`">`), 1)
		}
		return os.WriteFile(dst, data, 0600)
	})
	if err == nil {
		err = os.WriteFile(filepath.Join(root, "icon.png"), shared.Icon, 0600)
	}
	if err != nil {
		_ = os.RemoveAll(root)
		return "", err
	}
	return root, nil
}

const PanelPolicy = "default-src 'self'; connect-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; base-uri 'none'; object-src 'none'; form-action 'none'; frame-src 'none'; worker-src 'none'"
