package tunnel

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHeaderConversionAndIngress(t *testing.T) {
	var handled int
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled++
		if r.Header.Get("Authorization") != "Bearer current" || r.Header.Get("X-GG-Tunnel-Origin") != "" || r.Header.Get(upgradeHeader) != "" {
			t.Error("wrong forwarded headers")
		}
		if r.URL.RawQuery != "alt=sse" || r.URL.Path != "/v1/chat/completions" {
			t.Error("lost request target")
		}
		w.Header().Set("Retry-After", "15")
		w.Header().Set("CF-Cloudflared-Response-Meta", "invalid")
		w.WriteHeader(429)
	}))
	c.apply([]byte(`{"version":1,"config":{"ingress":[{"hostname":"gateway.test","path":"^/v1/chat/","service":"http://127.0.0.1:18080"},{"service":"http_status:404"}]}}`))
	check := func(host, path, serialized string, registered bool, want int) http.Header {
		t.Helper()
		r := httptest.NewRequest("POST", "https://"+host+path, nil)
		r.Header.Set(requestHeaders, serialized)
		r.Header.Set("X-GG-Tunnel-Origin", "forged")
		w := httptest.NewRecorder()
		c.proxy(w, r, registered)
		if w.Code != want {
			t.Fatalf("expected %d, got %d", want, w.Code)
		}
		return w.Header()
	}
	path := "/v1/%63hat/completions?alt=sse"
	check("gateway.test", path, "", false, 503)
	check("bad.test", path, "", true, 404)
	check("gateway.test", "/v1/%2e%2e/admin/state", "", true, 404)
	check("gateway.test", path, "invalid", true, 400)
	pair := func(k, v string) string {
		return base64.RawStdEncoding.EncodeToString([]byte(k)) + ":" + base64.RawStdEncoding.EncodeToString([]byte(v))
	}
	check("gateway.test", path, pair("Authorization", "broken\r\nX-Test: a"), true, 400)
	check("gateway.test", path, pair("X-Test", strings.Repeat("x", 65536)), true, 431)
	h := check("gateway.test", path, pair("Authorization", "Bearer current")+";"+pair(upgradeHeader, "control-stream"), true, 429)
	if handled != 1 || h.Get(metaHeader) != originMeta || h.Get(responseHeaders) != pair("Retry-After", "15") {
		t.Fatal("header or route mismatch", h)
	}
}

func TestSharedQuotaAndUnauthenticatedBody(t *testing.T) {
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	c.apply([]byte(`{"version":1,"config":{"ingress":[{"service":"http://localhost:18080"}]}}`))
	c.budget.Store(maxTotalBody - 3)
	b := &limitedBody{ReadCloser: io.NopCloser(strings.NewReader("abc")), client: c}
	_, err := io.ReadAll(b)
	must(t, err)
	b2 := &limitedBody{ReadCloser: io.NopCloser(strings.NewReader("extra")), client: c}
	_, err = io.ReadAll(b2)
	if !errors.Is(err, ErrBusy) || b2.held != 0 || c.budget.Load() != maxTotalBody {
		t.Fatal("quota not enforced")
	}
	_ = b.Close()
	if c.budget.Load() != maxTotalBody-3 {
		t.Fatal("Close should immediately release held budget")
	}
	body := strings.NewReader("abc")
	w := httptest.NewRecorder()
	c.proxy(w, httptest.NewRequest("POST", "https://api.example.org/v1/chat/completions", body), true)
	if w.Code != 401 || body.Len() != 3 || c.budget.Load() != maxTotalBody-3 {
		t.Fatal("read unauthorized body")
	}
}
func TestSlotRecoveryAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, err := New(ctx, testToken(), 18080, 2, Auto, http.NotFoundHandler(), func(string, string) {})
	must(t, err)
	c.connected(1, "edge2", HTTP2)
	if status := c.Status(); status.Active != 1 || status.Target != 2 || status.Phase != "connected" {
		t.Fatalf("wrong partial status: %+v", status)
	}
	c.connected(0, "edge1", QUIC)
	if status := c.Status(); status.Active != 2 || len(status.Locations) != 2 || status.Protocols[0] != QUIC || status.Protocols[1] != HTTP2 {
		t.Fatal(status)
	}
	c.Stop()
	if c.Status().Active != 0 || c.Status().Phase != "idle" {
		t.Fatal("stale connections after stop")
	}
}

func TestCheckpointBeforeRegister(t *testing.T) {
	c := testClient(t, nil)
	done := make(chan struct{})
	c.log = func(level, m string) {
		if level == "WARN" {
			select {
			case <-done:
			default:
				close(done)
			}
		}
	}
	c.dial = func(context.Context, int, int) (net.Conn, string) { return nil, "DNS test failure" }
	ended := make(chan struct{})
	go func() { c.Run(); close(ended) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("missing failure")
	}
	if c.Status().Phase != "reconnecting" {
		t.Fatal("missing reconnecting state")
	}
	c.Stop()
	select {
	case <-ended:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("stop did not interrupt backoff")
	}
}
