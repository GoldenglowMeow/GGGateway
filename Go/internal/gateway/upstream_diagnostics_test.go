package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNetworkMilestones(t *testing.T) {
	trace := &upstreamTrace{started: time.Now()}
	hooks := trace.hooks()
	check := func(expected string) {
		t.Helper()
		line := trace.failure(context.DeadlineExceeded, "ListModels", time.Now())
		if !strings.Contains(line, "上游传输超时（"+expected+"）") || strings.Contains(line, "hidden") {
			t.Fatal(line)
		}
	}
	check("阶段未知")
	hooks.GetConn("hidden")
	hooks.DNSStart(httptrace.DNSStartInfo{Host: "hidden"})
	check("DNS 解析")
	hooks.DNSDone(httptrace.DNSDoneInfo{})
	hooks.ConnectStart("tcp", "hidden")
	check("建立 TCP 连接")
	hooks.ConnectDone("tcp", "hidden", nil)
	hooks.TLSHandshakeStart()
	check("TLS 握手")
	hooks.TLSHandshakeDone(tls.ConnectionState{NegotiatedProtocol: "h2"}, nil)
	hooks.GotConn(httptrace.GotConnInfo{})
	check("发送请求")
	hooks.WroteRequest(httptrace.WroteRequestInfo{})
	check("等待上游首字节")
	hooks.GotFirstResponseByte()
	check("接收上游响应")
	line := trace.failure(io.ErrUnexpectedEOF, "ListModels", time.Now())
	for _, part := range []string{"taskMs=", "dnsMs=", "connectMs=", "tlsMs=", "sendMs=", "waitMs=", "receiveMs=", "proto=h2", "reused=false"} {
		if !strings.Contains(line, part) {
			t.Fatalf("missing %s: %s", part, line)
		}
	}
	hooks.GetConn("hidden")
	hooks.GotConn(httptrace.GotConnInfo{Reused: true})
	var wg sync.WaitGroup
	// A losing dial may finish after an existing HTTP/2 connection is acquired.
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hooks.ConnectDone("tcp", "", nil)
			hooks.TLSHandshakeStart()
			checkConcurrent := trace.failure(io.ErrUnexpectedEOF, "ListModels", time.Now())
			if strings.Contains(checkConcurrent, "tlsMs=") || !strings.Contains(checkConcurrent, "reused=true") {
				t.Error(checkConcurrent)
			}
		}()
	}
	wg.Wait()
}

type testReadLoss struct{ err error }

func (r testReadLoss) Read([]byte) (int, error) { return 0, r.err }
func (testReadLoss) Close() error               { return nil }

func TestUpstreamDiagnosticsAccountRequestAndBodyFailure(t *testing.T) {
	for _, test := range []struct {
		name  string
		err   error
		body  bool
		phase string
	}{
		{"dns", &net.DNSError{Err: "private-error", Name: "private-host", IsTimeout: true}, false, "DNS 解析"},
		{"body", io.ErrUnexpectedEOF, true, "接收上游响应"},
		{"cancel", context.Canceled, false, ""},
		{"canceled read", context.Canceled, true, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs []string
			ss := &session{id: "F86D4A-account", logDiagnostic: func(source, _, text string) { logs = append(logs, source+" "+text) }}
			ss.http = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
				if test.body {
					return &http.Response{StatusCode: 200, Proto: "HTTP/2.0", Body: testReadLoss{test.err}}, nil
				}
				return nil, test.err
			})}
			ctx := context.WithValue(context.Background(), diagnosticRequestID{}, "test-request")
			req, err := http.NewRequestWithContext(ctx, "GET", studio+"/prompts/new_chat?key=private-value", nil)
			must(t, err)
			req.Header.Set("Authorization", "Bearer private-auth")
			resp, err := ss.doUpstream(req, false)
			if test.body {
				must(t, err)
				defer resp.Body.Close()
				_, err = io.ReadAll(resp.Body)
				_, _ = resp.Body.Read(make([]byte, 1))
			}
			if !errors.Is(err, test.err) {
				t.Fatalf("original error lost: %v", err)
			}
			if test.phase == "" {
				if len(logs) > 0 {
					t.Fatal(logs)
				}
				return
			}
			if len(logs) != 1 {
				t.Fatal(logs)
			}
			for _, field := range []string{"UpstreamNet", "[F86D4A]", "[test-request]", "endpoint=AIStudioPage", test.phase} {
				if !strings.Contains(logs[0], field) || strings.Contains(logs[0], "private-") || strings.Contains(logs[0], "https://") {
					t.Fatal(logs)
				}
			}
		})
	}
}

func TestFailedTierLookupIsLoggedEvenWhenListSucceeds(t *testing.T) {
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/GetAiStudioBenefitTier") {
			return nil, context.DeadlineExceeded
		}
		return response(200, "[[]]"), nil
	}, 1)
	must(t, g.refresh(s, "acc0"))
	rows, err := g.store.history("logs")
	must(t, err)
	count := 0
	for _, row := range rows {
		if row.Source == "UpstreamNet" && strings.Contains(row.Message, "GetAiStudioBenefitTier") && strings.Contains(row.Message, "[acc0]") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("tier failure count %d", count)
	}
}

func TestRequestIDsReachNetworkDiagnostics(t *testing.T) {
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	}, 1)
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if w.Code != 504 {
		t.Fatal(w.Code)
	}
	calls, err := g.store.history("calls")
	must(t, err)
	events, err := g.store.history("logs")
	must(t, err)
	for _, event := range events {
		if event.Source == "UpstreamNet" && strings.Contains(event.Message, "["+calls[0].ID+"]") && strings.Contains(event.Message, "GenerateContent") {
			return
		}
	}
	t.Error("no matching GenerateContent failure")
}

func TestDiagnosticsReportProxyStatusWithoutLeakingOrResolvingTwice(t *testing.T) {
	proxy, _ := url.Parse("http://private-user:private-pass@private-host:8080")
	var calls int
	tr := &http.Transport{Proxy: func(r *http.Request) (*url.URL, error) { calls++; return proxy, nil }}
	observeProxy(tr)
	trace := &upstreamTrace{started: time.Now()}
	req, err := http.NewRequestWithContext(context.WithValue(context.Background(), traceKey{}, trace), "GET", studio, nil)
	must(t, err)
	result, err := tr.Proxy(req)
	must(t, err)
	if result != proxy || calls != 1 {
		t.Fatal("proxy selection changed")
	}
	line := trace.failure(context.DeadlineExceeded, "AIStudioPage", time.Now())
	if !strings.Contains(line, "proxy=true") || strings.Contains(line, "private-") {
		t.Fatal(line)
	}
}

func TestOptionalTierHTTPFailureIsVisibleWithoutErrorBody(t *testing.T) {
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/GetAiStudioBenefitTier") {
			return response(503, "private-response"), nil
		}
		return response(200, "[[]]"), nil
	}, 1)
	must(t, g.refresh(s, "acc0"))
	rows, err := g.store.history("logs")
	must(t, err)
	for _, r := range rows {
		if strings.Contains(r.Message, "GetAiStudioBenefitTier") && strings.Contains(r.Message, "503") && !strings.Contains(r.Message, "private-response") {
			return
		}
	}
	t.Error("missing status for failed benefit tier request")
}
