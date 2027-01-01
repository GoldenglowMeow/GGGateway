package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func waitProfile(t *testing.T, g *Gateway, id string) {
	t.Helper()
	g.mu.Lock()
	job := g.profiles.pending[id]
	g.mu.Unlock()
	if job != nil {
		select {
		case <-job.done:
		case <-time.After(3 * time.Second):
			t.Fatal("account sync did not finish")
		}
	}
}

func TestImportProfileWithoutStartingAPI(t *testing.T) {
	var pages, tiers atomic.Int32
	g, _ := testGateway(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/u/2/prompts/new_chat":
			pages.Add(1)
			resp := response(200, `{"QrtxK":"2","oPEP7c":"user@example.invalid"}`)
			resp.Header.Add("Set-Cookie", "theme=example; Path=/")
			return resp, nil
		case strings.HasSuffix(r.URL.Path, "/GetAiStudioBenefitTier"):
			tiers.Add(1)
			return response(200, "[1]"), nil
		default:
			t.Error("profile sync must not sign, load models or send a conversation")
			return response(500, "unexpected"), nil
		}
	}, 0)
	g.Stop()
	must(t, g.editAccount(M{"action": "import", "cookie": "SAPISID=mock-token", "index": 2}))
	a := g.Snapshot().Accounts[0]
	waitProfile(t, g, a.ID)
	cfg, err := g.store.Load()
	must(t, err)
	got := cfg.Accounts[0]
	if g.Running() || cfg.Running || got.Email != "user@example.invalid" || got.Tier != "Pro" || got.AuthUser != 2 || len(got.Cookies) != len(a.Cookies) || len(got.Models) != 0 {
		t.Fatal("import did not persist just the expected profile before API startup")
	}
	state := g.stateParts(accountsChanged)["accounts"].([]Account)[0]
	if state.Email != got.Email || state.Tier != got.Tier || len(state.Cookies) != 0 {
		t.Fatal("wrong console profile")
	}
	must(t, g.editAccount(M{"action": "refresh", "id": a.ID}))
	if pages.Load() != 2 || tiers.Load() != 2 || g.Running() {
		t.Fatal("manual refresh should update both fields without starting the API")
	}
	logs, err := g.store.history("logs")
	must(t, err)
	for _, row := range logs {
		if strings.Contains(row.Message, "user@example.invalid") || strings.Contains(row.Message, "mock-token") {
			t.Fatal("profile details in diagnostics")
		}
	}
}

func TestStartupProfileIsIndependentOfCatalogAndGeneration(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var pages atomic.Int32
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet:
			if pages.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			return response(200, `{"oPEP7c":"sync@example.invalid"}`), nil
		case strings.HasSuffix(r.URL.Path, "/GetAiStudioBenefitTier"):
			return response(200, "[1]"), nil
		case strings.HasSuffix(r.URL.Path, "/ListModels"):
			return response(200, "[[]]"), nil
		default:
			t.Error("unexpected request during startup")
			return response(500, ""), nil
		}
	}, 1)
	ready := make(chan struct{})
	go func() { g.refreshAll(s); close(ready) }()
	for _, ch := range []chan struct{}{entered, ready} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("catalog startup blocked on profile page")
		}
	}
	if g.Snapshot().Accounts[0].Tier != "Pro" {
		t.Fatal("tier not published before profile completion")
	}
	ss := s.sessions["acc0"]
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	must(t, ss.lock(ctx))
	ss.unlock()
	g.refreshAll(s) // concurrent lookups for the same login must coalesce
	cursor, _, _ := g.store.updates.since(0)
	close(release)
	waitProfile(t, g, "acc0")
	_, mask, _ := g.store.updates.since(cursor)
	if mask&accountsChanged == 0 || g.Snapshot().Accounts[0].Email != "sync@example.invalid" || ss.email != "" || ss.visit != "test" {
		t.Fatal("missing account update or modified live session")
	}
	g.refreshAll(s)
	if pages.Load() != 1 {
		t.Fatal("repeated page lookup for a known or pending profile")
	}
	must(t, g.editAccount(M{"id": "acc0", "action": "refresh"}))
	if pages.Load() != 2 {
		t.Fatal("manual refresh did not recheck email")
	}
}

func TestProfileFailureDoesNotInvalidateCatalog(t *testing.T) {
	for _, page := range []string{"timeout", "blank", "mismatched", "service"} {
		t.Run(page, func(t *testing.T) {
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					switch page {
					case "timeout":
						return nil, context.DeadlineExceeded
					case "mismatched":
						return response(200, `{"QrtxK":"3","oPEP7c":"other@example.invalid"}`), nil
					case "service":
						return response(200, `{"oPEP7c":"bot@project.gserviceaccount.com"}`), nil
					}
					return response(200, "<html></html>"), nil
				}
				if strings.HasSuffix(r.URL.Path, "/GetAiStudioBenefitTier") {
					return response(200, "[1]"), nil
				}
				return response(200, "[[]]"), nil
			}, 1)
			g.mu.Lock()
			g.config.Accounts[0].Email = "original@example.invalid"
			g.mu.Unlock()
			must(t, g.refresh(s, "acc0"))
			a := g.Snapshot().Accounts[0]
			if a.Email != "original@example.invalid" || a.AuthUser != 0 || a.Tier != "Pro" || !eligible(a) {
				t.Fatal("optional page failure affected a working account")
			}
		})
	}
}

func TestProfileRejectsRetiredLogin(t *testing.T) {
	for _, op := range []string{"import", "delete", "toggle"} {
		t.Run(op, func(t *testing.T) {
			entered, cancelled := make(chan struct{}), make(chan struct{})
			g, _ := testGateway(t, func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					if strings.HasPrefix(r.URL.Path, "/u/1/") {
						close(entered)
						<-r.Context().Done()
						close(cancelled)
						return response(200, `{"oPEP7c":"old@example.invalid"}`), nil
					}
					return response(200, `{"oPEP7c":"new@example.invalid"}`), nil
				}
				return response(200, "[2]"), nil
			}, 1)
			g.Stop()
			must(t, g.editAccount(M{"action": "import", "id": "acc0", "index": 1, "cookie": "SAPISID=old"}))
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("lookup did not start")
			}
			must(t, g.editAccount(M{"action": op, "id": "acc0", "index": 0, "cookie": "SAPISID=new"}))
			select {
			case <-cancelled:
			case <-time.After(time.Second):
				t.Fatal("old lookup was not cancelled")
			}
			waitProfile(t, g, "acc0")
			all := g.Snapshot().Accounts
			switch op {
			case "delete":
				if len(all) != 0 {
					t.Fatal("restored deleted account")
				}
			case "toggle":
				if all[0].Enabled || all[0].Email != "" {
					t.Fatal("updated disabled account")
				}
			case "import":
				if all[0].Email != "new@example.invalid" || all[0].Tier != "Ultra" {
					t.Fatal("stale login replaced the new profile")
				}
			}
		})
	}
}

func TestProfileSkipsPausedAndDisabledAccounts(t *testing.T) {
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprint("paused=", paused), func(t *testing.T) {
			g, _ := testGateway(t, func(*http.Request) (*http.Response, error) {
				t.Error("inactive account contacted upstream")
				return response(500, ""), nil
			}, 1)
			g.Stop()
			g.mu.Lock()
			g.config.Paused = paused
			g.config.Accounts[0].Enabled = paused
			g.mu.Unlock()
			must(t, g.editAccount(M{"action": "import", "id": "acc0", "cookie": "SAPISID=test"}))
			waitProfile(t, g, "acc0")
			if g.editAccount(M{"action": "refresh", "id": "acc0"}) == nil {
				t.Error("allowed a manual refresh")
			}
		})
	}
}
