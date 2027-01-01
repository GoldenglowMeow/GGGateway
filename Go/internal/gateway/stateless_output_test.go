package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func newStatelessRecorder(protocol clientProtocol, stream bool) (*output, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	return &output{protocol: protocol, w: w, gemini: protocol.google(), stream: stream, sse: stream, search: true,
		created: 1780000000, id: "local_1", model: "alias", upstream: "upstream", cache: &signatures{}}, w
}

func readOutputEvents(t *testing.T, body string, protocol clientProtocol) []M {
	t.Helper()
	var events []M
	done := false
	for _, raw := range strings.Split(strings.TrimSpace(body), "\n\n") {
		if raw == ": keepalive" {
			continue
		}
		if done {
			t.Fatal("data after terminal marker")
		}
		header, data, ok := strings.Cut(raw, "\ndata: ")
		if !ok || !strings.HasPrefix(header, "event: ") {
			t.Fatalf("invalid SSE frame: %q", raw)
		}
		name := strings.TrimPrefix(header, "event: ")
		if name == "done" && data == "[DONE]" {
			done = true
			continue
		}
		var event M
		must(t, decodeProtocolJSON([]byte(data), &event))
		if field(event, "type", "event_type") != name {
			t.Fatalf("mismatched type: %s", raw)
		}
		if protocol == protocolResponses && (event["sequence_number"] == nil || number(event["sequence_number"]) != int64(len(events))) {
			t.Fatalf("non-sequential event: %s", raw)
		}
		events = append(events, event)
	}
	if len(events) == 0 || done != (protocol == protocolInteractions) {
		t.Fatalf("missing events or invalid termination: %s", body)
	}
	return events
}

func TestStatelessOutputItemsAndEvents(t *testing.T) {
	for _, protocol := range []clientProtocol{protocolResponses, protocolInteractions} {
		for _, stream := range []bool{false, true} {
			o, w := newStatelessRecorder(protocol, stream)
			o.responseOptions(M{"store": true, "input": "no echo", "metadata": M{"key": "value"}, "generation_config": M{"stream_function_call_arguments": true}})
			must(t, o.accept(chunk{responseID: "upstream-1", parts: []M{{"text": "first", "thought": true}}}))
			if stream && (!w.Flushed || !strings.Contains(w.Body.String(), "first")) || !stream && w.Body.Len() > 0 {
				t.Fatal("streaming was delayed or synchronous response emitted prematurely")
			}
			must(t, o.accept(chunk{parts: []M{
				{"text": " second", "thought": true},
				{"functionCall": M{"name": "lookup", "args": M{"n": json.Number("9007199254740993")}}, "thoughtSignature": "proof"},
				{"inlineData": M{"mimeType": "image/jpeg", "data": "QUJD"}},
				{"text": "A🙂"},
			}}))
			must(t, o.accept(chunk{parts: []M{{"text": "中文"}}, grounding: A{nil, nil, A{
				A{A{3, 5, 11, "中文"}, A{0, 0}}, A{A{3, 2, 5}, A{0}}, A{A{0, 0, 5, "first"}, A{0}},
			}}}))
			must(t, o.accept(chunk{responseID: "upstream-2", reason: "STOP",
				usage:     Usage{Input: 20, Output: 4, Thoughts: 7, Tools: 3, Cached: 12, Total: 34},
				grounding: A{nil, A{A{A{"https://example.invalid", "Source"}}}}}))
			must(t, o.complete())
			body := w.Body.String()
			if strings.Contains(body, "no echo") || strings.Contains(body, "upstream-") || strings.Contains(body, "choices") {
				t.Fatalf("unexpected client fields: %s", body)
			}
			var final M
			var events []M
			if stream {
				events = readOutputEvents(t, body, protocol)
				final = obj(field(events[len(events)-1], "response", "interaction"))
				if obj(field(events[0], "response", "interaction"))["id"] != o.id {
					t.Fatalf("missing initial id: %v", events[0])
				}
			} else {
				must(t, decodeProtocolJSON(w.Body.Bytes(), &final))
			}
			u := obj(final["usage"])
			if final["id"] != o.id || final["model"] != o.model || number(u["total_tokens"]) != 34 {
				t.Fatalf("invalid envelope: %v", final)
			}
			var callID string
			var notes A
			if protocol == protocolResponses {
				items := arr(final["output"])
				if len(items) != 4 || final["store"] != false || obj(final["metadata"])["key"] != "value" || final["status"] != "completed" || number(u["input_tokens"]) != 23 || number(u["output_tokens"]) != 11 || number(obj(u["output_tokens_details"])["reasoning_tokens"]) != 7 {
					t.Fatalf("response: %v", final)
				}
				lookup, photo := obj(items[1]), obj(items[2])
				callID = str(lookup["call_id"])
				msg := obj(at(obj(items[3])["content"], 0))
				notes = arr(msg["annotations"])
				if obj(at(obj(items[0])["summary"], 0))["text"] != "first second" || openAIThoughtSignature(lookup) != "proof" || lookup["arguments"] != `{"n":9007199254740993}` || photo["result"] != "QUJD" || photo["output_format"] != "jpeg" || msg["text"] != "A🙂中文" {
					t.Fatalf("items: %v", items)
				}
				done := 0
				for _, event := range events {
					i := number(event["output_index"])
					if id := event["item_id"]; id != nil && obj(items[i])["id"] != id {
						t.Fatalf("item ID changed: %v", event)
					}
					if event["type"] == "response.output_item.done" {
						if !reflect.DeepEqual(event["item"], items[i]) {
							t.Fatalf("replayed item changed: %v, %v", event, items[i])
						}
						done++
					}
				}
				if stream && (done != len(items) || !strings.Contains(body, "event: response.output_text.annotation.added")) {
					t.Fatal("missing item completion or citation")
				}
			} else {
				if final["status"] != "requires_action" || number(u["total_input_tokens"]) != 20 || number(u["total_output_tokens"]) != 4 || number(u["total_tool_use_tokens"]) != 3 || number(u["total_thought_tokens"]) != 7 {
					t.Fatalf("interaction: %v", final)
				}
				if stream {
					if final["steps"] != nil || len(o.stateless.items) != 0 {
						t.Fatal("stream retained steps")
					}
					starts, stops := 0, 0
					for _, event := range events {
						step, delta := obj(event["step"]), obj(event["delta"])
						switch event["event_type"] {
						case "step.start":
							if number(event["index"]) != int64(starts) || starts != stops {
								t.Fatalf("overlapping or reordered steps: %v", event)
							}
							starts++
							if step["type"] == "function_call" {
								callID = str(step["id"])
							}
						case "step.stop":
							stops++
						}
						if delta["type"] == "text_annotation_delta" {
							notes = arr(delta["annotations"])
						}
					}
					if starts != 3 || stops != 3 || !strings.Contains(body, "thought_signature") || !strings.Contains(body, "arguments_delta") || !strings.Contains(body, "9007199254740993") {
						t.Fatalf("steps: %v", events)
					}
				} else {
					steps := arr(final["steps"])
					if len(steps) != 3 || obj(steps[0])["signature"] != "proof" || obj(at(obj(steps[0])["summary"], 0))["text"] != "first second" {
						t.Fatalf("steps: %v", steps)
					}
					callID = str(obj(steps[1])["id"])
					content := arr(obj(steps[2])["content"])
					notes = arr(obj(at(content, 1))["annotations"])
					if number(obj(obj(steps[1])["arguments"])["n"]) != 9007199254740993 || obj(at(content, 0))["data"] != "QUJD" || obj(at(content, 1))["text"] != "A🙂中文" {
						t.Fatalf("interaction: %v", final)
					}
				}
			}
			start, end := int64(2), int64(4)
			if protocol == protocolInteractions {
				start, end = 5, 11
			}
			if len(notes) != 1 || number(obj(notes[0])["start_index"]) != start || number(obj(notes[0])["end_index"]) != end || obj(notes[0])["url"] != "https://example.invalid" {
				t.Fatalf("%s stream=%v citations: %v", protocol.label(), stream, notes)
			}
			if callID == "" || o.cache.get(o.upstream, callID) != "" {
				t.Fatal("invalid or prematurely cached call")
			}
			o.rememberSignatures()
			if o.cache.get(o.upstream, callID) != "proof" {
				t.Fatal("signature not associated with the emitted call ID")
			}
		}
	}
}

func TestStatelessOutputTerminalStates(t *testing.T) {
	for _, protocol := range []clientProtocol{protocolResponses, protocolInteractions} {
		for _, tc := range []struct{ reason, status, detail string }{
			{"MAX_TOKENS", "incomplete", "max_output_tokens"},
			{"SAFETY", "incomplete", "content_filter"},
			{"MALFORMED_FUNCTION_CALL", "failed", ""},
		} {
			o, w := newStatelessRecorder(protocol, true)
			must(t, o.accept(chunk{parts: []M{{"text": "partial"}}, reason: tc.reason}))
			err := o.complete()
			if protocol == protocolInteractions && tc.reason != "MAX_TOKENS" {
				var issue *problem
				if !errors.As(err, &issue) {
					t.Fatalf("expected generation error: %v", err)
				}
				o.reject(issue)
				events := readOutputEvents(t, w.Body.String(), protocol)
				last := events[len(events)-1]
				if last["event_type"] != "error" || obj(last["error"])["code"] != strings.ToLower(tc.reason) {
					t.Fatalf("generation error: %v", last)
				}
				continue
			}
			must(t, err)
			events := readOutputEvents(t, w.Body.String(), protocol)
			last := events[len(events)-1]
			final := obj(field(last, "response", "interaction"))
			if final["status"] != tc.status {
				t.Fatalf("terminal: %v", last)
			}
			if protocol == protocolResponses && (last["type"] != "response."+tc.status || tc.detail != "" && obj(final["incomplete_details"])["reason"] != tc.detail || tc.status == "failed" && obj(final["error"])["message"] != tc.reason) {
				t.Fatalf("invalid terminal: %v", last)
			}
		}
		for _, stage := range []int{0, 1, 2} {
			o, w := newStatelessRecorder(protocol, true)
			if stage == 1 {
				must(t, o.writePayload([]byte(": keepalive\n\n")))
			}
			if stage == 2 {
				must(t, o.accept(chunk{parts: []M{{"text": "partial"}}}))
			}
			o.reject(&problem{Code: 429, Message: "wait", RetryAfter: 5})
			if stage == 0 {
				if w.Code != 429 || w.Header().Get("Retry-After") != "5" || !strings.Contains(w.Body.String(), "wait") {
					t.Fatalf("ordinary rejection: %v", w)
				}
				continue
			}
			events := readOutputEvents(t, w.Body.String(), protocol)
			last := events[len(events)-1]
			if protocol == protocolResponses && (events[0]["type"] != "response.created" || events[1]["type"] != "response.in_progress" ||
				strings.Count(w.Body.String(), "event: response.created") != 1 || obj(events[0]["response"])["id"] != obj(last["response"])["id"]) {
				t.Fatalf("invalid stream start after commit: %v", events)
			}
			if protocol == protocolResponses && (last["type"] != "response.failed" || obj(obj(last["response"])["error"])["message"] != "wait") || protocol == protocolInteractions && (last["event_type"] != "error" || obj(last["error"])["message"] != "wait") {
				t.Fatalf("stream rejection: %v", last)
			}
		}
	}
}

func TestStatelessOutputInteractionBlockBeforeFirstFrame(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			c      chunk
			status int
			code   string
		}{
			{chunk{feedback: M{"blockReason": "SAFETY", "blockReasonMessage": "blocked"}}, 400, "safety"},
			{chunk{reason: "MALFORMED_FUNCTION_CALL"}, 502, "malformed_function_call"},
			{chunk{reason: "MODEL_ARMOR"}, 400, "content_blocked"},
		} {
			o, w := newStatelessRecorder(protocolInteractions, stream)
			must(t, o.accept(tc.c))
			var issue *problem
			if !errors.As(o.complete(), &issue) || w.Body.Len() != 0 {
				t.Fatal("committed success headers before a generation error")
			}
			o.reject(issue)
			var body M
			must(t, decodeProtocolJSON(w.Body.Bytes(), &body))
			if w.Code != tc.status || obj(body["error"])["code"] != tc.code {
				t.Fatalf("invalid error: %d %v", w.Code, body)
			}
		}
	}
}

type failedStatelessWriter struct{ *httptest.ResponseRecorder }

func (w failedStatelessWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestStatelessOutputLimitsAndDisconnect(t *testing.T) {
	for _, protocol := range []clientProtocol{protocolResponses, protocolInteractions} {
		o, w := newStatelessRecorder(protocol, true)
		o.w = failedStatelessWriter{w}
		err := o.accept(chunk{parts: []M{{"text": "hello"}}})
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("write failure lost: %v", err)
		}
		o, _ = newStatelessRecorder(protocol, protocol == protocolResponses)
		o.size = maxMergedResponseBytes
		var issue *problem
		if err := o.accept(chunk{parts: []M{{"text": "excess"}}}); !errors.As(err, &issue) || issue.Code != 502 {
			t.Fatalf("limit must be a protocol failure: %v", err)
		}
		o, _ = newStatelessRecorder(protocol, false)
		o.outputState().spans = make([]outputSpan, maxMergedResponseParts)
		if err := o.accept(chunk{parts: []M{{"text": "excess"}}}); !errors.As(err, &issue) || issue.Code != 502 {
			t.Fatalf("part limit: %v", err)
		}
	}
}

func TestStatelessOutputBuiltinToolsAndMedia(t *testing.T) {
	search := M{"toolCall": M{"toolType": "GOOGLE_SEARCH", "args": M{"query": "language"}}, "thoughtSignature": "search-proof"}
	found := M{"toolResponse": M{"toolType": "GOOGLE_SEARCH", "response": M{"result": A{M{"url": "https://example.invalid"}}}}}
	o, w := newStatelessRecorder(protocolInteractions, false)
	must(t, o.accept(chunk{reason: "STOP", parts: []M{
		search, found,
		{"executableCode": M{"code": "print(1)", "language": "PYTHON"}},
		{"codeExecutionResult": M{"outcome": "OUTCOME_OK", "output": "1"}},
		{"functionCall": M{"name": "scan", "args": M{}}},
		{"functionResponse": M{"name": "scan", "response": M{"ok": true}}},
		{"inlineData": M{"mimeType": "audio/L16;rate=24000;channels=1", "data": "QUJD"}},
		{"fileData": M{"mimeType": "video/mp4", "fileUri": "gs://bucket/video"}},
	}}))
	must(t, o.complete())
	var final M
	must(t, decodeProtocolJSON(w.Body.Bytes(), &final))
	steps := arr(final["steps"])
	if len(steps) != 7 || final["status"] != "completed" {
		t.Fatalf("unexpected steps: %v", steps)
	}
	for i, kind := range []string{"google_search", "code_execution", "function"} {
		call, result := obj(steps[i*2]), obj(steps[i*2+1])
		if call["type"] != kind+"_call" || result["type"] != kind+"_result" || str(call["id"]) == "" || call["id"] != result["call_id"] {
			t.Fatalf("unpaired tools: %v %v", call, result)
		}
	}
	content := arr(obj(steps[6])["content"])
	audio, video := obj(at(content, 0)), obj(at(content, 1))
	if at(obj(obj(steps[0])["arguments"])["queries"], 0) != "language" || obj(steps[0])["signature"] != "search-proof" ||
		audio["mime_type"] != "audio/l16" || number(audio["sample_rate"]) != 24000 || number(audio["channels"]) != 1 || video["uri"] != "gs://bucket/video" {
		t.Fatalf("incorrect media or search arguments: %v", steps)
	}
	o, w = newStatelessRecorder(protocolResponses, true)
	must(t, o.accept(chunk{parts: []M{search, found}}))
	must(t, o.complete())
	events := readOutputEvents(t, w.Body.String(), protocolResponses)
	item := obj(at(obj(events[len(events)-1]["response"])["output"], 0))
	if item["type"] != "web_search_call" || obj(item["action"])["query"] != "language" || !strings.Contains(w.Body.String(), "event: response.web_search_call.completed") {
		t.Fatal(w.Body.String())
	}
}

func TestStatelessOutputInteractionFunctionStreamingOption(t *testing.T) {
	var cases []struct {
		Name    string
		Request M
		Steps   []string
	}
	must(t, json.Unmarshal([]byte(wireFixture(t, "interaction-arguments")), &cases))
	for _, tc := range cases {
		o, w := newStatelessRecorder(protocolInteractions, true)
		o.responseOptions(tc.Request)
		must(t, o.accept(chunk{reason: "STOP", parts: []M{{"functionCall": M{"name": "scan", "id": "my_call", "args": M{"q": "same value"}}}}}))
		must(t, o.complete())
		var step M
		var encoded string
		var steps []string
		for _, event := range readOutputEvents(t, w.Body.String(), protocolInteractions) {
			if name := str(event["event_type"]); strings.HasPrefix(name, "step.") {
				steps = append(steps, name)
			}
			if event["event_type"] == "step.start" {
				step = obj(event["step"])
			}
			if d := obj(event["delta"]); d["type"] == "arguments_delta" {
				encoded += str(d["arguments"])
			}
		}
		if !reflect.DeepEqual(steps, tc.Steps) {
			t.Fatalf("%s: got steps %v, want %v", tc.Name, steps, tc.Steps)
		}
		deltas := slices.Contains(tc.Steps, "step.delta")
		args := obj(step["arguments"])
		if step["id"] != "my_call" || step["name"] != "scan" || args == nil || strings.Count(w.Body.String(), "same value") != 1 {
			t.Fatalf("malformed call or duplicated arguments: %s", w.Body.String())
		}
		if deltas && (len(args) != 0 || encoded != `{"q":"same value"}`) || !deltas && (args["q"] != "same value" || encoded != "") {
			t.Fatalf("configuration %v: %s", tc.Name, w.Body.String())
		}
	}
}

func TestStatelessInteractionSignedTextWithLateGrounding(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tail := range []bool{false, true} {
			o, w := newStatelessRecorder(protocolInteractions, stream)
			text := M{"text": "你🙂"}
			if !tail {
				text["thoughtSignature"] = "sig"
			}
			must(t, o.accept(chunk{parts: []M{text}}))
			if stream && !strings.Contains(w.Body.String(), "你🙂") {
				t.Fatal("text delayed")
			}
			if tail {
				must(t, o.accept(chunk{parts: []M{{"text": "", "thoughtSignature": "sig"}}}))
			}
			must(t, o.accept(chunk{reason: "STOP", grounding: A{nil, A{A{A{"https://example.com", "site"}}}, A{A{A{0, 3, 7, "🙂"}, A{0}}}}}))
			must(t, o.complete())
			body := w.Body.String()
			if strings.Count(body, `"signature":"sig"`) != 1 || strings.Count(body, "https://example.com") != 1 || strings.Index(body, "https://example.com") > strings.Index(body, `"signature":"sig"`) {
				t.Fatalf("stream=%v tail=%v: %s", stream, tail, body)
			}
			if stream {
				readOutputEvents(t, body, protocolInteractions)
			}
		}
	}
}

func TestInteractionCitationRetention(t *testing.T) {
	const url = "https://example.invalid"
	grounding := A{nil, A{A{A{url, "site"}}}, A{A{A{0, 3, 7, "🙂"}, A{0}}}}
	for _, tc := range []struct {
		name          string
		slot          int
		early, retain bool
	}{
		{"plain", -1, false, false},
		{"code execution", 0, false, false},
		{"custom function", 1, false, false},
		{"search", 3, false, true},
		{"url context", 7, false, true},
		{"maps", 10, false, true},

		{"grounding in first frame", -1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, w := newStatelessRecorder(protocolInteractions, true)
			var wire A
			if tc.slot >= 0 {
				wire = array(6, A{array(tc.slot, A{})})
			}
			o.configureCitations(wire)
			first := chunk{parts: []M{{"text": "你"}}}
			if tc.early {
				first.grounding = grounding
			}
			must(t, o.accept(first))
			must(t, o.accept(chunk{parts: []M{{"text": "🙂"}}}))
			if !strings.Contains(w.Body.String(), "🙂") || (o.stateless.text.Len() > 0) != tc.retain {
				t.Fatal("delayed delivery or incorrect retention")
			}
			must(t, o.accept(chunk{parts: []M{{"text": "", "thoughtSignature": "proof"}}}))
			end := chunk{reason: "STOP"}
			if tc.retain && !tc.early {
				end.grounding = grounding
			}
			must(t, o.accept(end))
			must(t, o.complete())
			body := w.Body.String()
			if strings.Contains(body, url) != tc.retain || !strings.Contains(body, "proof") {
				t.Fatal(body)
			}
			readOutputEvents(t, body, protocolInteractions)
		})
	}
}

func TestInteractionPlainStreamKeepsNoBody(t *testing.T) {
	o, w := newStatelessRecorder(protocolInteractions, true)
	o.configureCitations(nil)
	text := strings.Repeat("x", 64<<10)
	for range streamCitationBytes/len(text) + 1 {
		must(t, o.accept(chunk{parts: []M{{"text": text}}}))
		if !strings.Contains(w.Body.String(), text) {
			t.Fatal("missing text delta")
		}
		w.Body.Reset()
	}
	s := o.stateless
	if s.text.Cap() != 0 || s.part != nil || len(s.spans) != 1 || s.spans[0].content != nil || s.citationBytes != 0 || o.citations.full {
		t.Fatal("stream kept a copy of the emitted text or consumed the citation budget")
	}
	must(t, o.complete())
}
