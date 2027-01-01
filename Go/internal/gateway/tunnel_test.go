package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTunnelExposure(t *testing.T) {
	g, _ := testGateway(t, nil, 1)
	const adminKey = "console-token"
	console := g.Admin(adminKey, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	g.mu.Lock()
	g.httpServer = &HTTPServer{console: console, server: &http.Server{}}
	g.config.Options.TunnelEnabled = true
	g.mu.Unlock()
	call := func(path, key string, status int) string {
		t.Helper()
		method := "GET"
		if strings.HasPrefix(path, "/admin") || strings.HasPrefix(path, "/_desktop") {
			method = "POST"
		}
		r := httptest.NewRequest(method, "https://api.example.org"+path, strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.routeTunnel(nil, w, r)
		if w.Code != status {
			t.Fatalf("%s got %d want %d", path, w.Code, status)
		}
		return w.Body.String()
	}
	for _, dual := range []bool{false, true} {
		g.mu.Lock()
		g.config.Options.DualPort = dual
		g.mu.Unlock()
		call("/", adminKey, 404)
		call("/admin/state", adminKey, 404)
		call("/_desktop/open", adminKey, 404)
		call("/admin/browser-login", adminKey, 404)
		if body := call("/health", "", 200); strings.TrimSpace(body) != `{"ok":true}` {
			t.Fatal("unexpected tunnel health response", body)
		}
		call("/v1/models", adminKey, 401)
		call("/v1/models", g.DefaultKey(), 200)
		call("/v1beta/models", g.DefaultKey(), 200)
	}
	g.mu.Lock()
	g.config.Options.TunnelConsole = true
	g.mu.Unlock()
	call("/", "", 200)
	call("/admin/state", g.DefaultKey(), 401)
	data := call("/admin/state", adminKey, 200)
	if !strings.Contains(data, `"viaTunnel":true`) || strings.Contains(data, `"browserLogin"`) {
		t.Fatal("remote session reported as local")
	}
	call("/admin/browser-login", adminKey, 404)
	call("/_desktop/open", adminKey, 404)
	direct := httptest.NewRequest("GET", "http://127.0.0.1/v1/models", nil)
	direct.Header.Set("X-GG-Tunnel-Origin", "true")
	if fromTunnel(direct) {
		t.Fatal("accepted forged origin header")
	}
}
func TestTunnelPreferences(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	g.stop(false)
	token := base64.StdEncoding.EncodeToString([]byte(`{"a":"test-account","s":"dGVzdA==","t":"90740b45-36b8-4efa-bbac-74ca76aafb16"}`))
	save := func(changes M) error {
		changes["version"] = g.state()["settingsVersion"]
		data, _ := json.Marshal(changes)
		return g.savePreferences(data)
	}
	if e := save(M{"options": M{"tunnelEnabled": true}}); e == nil {
		t.Fatal("enabled empty tunnel")
	}
	if e := save(M{"options": M{"tunnelConnections": 5}}); e == nil {
		t.Fatal("invalid number of connections")
	}
	if g.Snapshot().Options.TunnelProtocol != "auto" {
		t.Fatal("expected automatic protocol selection")
	}
	if e := save(M{"options": M{"tunnelProtocol": "http3"}}); e == nil {
		t.Fatal("invalid protocol accepted")
	}
	must(t, save(M{"options": M{"tunnelProtocol": "http2"}}))
	must(t, save(M{"options": M{"tunnelProtocol": "quic"}}))
	if e := save(M{"tunnelToken": "bad token"}); e == nil {
		t.Fatal("invalid token accepted")
	}
	must(t, save(M{"tunnelToken": "cloudflared tunnel run --token " + token, "options": M{"tunnelEnabled": true, "tunnelConnections": 3}}))
	data, e := json.Marshal(g.state())
	must(t, e)
	if bytes.Contains(data, []byte(token)) || bytes.Contains(data, []byte("test-account")) || bytes.Contains(data, []byte("tunnelToken")) {
		t.Fatal("credential leaked in state")
	}
	if g.Snapshot().Options.TunnelConsole || g.tunnelStatus().Phase != "idle" {
		t.Fatal("wrong defaults or active while stopped")
	}
	must(t, save(M{"options": M{"tunnelHeartbeat": false}}))
	saved, e := g.store.Load()
	must(t, e)
	if saved.TunnelToken != token || saved.Options.PreHeaderHeartbeat != HeartbeatOff || saved.Options.TunnelConnections != 3 || saved.Options.TunnelProtocol != "quic" {
		t.Fatal("saved token or configuration lost")
	}
	var encrypted []byte
	must(t, g.store.db.QueryRow("SELECT payload FROM settings WHERE id=1").Scan(&encrypted))
	if bytes.Contains(encrypted, []byte(token)) {
		t.Fatal("plaintext token on disk")
	}
	if e := save(M{"tunnelToken": ""}); e == nil {
		t.Fatal("cleared token while still enabled")
	}
	must(t, save(M{"tunnelToken": "", "options": M{"tunnelEnabled": false}}))
	if g.Snapshot().TunnelToken != "" {
		t.Fatal("token not cleared")
	}
}
func TestTunnelSSE(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := defaults().Options
		o.Heartbeat = false
		if newHeartbeat(true, false, o).next != nil || newHeartbeat(false, true, o).next != nil {
			t.Fatal("precommit outside tunnel SSE")
		}
		w := httptest.NewRecorder()
		out := &output{w: w, sse: true, stream: true}
		h := newHeartbeat(true, true, o)
		start := time.Now()
		<-h.next
		if time.Since(start) != 100*time.Second {
			t.Fatal("wrong preheader delay")
		}
		must(t, h.send(out))
		if !w.Flushed || w.Code != 200 || w.Body.String() != ": keepalive\n\n" {
			t.Fatal("missing initial comment")
		}
		<-h.next
		must(t, h.send(out))
		must(t, out.frame(M{"text": "answer"}))
		h.afterFrame()
		if h.next != nil {
			t.Fatal("disabled idle heartbeat still armed")
		}
		out.reject(fail(429, "limited"))
		if !strings.Contains(w.Body.String(), "limited") || !strings.HasSuffix(w.Body.String(), "data: [DONE]\n\n") {
			t.Fatal(w.Body.String())
		}
		o.Heartbeat = true
		o.PreHeaderHeartbeat = HeartbeatOff
		h = newHeartbeat(true, true, o)
		if h.next != nil {
			t.Fatal("idle heartbeat committed headers early")
		}
		h.afterFrame()
		start = time.Now()
		<-h.next
		if time.Since(start) != 25*time.Second {
			t.Fatal("wrong interval")
		}
		h.stop()
		fresh := httptest.NewRecorder()
		early := &output{w: fresh, sse: true, stream: true}
		early.reject(fail(429, "limited"))
		if fresh.Code != 429 {
			t.Fatal("premature HTTP 200")
		}
	})
}
