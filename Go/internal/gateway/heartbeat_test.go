package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestPreHeaderHeartbeatPreferences(t *testing.T) {
	o := defaults().Options
	if o.PreHeaderHeartbeat != HeartbeatTunnel {
		t.Fatal("new installations should only precommit tunnel streams")
	}
	for _, tc := range []struct {
		patch string
		want  HeartbeatScope
	}{
		{`{"tunnelHeartbeat":false}`, HeartbeatOff},
		{`{"tunnelHeartbeat":true}`, HeartbeatTunnel},
		{`{"preHeaderHeartbeat":"all","tunnelHeartbeat":false}`, HeartbeatAll},
		{`{"heartbeat":false}`, HeartbeatAll},
	} {
		must(t, json.Unmarshal([]byte(tc.patch), &o))
		if o.PreHeaderHeartbeat != tc.want || o.Port != 18080 {
			t.Fatalf("unexpected settings after %s", tc.patch)
		}
	}
	g, _ := testGateway(t, nil, 0)
	save := func(scope string) error {
		data, err := json.Marshal(M{"version": g.state()["settingsVersion"], "options": M{"preHeaderHeartbeat": scope}})
		must(t, err)
		return g.savePreferences(data)
	}
	for _, scope := range []string{"off", "tunnel", "all"} {
		must(t, save(scope))
		saved, err := g.store.Load()
		must(t, err)
		data, err := json.Marshal(g.state()["options"])
		must(t, err)
		if string(saved.Options.PreHeaderHeartbeat) != scope || !strings.Contains(string(data), `"preHeaderHeartbeat":"`+scope+`"`) || strings.Contains(string(data), "tunnelHeartbeat") {
			t.Fatalf("incorrect saved or advertised heartbeat scope %q", scope)
		}
	}
	if save("invalid") == nil || g.Snapshot().Options.PreHeaderHeartbeat != HeartbeatAll {
		t.Fatal("invalid setting should not change the active scope")
	}
}

func TestPreHeaderHeartbeatScopes(t *testing.T) {
	for _, tc := range []struct {
		scope          HeartbeatScope
		direct, tunnel bool
	}{
		{HeartbeatOff, false, false},
		{HeartbeatTunnel, false, true},
		{HeartbeatAll, true, true},
	} {
		for _, idle := range []bool{false, true} {
			o := Options{Heartbeat: idle, PreHeaderHeartbeat: tc.scope}
			for viaTunnel, want := range map[bool]bool{false: tc.direct, true: tc.tunnel} {
				for _, stream := range []bool{false, true} {
					h := newHeartbeat(stream, viaTunnel, o)
					if (h.next != nil) != (stream && want) {
						t.Errorf("unexpected pre-header timer for %s, stream=%v, tunnel=%v, idle=%v", tc.scope, stream, viaTunnel, idle)
					}
					h.afterFrame()
					if (h.next != nil) != (stream && idle) {
						t.Error("only the idle option should control heartbeats after the first payload")
					}
					h.stop()
				}
			}
		}
	}
}

type heartbeatRecorder struct {
	*httptest.ResponseRecorder
	start   time.Time
	flushes []time.Duration
}

func (w *heartbeatRecorder) Flush() {
	w.flushes = append(w.flushes, time.Since(w.start))
	w.ResponseRecorder.Flush()
}

func TestPreHeaderHeartbeatWithSlowFirstFrame(t *testing.T) {
	for _, format := range []string{"sse", "jsonStream"} {
		t.Run(format, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
					if !strings.HasSuffix(r.URL.Path, "/GenerateContent") {
						return response(200, "[]"), nil
					}
					reader, writer := io.Pipe()
					go func() {
						defer writer.Close()
						time.Sleep(160 * time.Second)
						_, _ = io.WriteString(writer, sampleStream("ready", 1))
					}()
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: reader}, nil
				}, 1)
				o := g.Snapshot().Options
				o.PreHeaderHeartbeat, o.Heartbeat = HeartbeatAll, false
				must(t, g.Configure(o))
				body := strings.TrimSuffix(openAIRequest, "}") + `,"stream":true}`
				path := "/v1/chat/completions"
				if format == "jsonStream" {
					path, body = jsonStreamPath, geminiHeartbeatRequest
				}
				req := httptest.NewRequest("POST", path, strings.NewReader(body))
				req.Header.Set("x-api-key", g.DefaultKey())
				w := &heartbeatRecorder{ResponseRecorder: httptest.NewRecorder(), start: time.Now()}
				g.api(s, w, req)
				want := []time.Duration{100 * time.Second, 125 * time.Second, 150 * time.Second, 160 * time.Second}
				if len(w.flushes) < len(want) || !slices.Equal(w.flushes[:len(want)], want) {
					t.Fatalf("unexpected flush times: %v", w.flushes)
				}
				got := w.Body.String()
				if format == "jsonStream" {
					items := heartbeatItems(t, w)
					if len(items) != 5 || !strings.Contains(string(items[3]), "ready") || !strings.Contains(string(items[4]), "STOP") {
						t.Fatal(got)
					}
					for _, item := range items[:3] {
						assertJSONHeartbeat(t, item)
					}
					if call := storedCall(t, g); call.First < 160000 || call.Usage.Total == 0 || call.Delivery != "jsonStream" {
						t.Fatalf("wrong first time or usage: %v %v %v", call.First, call.Usage, call.Delivery)
					}
					return
				}
				if !strings.HasPrefix(got, strings.Repeat(": keepalive\n\n", 3)+"data: ") ||
					!strings.Contains(got, "ready") || !strings.HasSuffix(got, "data: [DONE]\n\n") {
					t.Fatalf("missing heartbeats or model response: %s", got)
				}
			})
		})
	}
}

const jsonStreamPath = "/v1beta/models/pg-gemini-4-neon:streamGenerateContent"
const geminiHeartbeatRequest = `{"contents":[{"parts":[{"text":"hi"}]}]}`

func heartbeatItems(t *testing.T, w *heartbeatRecorder) []json.RawMessage {
	t.Helper()
	var items []json.RawMessage
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || w.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatalf("unexpected stream status %d, headers %v", w.Code, w.Header())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
		t.Fatalf("invalid JSON stream %q: %v", w.Body.String(), err)
	}
	return items
}

func assertJSONHeartbeat(t *testing.T, item json.RawMessage) {
	t.Helper()
	if string(item) != `{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"index":0}]}` {
		t.Fatalf("not an empty Gemini model text frame: %s", item)
	}
}

func TestGeminiJSONHeartbeatBeforeFirstAndMidStream(t *testing.T) {
	for _, tc := range []struct {
		name         string
		scope        HeartbeatScope
		tunnel, idle bool
		want         []int
	}{
		{"tunnel", HeartbeatTunnel, true, true, []int{100, 125, 130, 155, 180, 185, 185, 185}},
		{"direct", HeartbeatTunnel, false, true, []int{130, 155, 180, 185, 185, 185}},
		{"pre only", HeartbeatAll, false, false, []int{100, 125, 130, 185, 185, 185}},
		{"off", HeartbeatOff, true, false, []int{130, 185, 185, 185}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
					raw := multiFrameStream([]A{{A{nil, "first"}}, {A{nil, "last"}}}, 1)
					before, after, _ := strings.Cut(raw, "last")
					reader, writer := io.Pipe()
					go func() {
						defer writer.Close()
						time.Sleep(130 * time.Second)
						_, _ = io.WriteString(writer, before)
						time.Sleep(55 * time.Second)
						_, _ = io.WriteString(writer, "last"+after)
					}()
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: reader}, nil
				}, 1)
				g.mu.Lock()
				g.config.Options.PreHeaderHeartbeat = tc.scope
				g.config.Options.Heartbeat = tc.idle
				g.config.Options.TunnelEnabled = tc.tunnel
				g.mu.Unlock()
				req := httptest.NewRequest("POST", jsonStreamPath, strings.NewReader(geminiHeartbeatRequest))
				req.Header.Set("x-api-key", g.DefaultKey())
				w := &heartbeatRecorder{ResponseRecorder: httptest.NewRecorder(), start: time.Now()}
				if tc.tunnel {
					g.routeTunnel(nil, w, req)
				} else {
					g.api(s, w, req)
				}
				items := heartbeatItems(t, w)
				if len(w.flushes) != len(tc.want) || len(items) != len(tc.want)-1 {
					t.Fatalf("flushed %v: %s", w.flushes, w.Body)
				}
				for i, sec := range tc.want {
					if w.flushes[i] != time.Duration(sec)*time.Second {
						t.Fatalf("flush times %v, want %v", w.flushes, tc.want)
					}
					if sec != 130 && sec != 185 {
						assertJSONHeartbeat(t, items[i])
					}
				}
				call := storedCall(t, g)
				if call.First != 130000 || call.Usage.Total != 21 || call.Status != 200 || call.FinishReason != "STOP" {
					t.Fatalf("incorrect trace: first=%d usage=%v status=%d finish=%s", call.First, call.Usage, call.Status, call.FinishReason)
				}
				capture, err := g.store.detail("captures", call.Capture)
				must(t, err)
				if obj(capture.Data)["response"] != w.Body.String() {
					t.Fatal("wire capture omitted a heartbeat")
				}
			})
		})
	}
}

func TestGeminiJSONHeartbeatErrorFraming(t *testing.T) {
	for _, sec := range []int{90, 110} {
		synctest.Test(t, func(t *testing.T) {
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				time.Sleep(time.Duration(sec) * time.Second)
				return response(400, `{"error":{"message":"invalid request"}}`), nil
			}, 1)
			g.mu.Lock()
			g.config.Options.PreHeaderHeartbeat = HeartbeatAll
			g.mu.Unlock()
			req := httptest.NewRequest("POST", jsonStreamPath, strings.NewReader(geminiHeartbeatRequest))
			req.Header.Set("x-api-key", g.DefaultKey())
			w := &heartbeatRecorder{ResponseRecorder: httptest.NewRecorder(), start: time.Now()}
			g.api(s, w, req)
			body := w.Body.Bytes()
			if sec > 100 {
				items := heartbeatItems(t, w)
				if len(items) != 2 {
					t.Fatalf("wrong number of frames: %s", body)
				}
				assertJSONHeartbeat(t, items[0])
				body = items[1]
			} else if w.Code != 400 {
				t.Fatalf("expected early HTTP 400, got %d", w.Code)
			}
			var result M
			must(t, json.Unmarshal(body, &result))
			call := storedCall(t, g)
			if number(obj(result["error"])["code"]) != 400 || call.Status != 400 || call.First != 0 {
				t.Fatalf("error or TTFT changed: %s, status %d, first %d", body, call.Status, call.First)
			}
		})
	}
}

func multiFrameStream(partFrames []A, finish int) string {
	frames := A{}
	for i, parts := range partFrames {
		fin := 0
		if i == len(partFrames)-1 {
			fin = finish
		}
		frames = append(frames, A{A{A{A{parts, "model"}, fin}}})
	}
	frames = append(frames, array(2, A{12, 9, 21}))
	raw, _ := json.Marshal(A{frames, A{0}})
	return ")]}'\n" + string(raw)
}
