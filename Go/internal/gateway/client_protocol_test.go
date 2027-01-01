package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSharedStatelessRequests(t *testing.T) {
	var cases []struct {
		Name, Protocol               string
		Body                         json.RawMessage
		Texts, Calls, Results, Tools []string
		Layers                       [][]int
		Turns, Stops                 json.RawMessage
		Thinking, ResponseSchema     json.RawMessage
		FunctionResponse             json.RawMessage
		ResponseMimeType             string
		TextSignature                string
		System                       string
		Search, Images               *int
		Error                        int
	}
	must(t, json.Unmarshal([]byte(wireFixture(t, "stateless-requests")), &cases))
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			var raw M
			must(t, decodeProtocolJSON(tc.Body, &raw))
			protocol := protocolForRoute("/v1/"+tc.Protocol, false)
			if !protocol.stateless() {
				t.Fatal(tc.Protocol)
			}
			selected := resolveRequest(defaultCatalog, str(raw["model"]))
			if selected.model.Name == "" {
				t.Fatal("missing test model")
			}
			var native M
			var recovery argumentRecovery
			err := validateStatelessRequest(protocol, raw)
			if err == nil {
				native, err = protocol.prepare(selected, raw, &recovery)
			}
			if tc.Error != 0 {
				if err == nil || classify(err).Code != tc.Error {
					t.Fatalf("want HTTP %d, got %v", tc.Error, err)
				}
				return
			}
			must(t, err)
			encoded, err := encodeIntermediate(native, selected.model, selected.level, true, &signatures{})
			must(t, err)
			if at(encoded.wire, 11) != nil {
				t.Fatal("unexpected previous turn ID in stateless request")
			}
			checkField := func(name string, expected json.RawMessage, actual any) {
				t.Helper()
				if expected == nil {
					return
				}
				var value any
				must(t, decodeProtocolJSON(expected, &value))
				got := mustProtocolJSON(t, actual)
				if want := mustProtocolJSON(t, value); string(got) != string(want) {
					t.Fatalf("%s %s, want %s", name, got, want)
				}
			}
			checkField("turns", tc.Turns, at(encoded.wire, 1))
			checkField("stops", tc.Stops, at(encoded.wire, 3, 1))
			checkField("thinking", tc.Thinking, at(encoded.wire, 3, 16))
			checkField("schema", tc.ResponseSchema, at(encoded.wire, 3, 8))
			checkField("function response", tc.FunctionResponse, at(encoded.wire, 1, 2, 0, 0, 11))
			if tc.ResponseMimeType != "" && at(encoded.wire, 3, 7) != tc.ResponseMimeType {
				t.Fatalf("response MIME type %v, want %q", at(encoded.wire, 3, 7), tc.ResponseMimeType)
			}
			var tools []string
			for _, tool := range arr(at(encoded.wire, 6)) {
				for slot, name := range map[int]string{0: "codeExecution", 3: "googleSearch", 7: "urlContext", 10: "googleMaps"} {
					if at(tool, slot) != nil {
						tools = append(tools, name)
					}
				}
				for _, fn := range arr(at(tool, 1)) {
					tools = append(tools, str(at(fn, 0)))
				}
			}
			if tc.Tools != nil && !slices.Equal(tools, tc.Tools) {
				t.Fatalf("tools: %v, want %v", tools, tc.Tools)
			}
			if tc.Layers != nil {
				for i, expected := range tc.Layers {
					got, _ := json.Marshal(at(encoded.wire, 1, 0, 0, i, 44+i, 2))
					want, _ := json.Marshal(expected)
					if string(got) != string(want) {
						t.Fatalf("layers %s, want %s", got, want)
					}
				}
			}
			if tc.TextSignature != "" && at(encoded.wire, 1, 1, 0, 0, 14) != tc.TextSignature {
				t.Fatalf("lost text signature: %v", native)
			}
			var texts, calls, results []string
			images, search := 0, 0
			for _, content := range arr(native["contents"]) {
				for _, item := range arr(obj(content)["parts"]) {
					p := obj(item)
					if text, ok := p["text"].(string); ok {
						texts = append(texts, text)
					}
					if c := obj(p["functionCall"]); c != nil {
						calls = append(calls, str(c["name"]))
					}
					if c := obj(p["functionResponse"]); c != nil {
						results = append(results, str(c["name"]))
					}
					if strings.HasPrefix(str(obj(p["inlineData"])["mimeType"]), "image/") {
						images++
					}
				}
			}
			for _, item := range arr(native["tools"]) {
				if obj(item)["googleSearch"] != nil {
					search++
				}
			}
			if tc.Texts != nil && !slices.Equal(tc.Texts, texts) || tc.Calls != nil && !slices.Equal(tc.Calls, calls) || tc.Results != nil && !slices.Equal(tc.Results, results) ||
				tc.Images != nil && *tc.Images != images || tc.Search != nil && *tc.Search != search ||
				tc.System != "" && str(obj(at(obj(native["systemInstruction"])["parts"], 0))["text"]) != tc.System {
				t.Fatalf("unexpected normalized request: %v", native)
			}
		})
	}
}

func TestStatelessGenerationEndpoints(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/interactions", "/v1beta/interactions"} {
		for _, streaming := range []bool{false, true} {
			mode := "sync"
			if streaming {
				mode = "sse"
			}
			t.Run(path+"/"+mode, func(t *testing.T) {
				g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
					var wire A
					if err := json.NewDecoder(r.Body).Decode(&wire); err != nil || at(wire, 1, 0, 0, 0, 1) != "你好" || at(wire, 11) != nil {
						t.Error("stateless message did not reach generation intact")
					}
					return response(200, sampleStream("世界", 1)), nil
				}, 1)
				body, _ := json.Marshal(M{"model": "pg-gemini-4-neon", "input": "你好", "stream": streaming})
				w := apiCall(t, g, s, path, string(body))
				if w.Code != 200 {
					t.Fatal(w.Code, w.Body.String())
				}
				got := w.Body.String()
				google := path != "/v1/responses"
				proto, start, delta, finish, key, items := "Responses", "response.created", "response.output_text.delta", "response.completed", "response", "output"
				if google {
					proto, start, delta, finish, key, items = "Interactions", "interaction.created", "step.delta", "interaction.completed", "interaction", "steps"
				}
				var result M
				if !streaming {
					must(t, json.Unmarshal(w.Body.Bytes(), &result))
				} else {
					if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
						t.Fatal("wrong content type")
					}
					var id string
					var sawText bool
					for i, block := range strings.Split(strings.TrimSpace(got), "\n\n") {
						event, payload, ok := strings.Cut(block, "\ndata: ")
						if !ok || !strings.HasPrefix(event, "event: ") {
							t.Fatalf("invalid SSE: %.160s", block)
						}
						event = strings.TrimPrefix(event, "event: ")
						if event == "done" && payload == "[DONE]" && google && result != nil {
							continue
						}
						var frame M
						must(t, json.Unmarshal([]byte(payload), &frame))
						if google && frame["event_type"] != event || !google && (frame["type"] != event || number(frame["sequence_number"]) != int64(i)) {
							t.Fatal(frame)
						}
						if i == 0 {
							id = str(obj(frame[key])["id"])
							if event != start || id == "" {
								t.Fatal("missing start", event)
							}
						}
						if event == delta && strings.Contains(payload, "世界") {
							sawText = true
						}
						if event == finish {
							if !sawText || result != nil {
								t.Fatal("unexpected terminal event")
							}
							result = obj(frame[key])
						}
					}
					if id == "" || result["id"] != id {
						t.Fatal("missing or inconsistent response ID")
					}
				}
				if !strings.Contains(got, "世界") || str(result["id"]) == "" || result["status"] != "completed" || number(obj(result["usage"])["total_tokens"]) != 19 {
					t.Fatal("invalid result", result)
				}
				if (!streaming || !google) && len(arr(result[items])) != 1 {
					t.Fatal("missing final items", result)
				}
				if !google && result["store"] != false {
					t.Error("response claimed to have been stored")
				}
				list, _, err := g.store.list("calls", 0, 10)
				must(t, err)
				if len(list) != 1 || list[0].Protocol != proto || list[0].ClientFinish != "completed" || list[0].Delivery != mode || list[0].Usage.Total != 19 {
					t.Fatalf("incorrect %s %s call record: %+v", proto, mode, list)
				}
				entry, err := g.store.detail("captures", list[0].Capture)
				must(t, err)
				if entry.Protocol != proto || obj(entry.Data)["response"] != got {
					t.Fatal("capture did not match delivered response")
				}
			})
		}
	}
}

func TestStatelessRouteScope(t *testing.T) {
	var sent atomic.Int32
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
		sent.Add(1)
		return response(200, sampleStream("ok", 1)), nil
	}, 1)
	for _, path := range []string{"/v1/responses", "/v1/interactions", "/v1beta/interactions"} {
		for _, invalid := range []string{`{"input":"hi"}`, `{"model":"unknown","store":true,"input":"hi"}`, `{"model":"pg-gemini-4-neon","background":true,"input":"hi"}`} {
			if w := apiCall(t, g, s, path, invalid); w.Code != 400 || !json.Valid(w.Body.Bytes()) {
				t.Fatal(path, w.Code, w.Body.String())
			}
		}
		for suffix, data := range map[string]string{"/existing-id": "", "/existing-id/cancel": "{}"} {
			w := apiCall(t, g, s, path+suffix, data)
			var payload M
			must(t, json.Unmarshal(w.Body.Bytes(), &payload))
			detail := obj(payload["error"])
			if w.Code != 404 || detail == nil {
				t.Fatal(path+suffix, w.Code, payload)
			}
			if path == "/v1/responses" {
				if detail["type"] != "invalid_request_error" || detail["code"] != nil {
					t.Fatal("unexpected Responses route error", detail)
				}
			} else if detail["code"] != "not_found" {
				t.Fatal("unexpected Interactions route error", detail)
			}
		}
	}
	if sent.Load() != 0 {
		t.Fatal("rejected requests reached the upstream")
	}
	for _, path := range []string{"/responses", "/v1/v1/responses", "/interactions", "/v1beta/v1beta/interactions"} {
		if w := apiCall(t, g, s, path, `{"model":"pg-gemini-4-neon","input":"hi"}`); w.Code != 200 {
			t.Error(path, w.Code, w.Body.String())
		}
	}
	g.mu.Lock()
	g.config.Options.CompatibleRoutes = false
	g.mu.Unlock()
	for _, path := range []string{"/responses", "/v1/v1/responses", "/interactions", "/v1beta/v1beta/interactions"} {
		if w := apiCall(t, g, s, path, `{"model":"pg-gemini-4-neon","input":"hi"}`); w.Code != 404 {
			t.Error("strict route", path, w.Code)
		}
	}
}

func TestInteractionsErrorsAndRevision(t *testing.T) {
	g, s := testGateway(t, nil, 0)
	for _, path := range []string{"/v1/interactions", "/v1beta/interactions"} {
		for _, tc := range []struct {
			revision string
			auth     bool
			want     int
			code     string
		}{
			{"", false, 401, "authentication"},
			{"2026-05-07", true, 400, "invalid_request"},
			{"2026-05-20", true, 404, "model_not_found"},
			{"", true, 404, "model_not_found"},
		} {
			req := httptest.NewRequest("POST", path, strings.NewReader(`{"input":"hi","model":"unknown"}`))
			if tc.auth {
				req.Header.Set("x-goog-api-key", g.DefaultKey())
			}
			if tc.revision != "" {
				req.Header.Set("Api-Revision", tc.revision)
			}
			w := httptest.NewRecorder()
			g.api(s, w, req)
			var body M
			must(t, json.Unmarshal(w.Body.Bytes(), &body))
			if e := obj(body["error"]); w.Code != tc.want || e["code"] != tc.code || str(e["message"]) == "" {
				t.Fatalf("%s revision %q: %d %v", path, tc.revision, w.Code, body)
			}
		}
	}
}
