package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func loginTest(t *testing.T, open func(context.Context) (DesktopSession, error)) (*Gateway, http.Handler) {
	t.Helper()
	t.Setenv("GG_MASTER_KEY", "")
	store, err := OpenStore(t.TempDir())
	must(t, err)
	t.Cleanup(func() { store.Close() })
	g, err := New(store)
	must(t, err)
	t.Cleanup(g.Close)
	// A saved login may start a profile check even before the API is running.
	g.mu.Lock()
	g.profiles.standby = localSigner{}
	g.transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return response(200, "[]"), nil
	})
	g.config.Accounts = []Account{{ID: "acc0", Label: "acc0", Enabled: true, Cookies: []Cookie{{Name: "SAPISID", Value: "acc0", Path: "/", Domain: "google.com"}}}}
	g.mu.Unlock()
	closeDesktop, err := g.EnableDesktopLogin(t.Context(), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 18081}, func(ctx context.Context, _ func(string, string)) (DesktopSession, error) { return open(ctx) })
	must(t, err)
	t.Cleanup(closeDesktop)
	return g, g.Admin("test-key", http.NotFoundHandler())
}

const testOrigin = "http://127.0.0.1:18081"

func loginRequest(ctx context.Context, h http.Handler, op string, req M, modify func(*http.Request)) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(req)
	dest := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 18081}
	r := httptest.NewRequestWithContext(context.WithValue(ctx, http.LocalAddrContextKey, dest), "POST", testOrigin+"/admin/"+op, strings.NewReader(string(raw)))
	r.RemoteAddr = "127.0.0.1:50043"
	r.Header.Set("Authorization", "Bearer test-key")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", testOrigin)
	if modify != nil {
		modify(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func localProbe(t *testing.T, g *Gateway, op, origin string, status int) M {
	t.Helper()
	req, err := http.NewRequest("GET", "http://"+g.desktop.address+"/desktop/"+op, nil)
	must(t, err)
	req.Header.Set("Origin", origin)
	res, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	must(t, err)
	defer res.Body.Close()
	if res.StatusCode != status {
		t.Fatalf("probe %s status %d, want %d", op, res.StatusCode, status)
	}
	if status != 200 {
		if res.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("untrusted origin was allowed")
		}
		return nil
	}
	if res.Header.Get("Access-Control-Allow-Origin") != origin || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("invalid desktop probe headers")
	}
	var obj M
	must(t, json.NewDecoder(res.Body).Decode(&obj))
	if obj["instance"] != g.desktop.instance {
		t.Fatal("instance mismatch")
	}
	return obj
}
func testTicket(t *testing.T, g *Gateway) string {
	t.Helper()
	return str(localProbe(t, g, "ticket", testOrigin, 200)["ticket"])
}

func TestBrowserLoginRequiresSeparateLocalProof(t *testing.T) {
	var opened atomic.Int32
	g, h := loginTest(t, func(context.Context) (DesktopSession, error) { opened.Add(1); return DesktopSession{}, nil })
	w := loginRequest(t.Context(), h, "state", M{}, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), g.desktop.instance) || strings.Contains(w.Body.String(), "ticket") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "connect-src 'self' http://"+g.desktop.address) {
		t.Fatal("missing or unsafe desktop discovery")
	}
	if localProbe(t, g, "check", testOrigin, 200)["ticket"] != nil {
		t.Fatal("check issued ticket")
	}
	for _, origin := range []string{"", "null", "https://example.com", "http://localhost:18080", "http://127.0.0.1:18081.evil.example"} {
		localProbe(t, g, "ticket", origin, 404)
	}
	token := testTicket(t, g)
	for _, tamper := range []func(*http.Request){
		func(r *http.Request) { r.RemoteAddr = "192.168.10.11:33554" },
		func(r *http.Request) { r.Header.Add("Forwarded", "for=192.168.1.25") },
		func(r *http.Request) { r.Header.Add("X-Forwarded-Host", "localhost") },
		func(r *http.Request) { r.Header.Add("Via", "proxy") },
		func(r *http.Request) { r.Header.Set("Origin", "null") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		func(r *http.Request) { r.Host = "example.org" },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Del("Authorization") },
	} {
		state := loginRequest(t.Context(), h, "state", M{}, tamper)
		if strings.Contains(state.Body.String(), "browserLogin") {
			t.Fatal("discovery advertised to remote client")
		}
		res := loginRequest(t.Context(), h, "browser-login", M{"ticket": token}, tamper)
		if res.Code != 403 && res.Code != 401 {
			t.Fatalf("forbidden request got %d", res.Code)
		}
	}
	// A plain SSH tunnel can preserve the loopback address, Host and Origin.
	// Information returned by /state alone must never suffice to open a window.
	for _, token := range []string{"", "not-a-ticket", g.desktop.instance} {
		res := loginRequest(t.Context(), h, "browser-login", M{"ticket": token}, nil)
		if res.Code != 403 {
			t.Fatalf("bad proof accepted, status %d", res.Code)
		}
	}
	g.desktop.mu.Lock()
	g.desktop.expires = time.Now().Add(-time.Second)
	g.desktop.mu.Unlock()
	if loginRequest(t.Context(), h, "browser-login", M{"ticket": token}, nil).Code != 403 || opened.Load() != 0 {
		t.Fatal("expired ticket opened a window")
	}
	token = testTicket(t, g)
	cancelled := loginRequest(t.Context(), h, "browser-login", M{"ticket": token, "id": "acc0"}, nil)
	if cancelled.Code != 200 || !strings.Contains(cancelled.Body.String(), "cancelled") || loginRequest(t.Context(), h, "browser-login", M{"ticket": token}, nil).Code != 403 || opened.Load() != 1 {
		t.Fatal("cancel or one-shot handling failed")
	}
	if g.Snapshot().Accounts[0].Cookies[0].Value != "acc0" {
		t.Fatal("cancellation replaced credentials")
	}
}
func TestDesktopLoginOnlyAfterConfirmation(t *testing.T) {
	var session DesktopSession
	g, h := loginTest(t, func(context.Context) (DesktopSession, error) { return session, nil })
	session.Cookies = []Cookie{
		{Domain: ".google.com", Path: "/", Name: "SAPISID", Value: "new-test-value"},
		{Domain: "accounts.google.com", Path: "/", Name: "unrelated", Value: "not-for-studio", HostOnly: true},
	}
	for _, raw := range []string{"https://accounts.google.com/", "http://aistudio.google.com", "https://aistudio.google.com.example.com", "https://aistudio.google.com/u/10000/", "https://other@aistudio.google.com/"} {
		session.URL = raw
		if loginRequest(t.Context(), h, "browser-login", M{"ticket": testTicket(t, g), "id": "acc0"}, nil).Code != 400 {
			t.Error("allowed non-studio result", raw)
		}
	}
	session.URL = "https://aistudio.google.com/u/2/prompts/new_chat"
	w := loginRequest(t.Context(), h, "browser-login", M{"ticket": testTicket(t, g), "id": "acc0", "index": 7, "cookie": "SAPISID=forged"}, nil)
	a := g.Snapshot().Accounts[0]
	if w.Code != 200 || a.AuthUser != 2 || len(a.Cookies) != 1 || a.Cookies[0].Value != "new-test-value" || a.Label != "acc0" || strings.Contains(w.Body.String(), "new-test-value") {
		t.Fatal("invalid sign-in result or leaked a credential")
	}
	session.URL = "https://aistudio.google.com/prompts/new_chat?authuser=3"
	w = loginRequest(t.Context(), h, "browser-login", M{"ticket": testTicket(t, g), "label": "Work"}, nil)
	entries := g.Snapshot().Accounts
	if w.Code != 200 || len(entries) != 2 || entries[1].AuthUser != 3 || entries[1].Label != "Work" {
		t.Fatal("could not add new account")
	}
}
func TestLoginCancelledOnDisconnect(t *testing.T) {
	started := make(chan struct{})
	g, h := loginTest(t, func(ctx context.Context) (DesktopSession, error) {
		close(started)
		<-ctx.Done()
		return DesktopSession{}, ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	token := testTicket(t, g)
	done := make(chan struct{})
	go func() {
		defer close(done)
		loginRequest(ctx, h, "browser-login", M{"ticket": token, "id": "acc0"}, nil)
	}()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("login did not start")
	}
	if g.editAccount(M{"id": "acc0", "action": "delete"}) == nil {
		t.Fatal("deleted account during login")
	}
	if loginRequest(t.Context(), h, "browser-login", M{"ticket": testTicket(t, g)}, nil).Code != 409 {
		t.Fatal("allowed concurrent login")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("window not released on disconnect")
	}
	must(t, g.editAccount(M{"id": "acc0", "action": "rename", "label": "Edited"}))
}
func TestNoBrowserLoginInServerMode(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	h := g.Admin("test-key", http.NotFoundHandler())
	if loginRequest(t.Context(), h, "browser-login", M{}, nil).Code != 403 {
		t.Fatal("server accepted login")
	}
	open := func(context.Context, func(string, string)) (DesktopSession, error) {
		return DesktopSession{}, errors.New("must not start")
	}
	if _, err := g.EnableDesktopLogin(t.Context(), &net.TCPAddr{IP: net.IPv4zero, Port: 18081}, open); err == nil {
		t.Fatal("wildcard listener accepted")
	}
	g.Docker = true
	if _, err := g.EnableDesktopLogin(t.Context(), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 18081}, open); err == nil {
		t.Fatal("Docker accepted")
	}
}

func TestLoginVerificationMovesWithConsole(t *testing.T) {
	g, h := loginTest(t, func(context.Context) (DesktopSession, error) { return DesktopSession{}, nil })
	ticket := testTicket(t, g)
	g.desktop.setAdminPort(18082)
	localProbe(t, g, "check", testOrigin, 404)
	localProbe(t, g, "check", "http://127.0.0.1:18082", 200)
	g.desktop.setAdminPort(18081)
	if loginRequest(t.Context(), h, "browser-login", M{"ticket": ticket}, nil).Code != 403 {
		t.Fatal("login ticket survived a console port change")
	}
}

func TestDesktopLoginRecordsProgressBeforeWindowCloses(t *testing.T) {
	g, h := loginTest(t, func(context.Context) (DesktopSession, error) { return DesktopSession{}, nil })
	started := make(chan struct{})
	done := make(chan struct{})
	g.desktop.open = func(ctx context.Context, report func(string, string)) (DesktopSession, error) {
		report("INFO", "重定向 #6 · accounts.youtube.com")
		close(started)
		<-ctx.Done()
		return DesktopSession{}, ctx.Err()
	}
	ticket := testTicket(t, g)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	go func() {
		defer close(done)
		loginRequest(ctx, h, "browser-login", M{"ticket": ticket, "label": "private-label"}, nil)
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("login did not open")
	}
	checkLogs := func(want string) {
		t.Helper()
		w := loginRequest(t.Context(), h, "records", M{"kind": "logs", "sources": A{"网页登录"}}, nil)
		contents := w.Body.String()
		if w.Code != 200 || !strings.Contains(contents, want) || strings.Contains(contents, "private-label") || strings.Contains(contents, ticket) {
			t.Fatal("missing or unsafe login diagnostics")
		}
	}
	checkLogs("accounts.youtube.com")
	cancel()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("login did not close")
	}
	checkLogs("取消登录")
}

func TestCookieBindingDiagnosticsWithoutLeakingSecrets(t *testing.T) {
	var session DesktopSession
	g, h := loginTest(t, func(context.Context) (DesktopSession, error) { return session, nil })
	session.URL = "https://aistudio.google.com/prompts/new_chat"
	session.Cookies = []Cookie{
		{Domain: ".google.com", Path: "/", Name: "SAPISID", Value: "secret-sapisid-val"},
		{Domain: ".google.com", Path: "/", Name: "__Secure-1PSIDTS", Value: "secret-ts1-val"},
	}
	w := loginRequest(t.Context(), h, "browser-login", M{"ticket": testTicket(t, g), "id": "acc0"}, nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	logsResp := loginRequest(t.Context(), h, "records", M{"kind": "logs", "sources": A{"网页登录"}}, nil).Body.String()
	if !strings.Contains(logsResp, "__Secure-1PSIDTS(已签发)") || !strings.Contains(logsResp, "__Secure-1PSIDRTS(未签发)") ||
		strings.Contains(logsResp, "secret-sapisid-val") || strings.Contains(logsResp, "secret-ts1-val") || strings.Contains(logsResp, "检测到设备绑定刷新凭证") {
		t.Fatalf("unexpected unbound login diagnostics: %s", logsResp)
	}

	session.Cookies = append(session.Cookies, Cookie{
		Domain: "accounts.google.com", Path: "/", Name: "__Secure-1PSIDRTS", Value: "secret-rts1-val", HostOnly: true,
	})
	w = loginRequest(t.Context(), h, "browser-login", M{"ticket": testTicket(t, g), "id": "acc0"}, nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	logsResp = loginRequest(t.Context(), h, "records", M{"kind": "logs", "sources": A{"网页登录"}}, nil).Body.String()
	if !strings.Contains(logsResp, "__Secure-1PSIDRTS(已签发)") || !strings.Contains(logsResp, "检测到设备绑定刷新凭证") ||
		strings.Contains(logsResp, "secret-rts1-val") {
		t.Fatalf("unexpected bound login diagnostics: %s", logsResp)
	}
}
