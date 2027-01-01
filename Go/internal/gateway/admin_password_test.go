package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func clearAdminEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GG_ADMIN_KEY_FILE", "")
	t.Setenv("GG_ADMIN_KEY", "")
}

func passwordRequest(t *testing.T, h http.Handler, action, password, next string, basic bool, code int) M {
	t.Helper()
	body, err := json.Marshal(M{"password": next})
	must(t, err)
	r := httptest.NewRequest("POST", "http://127.0.0.1/admin/"+action, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if basic {
		r.SetBasicAuth("gggateway", password)
	} else {
		r.Header.Set("Authorization", "Bearer "+password)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != code {
		t.Fatalf("admin/%s: got %d want %d", action, w.Code, code)
	}
	if (len(password) > 10 && strings.Contains(w.Body.String(), password)) || (len(next) > 10 && strings.Contains(w.Body.String(), next)) {
		t.Fatal("management credential was returned")
	}
	var result M
	must(t, json.Unmarshal(w.Body.Bytes(), &result))
	return result
}

func TestAdminPasswordRotation(t *testing.T) {
	clearAdminEnv(t)
	dir := t.TempDir()
	password, err := OpenAdminPassword(dir)
	must(t, err)
	old := password.Current()
	g, _ := testGateway(t, nil, 0)
	h := g.AdminWithPassword(password, http.NotFoundHandler())
	state := passwordRequest(t, h, "state", old, "", false, 200)
	if state["adminPasswordSource"] != "local" {
		t.Fatal("generated password is not editable")
	}
	const next = "控制台的新密码-测试 2026!🔒✨"
	passwordRequest(t, h, "password", "unauthorized", next, false, 401)
	passwordRequest(t, h, "password", g.DefaultKey(), next, false, 401)
	for _, invalid := range []string{"", "short", old, strings.Repeat("x", 257), " trailing-or-leading-spaces", "bad-newline-in-\npassword"} {
		passwordRequest(t, h, "password", old, invalid, false, 400)
	}
	if password.Current() != old {
		t.Fatal("invalid update changed password")
	}
	passwordRequest(t, h, "password", old, next, false, 200)
	passwordRequest(t, h, "state", old, "", false, 401)
	passwordRequest(t, h, "state", next, "", true, 200)
	passwordRequest(t, h, "state", next, "", false, 200)
	reopened, err := OpenAdminPassword(dir)
	must(t, err)
	if reopened.Current() != next {
		t.Fatal("new password did not survive restart")
	}
	if g.Snapshot().Keys[0].Value == "" || state["settingsVersion"] != g.state()["settingsVersion"] {
		t.Fatal("password change affected gateway preferences")
	}
	file, err := os.Stat(filepath.Join(dir, "admin.key"))
	must(t, err)
	if runtime.GOOS != "windows" && file.Mode().Perm()&0077 != 0 {
		t.Fatal("world-readable admin file")
	}
	passwordRequest(t, h, "password", next, "another-good-password", true, 200)
	passwordRequest(t, h, "state", next, "", true, 401)
}

func TestAdminPasswordReadOnlySources(t *testing.T) {
	clearAdminEnv(t)
	dir := t.TempDir()
	original, err := OpenAdminPassword(dir)
	must(t, err)
	g, _ := testGateway(t, nil, 0)
	externalFile := filepath.Join(dir, "injected.key")
	const external = "externally-provided-password"
	const env = "environment-password"
	must(t, os.WriteFile(externalFile, []byte(external+"\n"), 0600))
	t.Setenv("GG_ADMIN_KEY", env)
	for _, tc := range []struct{ path, value, source string }{
		{"", env, "env"}, {externalFile, external, "file"},
	} {
		t.Setenv("GG_ADMIN_KEY_FILE", tc.path)
		p, err := OpenAdminPassword(dir)
		must(t, err)
		if p.Current() != tc.value {
			t.Fatal("incorrect precedence")
		}
		h := g.AdminWithPassword(p, http.NotFoundHandler())
		if passwordRequest(t, h, "state", tc.value, "", false, 200)["adminPasswordSource"] != tc.source {
			t.Fatal("source mismatch")
		}
		passwordRequest(t, h, "password", tc.value, "replacement-password", false, 403)
		passwordRequest(t, h, "state", original.Current(), "", false, 401)
		if p.Current() != tc.value {
			t.Fatal("overrode managed password")
		}
	}
	clearAdminEnv(t)
	restored, err := OpenAdminPassword(dir)
	must(t, err)
	raw, err := os.ReadFile(externalFile)
	must(t, err)
	if restored.Current() != original.Current() || string(raw) != external+"\n" {
		t.Fatal("managed update wrote to a credential file")
	}
}

func TestAdminPasswordMinimum(t *testing.T) {
	for _, ch := range []string{"x", "密", "🔑"} {
		dir := t.TempDir()
		clearAdminEnv(t)
		short, valid := strings.Repeat(ch, 11), strings.Repeat(ch, 12)
		p, err := OpenAdminPassword(dir)
		must(t, err)
		if p.change(p.Current(), short) == nil {
			t.Fatal("11 characters accepted")
		}
		must(t, p.change(p.Current(), valid))
		loaded, err := OpenAdminPassword(dir)
		must(t, err)
		if loaded.Current() != valid {
			t.Fatal("12 characters did not persist")
		}
		t.Setenv("GG_ADMIN_KEY", short)
		if _, err := OpenAdminPassword(dir); err == nil {
			t.Fatal("short env password accepted")
		}
		t.Setenv("GG_ADMIN_KEY", valid)
		_, err = OpenAdminPassword(dir)
		must(t, err)
		path := filepath.Join(dir, "external")
		t.Setenv("GG_ADMIN_KEY_FILE", path)
		must(t, os.WriteFile(path, []byte(short), 0600))
		if _, err := OpenAdminPassword(dir); err == nil {
			t.Fatal("short file password accepted")
		}
		must(t, os.WriteFile(path, []byte(valid+"\n"), 0600))
		_, err = OpenAdminPassword(dir)
		must(t, err)
	}
}

func TestAdminPasswordConcurrentChangeAndIOFailure(t *testing.T) {
	clearAdminEnv(t)
	dir := t.TempDir()
	p, err := OpenAdminPassword(dir)
	must(t, err)
	old := p.Current()
	var wins atomic.Int32
	var wg sync.WaitGroup
	for _, v := range []string{"replacement-one-password", "replacement-two-password"} {
		wg.Go(func() {
			if p.change(old, v) == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	loaded, err := OpenAdminPassword(dir)
	must(t, err)
	if wins.Load() != 1 || p.Current() != loaded.Current() {
		t.Fatal("two concurrent writes accepted")
	}
	p.path = filepath.Join(dir, "missing", "admin.key")
	if p.change(p.Current(), "failure-test-replacement") == nil || p.Current() != loaded.Current() {
		t.Fatal("failed write changed active password")
	}
}

func TestTrayPublicAddress(t *testing.T) {
	for _, tc := range []struct {
		hosts []string
		want  string
	}{
		{nil, ""}, {[]string{"*.example.org"}, ""},
		{[]string{"*.example.org", "api.example.org", "other.example.org"}, "https://api.example.org"},
	} {
		if firstPublicURL(tc.hosts) != tc.want {
			t.Fatal(tc)
		}
	}
}
