package gateway

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
)

func catalogTestCookies() []Cookie {
	return []Cookie{{Name: "SAPISID", Value: "catalog-fixture", Path: "/", Domain: "google.com"}}
}

func TestEmptySessionStaysUnavailableAfterReload(t *testing.T) {
	g, s := testGateway(t, nil, 1)
	ss := s.sessions["acc0"]
	u, _ := url.Parse(studio + "/")
	ss.jar.items = []Cookie{{Name: "theme", Value: "blue", Domain: u.Hostname(), Path: "/", HostOnly: true}}
	ss.jar.update(slices.Clone(ss.jar.items))
	ss.jar.SetCookies(u, []*http.Cookie{{Name: "theme", Path: "/", MaxAge: -1}})
	cfg, err := g.store.Load()
	must(t, err)
	if len(cfg.Accounts[0].Cookies) != 0 || eligible(cfg.Accounts[0]) || eligible(g.Snapshot().Accounts[0]) {
		t.Fatal("empty account reentered the pool")
	}
	if !g.stateParts(accountsChanged)["accounts"].([]Account)[0].LoginRequired {
		t.Fatal("empty account was presented as signed in")
	}
	if candidates, _ := g.choose(s, Model{Name: "gemini-4-neon"}); len(candidates) != 0 {
		t.Fatal("empty account was selected")
	}
}

func TestSessionWriteRecoversAfterTransientStorageFailure(t *testing.T) {
	for _, next := range []string{"same notice", "rename", "delete"} {
		t.Run(next, func(t *testing.T) {
			g, s := testGateway(t, nil, 1)
			jar := s.sessions["acc0"].jar
			u, _ := url.Parse(studio + "/")
			must(t, g.editAccount(M{"action": "rename", "id": "acc0", "label": "before"}))
			_, err := g.store.db.Exec("CREATE TRIGGER fixture_fail BEFORE INSERT ON settings BEGIN SELECT RAISE(FAIL, 'test'); END")
			must(t, err)
			marker := []*http.Cookie{{Name: "theme", Value: "blue", Path: "/"}}
			jar.SetCookies(u, marker)
			if !jar.dirty || !slices.Equal(jar.items, g.Snapshot().Accounts[0].Cookies) {
				t.Fatal("live session and account snapshot diverged")
			}
			_, err = g.store.db.Exec("DROP TRIGGER fixture_fail")
			must(t, err)
			switch next {
			case "same notice":
				jar.SetCookies(u, marker)
				if jar.dirty {
					t.Fatal("failed to retry unchanged snapshot")
				}
			case "rename":
				must(t, g.editAccount(M{"action": "rename", "id": "acc0", "label": "after"}))
			case "delete":
				must(t, g.editAccount(M{"action": "delete", "id": "acc0"}))
				jar.SetCookies(u, marker)
			}
			cfg, err := g.store.Load()
			must(t, err)
			if next == "delete" {
				if len(cfg.Accounts) != 0 {
					t.Fatal("stale session restored deleted account")
				}
			} else if !slices.Equal(jar.items, cfg.Accounts[0].Cookies) {
				t.Fatal("latest session was not saved")
			}
		})
	}
}

func TestSessionWriteDoesNotReplaceNewerConfig(t *testing.T) {
	g, s := testGateway(t, nil, 1)
	must(t, g.editAccount(M{"action": "rename", "id": "acc0", "label": "before"}))
	newer, err := g.store.Load()
	must(t, err)
	newer.Accounts[0].Label = "other instance"
	must(t, g.store.Save(newer))
	jar := s.sessions["acc0"].jar
	u, _ := url.Parse(studio + "/")
	jar.SetCookies(u, []*http.Cookie{{Name: "theme", Value: "blue", Path: "/"}})
	cfg, err := g.store.Load()
	must(t, err)
	if jar.dirty || cfg.Accounts[0].Label != "other instance" || !slices.Equal(cfg.Accounts[0].Cookies, newer.Accounts[0].Cookies) {
		t.Fatal("late local write conflicted with another instance")
	}
}
