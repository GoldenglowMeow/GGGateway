package tunnel

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/cloudflared/tunnelrpc/proto"
	"github.com/google/uuid"
	"github.com/quic-go/quic-go"
	"golang.org/x/net/http2"
	"zombiezen.com/go/capnproto2/rpc"
)

func testToken() string {
	return base64.StdEncoding.EncodeToString([]byte(`{"a":"test-account","t":"90740b45-36b8-4efa-bbac-74ca76aafb16","s":"dGVzdA=="}`))
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func testClient(t *testing.T, handler http.Handler) *Client {
	t.Helper()
	client, err := New(t.Context(), testToken(), 18080, 1, HTTP2, handler, func(level, msg string) { t.Log(level, msg) })
	must(t, err)
	t.Cleanup(client.Stop)
	return client
}
func TestTokenAndConfig(t *testing.T) {
	for _, input := range []string{testToken(), "cloudflared.exe service install " + testToken(), "docker run cloudflare/cloudflared:latest tunnel run --token=\"" + testToken() + "\""} {
		token, _, err := ParseToken(input)
		must(t, err)
		if token != testToken() {
			t.Fatal("did not isolate token")
		}
	}
	for _, raw := range []string{"", testToken() + " " + testToken(), testToken()[:20], "valid-looking --token eyJwIjoibm8ifQ=="} {
		if _, _, err := ParseToken(raw); err == nil {
			t.Error("accepted invalid token")
		}
	}
	c := testClient(t, nil)
	update := func(v int, config string) configReply {
		return c.apply([]byte(fmt.Sprintf(`{"version":%d,"config":%s}`, v, config)))
	}
	good := `{"ingress":[{"hostname":"*.example.com","path":"^/one\\+two$","service":"http_status:401"},{"hostname":"api.example.com","service":"http://localhost:18080"},{"service":"http_status:404"}]}`
	if r := update(0, good); r.Error != "" || r.Version != 0 {
		t.Fatal(r)
	}
	if c.routes.match("api.example.com:443", "/one+two").status != 401 || c.routes.match("api.example.com", "/one").status != 0 || c.routes.match("other.com", "/thing").status != 404 {
		t.Error("bad match order")
	}
	for _, invalid := range []string{
		`{"ingress":[{"service":"http_status:101"}]}`,
		`{"originRequest":{"ipRules":[{}]},"ingress":[{"service":"http_status:404"}]}`,
		`{"ingress":[{"service":"http://localhost:18080","originRequest":{"proxyPort":8888}}]}`,
		`{"originRequest":{"connectTimeout":"bad"},"ingress":[{"service":"http_status:404"}]}`,
		`{"ingress":[{"service":"http://example.org:18080"}]}`,
		`{"ingress":[{"service":"https://127.0.0.1:18080"}]}`,
		`{"ingress":[{"service":"http://127.0.0.1:18081"}]}`,
		`{"ingress":[{"hostname":"test","service":"http_status:404"}]}`,
		`{"ingress":[{"service":"http://127.0.0.1:18080","originRequest":{"access":{"required":true}}}]}`,
		`{"originRequest":{"access":{"required":true}},"ingress":[{"service":"http_status:404"}]}`,
		`{"warp-routing":{"enabled":true},"ingress":[{"service":"http_status:404"}]}`,
	} {
		if r := update(1, invalid); r.Error == "" || r.Version != 0 || c.routes != nil {
			t.Fatalf("bad route accepted %+v", r)
		}
	}
	if r := update(1, good); r.Error != "" || r.Version != 1 {
		t.Fatal(r)
	}
	if r := update(2, `{"ingress":[{"service":"http_status:404"}]}`); r.Version != 2 || c.routes == nil || len(c.routes.hosts) != 0 {
		t.Fatal(r)
	}
	if r := update(1, good); r.Version != 2 || len(c.routes.hosts) != 0 {
		t.Fatal("stale config overwrote current")
	}
}

type fakeService struct{ registered, unregistered chan struct{} }

func (s *fakeService) RegisterConnection(p proto.RegistrationServer_registerConnection) error {
	auth, e := p.Params.Auth()
	if e != nil {
		return e
	}
	account, _ := auth.AccountTag()
	secret, _ := auth.TunnelSecret()
	id, _ := p.Params.TunnelId()
	options, _ := p.Params.Options()
	client, _ := options.Client()
	clientID, _ := client.ClientId()
	features, _ := client.Features()
	if account != "test-account" || string(secret) != "test" || len(id) != 16 || len(clientID) != 16 || features.Len() != 2 || p.Params.ConnIndex() != 0 {
		return fmt.Errorf("invalid registration")
	}
	result, e := p.Results.NewResult()
	if e != nil {
		return e
	}
	info, e := result.Result().NewConnectionDetails()
	if e != nil {
		return e
	}
	connID := uuid.New()
	if e = info.SetUuid(connID[:]); e != nil {
		return e
	}
	info.SetTunnelIsRemotelyManaged(true)
	close(s.registered)
	return info.SetLocationName("test01")
}
func (s *fakeService) UnregisterConnection(proto.RegistrationServer_unregisterConnection) error {
	close(s.unregistered)
	return nil
}
func (s *fakeService) UpdateLocalConfiguration(proto.RegistrationServer_updateLocalConfiguration) error {
	return fmt.Errorf("unexpected local config")
}

type peerStream struct {
	io.ReadCloser
	io.WriteCloser
}

func (p *peerStream) Close() error { p.WriteCloser.Close(); return p.ReadCloser.Close() }

func TestReverseHTTP2(t *testing.T) {
	testReverseHTTP2(t, HTTP2)
}

func TestAutoFallbackToReverseHTTP2(t *testing.T) {
	testReverseHTTP2(t, Auto)
}

func testReverseHTTP2(t *testing.T, mode Protocol) {
	// The gateway initiates TLS as a client. The peer sends the HTTP/2 preface
	// and uses the real cloudflared RPC interface on a live bidirectional stream.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	certSource := httptest.NewTLSServer(http.NotFoundHandler())
	cert := certSource.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(certSource.Certificate())
	certSource.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	cancelSeen := make(chan struct{})
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sample" || r.Header.Get(upgradeHeader) != "" {
			http.Error(w, "bad headers", 400)
			return
		}
		raw, e := io.ReadAll(r.Body)
		if e != nil || string(raw) != "sample-body" {
			http.Error(w, "bad upload", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Retry-After", "3")
		_, _ = io.WriteString(w, "data: hello\n\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(cancelSeen)
	}))
	c.mode = mode
	var udpDials int
	c.dialQUIC = func(context.Context, int, int) (*quic.Conn, string) {
		udpDials++
		return nil, "UDP 7844 unavailable"
	}
	registered := make(chan struct{}, 1)
	c.log = func(level, message string) {
		if level == "INFO" && strings.Contains(message, "已注册") {
			select {
			case registered <- struct{}{}:
			default:
			}
		}
	}
	c.dial = func(ctx context.Context, _, _ int) (net.Conn, string) {
		d := tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: "127.0.0.1"}}
		conn, e := d.DialContext(ctx, "tcp", ln.Addr().String())
		if e != nil {
			return nil, "test TLS failed"
		}
		return conn, ""
	}
	done := make(chan struct{})
	go func() { c.Run(); close(done) }()
	defer func() {
		c.Stop()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Error("tunnel leaked")
		}
	}()
	_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(4 * time.Second))
	tcp, e := ln.Accept()
	must(t, e)
	edge := tls.Server(tcp, &tls.Config{Certificates: []tls.Certificate{cert}})
	defer edge.Close()
	must(t, edge.HandshakeContext(ctx))
	tr := http2.Transport{}
	cc, e := tr.NewClientConn(edge)
	must(t, e)
	defer cc.Close()
	req := func(kind string, body io.Reader) *http.Request {
		r, e := http.NewRequestWithContext(ctx, "POST", "https://api.example.com/v1/chat/completions", body)
		must(t, e)
		if kind != "" {
			r.Header.Set(upgradeHeader, kind)
		}
		return r
	}
	pr, pw := io.Pipe()
	res, e := cc.RoundTrip(req("control-stream", pr))
	must(t, e)
	fake := &fakeService{make(chan struct{}), make(chan struct{})}
	service := proto.RegistrationServer_ServerToClient(fake)
	peer := rpc.NewConn(rpc.StreamTransport(&peerStream{res.Body, pw}), rpc.MainInterface(service.Client), rpc.ConnLog(quietLog{}))
	defer peer.Close()
	select {
	case <-fake.registered:
	case <-ctx.Done():
		t.Fatal("no registration")
	}
	update := `{"version":1,"config":{"ingress":[{"hostname":"api.example.com","service":"http://127.0.0.1:18080"},{"service":"http_status:404"}]}}`
	resp, e := cc.RoundTrip(req("update-configuration", strings.NewReader(update)))
	must(t, e)
	var reply configReply
	must(t, json.NewDecoder(resp.Body).Decode(&reply))
	resp.Body.Close()
	if reply.Version != 1 || reply.Error != "" {
		t.Fatal(reply)
	}
	select {
	case <-registered:
	case <-ctx.Done():
		t.Fatal("registration result not received")
	}
	st := c.Status()
	if !slices.Equal(st.Protocols, []Protocol{HTTP2}) || !slices.Equal(st.Hosts, []string{"api.example.com"}) || !slices.Equal(st.Locations, []string{"test01"}) {
		t.Fatalf("bad status %+v", st)
	}
	chat := req("", strings.NewReader("sample-body"))
	chat.Header.Set(requestHeaders, encodeHeaders(http.Header{"Authorization": {"Bearer sample"}}))
	stream, e := cc.RoundTrip(chat)
	must(t, e)
	line, e := bufio.NewReader(stream.Body).ReadString('\n')
	must(t, e)
	if line != "data: hello\n" || stream.StatusCode != 200 || stream.Header.Get(metaHeader) != originMeta || !strings.Contains(stream.Header.Get(responseHeaders), base64.RawStdEncoding.EncodeToString([]byte("text/event-stream"))) {
		t.Fatalf("bad stream %d %q %v", stream.StatusCode, line, stream.Header)
	}
	stream.Body.Close()
	select {
	case <-cancelSeen:
	case <-ctx.Done():
		t.Fatal("client cancellation did not reach gateway")
	}
	c.Stop()
	select {
	case <-fake.unregistered:
	case <-ctx.Done():
		t.Fatal("did not unregister")
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("tunnel did not exit")
	}
	if c.budget.Load() != 0 {
		t.Fatal("budget not released")
	}
	if (mode == HTTP2 && udpDials != 0) || (mode == Auto && udpDials != 1) {
		t.Fatalf("unexpected UDP attempts: %d", udpDials)
	}
}

func TestTimeoutBeforeControlStream(t *testing.T) {
	c := testClient(t, nil)
	c.registerTimeout = 60 * time.Millisecond
	warn := make(chan string, 1)
	c.log = func(_, message string) {
		select {
		case warn <- message:
		default:
		}
	}
	c.dial = func(context.Context, int, int) (net.Conn, string) {
		a, b := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, b); b.Close() }()
		return a, ""
	}
	done := make(chan struct{})
	go func() { c.Run(); close(done) }()
	select {
	case message := <-warn:
		if !strings.Contains(message, "注册超时") {
			t.Fatal(message)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing registration timeout")
	}
	c.Stop()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stuck without control stream")
	}
}

func TestEdgeAddressRotation(t *testing.T) {
	hosts := []string{"region1", "region2"}
	for index := range 4 {
		for _, addressCount := range []int{2, 3, 4, 10} {
			seen := make(map[string]map[int]bool)
			for attempt := range len(hosts) * addressCount {
				host, offset := edgeTarget(hosts, index, attempt)
				if host != hosts[(index+attempt)%len(hosts)] || attempt == 0 && offset != index/len(hosts) {
					t.Fatalf("slot %d attempt %d: unexpected %s offset %d", index, attempt, host, offset)
				}
				if seen[host] == nil {
					seen[host] = make(map[int]bool)
				}
				seen[host][offset%addressCount] = true
			}
			for _, host := range hosts {
				if len(seen[host]) != addressCount {
					t.Fatalf("slot %d, %s: visited %v, want %d addresses", index, host, seen[host], addressCount)
				}
			}
		}
	}
}

// Use a registered HTTP/2 session on a pipe. The first request continues
// receiving upstream data after its edge disappears; the second must be able
// to use a replacement session while the first is still draining.
func TestHTTP2ReconnectDuringDetachedRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/first" {
			defer close(finished)
			close(started)
			<-r.Context().Done()
			select {
			case <-release:
			case <-ctx.Done():
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	c.apply([]byte(`{"version":1,"config":{"ingress":[{"service":"http://localhost:18080"}]}}`))
	connect := func() (*http2.ClientConn, <-chan struct{}) {
		t.Helper()
		conn, edge := net.Pipe()
		s := &edgeSession{client: c, conn: conn, protocol: HTTP2}
		s.registered.Store(true)
		done := make(chan struct{})
		go func() { defer close(done); s.serve() }()
		cc, err := new(http2.Transport).NewClientConn(edge)
		must(t, err)
		t.Cleanup(func() { _ = cc.Close() })
		return cc, done
	}
	await := func(done <-chan struct{}, message string) {
		t.Helper()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal(message)
		}
	}
	first, disconnected := connect()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://local.test/first", nil)
	must(t, err)
	go func() {
		if res, _ := first.RoundTrip(req); res != nil {
			res.Body.Close()
		}
	}()
	await(started, "request missing")
	must(t, first.Close())
	await(disconnected, "old edge waiting for detached handler")
	second, done := connect()
	req, err = http.NewRequestWithContext(ctx, "GET", "https://local.test/second", nil)
	must(t, err)
	resp, err := second.RoundTrip(req)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatal(resp.StatusCode)
	}
	must(t, second.Close())
	await(done, "second edge did not close")
	select {
	case <-finished:
		t.Fatal("first request ended early")
	default:
	}
	close(release)
	c.requests.Wait()
	await(finished, "first request did not drain")
}
