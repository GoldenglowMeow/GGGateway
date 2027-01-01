package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"time"
)

// These are the gateway's own IDs. Never use client headers, URLs or labels as
// correlation keys: they may contain an email, a key or a user-supplied path.
type diagnosticRequestID struct{}
type traceKey struct{}

// Observe the transport's actual decision once. Do not query system proxy
// settings separately or log the proxy URL (it may contain credentials).
func observeProxy(tr *http.Transport) {
	resolve := tr.Proxy
	if resolve == nil {
		return
	}
	tr.Proxy = func(r *http.Request) (*url.URL, error) {
		proxy, err := resolve(r)
		if t, _ := r.Context().Value(traceKey{}).(*upstreamTrace); t != nil && err == nil {
			t.mu.Lock()
			t.proxy = fmt.Sprint(proxy != nil)
			t.mu.Unlock()
		}
		return proxy, err
	}
}

func (s *session) diagnostic(ctx context.Context, source, message string) {
	s.report(ctx, source, "WARN", message)
}

func (s *session) report(ctx context.Context, source, level, message string) {
	if s.logDiagnostic == nil {
		return
	}
	prefix := "[" + s.id[:min(6, len(s.id))] + "]"
	if id, _ := ctx.Value(diagnosticRequestID{}).(string); id != "" {
		prefix += " [" + id + "]"
	}
	s.logDiagnostic(source, level, prefix+" "+message)
}

func endpointForLog(addr string) string {
	switch addr {
	case challengeURL:
		return "Waa/Create"
	case rpcBase + "/GenerateContent":
		return "GenerateContent"
	case rpcBase + "/GetAiStudioBenefitTier":
		return "GetAiStudioBenefitTier"
	case rpcBase + "/ListModels":
		return "ListModels"
	case rpcBase + "/GetLoggingContext":
		return "GetLoggingContext"
	case rpcBase + "/AcceptTerms":
		return "AcceptTerms"
	}
	switch {
	case strings.HasPrefix(addr, studio+"/") && strings.Contains(addr, "/prompts/"):
		return "AIStudioPage"
	case strings.HasPrefix(addr, "https://www.google.com/js/"), strings.HasPrefix(addr, "https://www.gstatic.com/"):
		return "WAAInterpreter"
	default:
		return "Other"
	}
}

// httptrace can call the hooks from concurrent dial attempts and also after
// Do returns. A late dial must not overwrite progress on the winning connection.
type upstreamTrace struct {
	mu                                           sync.Mutex
	started                                      time.Time
	phase                                        string
	proxy                                        string
	protocol                                     string
	reused                                       string
	acquired                                     bool
	dns, connect, handshake, send, wait, receive transferInterval
}
type transferInterval struct{ start, end time.Time }

func (i *transferInterval) begin(now time.Time) { *i = transferInterval{start: now} }
func (i *transferInterval) finish(now time.Time) {
	if !i.start.IsZero() && i.end.IsZero() {
		i.end = now
	}
}

func (t *upstreamTrace) hooks() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GetConn: func(string) {
			t.mu.Lock()
			defer t.mu.Unlock()
			t.phase = "等待连接"
			t.acquired = false
			t.protocol, t.reused = "", ""
			t.dns, t.connect, t.handshake = transferInterval{}, transferInterval{}, transferInterval{}
			t.send, t.wait, t.receive = transferInterval{}, transferInterval{}, transferInterval{}
		},
		DNSStart: func(httptrace.DNSStartInfo) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if !t.acquired {
				t.phase = "DNS 解析"
				t.dns.begin(time.Now())
			}
		},
		DNSDone: func(info httptrace.DNSDoneInfo) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if !t.acquired {
				t.dns.finish(time.Now())
				if info.Err == nil && t.phase == "DNS 解析" {
					t.phase = "等待连接"
				}
			}
		},
		ConnectStart: func(network, _ string) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.acquired || t.phase == "TLS 握手" {
				return
			}
			t.phase = "建立连接"
			if strings.HasPrefix(network, "tcp") {
				t.phase = "建立 TCP 连接"
			}
			if t.connect.start.IsZero() || !t.connect.end.IsZero() {
				t.connect.begin(time.Now())
			}
		},
		ConnectDone: func(_, _ string, err error) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.acquired || t.phase == "TLS 握手" {
				return
			}
			if err == nil {
				t.connect.finish(time.Now())
				t.phase = "建立连接"
			}
		},
		TLSHandshakeStart: func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if !t.acquired {
				t.phase = "TLS 握手"
				t.handshake.begin(time.Now())
			}
		},
		TLSHandshakeDone: func(state tls.ConnectionState, err error) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.acquired {
				return
			}
			t.handshake.finish(time.Now())
			if err == nil {
				t.protocol = state.NegotiatedProtocol
				t.phase = "等待连接"
			}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			t.mu.Lock()
			defer t.mu.Unlock()
			t.acquired = true
			t.reused = fmt.Sprint(info.Reused)
			t.phase = "发送请求"
			t.send.begin(time.Now())
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			t.mu.Lock()
			defer t.mu.Unlock()
			now := time.Now()
			t.send.finish(now)
			if info.Err == nil && t.receive.start.IsZero() {
				t.phase = "等待上游首字节"
				t.wait.begin(now)
			}
		},
		GotFirstResponseByte: func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			now := time.Now()
			t.wait.finish(now)
			t.phase = "接收上游响应"
			t.receive.begin(now)
		},
	}
}

func (t *upstreamTrace) received(resp *http.Response) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.protocol = resp.Proto
	if t.receive.start.IsZero() {
		now := time.Now()
		t.wait.finish(now)
		t.receive.begin(now)
	}
	t.phase = "接收上游响应"
}

func protocolLabel(protocol string) string {
	switch protocol {
	case "HTTP/2.0", "h2":
		return "h2"
	case "http/1.1", "HTTP/1.1":
		return "http/1.1"
	case "HTTP/1.0":
		return "http/1.0"
	}
	return "unknown"
}

func (t *upstreamTrace) failure(err error, endpoint string, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	phase := or(t.phase, "阶段未知")
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	if errors.As(err, &dns) {
		phase = "DNS 解析"
	} else if errors.As(err, &cert) {
		phase = "TLS 握手"
	}
	reason := "中断"
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		reason = "超时"
	}
	proto := protocolLabel(t.protocol)
	var msg strings.Builder
	fmt.Fprintf(&msg, "上游传输%s（%s） endpoint=%s taskMs=%d proto=%s reused=%s proxy=%s", reason, phase, endpoint, now.Sub(t.started).Milliseconds(), proto, or(t.reused, "unknown"), or(t.proxy, "unknown"))
	for _, v := range []struct {
		name     string
		interval transferInterval
	}{
		{"dns", t.dns}, {"connect", t.connect}, {"tls", t.handshake}, {"send", t.send}, {"wait", t.wait}, {"receive", t.receive},
	} {
		slot := v.interval
		if slot.start.IsZero() {
			continue
		}
		if slot.end.IsZero() {
			slot.end = now
		}
		fmt.Fprintf(&msg, " %sMs=%d", v.name, max(0, slot.end.Sub(slot.start).Milliseconds()))
	}
	return msg.String()
}

type monitoredUpstreamBody struct {
	io.ReadCloser
	loginResult func(int, string)
	once        sync.Once
	report      func(error)
	timedOut    bool
}

func (r *monitoredUpstreamBody) Read(buf []byte) (int, error) {
	n, err := r.ReadCloser.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		r.once.Do(func() {
			var netErr net.Error
			r.timedOut = errors.As(err, &netErr) && netErr.Timeout()
			r.report(err)
		})
	}
	return n, err
}

func (s *session) doUpstream(r *http.Request, fresh bool) (*http.Response, error) {
	client := s.http
	if tr, ok := client.Transport.(*http.Transport); fresh && ok {
		// Isolate this one send without disturbing concurrent requests, cookies or proxy settings.
		one := *client
		isolated := tr.Clone()
		isolated.DisableKeepAlives = true
		one.Transport = isolated
		client = &one
	}
	if s.logDiagnostic == nil && diagnosticsFor(r.Context()) == nil {
		return client.Do(r)
	}
	ctx := r.Context()
	endpoint := endpointForLog(r.URL.String())
	t := &upstreamTrace{started: time.Now()}
	if tr, ok := client.Transport.(*http.Transport); ok && tr.Proxy == nil {
		t.proxy = "false"
	}
	report := func(err error) {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		var rpc *problem
		if errors.As(err, &rpc) {
			return
		}
		s.diagnostic(ctx, "UpstreamNet", t.failure(err, endpoint, time.Now()))
	}
	prev := s.login.previous(endpoint)
	wire := r.WithContext(httptrace.WithClientTrace(context.WithValue(ctx, traceKey{}, t), t.hooks()))
	if receiver(ctx).lost() {
		return nil, context.Canceled
	}
	resp, err := client.Do(wire)
	if err != nil {
		report(err)
		return resp, err
	}
	t.received(resp)
	if d := diagnosticsFor(ctx); d != nil {
		d.response(r, resp, t)
	}
	body := &monitoredUpstreamBody{ReadCloser: resp.Body, report: report}
	resp.Body = body
	if wire.Method == http.MethodPost || resp.StatusCode == http.StatusUnauthorized || len(resp.Header.Values("Set-Cookie")) > 0 {
		// http.Client has attached the actual sent cookies and already applied Set-Cookie.
		if resp.Request != nil {
			wire = resp.Request
		}
		sent := sentLogin(wire)
		after := s.loginAfter(wire, resp, sent)
		if resp.StatusCode == http.StatusUnauthorized || (endpoint == "GenerateContent" && resp.StatusCode == http.StatusOK) {
			// Use the original error parser and wait for any trailing RPC status.
			body.loginResult = func(status int, message string) { s.observeLogin(ctx, endpoint, prev, sent, after, status, message) }
		} else if wire.Method == http.MethodPost {
			s.observeLogin(ctx, endpoint, prev, sent, after, resp.StatusCode, "")
		}
	}
	return resp, nil
}
