package tunnel

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudflare/cloudflared/tunnelrpc/proto"
	"github.com/quic-go/quic-go"
	capnp "zombiezen.com/go/capnproto2"
	"zombiezen.com/go/capnproto2/rpc"
)

// A real localhost UDP peer using the published cloudflared RPC schema.
// No credentials, external DNS or Cloudflare connection required.
func localEdge(t *testing.T, c *Client) (*quic.Conn, *quic.Stream, <-chan struct{}) {
	t.Helper()
	ln, done := startLocalEdge(t, c)
	conn, stream := acceptLocalEdge(t, ln)
	return conn, stream, done
}

func startLocalEdge(t *testing.T, c *Client) (*quic.Listener, <-chan struct{}) {
	t.Helper()
	source := httptest.NewTLSServer(http.NotFoundHandler())
	roots := x509.NewCertPool()
	roots.AddCert(source.Certificate())
	cert := source.TLS.Certificates[0]
	source.Close()
	ln, err := quic.ListenAddr("127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"argotunnel"}}, quicConfig(false))
	must(t, err)
	t.Cleanup(func() { ln.Close() })
	c.dialQUIC = func(ctx context.Context, _, _ int) (*quic.Conn, string) {
		q, e := quic.DialAddr(ctx, ln.Addr().String(), &tls.Config{ServerName: "127.0.0.1", RootCAs: roots, NextProtos: []string{quicALPN}}, quicConfig(false))
		if e != nil {
			return nil, "localhost QUIC dial failed"
		}
		return q, ""
	}
	done := make(chan struct{})
	go func() { defer close(done); c.Run() }()
	t.Cleanup(func() {
		c.Stop()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Error("stuck QUIC worker")
		}
	})
	return ln, done
}

func acceptLocalEdge(t *testing.T, ln *quic.Listener) (*quic.Conn, *quic.Stream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, e := ln.Accept(ctx)
	must(t, e)
	stream, e := conn.AcceptStream(ctx)
	must(t, e)
	if stream.StreamID() != 0 {
		t.Fatal("control stream not first")
	}
	return conn, stream
}

func updateRoutes(t *testing.T, ctx context.Context, conn *quic.Conn, version int32, raw string, want int32, rejected bool) {
	t.Helper()
	stream, e := conn.OpenStreamSync(ctx)
	must(t, e)
	_, e = io.WriteString(stream, "\x52\xbb\x82\x5c\xdb\x65")
	must(t, e)
	peer := rpc.NewConn(rpc.StreamTransport(&rpcStream{Stream: stream}), rpc.ConnLog(quietLog{}))
	defer peer.Close()
	client := proto.CloudflaredServer{Client: peer.Bootstrap(ctx)}
	reply, e := client.UpdateConfiguration(ctx, func(p proto.ConfigurationManager_updateConfiguration_Params) error {
		p.SetVersion(version)
		return p.SetConfig([]byte(raw))
	}).Result().Struct()
	must(t, e)
	message, e := reply.Err()
	must(t, e)
	if reply.LatestAppliedVersion() != want || (message != "") != rejected {
		t.Fatalf("config reply %d %q", reply.LatestAppliedVersion(), message)
	}
}

const testPreamble = "\x0a\x36\xcd\x12\xa1\x3e01"

func requestQUIC(t *testing.T, ctx context.Context, q *quic.Conn, host, path string, fields [][2]string, body string) (*quic.Stream, http.Header) {
	t.Helper()
	stream, e := q.OpenStreamSync(ctx)
	must(t, e)
	deadline, _ := ctx.Deadline()
	must(t, stream.SetDeadline(deadline))
	_, e = io.WriteString(stream, testPreamble)
	must(t, e)
	msg, seg, e := capnp.NewMessage(capnp.SingleSegment(nil))
	must(t, e)
	request, e := proto.NewRootConnectRequest(seg)
	must(t, e)
	must(t, request.SetDest("https://"+host+path))
	request.SetType(proto.ConnectionType_http)
	fields = append(fields, [2]string{"HttpHost", host})
	meta, e := request.NewMetadata(int32(len(fields)))
	must(t, e)
	for i, kv := range fields {
		must(t, meta.At(i).SetKey(kv[0]))
		must(t, meta.At(i).SetVal(kv[1]))
	}
	must(t, capnp.NewEncoder(stream).Encode(msg))
	if len(body) > 0 {
		_, e = io.WriteString(stream, body)
		must(t, e)
	}
	// Leave the write side open for fixed-size uploads until a response.
	if body == "" {
		must(t, stream.Close())
	}
	var prefix [len(testPreamble)]byte
	_, e = io.ReadFull(stream, prefix[:])
	must(t, e)
	if string(prefix[:]) != testPreamble {
		t.Fatal("invalid connect response preamble")
	}
	msg, e = capnp.NewDecoder(stream).Decode()
	must(t, e)
	result, e := proto.ReadRootConnectResponse(msg)
	must(t, e)
	why, e := result.Error()
	must(t, e)
	if why != "" {
		t.Fatal(why)
	}
	h := make(http.Header)
	meta, e = result.Metadata()
	must(t, e)
	for i := 0; i < meta.Len(); i++ {
		key, e := meta.At(i).Key()
		must(t, e)
		value, e := meta.At(i).Val()
		must(t, e)
		h.Add(strings.TrimPrefix(key, "HttpHeader:"), value)
	}
	return stream, h
}

func TestReverseQUIC(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	canceled := make(chan struct{})
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sample" || r.Header.Get(upgradeHeader) != "" || r.Header.Get(requestHeaders) != "" || r.Header.Get("X-GG-Tunnel-Origin") != "" || r.Header.Get("X-Injected") != "" {
			http.Error(w, "bad headers", 400)
			return
		}
		if r.Method == "GET" {
			w.WriteHeader(204)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if string(raw) != "sample-body" || r.ContentLength != 11 || r.URL.RawQuery != "alt=sse" || err != nil {
			http.Error(w, "bad upload", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Add("Set-Cookie", "one")
		w.Header().Add("Set-Cookie", "two")
		_, _ = io.WriteString(w, "data: hello\n\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(canceled)
	}))
	c.mode = Auto
	var tcpCalls atomic.Int32
	c.dial = func(context.Context, int, int) (net.Conn, string) { tcpCalls.Add(1); return nil, "unexpected fallback" }
	registered := make(chan struct{}, 1)
	c.log = func(level, message string) {
		if level == "INFO" && strings.Contains(message, "已注册") {
			select {
			case registered <- struct{}{}:
			default:
			}
		}
	}
	q, control, done := localEdge(t, c)
	service := &fakeService{make(chan struct{}), make(chan struct{})}
	server := proto.RegistrationServer_ServerToClient(service)
	peer := rpc.NewConn(rpc.StreamTransport(&rpcStream{Stream: control}), rpc.MainInterface(server.Client), rpc.ConnLog(quietLog{}))
	defer peer.Close()
	select {
	case <-registered:
	case <-ctx.Done():
		t.Fatal("registration never completed")
	}
	const good = `{"ingress":[{"hostname":"api.example.org","service":"http://localhost:18080"},{"service":"http_status:404"}]}`
	updateRoutes(t, ctx, q, 1, good, 1, false)
	if st := c.Status(); st.Active != 1 || !slices.Equal(st.Protocols, []Protocol{QUIC}) || !slices.Equal(st.Hosts, []string{"api.example.org"}) {
		t.Fatal(st)
	}
	hdr := [][2]string{
		{"HttpMethod", "POST"}, {"HttpHeader:Authorization", "Bearer sample"},
		{"HttpHeader:" + upgradeHeader, "control-stream"}, {"HttpHeader:X-GG-Tunnel-Origin", "bad"},
		{"HttpHeader:" + requestHeaders, encodeHeaders(http.Header{"X-Injected": {"oops"}})},
		{"HttpHeader:content-length", "11"},
	}
	chat, h := requestQUIC(t, ctx, q, "api.example.org", "/v1/chat/completions?alt=sse", hdr, "sample-body")
	if h.Get("HttpStatus") != "200" || h.Get("Content-Type") != "text/event-stream" || len(h.Values("Set-Cookie")) != 2 {
		t.Fatal(h)
	}
	line, err := bufio.NewReader(chat).ReadString('\n')
	must(t, err)
	if line != "data: hello\n" {
		t.Fatal("missing incremental response", line)
	}
	// A second independent request can complete before the first ends.
	get := [][2]string{{"HttpMethod", "GET"}, {"HttpHeader:Authorization", "Bearer sample"}}
	for _, tc := range []struct{ host, path, want string }{
		{"other.example.org", "/v1/models", "404"},
		{"api.example.org", "", "204"},
		{"api.example.org", "/a/../b", "404"},
		{"api.example.org", "/v1/models", "204"},
	} {
		stream, h := requestQUIC(t, ctx, q, tc.host, tc.path, get, "")
		if h.Get("HttpStatus") != tc.want {
			t.Fatal(tc, h)
		}
		_, err = io.Copy(io.Discard, stream)
		must(t, err)
	}
	chat.CancelRead(0)
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("lost client cancellation")
	}
	updateRoutes(t, ctx, q, 2, `{"ingress":[{"service":"http://external.example.org"}]}`, 1, true)
	if len(c.Status().Hosts) != 0 {
		t.Fatal("routes not suspended after rejection")
	}
	updateRoutes(t, ctx, q, 2, good, 2, false)
	c.Stop()
	select {
	case <-service.unregistered:
	case <-ctx.Done():
		t.Fatal("missing QUIC unregister")
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("did not stop")
	}
	if c.budget.Load() != 0 || tcpCalls.Load() != 0 {
		t.Fatal("leaked budget or unexpected fallback")
	}
}

type refusingEdge struct{ fakeService }

func (s *refusingEdge) RegisterConnection(p proto.RegistrationServer_registerConnection) error {
	result, err := p.Results.NewResult()
	if err != nil {
		return err
	}
	negative, err := result.Result().NewError()
	if err != nil {
		return err
	}
	negative.SetShouldRetry(false)
	return negative.SetCause("unauthorized")
}

func TestAutoDoesNotRetryRejectedRegistration(t *testing.T) {
	c := testClient(t, nil)
	c.mode = Auto
	var attempts atomic.Int32
	c.dial = func(context.Context, int, int) (net.Conn, string) { attempts.Add(1); return nil, "unexpected HTTP/2" }
	_, stream, done := localEdge(t, c)
	server := proto.RegistrationServer_ServerToClient(&refusingEdge{})
	peer := rpc.NewConn(rpc.StreamTransport(&rpcStream{Stream: stream}), rpc.MainInterface(server.Client), rpc.ConnLog(quietLog{}))
	defer peer.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("ignored permanent rejection")
	}
	if st := c.Status(); st.Phase != "failed" || attempts.Load() != 0 || !strings.Contains(st.Error, "Token") {
		t.Fatal(st)
	}
}

func TestProtocolSelection(t *testing.T) {
	for _, tc := range []struct {
		mode Protocol
		want []Protocol
	}{
		{Auto, []Protocol{QUIC, HTTP2}}, {HTTP2, []Protocol{HTTP2}}, {QUIC, []Protocol{QUIC}},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			c := testClient(t, nil)
			c.mode = tc.mode
			var tried []Protocol
			record := func(p Protocol) {
				tried = append(tried, p)
				if len(tried) == len(tc.want) {
					c.Stop()
				}
			}
			c.dialQUIC = func(context.Context, int, int) (*quic.Conn, string) { record(QUIC); return nil, "blocked UDP" }
			c.dial = func(context.Context, int, int) (net.Conn, string) { record(HTTP2); return nil, "blocked TCP" }
			c.Run()
			if !slices.Equal(tried, tc.want) {
				t.Fatal(tried)
			}
		})
	}
}

func TestAutoReconnectPrefersQUICAfterRegisteredDisconnect(t *testing.T) {
	c := testClient(t, nil)
	c.mode = Auto
	c.registerTimeout = time.Second
	registered := make(chan struct{}, 1)
	c.log = func(level, message string) {
		if level == "INFO" && strings.Contains(message, "已注册") {
			registered <- struct{}{}
		}
	}
	fallback := make(chan struct{})
	c.dial = func(ctx context.Context, _, _ int) (net.Conn, string) {
		close(fallback)
		<-ctx.Done()
		return nil, "stopped"
	}
	ln, _ := startLocalEdge(t, c)
	q, stream := acceptLocalEdge(t, ln)
	server := proto.RegistrationServer_ServerToClient(&fakeService{make(chan struct{}), make(chan struct{})})
	peer := rpc.NewConn(rpc.StreamTransport(&rpcStream{Stream: stream}), rpc.MainInterface(server.Client), rpc.ConnLog(quietLog{}))
	defer peer.Close()
	select {
	case <-registered:
	case <-time.After(4 * time.Second):
		t.Fatal("first QUIC connection did not register")
	}
	must(t, q.CloseWithError(0, ""))

	// A fresh QUIC control stream must arrive first. Leave this second
	// registration unanswered to verify HTTP/2 is still tried on timeout.
	second, _ := acceptLocalEdge(t, ln)
	defer second.CloseWithError(0, "")
	select {
	case <-fallback:
	case <-time.After(4 * time.Second):
		t.Fatal("registration timeout on replacement QUIC did not fall back to HTTP/2")
	}
}

func TestAutoFallbackAfterQUICRegisterTimeout(t *testing.T) {
	c := testClient(t, nil)
	c.mode = Auto
	c.registerTimeout = 300 * time.Millisecond
	seen := make(chan struct{}, 1)
	c.dial = func(context.Context, int, int) (net.Conn, string) {
		seen <- struct{}{}
		c.Stop()
		return nil, "stopped"
	}
	_, _, done := localEdge(t, c)
	select {
	case <-seen:
	case <-time.After(3 * time.Second):
		t.Fatal("registration timeout did not trigger fallback")
	}
	<-done
}

func TestAutoRetriesBothRegionsAfterBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := testClient(t, nil)
		c.mode = Auto
		type attempt struct {
			protocol Protocol
			round    int
		}
		var sequence []attempt
		c.dialQUIC = func(_ context.Context, _, round int) (*quic.Conn, string) {
			sequence = append(sequence, attempt{QUIC, round})
			return nil, "blocked UDP"
		}
		c.dial = func(_ context.Context, _, round int) (net.Conn, string) {
			sequence = append(sequence, attempt{HTTP2, round})
			if len(sequence) >= 4 {
				c.Stop()
			}
			return nil, "blocked TCP"
		}
		start := time.Now()
		c.Run()
		if !slices.Equal(sequence, []attempt{{QUIC, 0}, {HTTP2, 0}, {QUIC, 1}, {HTTP2, 1}}) || time.Since(start) < time.Second {
			t.Fatalf("unexpected reconnects %v after %v", sequence, time.Since(start))
		}
	})
}

func TestQUICShortUpload(t *testing.T) {
	b := &fixedRequestBody{ReadCloser: io.NopCloser(strings.NewReader("abc")), remaining: 4}
	if _, err := io.ReadAll(b); err != io.ErrUnexpectedEOF {
		t.Fatalf("truncated upload was accepted: %v", err)
	}
}

func TestQUICDisconnectDuringDetachedRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release, disconnected := make(chan struct{}), make(chan struct{})
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(disconnected)
		// The gateway is still waiting for the upstream response.
		select {
		case <-release:
		case <-ctx.Done():
		}
	}))
	c.mode = QUIC
	registered, dropped := make(chan struct{}, 1), make(chan struct{}, 1)
	c.log = func(level, message string) {
		if level == "INFO" && strings.Contains(message, "已注册") {
			registered <- struct{}{}
		} else if level == "WARN" && strings.Contains(message, "边缘连接已断开") {
			dropped <- struct{}{}
		}
	}
	await := func(done <-chan struct{}, message string) {
		t.Helper()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal(message)
		}
	}
	q, control, done := localEdge(t, c)
	service := &fakeService{make(chan struct{}), make(chan struct{})}
	server := proto.RegistrationServer_ServerToClient(service)
	peer := rpc.NewConn(rpc.StreamTransport(&rpcStream{Stream: control}), rpc.MainInterface(server.Client), rpc.ConnLog(quietLog{}))
	defer peer.Close()
	await(registered, "registration did not complete")
	updateRoutes(t, ctx, q, 1, `{"ingress":[{"service":"http://localhost:18080"}]}`, 1, false)
	_, h := requestQUIC(t, ctx, q, "api.example.org", "/v1/models", [][2]string{{"HttpMethod", "GET"}}, "")
	if h.Get("HttpStatus") != "200" {
		t.Fatal(h)
	}
	must(t, q.CloseWithError(0, ""))
	await(disconnected, "request was not canceled")
	await(dropped, "session still waiting for detached handler")
	if c.Status().Active != 0 {
		t.Fatal("dead slot still active")
	}
	c.Stop()
	select {
	case <-done:
		t.Fatal("connector exited before detached request finished")
	default:
	}
	close(release)
	await(done, "connector did not drain")
}
