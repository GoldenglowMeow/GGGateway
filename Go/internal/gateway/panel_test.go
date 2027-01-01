package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newDesktopTest(t *testing.T, edit func(*Options)) (*Gateway, *HTTPServer, http.Handler) {
	t.Helper()
	t.Setenv("GG_MASTER_KEY", "")
	store, e := OpenStore(t.TempDir())
	must(t, e)
	t.Cleanup(func() { store.Close() })
	c := defaults()
	c.Options.Port, c.Options.AdminPort = unusedPorts(t)
	c.Options.IPv6 = false
	c.Options.AutoCheckUpdates = false
	if edit != nil {
		edit(&c.Options)
	}
	must(t, store.Save(c))
	g, e := New(store)
	must(t, e)
	t.Cleanup(g.Close)
	t.Cleanup(g.EnablePanelLogin(t.Context(), func(context.Context, func(string, string)) (DesktopSession, error) { return DesktopSession{}, nil }, nil))
	h := g.Admin(portTestKey, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("web assets")) }))
	s, e := g.ListenDesktopHTTP("127.0.0.1", 0, h)
	must(t, e)
	return g, s, h
}

func panelPost(t *testing.T, h http.Handler, action, body string, want int) M {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "https://panel.gggateway.invalid/admin/"+action, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Native-Panel", "true")
	r.Header.Set("Origin", "https://panel.gggateway.invalid")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s got %d want %d", action, w.Code, want)
	}
	var result M
	must(t, json.Unmarshal(w.Body.Bytes(), &result))
	return result
}

func TestWindowsPanelHasNoListenerAndRecoversBusyPort(t *testing.T) {
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	must(t, e)
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	g, s, h := newDesktopTest(t, func(o *Options) { o.Port = busy })
	if len(s.sockets) != 0 || g.desktop.probeAddress() != "" {
		t.Fatal("unexpected TCP listener")
	}
	native := PanelHandler(h)
	panelPost(t, h, "state", "{}", 401)
	panelPost(t, RecoveryHandler(h), "state", "{}", 401)
	state := panelPost(t, native, "state", "{}", 200)
	if state["desktopPanel"] != true || state["webRunning"] != false || state["browserLogin"].(map[string]any)["native"] != true {
		t.Fatal("native transport missing")
	}
	panelPost(t, native, "browser-login", "{}", 200)
	panelPost(t, native, "start", "{}", 400)
	if panelPost(t, native, "state", "{}", 200)["failure"] == "" {
		t.Fatal("missing port conflict")
	}
	free, _ := unusedPorts(t)
	panelPost(t, native, "settings", fmt.Sprintf("{\"port\":%d,\"lan\":true}", free), 200)
	if panelPost(t, native, "state", "{}", 200)["failure"] != "" {
		t.Fatal("stale port conflict")
	}
	panelPost(t, native, "start", "{}", 200)
	portRequest(t, free, "POST", "/admin/state", portTestKey, "{}", 404)
	modelsOK(t, g)
	panelPost(t, native, "stop", "{}", 200)
	if len(s.sockets) != 0 {
		t.Fatal("API port not released")
	}
}

func TestPanelLoginAfterRuntimeInstallation(t *testing.T) {
	g, s, h := newDesktopTest(t, nil)
	defer s.Shutdown(t.Context())
	installed := false
	g.desktop.available = func() bool { return installed }
	panel := PanelHandler(h)
	if panelPost(t, panel, "state", "{}", 200)["browserLogin"] != nil {
		t.Fatal("login offered without the runtime")
	}
	panelPost(t, panel, "browser-login", "{}", 403)
	installed = true
	if panelPost(t, panel, "state", "{}", 200)["browserLogin"] == nil {
		t.Fatal("login did not become available after installation")
	}
	if g.desktop.allowed(httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Fatal("runtime availability should not authorize an arbitrary browser")
	}
}

func TestWindowsPanelWebConflictDoesNotBlockAPI(t *testing.T) {
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	must(t, e)
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	g, s, h := newDesktopTest(t, func(o *Options) { o.WebEnabled = true; o.DualPort = true; o.AdminPort = busy })
	native := PanelHandler(h)
	state := panelPost(t, native, "state", "{}", 200)
	if state["webFailure"] == "" || state["webRunning"] != false {
		t.Fatal("missing web conflict")
	}
	must(t, g.Start())
	modelsOK(t, g)
	o := g.Snapshot().Options
	o.AdminPort, _ = unusedPorts(t)
	must(t, g.Configure(o))
	state = panelPost(t, native, "state", "{}", 200)
	if state["webFailure"] != "" || state["webRunning"] != true || g.desktop.probeAddress() == "" {
		t.Fatal("no recovery")
	}
	portRequest(t, o.AdminPort, "POST", "/admin/state", "", "{}", 401)
	portRequest(t, o.AdminPort, "POST", "/admin/state", portTestKey, "{}", 200)
	prev := g.current
	o.AdminPort = busy
	if e := g.Configure(o); e == nil {
		t.Fatal("failed bind must roll back")
	}
	portRequest(t, g.Snapshot().Options.AdminPort, "GET", "/", "", "", 200)
	o.WebEnabled = false
	must(t, g.Configure(o))
	if s.webFailure != "" || g.current != prev || g.desktop.probeAddress() != "" {
		t.Fatal("turning off web disrupted API or left probe")
	}
	modelsOK(t, g)
}

func TestWindowsPanelIndependentLANPermissionsAndEvents(t *testing.T) {
	g, s, h := newDesktopTest(t, nil)
	o := g.Snapshot().Options
	fake := func(path string) *http.Request {
		r := httptest.NewRequest("GET", "http://192.168.10.3/"+path, nil)
		r.RemoteAddr = "192.168.10.8:45678"
		return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(192, 168, 10, 3), Port: o.Port}))
	}
	o.LAN = true
	o.WebEnabled = true
	must(t, g.Configure(o))
	if g.streamAllowed(fake("admin/events")) {
		t.Fatal("API LAN switch exposed web")
	}
	must(t, g.Start())
	portRequest(t, o.Port, "GET", "/", "", "", 200)
	o.LAN = false
	o.WebLAN = true
	must(t, g.Configure(o))
	if !g.streamAllowed(fake("admin/events")) {
		t.Fatal("web listener unavailable")
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, fake("health"))
	if w.Code != 404 {
		t.Fatalf("Web LAN exposes API %d", w.Code)
	}
	o.WebEnabled = false
	must(t, g.Configure(o))
	if g.streamAllowed(fake("admin/events")) {
		t.Fatal("existing browser stream not revoked")
	}
	if !g.streamAllowed(httptest.NewRequest("POST", "/admin/events", nil).WithContext(context.WithValue(t.Context(), panelOrigin{}, true))) {
		t.Fatal("panel SSE depends on HTTP binding")
	}
	req := httptest.NewRequest("POST", "/admin/events", strings.NewReader(fmt.Sprintf("{\"launch\":%q,\"revision\":0}", g.launch)))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	PanelHandler(h).ServeHTTP(w, req.WithContext(ctx))
	if !w.Flushed || !strings.Contains(w.Body.String(), "event: ready") {
		t.Fatal("in-process SSE did not flush")
	}
}

func TestDesktopWebRetrySharedPort(t *testing.T) {
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	must(t, e)
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	_, _, h := newDesktopTest(t, func(o *Options) { o.WebEnabled = true; o.Port = busy })
	native := PanelHandler(h)
	panelPost(t, native, "retry-web", "{}", 400)
	must(t, ln.Close())
	panelPost(t, native, "retry-web", "{}", 200)
	portRequest(t, busy, "POST", "/admin/state", "", "{}", 401)
	portRequest(t, busy, "POST", "/admin/retry-web", portTestKey, "{}", 404)
	portRequest(t, busy, "POST", "/admin/state", portTestKey, "{}", 200)
}

func TestDesktopPinnedLoopbackWebStaysPrivate(t *testing.T) {
	s := &HTTPServer{panel: true, adminHost: "127.0.0.1", fixedPort: 18080}
	o := Options{Port: 18080, LAN: true, WebLAN: true}
	r := httptest.NewRequest("GET", "http://192.168.10.3:18080/", nil)
	r.RemoteAddr = "192.168.10.8:45678"
	req := r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(192, 168, 10, 3), Port: o.Port}))
	if s.allowsConsole(req, o) {
		t.Fatal("pinned Web management exposed over API LAN socket")
	}
	s.adminHost = "0.0.0.0"
	if !s.allowsConsole(req, o) {
		t.Fatal("explicit remote bind was ignored")
	}
}

func TestCommandStatusDoesNotLoadConsoleHistory(t *testing.T) {
	g, _, handler := newDesktopTest(t, nil)
	status := func() M { return panelPost(t, PanelHandler(handler), "status", "{}", 200) }
	panelPost(t, handler, "status", "{}", 401)
	state := status()
	if state["started"] != nil || state["webRunning"] != false || state["desktopPanel"] != true {
		t.Fatal("unexpected initial state", state)
	}
	if data, _ := json.Marshal(state); len(data) > 300 {
		t.Fatalf("status snapshot contains unrelated state: %d bytes", len(data))
	} else {
		t.Logf("status snapshot %d bytes", len(data))
	}
	g.store.mu.Lock()
	loaded := g.store.indexes["calls"] != nil
	g.store.mu.Unlock()
	if loaded {
		t.Fatal("status queried history")
	}
	o := g.Snapshot().Options
	o.DualPort, o.WebEnabled = true, true
	must(t, g.Configure(o))
	must(t, g.Start())
	state = status()
	if state["started"] == nil || state["webRunning"] != true || state["webHost"] != "127.0.0.1" || int(number(state["consolePort"])) != o.AdminPort {
		t.Fatal(state)
	}
}
