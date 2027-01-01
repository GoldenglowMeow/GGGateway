package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func armCaptured(t *testing.T, g *Gateway, id string) {
	t.Helper()
	for _, op := range []string{"preview", "arm"} {
		_, err := g.replayCommand(t.Context(), M{"op": op, "id": id})
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
	}
}

func TestReplayClientPayload(t *testing.T) {
	const chat = "/v1/chat/completions"
	const typed = `{"model":"pg-gemini-4-neon","input":"你好"}`
	const native = `{"contents":[{"parts":[{"text":"你好"}]}]}`
	const path = "/v1beta/models/pg-gemini-4-neon:"
	stream := func(body string) string { return strings.TrimSuffix(body, "}") + `,"stream":true}` }
	for _, test := range []struct{ path, body string }{
		{chat, openAIRequest}, {chat, stream(openAIRequest)},
		{"/v1/responses", typed}, {"/v1/responses", stream(typed)},
		{"/v1beta/interactions", typed}, {"/v1/interactions", stream(typed)},
		{path + "generateContent", native}, {path + "streamGenerateContent", native}, {path + "streamGenerateContent?alt=sse", native},
	} {
		t.Run(test.path, func(t *testing.T) {
			var upstream atomic.Int32
			g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
				upstream.Add(1)
				return response(200, sampleStream("世界", 1)), nil
			}, 1)
			original := apiCall(t, g, s, test.path, test.body)
			if original.Code != 200 {
				t.Fatal(original.Body.String())
			}
			calls, _, e := g.store.list("calls", 0, 10)
			must(t, e)
			source := calls[0]
			armCaptured(t, g, source.Capture)
			invalid := apiCall(t, g, s, test.path, "{")
			if invalid.Code != 400 {
				t.Fatal(invalid.Code)
			}
			got := apiCall(t, g, s, test.path, strings.Replace(test.body, "你好", "完全不同", 1))
			if got.Code != 200 || got.Body.String() != original.Body.String() || upstream.Load() != 1 || got.Header().Get("Content-Type") != original.Header().Get("Content-Type") {
				t.Fatalf("replayed response differs, HTTP %d, upstream calls %d, mime %q vs %q", got.Code, upstream.Load(), got.Header().Get("Content-Type"), original.Header().Get("Content-Type"))
			}
			calls, _, e = g.store.list("calls", 0, 10)
			must(t, e)
			found := false
			for _, c := range calls {
				if c.ReplayOf != source.ID {
					continue
				}
				found = true
				if c.ReplayCapture != source.Capture || c.ID == source.ID || c.Capture != "" || c.Usage.Total != 0 || len(c.Charges) != 0 || c.UpstreamRequests != 0 {
					t.Fatal("replay counted or captured again")
				}
			}
			if !found {
				t.Fatal("missing replay record")
			}
			apiCall(t, g, s, test.path, test.body)
			if upstream.Load() != 2 {
				t.Fatal("ticket was reusable")
			}
		})
	}
}

func TestReplayConcurrentMatchAndKeyRotation(t *testing.T) {
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) { return response(200, sampleStream("ok", 1)), nil }, 1)
	apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	calls, _, e := g.store.list("calls", 0, 10)
	must(t, e)
	source := calls[0]
	armCaptured(t, g, source.Capture)
	for _, change := range []func(*Event){
		func(v *Event) { v.KeyID += "x" }, func(v *Event) { v.Model += "-search" }, func(v *Event) { v.Delivery = "sse" }, func(v *Event) { v.Protocol = "Gemini" },
	} {
		v := source
		change(&v)
		if handled, _ := g.claimReplay(t.Context(), s, &v, &output{w: httptest.NewRecorder()}); handled {
			t.Fatal("wrong request consumed ticket")
		}
	}
	var count atomic.Int32
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			v := source.snapshot()
			if handled, err := g.claimReplay(t.Context(), s, &v, &output{w: httptest.NewRecorder()}); handled && err == nil {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal(count.Load())
	}
	armCaptured(t, g, source.Capture)
	must(t, g.editKey(M{"action": "update", "id": source.KeyID, "name": "renamed", "value": g.DefaultKey()}))
	if g.replay == nil || g.replay.Key != "renamed" {
		t.Fatal("rename cancelled pending response")
	}
	must(t, g.editKey(M{"action": "update", "id": source.KeyID, "name": "renamed", "value": "new-local-value"}))
	if _, e := g.replayCommand(t.Context(), M{"op": "arm", "id": source.Capture}); e == nil || g.replay != nil {
		t.Fatal("old key still eligible")
	}
}

func TestReplayDisconnect(t *testing.T) {
	for _, stream := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		streamBody := openAIRequest
		if stream {
			streamBody = strings.TrimSuffix(streamBody, "}") + `,"stream":true}`
		}
		g, s := testGateway(t, func(req *http.Request) (*http.Response, error) {
			httptrace.ContextClientTrace(req.Context()).WroteRequest(httptrace.WroteRequestInfo{})
			cancel()
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(30 * time.Millisecond):
				return response(200, sampleStream("late", 1)), nil
			}
		}, 1)
		g.mu.Lock()
		g.config.Options.KeepReceiving = true
		g.mu.Unlock()
		r := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(streamBody))
		r.Header.Set("X-Api-Key", g.DefaultKey())
		g.api(s, httptest.NewRecorder(), r)
		calls, _, e := g.store.list("calls", 0, 10)
		must(t, e)
		if calls[0].Status != 499 || !calls[0].ResponseSaved {
			t.Fatalf("expected a complete cancelled response, got %d %q", calls[0].Status, calls[0].Message)
		}
		armCaptured(t, g, calls[0].Capture)
		got := apiCall(t, g, s, "/v1/chat/completions", streamBody)
		b, _ := io.ReadAll(got.Result().Body)
		if !strings.Contains(string(b), "late") {
			t.Fatal("missing recovered response")
		}
	}
}

func TestReplayEligibilityAndHeartbeat(t *testing.T) {
	const frame = `{"candidates":[{"finishReason":"STOP"}]}`
	v := Event{ID: "test", Capture: "call", Protocol: "Gemini", Model: "demo", Status: 200, KeyID: "key",
		Details: Details{Category: "chat", Delivery: "jsonStream", KeyVersion: "key"},
		Data:    M{"response": "[" + geminiHeartbeat + "," + geminiHeartbeat + "," + frame + "," + geminiHeartbeat + "]"}}
	got, e := replayBody(v)
	must(t, e)
	if strings.TrimSpace(got) != "["+frame+"]" {
		t.Fatal(got)
	}
	v.Protocol = "OpenAI"
	v.Delivery = "sse"
	data := "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	v.Data = M{"response": strings.Repeat(": keepalive\n\n", 3) + data}
	got, e = replayBody(v)
	must(t, e)
	if got != data {
		t.Fatal(got)
	}
	for _, change := range []func(*Event){
		func(e *Event) { e.KeyVersion = "" }, func(e *Event) { e.ResponseCut = true },
		func(e *Event) { e.ReplayOf = "call" }, func(e *Event) { e.Status = 499 },
		func(e *Event) { e.Data = M{"response": "data: {}\n\n"} },
	} {
		copy := v
		change(&copy)
		if _, err := replayBody(copy); err == nil {
			t.Fatal("ineligible source accepted")
		}
	}
}

func TestReplayReplacementExpiryAndClear(t *testing.T) {
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) { return response(200, sampleStream("ok", 1)), nil }, 1)
	apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	calls, _, e := g.store.list("calls", 0, 10)
	must(t, e)
	id := calls[0].Capture
	armCaptured(t, g, id)
	before := g.replay.Token
	if _, e := g.replayCommand(t.Context(), M{"op": "arm", "id": id}); e == nil {
		t.Fatal("blind replacement accepted")
	}
	_, e = g.replayCommand(t.Context(), M{"op": "arm", "id": id, "token": before})
	must(t, e)
	_, e = g.replayCommand(t.Context(), M{"op": "cancel", "token": before})
	must(t, e)
	g.mu.Lock()
	if g.replay == nil || g.replay.Token == before {
		g.mu.Unlock()
		t.Fatal("stale cancellation removed new ticket")
	}
	g.replay.Until = time.Now().Add(-time.Second).UnixMilli()
	g.validateReplayLocked()
	expired := g.replay == nil
	g.mu.Unlock()
	if !expired {
		t.Fatal("expired ticket still present")
	}
	armCaptured(t, g, id)
	must(t, g.store.clear("captures"))
	g.checkReplayRetention()
	if g.replay != nil {
		t.Fatal("cleared source still armed")
	}
}

func TestReplayDuringRegionPause(t *testing.T) {
	const path = "/v1/chat/completions"
	for _, pausedBeforeArm := range []bool{false, true} {
		var calls atomic.Int32
		g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return response(200, sampleStream("local", 1)), nil
		}, 1)
		original := apiCall(t, g, s, path, openAIRequest)
		records, _, err := g.store.list("calls", 0, 10)
		must(t, err)
		if pausedBeforeArm {
			g.pause(s, "region")
		}
		armCaptured(t, g, records[0].Capture)
		if !pausedBeforeArm {
			g.pause(s, "region")
		}
		checkMiss := func(body string) {
			t.Helper()
			miss := apiCall(t, g, s, path, body)
			if miss.Code != 403 || !strings.Contains(miss.Body.String(), regionMessage) {
				t.Fatalf("unmatched: HTTP %d %s", miss.Code, miss.Body.String())
			}
		}
		checkMiss(strings.TrimSuffix(openAIRequest, "}") + `,"stream":true}`)
		hit := apiCall(t, g, s, path, openAIRequest)
		if hit.Code != 200 || hit.Body.String() != original.Body.String() {
			t.Fatal(hit.Code, hit.Body.String())
		}
		checkMiss(openAIRequest)
		if calls.Load() != 1 {
			t.Fatal("upstream contacted while paused")
		}
		if s.ctx.Err() == nil || s.local.Err() != nil {
			t.Fatal("pause did not isolate local and upstream lifetimes")
		}
		g.Stop()
		if s.local.Err() == nil {
			t.Fatal("local request survived stop")
		}
	}
}

func TestReplayStopInterruptsReaderWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
			return response(200, sampleStream("source", 1)), nil
		}, 1)
		apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
		armCaptured(t, g, storedCall(t, g).Capture)
		g.store.reader.SetMaxOpenConns(1)
		held, err := g.store.reader.Conn(t.Context())
		must(t, err)
		defer held.Close()
		req, cancel := receiveRequest(t, g, openAIRequest)
		defer cancel()
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			g.api(s, w, req)
		}()
		synctest.Wait()
		if g.replay != nil || g.store.reader.Stats().WaitCount == 0 {
			t.Error("replay did not claim the ticket and wait for a reader")
		}
		g.Stop()
		synctest.Wait()
		select {
		case <-done:
			if w.Code != http.StatusGone {
				t.Errorf("stopped replay returned HTTP %d", w.Code)
			}
		default:
			t.Error("replay still waiting on a reader after service stop")
			must(t, held.Close())
			<-done
		}
	})
}

func TestReplayEndsWithRecordLifetime(t *testing.T) {
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) { return response(200, sampleStream("local", 1)), nil }, 1)
	apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	records, _, err := g.store.list("calls", 0, 10)
	must(t, err)
	v, err := g.store.detail("captures", records[0].Capture)
	must(t, err)
	limits := g.Snapshot().Options.Captures
	// Persist with a longer policy so pruning cannot hide a missing expiry check.
	now := time.Now()
	v.ID = "near-expiry"
	v.Time = now.Add(-time.Hour + time.Minute).UnixMilli()
	must(t, g.store.append("captures", v, limits))
	armCaptured(t, g, v.ID)
	g.mu.Lock()
	g.config.Options.Captures.Hours = 1
	g.validateReplayLocked()
	item := g.replayCopyLocked()
	g.mu.Unlock()
	if item == nil || item.Until != now.Add(time.Minute).UnixMilli() || item.Until != item.ExpiresAt {
		t.Fatal("ticket outlives source", item)
	}
	g.mu.Lock()
	g.replay.Time = now.Add(-time.Hour).UnixMilli()
	g.mu.Unlock()
	if ok, _ := g.claimReplay(t.Context(), s, &records[0], &output{w: httptest.NewRecorder()}); ok {
		t.Fatal("claimed expired record")
	}
	v.ID = "expired"
	v.Time = now.Add(-time.Hour).UnixMilli()
	must(t, g.store.append("captures", v, limits))
	for _, op := range []string{"preview", "arm"} {
		if _, err := g.replayCommand(t.Context(), M{"id": v.ID, "op": op}); err == nil {
			t.Fatalf("expired source allowed %s", op)
		}
	}
}

func TestSharedStatelessReplay(t *testing.T) {
	var cases []struct {
		Name, Protocol, Raw string
		Valid               bool
	}
	must(t, json.Unmarshal([]byte(wireFixture(t, "stateless-replay")), &cases))
	for _, tc := range cases {
		v := Event{ID: "test", Capture: "source", Model: "demo", Status: 200, KeyID: "key", Details: Details{Category: "chat", KeyVersion: "key"}}
		v.Protocol, v.Delivery, v.Data = tc.Protocol, "sse", M{"response": tc.Raw}
		if _, err := replayBody(v); (err == nil) != tc.Valid {
			t.Errorf("%s %s: expected valid=%v, got %v", tc.Protocol, tc.Name, tc.Valid, err)
		}
	}
}

func TestReplayFinalStatusAndExcerpt(t *testing.T) {
	v := Event{ID: "test", Capture: "source", Model: "demo", Status: 200, KeyID: "key", Details: Details{Category: "chat", KeyVersion: "key"}}
	for _, c := range []struct {
		protocol, delivery, body string
		valid                    bool
	}{
		{"Responses", "sync", `{"status":"failed"}`, false},
		{"Responses", "sync", `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, true},
		{"Interactions", "sync", `{"status":"requires_action"}`, true},
		{"Gemini", "jsonStream", `[{"candidates":[{"content":{"parts":[{"functionCall":{"args":{"finishReason":"STOP"}}}]}}]}]`, false},
		{"Gemini", "sync", `{"promptFeedback":{"blockReason":"SAFETY"}}`, true},
		{"Gemini", "sync", `{"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"}}`, false},
		{"Gemini", "sse", "data: {\"candidates\":[{\"finishReason\":\"MAX_TOKENS\"}]}\n\n", true},
		{"Gemini", "jsonStream", `[{"candidates":[{"finishReason":"STOP"}]}]x`, false},
		{"Gemini", "jsonStream", "[" + geminiHeartbeat + "]", false},
		{"OpenAI", "sse", "data: {}\n\ndata: [DONE]\n\n", false},
	} {
		v.Protocol, v.Delivery, v.Data = c.protocol, c.delivery, M{"response": c.body}
		if _, err := replayBody(v); (err == nil) != c.valid {
			t.Errorf("%s %s %s: %v", c.protocol, c.delivery, c.body, err)
		}
	}
	sse := `event: response.output_text.delta
data: {"delta":"hello"}

event: response.function_call_arguments.delta
data: {"delta":"private"}

event: response.output_text.done
data: {"text":"hello"}

event: response.completed
data: {"response":{"output":[{"content":[{"text":"hello"}]}]}}

`
	if excerpt := replayExcerpt(sse, "sse"); excerpt != "hello" {
		t.Fatal(excerpt)
	}
}

func TestReplayToolConfirmation(t *testing.T) {
	tool := array(10, A{"roll_dice", A{}, "call_1"})
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
		return response(200, multiFrameStream([]A{{tool}}, 1)), nil
	}, 1)
	rec := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "roll_dice") {
		t.Fatalf("no tool call: %s", rec.Body.String())
	}
	calls, _, err := g.store.list("calls", 0, 10)
	must(t, err)
	pre, err := g.replayCommand(t.Context(), M{"op": "preview", "id": calls[0].Capture})
	must(t, err)
	_, err = g.replayCommand(t.Context(), M{"op": "arm", "id": calls[0].Capture})
	if err == nil || !pre.(M)["record"].(*replayTicket).Tool {
		t.Fatalf("armed without confirmation: toolCalls=%d, preview.Tool=%t", calls[0].Tools, pre.(M)["record"].(*replayTicket).Tool)
	}
}

func TestReplayFailedResponses(t *testing.T) {
	for _, stream := range []bool{false, true} {
		g, s := testGateway(t, func(*http.Request) (*http.Response, error) { return response(200, sampleStream("", 10)), nil }, 1)
		body := "{\"model\":\"pg-gemini-4-neon\",\"input\":\"test\"}"
		if stream {
			body = strings.TrimSuffix(body, "}") + ",\"stream\":true}"
		}
		rec := apiCall(t, g, s, "/v1/responses", body)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "\"status\":\"failed\"") {
			t.Fatalf("did not produce failed status: %s", rec.Body.String())
		}
		calls, _, err := g.store.list("calls", 0, 10)
		must(t, err)
		_, err = g.replayCommand(t.Context(), M{"op": "arm", "id": calls[0].Capture})
		if err == nil {
			t.Errorf("failed generation armed unexpectedly")
		}
	}
}

func TestReplayGeminiNoFinish(t *testing.T) {
	const frame = `{"candidates":[{"content":{"parts":[{"text":"plain"}]}}]}`
	for delivery, body := range map[string]string{"sse": "data: " + frame + "\n\n", "jsonStream": "[" + frame + "]"} {
		v := Event{ID: "test", Capture: "call", Protocol: "Gemini", Model: "demo", Status: 200, KeyID: "key",
			Details: Details{Category: "chat", Delivery: delivery, KeyVersion: "key"}, Data: M{"response": body}}
		if _, err := replayBody(v); err == nil {
			t.Errorf("%s incomplete body accepted", delivery)
		}
	}
}

func TestReplayImmediatelyEvicted(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	limits := g.Snapshot().Options
	limits.Captures.MB = 1
	now := time.Now().UnixMilli()
	recent := Event{ID: "recent", Time: now, Data: M{"response": strings.Repeat("x", 600<<10)}}
	must(t, g.store.append("captures", recent, limits.Captures))
	call := Event{ID: "latecall", Time: now - 60000, Status: 499, Details: Details{ResponseSaved: true}, Message: "客户端断开后已收全响应"}
	late := call
	late.ID = "latecapture"
	late.Capture = call.ID
	late.Data = M{"response": strings.Repeat("y", 600<<10)}
	late.archive = &captureArchive{store: g.store, id: late.ID, budget: 1 << 20}
	g.persistCall(&callArchive{call: call, capture: &late, raw: []byte("{}"), captures: limits.Captures, calls: limits.Calls})
	after, err := g.store.detail("calls", call.ID)
	must(t, err)
	_, err = g.store.detail("captures", late.ID)

	if err == nil || after.ResponseSaved || after.Capture != "" {
		t.Fatal("marked saved despite immediate eviction")
	}
}
