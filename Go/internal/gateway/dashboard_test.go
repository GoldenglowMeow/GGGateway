package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Exercise the same JSON boundary used by the embedded console, including
// intentionally omitted fields such as the proxy credentials and existing keys.
func dashboardRequest(t *testing.T, g *Gateway, action string, query M, want int) M {
	t.Helper()
	buf, err := json.Marshal(query)
	must(t, err)
	req := httptest.NewRequest(http.MethodPost, "/admin/"+action, bytes.NewReader(buf))
	req.Header.Set("Authorization", "Bearer console-test")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.Admin("console-test", http.NotFoundHandler()).ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("admin/%s: HTTP %d, wanted %d: %s", action, w.Code, want, w.Body.String())
	}
	var result M
	must(t, json.Unmarshal(w.Body.Bytes(), &result))
	return result
}

func TestDashboardCaptureSortBeforePagination(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	now := time.Now().UnixMilli()
	lim := Limits{Days: 7, MB: 1, Enabled: true}
	for i, size := range []int{900, 200, 600, 300, 1500, 2000} {
		v := Event{ID: fmt.Sprint(i), Time: now + int64(i), Duration: int64(100 + i), Protocol: "OpenAI", AccountID: "a", Account: "First", Data: M{"response": strings.Repeat("a", size)}}
		if i == 4 {
			v.AccountID = "b"
			v.Account = "Second"
		}
		if i == 5 {
			v.Protocol = "Gemini"
		}
		must(t, g.store.append("captures", v, lim))
	}
	for _, sort := range []struct{ key, dir, want string }{
		{"size", "desc", "2"}, {"size", "asc", "3"}, {"total", "desc", "2"}, {"time", "asc", "1"},
	} {
		r := dashboardRequest(t, g, "records", M{"kind": "captures", "account": "a", "protocol": "OpenAI", "sort": sort.key, "direction": sort.dir, "limit": 1, "offset": 1}, 200)
		rows := arr(r["items"])
		if len(rows) != 1 || str(obj(rows[0])["id"]) != sort.want || obj(rows[0])["data"] != nil || number(r["before"]) != 2 || number(obj(r["stats"])["total"]) != 4 || len(obj(r["accounts"])) != 2 || number(r["bytes"]) < 2000 {
			t.Fatalf("sort %s/%s: %+v", sort.key, sort.dir, r)
		}
	}
}
func TestDashboardClearLaunchMixedStorage(t *testing.T) {
	for _, warm := range []bool{false, true} {
		t.Run(fmt.Sprintf("warm=%v", warm), func(t *testing.T) {
			g, _ := testGateway(t, nil, 0)
			s := g.store
			must(t, s.clear("logs"))
			if warm {
				_, e := s.history("logs")
				must(t, e)
			}
			for i, launch := range []string{"old", g.launch, "old", g.launch} {
				v := Event{ID: fmt.Sprint(i), Launch: launch, Time: time.Now().UnixMilli() + int64(i), Source: []string{"App", "HTTP", "Session", "App"}[i], Protocol: "INFO", Message: "log entry"}
				must(t, s.append("logs", v, Limits{Days: 7, MB: 1, Enabled: i < 2}))
			}
			dashboardRequest(t, g, "clear", M{"kind": "logs"}, 400)
			dashboardRequest(t, g, "clear", M{"kind": "logs", "launch": "old"}, 200)
			r := dashboardRequest(t, g, "records", M{"kind": "logs", "launch": "current", "sources": A{"HTTP"}}, 200)
			if len(arr(r["items"])) != 1 || len(obj(r["launches"])) != 1 || len(obj(r["sources"])) != 2 {
				t.Fatalf("unexpected result %+v", r)
			}
			if n := s.bytes["logs"]; n <= 0 || len(s.temporary["logs"]) != 1 || n != s.temporary["logs"][0].ByteSize {
				t.Fatalf("temporary budget drifted: %d", n)
			}
			if n := number(obj(s.sizes()["logs"])["count"]); n != 1 {
				t.Fatalf("disk count = %d", n)
			}
			s.mu.Lock()
			delete(s.indexes, "logs")
			s.mu.Unlock()
			rows, err := s.history("logs")
			must(t, err)
			if len(rows) != 2 || rows[0].Launch != g.launch || rows[1].Launch != g.launch {
				t.Fatal("deleted launch survived index reload")
			}
			dashboardRequest(t, g, "clear", M{"kind": "logs", "all": true}, 200)
			rows, err = s.history("logs")
			must(t, err)
			if len(rows) != 0 {
				t.Fatal("clear all retained logs")
			}
		})
	}
}

func TestDashboardPreferencesAtomicAndMasked(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	g.mu.Lock()
	g.config.Options.Proxy = "http://user:examplepassword@localhost:8123"
	g.mu.Unlock()
	old := g.Snapshot()
	view := dashboardRequest(t, g, "state", M{}, 200)
	text, _ := json.Marshal(view)
	if strings.Contains(string(text), old.Keys[0].Value) || strings.Contains(string(text), "examplepassword") {
		t.Fatal("unmasked credential returned")
	}
	ver := str(view["settingsVersion"])
	if ver == "" || obj(view["keyMasks"])[old.Keys[0].ID] == nil {
		t.Fatal("no key mask or version")
	}
	patch := M{"version": ver, "options": M{"retry": true, "retryMs": 258}, "keys": A{M{"id": old.Keys[0].ID, "name": "Renamed", "enabled": false}}}
	dashboardRequest(t, g, "preferences", patch, 400)
	if c := g.Snapshot(); c.Options != old.Options || c.Keys[0] != old.Keys[0] {
		t.Fatal("failed key edit changed settings")
	}
	patch["keys"] = A{M{"id": old.Keys[0].ID, "name": "Renamed", "enabled": true}, M{"name": "Second", "value": "demo-value", "enabled": true}}
	patch["quota"] = M{"Ultra": M{"pg-gemini-4-neon": M{"maxRequests": 100, "maxTokens": -2}}}
	dashboardRequest(t, g, "preferences", patch, 400)
	if c := g.Snapshot(); c.Options != old.Options || len(c.Keys) != 1 {
		t.Fatal("invalid quota partially saved")
	}
	patch["quota"] = M{"Ultra": M{"pg-gemini-4-neon": M{"maxRequests": 101, "maxTokens": 15500000}}}
	dashboardRequest(t, g, "preferences", patch, 200)
	c := g.Snapshot()
	if c.Options.Proxy != old.Options.Proxy || !c.Options.Retry || c.Options.RetryMS != 258 || len(c.Keys) != 2 || c.Keys[0].Name != "Renamed" || c.Keys[0].Value != old.Keys[0].Value || c.Quota["Ultra"]["pg-gemini-4-neon"].Requests != 101 {
		t.Fatal("saved preferences mismatch")
	}
	dashboardRequest(t, g, "preferences", M{"version": ver, "options": M{"retryMs": 0}}, 400)
	if g.Snapshot().Options.RetryMS != 258 {
		t.Fatal("stale draft overwrote preferences")
	}
}

func TestPreferencesConfirmOnlyTheCurrentRun(t *testing.T) {
	g, _ := testPorts(t, false)
	original := g.Snapshot().Options
	stopped := g.state()
	if stopped["runId"] != "" {
		t.Fatal("stale run on stopped server")
	}
	patch := M{"version": stopped["settingsVersion"], "options": M{"ipv6": !original.IPv6}}
	must(t, g.Start())
	conflict := dashboardRequest(t, g, "preferences", patch, 409)
	first := str(conflict["restartRun"])
	if first == "" || first != g.state()["runId"] || g.Snapshot().Options != original {
		t.Fatal("stale save restarted or changed the listener")
	}
	patch["restartRun"] = first
	g.Stop()
	must(t, g.Start())
	conflict = dashboardRequest(t, g, "preferences", patch, 409)
	if conflict["restartRun"] == first || g.Snapshot().Options != original {
		t.Fatal("accepted consent for a previous run")
	}
	patch["restartRun"] = conflict["restartRun"]
	dashboardRequest(t, g, "preferences", patch, 200)
	if g.Snapshot().Options.IPv6 == original.IPv6 || g.state()["runId"] == conflict["restartRun"] {
		t.Fatal("no restart after confirmation")
	}
}
