package gateway

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestInitialPasswordIsPrivateAndCreateOnly(t *testing.T) {
	clearAdminEnv(t)
	dir := t.TempDir()
	for _, invalid := range []string{"12345678901", " 123456789012", "123456789012\n", string(make([]byte, 257))} {
		if SetInitialPassword(dir, invalid) == nil {
			t.Fatal("invalid initial password accepted")
		}
	}
	const value = "测试密码-words '$ + space"
	must(t, SetInitialPassword(dir, value))
	info, err := os.Stat(filepath.Join(dir, "admin.key"))
	must(t, err)
	if info.Mode().Perm()&0077 != 0 && os.PathSeparator == '/' {
		t.Fatal("unexpected permissions")
	}
	if SetInitialPassword(dir, "replacement-value") == nil {
		t.Fatal("replaced existing password")
	}
	p, err := OpenAdminPassword(dir)
	must(t, err)
	if p.Current() != value {
		t.Fatal("password changed")
	}
	must(t, p.change(value, "new-local-password"))
	t.Setenv("GG_ADMIN_KEY", "external-setting")
	if SetInitialPassword(t.TempDir(), value) == nil {
		t.Fatal("external password shadowed")
	}
}

func TestFirstRunSurvivesRestartUntilFirstSuccessfulGeneration(t *testing.T) {
	g, r := testGateway(t, func(*http.Request) (*http.Response, error) {
		return response(200, sampleStream("ok", 1)), nil
	}, 1)
	if !g.Snapshot().ShowStartup || !g.Snapshot().SetupPending {
		t.Fatal("new store did not get both welcomes")
	}
	must(t, g.AcknowledgeStartup())
	apiCall(t, g, r, "/v1/models", "")
	apiCall(t, g, r, "/v1/chat/completions", "{")
	cfg, err := g.store.Load()
	must(t, err)
	if cfg.ShowStartup || !cfg.SetupPending {
		t.Fatal("list or failed call consumed first successful generation")
	}
	if w := apiCall(t, g, r, "/v1/chat/completions", openAIRequest); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if g.stateParts(runtimeChanged)["setupPending"] != false {
		t.Fatal("SSE did not clear the guide")
	}
	must(t, g.store.clear("calls"))
	reloaded, err := g.store.Load()
	must(t, err)
	if reloaded.ShowStartup || reloaded.SetupPending {
		t.Fatal("clearing calls reenabled onboarding")
	}
}

func TestOnboardingDismissalAndOldConfig(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	h := g.Admin("test-console-password", http.NotFoundHandler())
	passwordRequest(t, h, "dismiss-setup", "invalid-auth", "", false, 401)
	if !g.Snapshot().SetupPending {
		t.Fatal("unauthenticated dismissal")
	}
	for range 2 {
		passwordRequest(t, h, "dismiss-setup", "test-console-password", "", false, 200)
	}
	cfg, err := g.store.Load()
	must(t, err)
	if cfg.SetupPending || !cfg.ShowStartup {
		t.Fatal("guide and terminal welcome must be independent")
	}
	cfg.ShowStartup = false
	must(t, g.store.Save(cfg)) // Both false fields omitted, as in an existing installation.
	old, err := g.store.Load()
	must(t, err)
	if old.ShowStartup || old.SetupPending {
		t.Fatal("guide shown on an existing installation")
	}
}
