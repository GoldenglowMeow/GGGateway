package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func openConsoleEvents(t *testing.T, addr, key string, state M, status int) *bufio.Reader {
	t.Helper()
	data, err := json.Marshal(M{"launch": state["launch"], "revision": state["revision"], "recheckAt": state["recheckAt"]})
	must(t, err)
	req, err := http.NewRequest("POST", addr+"/admin/events", bytes.NewReader(data))
	must(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Do(req)
	must(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != status {
		t.Fatalf("HTTP %d, want %d", resp.StatusCode, status)
	}
	if status != 200 {
		return nil
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || resp.Header.Get("X-Accel-Buffering") != "no" || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatal(resp.Header)
	}
	reader := bufio.NewReader(resp.Body)
	readConsoleEvent(t, reader, "ready")
	return reader
}
func readConsoleEvent(t *testing.T, r *bufio.Reader, expected string) M {
	t.Helper()
	name, err := r.ReadString('\n')
	must(t, err)
	if name != "event: "+expected+"\n" {
		t.Fatalf("wrong event %q", name)
	}
	line, err := r.ReadString('\n')
	must(t, err)
	var data M
	must(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &data))
	blank, err := r.ReadString('\n')
	must(t, err)
	if blank != "\n" {
		t.Fatal("missing SSE delimiter")
	}
	return data
}

func TestAdminEventsSnapshotGapAndBatching(t *testing.T) {
	g, _ := testGateway(t, nil, 1)
	h := g.Admin(portTestKey, http.NotFoundHandler())
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	initial := g.state()
	openConsoleEvents(t, server.URL, "wrong", initial, 401)
	openConsoleEvents(t, server.URL, portTestKey, M{"launch": "stale"}, 409)
	// An event between the initial HTTP response and the subscription is
	// caught up even when nobody was connected at the time.
	g.log("INFO", "between requests")
	r := openConsoleEvents(t, server.URL, portTestKey, initial, 200)
	v := readConsoleEvent(t, r, "patch")
	if len(v) != 3 || v["sizes"] == nil || v["activity"] == nil {
		t.Fatalf("unexpected log patch fields %v", v)
	}
	cursor := M{"launch": g.launch, "revision": v["revision"]}
	other := openConsoleEvents(t, server.URL, portTestKey, cursor, 200)
	e := Event{ID: "first", Time: time.Now().UnixMilli(), AccountID: "acc0", Model: "demo"}
	for i := 1; i <= 32; i++ {
		e.First = int64(i)
		g.publish(e)
	}
	for _, stream := range []*bufio.Reader{r, other} {
		update := readConsoleEvent(t, stream, "patch")
		if number(obj(at(update["active"], 0))["first"]) != 32 || number(obj(update["metrics"])["total"]) != 1 || update["models"] != nil || update["accounts"] != nil || update["sizes"] != nil || number(update["revision"]) <= number(v["revision"]) {
			t.Fatal("missing latest call or unrelated fields")
		}
	}
	e.mark("工具调用", "example")
	g.publish(e)
	step := readConsoleEvent(t, r, "patch")
	if len(step) != 2 || step["active"] == nil {
		t.Fatal("timeline updates must not recompute the ledger")
	}
	g.mu.Lock()
	cfg := g.config.clone()
	cfg.Accounts[0].Label = "updated"
	cfg.Options.Proxy = "http://proxy-user:test-secret@localhost:1234"
	err := g.commitLocked(cfg)
	g.mu.Unlock()
	must(t, err)
	cfgPatch := readConsoleEvent(t, r, "patch")
	raw, err := json.Marshal(cfgPatch)
	must(t, err)
	if obj(at(cfgPatch["accounts"], 0))["label"] != "updated" || bytes.Contains(raw, []byte("SAPISID")) || bytes.Contains(raw, []byte("test-secret")) || bytes.Contains(raw, []byte(g.DefaultKey())) || cfgPatch["browserLogin"] != nil || cfgPatch["remoteConsole"] != nil {
		t.Error("configuration patch was not sanitized")
	}
}

func TestAdminStreamRevocationAndShutdown(t *testing.T) {
	clearAdminEnv(t)
	key, err := OpenAdminPassword(t.TempDir())
	must(t, err)
	old := key.Current()
	g, _ := testGateway(t, nil, 0)
	h := g.AdminWithPassword(key, http.NotFoundHandler())
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	r := openConsoleEvents(t, server.URL, old, g.state(), 200)
	passwordRequest(t, h, "password", old, "new-password-1234", false, 200)
	g.log("INFO", "after password rotation")
	if _, err := r.ReadByte(); err != io.EOF {
		t.Fatalf("old session still open: %v", err)
	}
	openConsoleEvents(t, server.URL, old, g.state(), 401)

	gateway, srv := testPorts(t, false)
	addr := fmt.Sprintf("http://127.0.0.1:%d", gateway.Snapshot().Options.Port)
	r = openConsoleEvents(t, addr, portTestKey, gateway.state(), 200)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	must(t, srv.Shutdown(ctx))
	if _, err := r.ReadByte(); err != io.EOF {
		t.Fatalf("stream outlived HTTP server: %v", err)
	}
}

func TestConsoleResumeAfterClockBoundary(t *testing.T) {
	g, _ := testGateway(t, nil, 1)
	h := httptest.NewServer(g.Admin(portTestKey, http.NotFoundHandler()))
	t.Cleanup(h.Close)
	state := g.state()
	state["recheckAt"] = time.Now().Add(-time.Hour).UnixMilli()
	r := openConsoleEvents(t, h.URL, portTestKey, state, 200)
	patch := readConsoleEvent(t, r, "patch")
	if number(patch["recheckAt"]) <= time.Now().UnixMilli() || patch["stats"] == nil || patch["accounts"] == nil {
		t.Fatal("expired state was not rechecked")
	}
}

func TestConsoleStoppedStateAndMaskedKeys(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	base := g.state()
	keys := base["keys"].([]Key)
	if base["started"] == nil || len(keys) == 0 || !keys[0].Enabled || keys[0].Value != "" ||
		!strings.Contains(base["keyMasks"].(map[string]string)[keys[0].ID], "••••") {
		t.Fatal("expected a running service and a masked key")
	}
	g.Stop()
	g.mu.Lock()
	c := g.config.clone()
	c.Keys[0].Enabled = false
	err := g.commitLocked(c)
	g.mu.Unlock()
	must(t, err)
	if g.state()["started"] != nil {
		t.Fatal("CLI would report a stopped service as running")
	}
	_, changes, _ := g.store.updates.since(base["revision"].(uint64))
	patch := g.stateParts(changes)
	started, present := patch["started"]
	updated := patch["keys"].([]Key)
	if !present || started != nil || len(updated) == 0 || updated[0].Enabled || updated[0].Value != "" {
		t.Fatal("stale start time or key after a partial refresh")
	}
}
