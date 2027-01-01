package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func receiveRequest(t *testing.T, g *Gateway, body string) (*http.Request, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("X-Api-Key", g.DefaultKey())
	return req, cancel
}

func TestReceiveCancelDuringPreparation(t *testing.T) {
	hits := 0
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
		hits++
		return response(200, sampleStream("unexpected", 1)), nil
	}, 1)
	req, cancel := receiveRequest(t, g, openAIRequest)
	defer cancel()
	g.mu.Lock()
	g.config.Options.KeepReceiving = true
	s.sessions["acc0"].logDiagnostic = func(source, level, line string) {
		if source == "Upstream" && strings.Contains(line, "发起第 1 次上游请求") {
			cancel()
		}
	}
	g.mu.Unlock()
	g.api(s, httptest.NewRecorder(), req)
	if v := storedCall(t, g); hits != 0 || v.Status != 499 || v.ResponseSaved {
		t.Fatalf("transport calls %d, status %d, saved %t", hits, v.Status, v.ResponseSaved)
	}
}

// Hold the transport at a fixed point while the downstream cancellation is
// processed. No sleeps, sockets or real generation requests are needed.
func TestReceiveRequestBoundary(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		wrote, failed, detached bool
	}{
		{name: "queued"},
		{name: "writing"},
		{name: "failed write", wrote: true, failed: true},
		{name: "before first byte", wrote: true, detached: true},
		{name: "staged upload fits once", wrote: true, detached: true},
		{name: "stop service", wrote: true, detached: true},
		{name: "request over budget", wrote: true},
		{name: "staged upload over budget", wrote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				arrived, release := make(chan struct{}), make(chan struct{})
				g, s := testGateway(t, func(req *http.Request) (*http.Response, error) {
					trace := httptrace.ContextClientTrace(req.Context())
					if tc.name != "queued" {
						trace.GotConn(httptrace.GotConnInfo{})
					}
					if tc.wrote {
						var info httptrace.WroteRequestInfo
						if tc.failed {
							info.Err = io.ErrClosedPipe
						}
						trace.WroteRequest(info)
					}
					close(arrived)
					select {
					case <-req.Context().Done():
						return nil, req.Context().Err()
					case <-release:
						return response(200, sampleStream("late", 1)), nil
					}
				}, 1)
				g.mu.Lock()
				g.config.Options.KeepReceiving = true
				g.config.Options.Captures.MB = 1
				g.mu.Unlock()
				body := openAIRequest
				switch tc.name {
				case "request over budget":
					body = strings.TrimSuffix(body, "}") + `,"unused":"` + strings.Repeat("x", 1<<20) + `"}`
				case "staged upload fits once":
					// The client and upstream bodies fit together. Charging the
					// client again would incorrectly cancel detached reception.
					body = strings.Replace(body, "你好", strings.Repeat("x", 400<<10), 1)
				case "staged upload over budget":
					body = strings.Replace(body, "你好", strings.Repeat("x", 600<<10), 1)
				}
				req, cancel := receiveRequest(t, g, body)
				done := make(chan struct{})
				go func() {
					defer close(done)
					g.api(s, httptest.NewRecorder(), req)
				}()
				select {
				case <-arrived:
				case <-done:
					t.Fatal("request didn't reach transport")
				}
				cancel()
				synctest.Wait()
				g.mu.Lock()
				active := len(g.receiving)
				g.mu.Unlock()
				if (active == 1) != tc.detached {
					t.Errorf("background jobs %d, expected detached %t", active, tc.detached)
				}
				if tc.name == "stop service" {
					g.Stop()
					synctest.Wait()
				}
				wantSaved := tc.detached && tc.name != "stop service"
				if !wantSaved {
					select {
					case <-done:
					default:
						t.Error("cancellation didn't stop transport")
					}
				}
				close(release)
				<-done
				v := storedCall(t, g)
				if v.Status != 499 || v.ResponseSaved != wantSaved || len(g.receiving) != 0 {
					t.Fatalf("status %d, saved %t, background jobs %d", v.Status, v.ResponseSaved, len(g.receiving))
				}
			})
		})
	}
}

func TestReceiveDetachedFailure(t *testing.T) {
	const model = "gemini-4-neon"
	for _, tc := range []struct {
		name                 string
		daily, rpc, cooldown bool
	}{
		{"rate limit", false, false, true},
		{"daily HTTP", true, false, true},
		{"daily RPC", true, true, true},
		{"cooldown off", true, true, false},
		{"continuation", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hits := 0
				reqCtx, cancel := context.WithCancel(t.Context())
				defer cancel()
				g, s := testGateway(t, func(req *http.Request) (*http.Response, error) {
					hits++
					httptrace.ContextClientTrace(req.Context()).WroteRequest(httptrace.WroteRequestInfo{})
					cancel()
					synctest.Wait()
					if tc.daily {
						return dailyError(t, model, tc.rpc), nil
					}
					if tc.name == "continuation" {
						var v A
						_ = parse(sampleStream("partial", 22), &v)
						v[0] = append(arr(v[0]), array(0, A{array(8, "next")}))
						raw, _ := json.Marshal(v)
						return response(200, string(raw)), nil
					}
					return response(429, `{"error":{"message":"Quota exceeded"}}`), nil
				}, 2)
				g.mu.Lock()
				o := &g.config.Options
				o.KeepReceiving, o.Retry, o.RetryMS = true, true, 0
				o.RetryPolicy.DailyCooldown = tc.cooldown
				o.RetryPolicy.Rules.Daily, o.RetryPolicy.Rules.Rate = retryAndSwitch, retryAndSwitch
				g.mu.Unlock()
				req := httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/v1/chat/completions", strings.NewReader(openAIRequest))
				req.Header.Set("X-Api-Key", g.DefaultKey())
				g.api(s, httptest.NewRecorder(), req)
				v := storedCall(t, g)
				if hits != 1 || v.Status != 499 || v.ResponseSaved || v.Retries != 0 || v.Switches != 0 || v.Rounds != 0 {
					t.Fatalf("hits %d, status %d, saved %t, retries %d, switches %d, continuations %d", hits, v.Status, v.ResponseSaved, v.Retries, v.Switches, v.Rounds)
				}
				if tc.name == "continuation" {
					return
				}
				if !slices.ContainsFunc(v.Timeline, func(step Step) bool {
					return step.Name == "上游尝试失败" && strings.Contains(step.Note, "429")
				}) {
					t.Error("missing upstream error")
				}
				if tc.daily && !slices.ContainsFunc(v.Charges, func(c Charge) bool { return c.Limit == "requests" }) {
					t.Error("missing quota denial")
				}
				until := g.Snapshot().Accounts[0].Cooldowns[model]
				if (until > time.Now().UnixMilli()) != tc.cooldown {
					t.Fatalf("unexpected cooldown %d", until)
				}
			})
		})
	}
}

type brokenReceiveWriter struct {
	*httptest.ResponseRecorder
	flushes int
}

func (w *brokenReceiveWriter) FlushError() error {
	w.flushes++
	return io.ErrClosedPipe
}

func TestReceiveFailedFlushCapturesEachFrameOnce(t *testing.T) {
	g, s := testGateway(t, func(req *http.Request) (*http.Response, error) {
		httptrace.ContextClientTrace(req.Context()).WroteRequest(httptrace.WroteRequestInfo{})
		return response(200, sampleStream("late", 1)), nil
	}, 1)
	g.mu.Lock()
	g.config.Options.KeepReceiving = true
	g.mu.Unlock()
	req, cancel := receiveRequest(t, g, strings.TrimSuffix(openAIRequest, "}")+`,"stream":true}`)
	defer cancel()
	w := &brokenReceiveWriter{ResponseRecorder: httptest.NewRecorder()}
	g.api(s, w, req)
	v := storedCall(t, g)
	if w.flushes != 1 || v.Status != 499 || !v.ResponseSaved {
		t.Fatalf("flushes %d, status %d, saved %t", w.flushes, v.Status, v.ResponseSaved)
	}
	record, err := g.store.detail("captures", v.Capture)
	must(t, err)
	content, err := replayBody(record)
	must(t, err)
	if strings.Count(content, `"role":"assistant"`) != 1 || strings.Count(content, "late") != 1 || !strings.HasSuffix(content, "data: [DONE]\n\n") {
		t.Error("failed or later frames were lost or duplicated")
	}
}

type receiveBody struct{ *strings.Reader }

func (b receiveBody) Read(p []byte) (int, error) {
	return b.Reader.Read(p[:min(len(p), 16<<10)])
}

func TestReceiveBudgetDuringUpstreamRead(t *testing.T) {
	for _, disconnected := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			text := strings.Repeat("x", 1200<<10)
			input := receiveBody{strings.NewReader(sampleStream(text, 1))}
			g, s := testGateway(t, func(req *http.Request) (*http.Response, error) {
				httptrace.ContextClientTrace(req.Context()).WroteRequest(httptrace.WroteRequestInfo{})
				if disconnected {
					cancel()
					synctest.Wait()
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(input)}, nil
			}, 1)
			g.mu.Lock()
			g.config.Options.KeepReceiving = true
			g.config.Options.Captures.MB = 1
			g.mu.Unlock()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(openAIRequest))
			req.Header.Set("X-Api-Key", g.DefaultKey())
			w := httptest.NewRecorder()
			g.api(s, w, req)
			v := storedCall(t, g)
			if disconnected {
				if input.Len() == 0 || v.Status != 499 || v.ResponseSaved || len(g.receiving) != 0 {
					t.Fatalf("unread %d, status %d, saved %t, active %d", input.Len(), v.Status, v.ResponseSaved, len(g.receiving))
				}
			} else if input.Len() != 0 || v.Status != 200 || !strings.Contains(w.Body.String(), text) {
				t.Fatalf("storage limit interrupted a live response, status %d", v.Status)
			}
		})
	}
}

func TestReceiveBufferedContentLimit(t *testing.T) {
	large := strings.Repeat("x", captureBufferLimit+1)
	for _, p := range []clientProtocol{protocolChat, protocolGemini, protocolResponses, protocolInteractions} {
		ctx, cancel := context.WithCancel(t.Context())
		r := &responseReceiver{budget: 8 << 20, cancel: cancel}
		if err := r.buffered([]M{{"inlineData": M{"mimeType": "audio/mpeg", "data": large}}}, p); err != nil || ctx.Err() != nil {
			t.Fatal("online client interrupted by storage limit")
		}
		if r.canSave() != (p == protocolChat || p == protocolResponses) {
			t.Fatalf("incorrect inline audio accounting for %v", p)
		}
		r.detached.Store(true)
		if err := r.buffered([]M{{"text": large}}, p); err == nil || ctx.Err() == nil {
			t.Fatalf("detached request continued past capture limit for %v", p)
		}
		cancel()
	}
}

// Let the peer consume the final bytes and close before Flush returns.
type terminalCloseWriter struct {
	*httptest.ResponseRecorder
	cancel    context.CancelFunc
	terminal  string
	hit, fail bool
}

func (w *terminalCloseWriter) FlushError() error {
	w.Flush()
	if !w.hit && strings.Contains(w.Body.String(), w.terminal) {
		w.hit = true
		w.cancel()
		synctest.Wait()
		if w.fail {
			return io.ErrClosedPipe
		}
	}
	return nil
}

func TestReceiveTerminalFlush(t *testing.T) {
	const typed = `{"model":"pg-gemini-4-neon","stream":true,"input":"hello"}`
	for _, tc := range []struct{ name, path, body, last string }{
		{"chat", "/v1/chat/completions", strings.TrimSuffix(openAIRequest, "}") + `,"stream":true}`, "data: [DONE]\n\n"},
		{"responses", "/v1/responses", typed, "event: response.completed\n"},
		{"interactions", "/v1/interactions", typed, "data: [DONE]\n\n"},
		{"json", jsonStreamPath, geminiHeartbeatRequest, "]\n"},
		{"sse", jsonStreamPath + "?alt=sse", geminiHeartbeatRequest, `"finishReason":"STOP"`},
	} {
		for _, fail := range []bool{false, true} {
			name := tc.name
			if fail {
				name += "/failed"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
						httptrace.ContextClientTrace(q.Context()).WroteRequest(httptrace.WroteRequestInfo{})
						return response(200, sampleStream("done", 1)), nil
					}, 1)
					g.mu.Lock()
					g.config.Options.KeepReceiving = true
					g.mu.Unlock()
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					req := httptest.NewRequestWithContext(ctx, "POST", tc.path, strings.NewReader(tc.body))
					req.Header.Set("X-Api-Key", g.DefaultKey())
					w := &terminalCloseWriter{ResponseRecorder: httptest.NewRecorder(), terminal: tc.last, cancel: cancel, fail: fail}
					g.api(s, w, req)
					v := storedCall(t, g)
					want := 200
					if fail {
						want = 499
					}
					if !w.hit || v.Status != want || v.ResponseSaved != fail || len(g.receiving) != 0 {
						t.Fatalf("terminal=%t status=%d saved=%t jobs=%d", w.hit, v.Status, v.ResponseSaved, len(g.receiving))
					}
				})
			})
		}
	}
}

func TestGenerationDeadlineAfterStreamCommit(t *testing.T) {
	chat := strings.TrimSuffix(openAIRequest, "}") + `,"stream":true}`
	const typed = `{"model":"pg-gemini-4-neon","stream":true,"input":"hello"}`
	for _, tc := range []struct{ name, path, body, terminal string }{
		{"preheader", "/v1/chat/completions", chat, "data: [DONE]"},
		{"chat", "/v1/chat/completions", chat, "data: [DONE]"},
		{"responses", "/v1/responses", typed, "event: response.failed"},
		{"interactions", "/v1/interactions", typed, "event: error"},
		{"json", jsonStreamPath, geminiHeartbeatRequest, "DEADLINE_EXCEEDED"},
		{"sse", jsonStreamPath + "?alt=sse", geminiHeartbeatRequest, "DEADLINE_EXCEEDED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
					reader, writer := io.Pipe()
					go func() {
						if tc.name != "preheader" {
							raw := multiFrameStream([]A{{A{nil, "first"}}, {A{nil, "never"}}}, 1)
							prefix, _, _ := strings.Cut(raw, "never")
							_, _ = io.WriteString(writer, prefix)
						}
						<-r.Context().Done()
						writer.CloseWithError(r.Context().Err())
					}()
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: reader}, nil
				}, 1)
				g.mu.Lock()
				g.config.Options.PreHeaderHeartbeat = HeartbeatAll
				g.config.Options.Heartbeat = false
				g.mu.Unlock()
				w := apiCall(t, g, s, tc.path, tc.body)
				v := storedCall(t, g)
				body := w.Body.String()
				if w.Code != 200 || v.Status != 504 || !strings.Contains(body, tc.terminal) ||
					!strings.Contains(body, "等待上游响应超时") || tc.name == "json" && !json.Valid(w.Body.Bytes()) {
					t.Fatalf("HTTP %d, status %d, body %s", w.Code, v.Status, body)
				}
			})
		})
	}
}
