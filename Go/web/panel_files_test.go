package web

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPanelFileMappingWithBundledAssets(t *testing.T) {
	root, err := TemporaryPanelFiles()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	doc, err := os.ReadFile(filepath.Join(root, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), PanelPolicy) {
		t.Fatal("mapped panel lacks CSP")
	}
	files := regexp.MustCompile(`(?:src|href)="/([^"]+)"`).FindAllSubmatch(doc, -1)
	if len(files) < 20 {
		t.Fatal("missing embedded scripts")
	}
	h := Handler()
	for _, m := range files {
		name := string(m[1])
		local, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest("GET", "/"+name, nil))
		if response.Code != 200 || len(local) == 0 || !bytes.Equal(local, response.Body.Bytes()) {
			t.Errorf("different contents for %s", name)
		}
	}
	for _, file := range []string{"admin.key", "main.go", "tests/panel.test.cjs", ".env"} {
		if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
			t.Errorf("unexpected file: %s", file)
		}
	}
}
