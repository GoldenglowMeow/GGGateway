package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func unusedPorts(t *testing.T) (int, int) {
	t.Helper()
	l1, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer l1.Close()
	l2, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer l2.Close()
	return l1.Addr().(*net.TCPAddr).Port, l2.Addr().(*net.TCPAddr).Port
}

const portTestKey = "test-management-key"

func testPorts(t *testing.T, dual bool) (*Gateway, *HTTPServer) {
	t.Helper()
	t.Setenv("GG_MASTER_KEY", "")
	store, err := OpenStore(t.TempDir())
	must(t, err)
	t.Cleanup(func() { store.Close() })
	g, err := New(store)
	must(t, err)
	t.Cleanup(g.Close)
	o := g.Snapshot().Options
	if o.ConsolePort() != 18080 || o.Port != 18080 || o.AdminPort != 18081 || o.DualPort {
		t.Fatal("new installations must share port 18080")
	}
	o.Port, o.AdminPort = unusedPorts(t)
	o.DualPort = dual
	o.IPv6 = false
	must(t, g.Configure(o))
	h := g.Admin(portTestKey, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "console-assets") }))
	srv, err := g.ListenHTTP("127.0.0.1", 0, h)
	must(t, err)
	return g, srv
}
func portRequest(t *testing.T, port int, method, path, auth, body string, status int) string {
	t.Helper()
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), strings.NewReader(body))
	must(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+auth)
	req.Header.Set("Origin", "https://console.example.com")
	client := http.Client{Timeout: 4 * time.Second}
	res, err := client.Do(req)
	must(t, err)
	defer res.Body.Close()
	buf, err := io.ReadAll(res.Body)
	must(t, err)
	if res.StatusCode != status {
		t.Fatalf("%s %s: got %d expected %d", method, path, res.StatusCode, status)
	}
	if consoleRoute(path) && res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("API CORS on management path %s", path)
	}
	return string(buf)
}
func modelsOK(t *testing.T, g *Gateway) {
	t.Helper()
	// No accounts are configured in these tests. The async startup worker
	// publishes the built-in catalog without opening a browser or using Google.
	g.mu.Lock()
	g.current.ready = true
	g.mu.Unlock()
	port := g.Snapshot().Options.Port
	for _, path := range []string{"/v1/models", "/v1beta/models", "/proxy/api/v1/models", "/models/"} {
		if !strings.Contains(portRequest(t, port, "GET", path, g.DefaultKey(), "", 200), "pg-") {
			t.Fatal("model list missing", path)
		}
	}
}

func TestHealthOnAPIPort(t *testing.T) {
	g, _ := testPorts(t, false)
	o := g.Snapshot().Options
	check := func(status int, want string) {
		t.Helper()
		res, err := (&http.Client{Timeout: 4 * time.Second}).Get(fmt.Sprintf("http://127.0.0.1:%d/health", o.Port))
		must(t, err)
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		must(t, err)
		if res.StatusCode != status || strings.TrimSpace(string(body)) != want || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("health returned %d %q, headers %v", res.StatusCode, body, res.Header)
		}
	}
	check(503, `{"ok":false}`)
	must(t, g.Start())
	check(200, `{"ok":true}`)
	portRequest(t, o.Port, "GET", "/v1/models", "", "", 401)
	portRequest(t, o.Port, "POST", "/v1/chat/completions", "", "{}", 401)
	portRequest(t, o.Port, "POST", "/v1beta/models/demo:generateContent", "", "{}", 401)
	g.Stop()
	check(503, `{"ok":false}`)
	o.DualPort = true
	must(t, g.Configure(o))
	must(t, g.Start())
	check(200, `{"ok":true}`)
	portRequest(t, o.AdminPort, "GET", "/health", "", "", 404)
}

func TestSharedPortRoutingLifecycle(t *testing.T) {
	g, _ := testPorts(t, false)
	port := g.Snapshot().Options.Port
	if got := portRequest(t, port, "GET", "/", "", "", 200); got != "console-assets" {
		t.Fatal("console unavailable at startup")
	}
	portRequest(t, port, "POST", "/admin/state", g.DefaultKey(), "{}", 401)
	portRequest(t, port, "OPTIONS", "/admin/legacy/models", "", "", 401)
	portRequest(t, port, "GET", "/v1/models", portTestKey, "", 401)
	portRequest(t, port, "GET", "/v1/models", g.DefaultKey(), "", 503)
	portRequest(t, port, "POST", "/admin/start", portTestKey, "{}", 200)
	modelsOK(t, g)
	portRequest(t, port, "POST", "/v1/chat/completions", portTestKey, "{}", 401)
	portRequest(t, port, "POST", "/v1beta/models/test:generateContent", g.DefaultKey(), "{}", 404)
	portRequest(t, port, "OPTIONS", "/v1/chat/completions", "", "", 204)
	portRequest(t, port, "POST", "/admin/stop", portTestKey, "{}", 200)
	portRequest(t, port, "POST", "/admin/state", portTestKey, "{}", 200)
	portRequest(t, port, "GET", "/v1beta/models", g.DefaultKey(), "", 503)
	portRequest(t, port, "POST", "/admin/start", portTestKey, "{}", 200)
	modelsOK(t, g)
}

func TestSwitchPortsDuringSave(t *testing.T) {
	g, _ := testPorts(t, false)
	must(t, g.Start())
	modelsOK(t, g)
	g.mu.Lock()
	active := g.current
	g.mu.Unlock()
	o := g.Snapshot().Options
	save := func(from int, options M, want int) {
		state := g.state()
		input, err := json.Marshal(M{"version": state["settingsVersion"], "restartRun": state["runId"], "options": options})
		must(t, err)
		portRequest(t, from, "POST", "/admin/preferences", portTestKey, string(input), want)
	}
	save(o.Port, M{"dualPort": true, "adminPort": o.Port}, 400)
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port
	save(o.Port, M{"dualPort": true, "adminPort": busyPort}, 400)
	save(o.Port, M{"port": busyPort}, 400)
	if g.Snapshot().Options != o || active.ctx.Err() != nil {
		t.Fatal("port conflict invalidated the active run")
	}
	save(o.Port, M{"dualPort": true}, 200)
	if active.ctx.Err() != nil {
		t.Fatal("moving only the console interrupted API calls")
	}
	portRequest(t, o.AdminPort, "GET", "/v1/models", g.DefaultKey(), "", 404)
	portRequest(t, o.AdminPort, "POST", "/admin/state", portTestKey, "{}", 200)
	portRequest(t, o.Port, "POST", "/admin/state", portTestKey, "{}", 404)
	modelsOK(t, g)
	portRequest(t, o.AdminPort, "POST", "/admin/stop", portTestKey, "{}", 200)
	freed, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", o.Port))
	must(t, err)
	freed.Close()
	save(o.AdminPort, M{"dualPort": false}, 200)
	portRequest(t, o.Port, "POST", "/admin/state", portTestKey, "{}", 200)
	save(o.Port, M{"port": o.AdminPort}, 200)
	portRequest(t, o.AdminPort, "POST", "/admin/state", portTestKey, "{}", 200)
	stored, err := g.store.Load()
	must(t, err)
	if stored.Options.DualPort || stored.Options.ConsolePort() != o.AdminPort || stored.Running {
		t.Fatal("mode not saved")
	}
}

func TestLANAccessFollowsPortMode(t *testing.T) {
	g, srv := testPorts(t, false)
	o := g.Snapshot().Options
	// Also validate the peer on existing connections after a live switch.
	probe := func(port int, path string, want int) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+portTestKey)
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "192.168.10.8:50001"
		addr := &net.TCPAddr{IP: net.IPv4(192, 168, 10, 7), Port: port}
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, addr))
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d", path, w.Code, want)
		}
		if strings.Contains(w.Body.String(), "browserLogin") {
			t.Fatal("advertised local login to a LAN client")
		}
	}
	probe(o.Port, "/admin/state", 404)
	o.LAN = true
	must(t, g.Configure(o))
	probe(o.Port, "/admin/state", 200)
	// An ordinary LAN toggle must not expose the console through a public
	// interface. A locally terminated reverse proxy is still a local peer.
	public := httptest.NewRequest(http.MethodGet, "/", nil)
	public.RemoteAddr = "203.0.113.8:40001"
	public = public.WithContext(context.WithValue(public.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(192, 168, 10, 7), Port: o.Port}))
	publicResponse := httptest.NewRecorder()
	srv.ServeHTTP(publicResponse, public)
	if publicResponse.Code != 404 {
		t.Fatal("LAN toggle exposed management to a public peer")
	}
	probe(o.Port, "/v1/chat/completions", 401)
	o.DualPort = true
	must(t, g.Configure(o))
	probe(o.Port, "/admin/state", 404)
	probe(o.AdminPort, "/admin/state", 404)
	portRequest(t, o.AdminPort, "POST", "/admin/state", portTestKey, "{}", 200)
	o.DualPort = false
	o.LAN = false
	must(t, g.Configure(o))
	probe(o.Port, "/admin/state", 404)
	portRequest(t, o.Port, "POST", "/admin/state", portTestKey, "{}", 200)
}

func TestSharedPortCancellationDoesNotKillConsole(t *testing.T) {
	g, _ := testPorts(t, false)
	must(t, g.Start())
	modelsOK(t, g)
	addr := fmt.Sprintf("127.0.0.1:%d", g.Snapshot().Options.Port)
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	must(t, err)
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(4 * time.Second))
	// A 100 response confirms the handler is blocked reading this upload.
	_, err = fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: 1024\r\nExpect: 100-continue\r\nConnection: close\r\n\r\n", addr, g.DefaultKey())
	must(t, err)
	var header [25]byte
	_, err = io.ReadFull(conn, header[:])
	must(t, err)
	if string(header[:]) != "HTTP/1.1 100 Continue\r\n\r\n" {
		t.Fatal("upload did not reach the API")
	}
	g.Stop()
	_, err = io.ReadAll(conn)
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("stop left upload blocked")
	}
	portRequest(t, g.Snapshot().Options.Port, "POST", "/admin/state", portTestKey, "{}", 200)
}

func TestFixedConsolePortAndDockerMode(t *testing.T) {
	for _, dual := range []bool{false, true} {
		t.Run(fmt.Sprintf("dual=%v", dual), func(t *testing.T) {
			t.Setenv("GG_MASTER_KEY", "")
			store, err := OpenStore(t.TempDir())
			must(t, err)
			defer store.Close()
			g, err := New(store)
			must(t, err)
			defer g.Close()
			o := g.Snapshot().Options
			o.Port, o.AdminPort = unusedPorts(t)
			o.IPv6 = false
			must(t, g.Configure(o))
			g.Docker = true
			fixed := o.Port
			if dual {
				fixed = o.AdminPort
			}
			_, err = g.ListenHTTP("127.0.0.1", fixed, g.Admin(portTestKey, http.NotFoundHandler()))
			must(t, err)
			must(t, g.Start())
			modelsOK(t, g)
			s := g.state()
			if s["consolePort"] != fixed || s["fixedAdminPort"] != fixed {
				t.Fatal("fixed port not reported")
			}
			input, err := json.Marshal(M{"version": s["settingsVersion"], "options": M{"port": 12345, "adminPort": 34567, "dualPort": true, "lan": true}})
			must(t, err)
			portRequest(t, fixed, "POST", "/admin/preferences", portTestKey, string(input), 200)
			if g.Snapshot().Options != o {
				t.Fatal("Docker port configuration changed via web UI")
			}
			if dual {
				portRequest(t, o.Port, "POST", "/admin/state", portTestKey, "{}", 404)
			}
			g.Stop()
			portRequest(t, fixed, "POST", "/admin/state", portTestKey, "{}", 200)
		})
	}
}
