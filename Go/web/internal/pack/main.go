// Command pack creates a temporary go build overlay for release builds.
// The embedded paths stay unchanged. Only the gzip representation is linked.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/httpencoding"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: go run ./web/internal/pack <temporary directory>")
	}
	dir, err := filepath.Abs(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	// Follow the package's go:embed patterns.
	cmd := exec.Command("go", "list", "-mod=readonly", "-json=Dir,EmbedFiles", "./web")
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		log.Fatal(err)
	}
	var pkg struct {
		Dir        string
		EmbedFiles []string
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		log.Fatal(err)
	}
	if err := pack(dir, pkg.Dir, pkg.EmbedFiles); err != nil {
		log.Fatal(err)
	}
}

func pack(dir, root string, files []string) error {
	replace := make(map[string]string)
	var buf bytes.Buffer
	z, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return err
	}
	for _, name := range files {
		if httpencoding.TextType(name) == "" {
			continue
		}
		src := filepath.Join(root, name)
		plain, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		buf.Reset()
		z.Reset(&buf)
		if _, err := z.Write(plain); err != nil {
			return err
		}
		if err := z.Close(); err != nil {
			return err
		}
		if buf.Len() >= len(plain) {
			continue
		}
		dst := filepath.Join(dir, name+".gz")
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, buf.Bytes(), 0644); err != nil {
			return err
		}
		replace[src] = dst
	}
	if len(replace) == 0 {
		return fmt.Errorf("no web assets were compressed")
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "overlay.json"), overlay, 0644)
}
