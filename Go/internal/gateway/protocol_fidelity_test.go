package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func protocolFidelityModel(t *testing.T) Model {
	t.Helper()
	m, ok := builtInModel("gemini-3.8-flash")
	if !ok {
		t.Fatal("missing default model")
	}
	return m
}

func TestProtocolFidelityNumberRoundTrip(t *testing.T) {
	const record = "9007199254740993"
	var request M
	if decodeProtocolJSON([]byte(`{"k":1} {"k":2}`), &request) == nil {
		t.Fatal("accepted trailing JSON")
	}
	must(t, decodeProtocolJSON([]byte(`{"messages":[{"role":"user","content":"q"},{"role":"assistant","tool_calls":[{"id":"a","function":{"name":"lookup","arguments":"{\"id\":9007199254740993}"}}]},{"role":"tool","tool_call_id":"a","content":"{\"id\":9007199254740993}"}]}`), &request))
	m := protocolFidelityModel(t)
	intermediate, err := prepareIntermediateGemini(request, false, nil)
	must(t, err)
	enc, err := encodeIntermediate(intermediate, m, "", false, &signatures{})
	must(t, err)
	if at(enc.wire, 1, 1, 0, 0, 10, 1, 0, 0, 1, 1) != json.Number(record) || at(enc.wire, 1, 2, 0, 0, 11, 1, 0, 0, 1, 1) != json.Number(record) {
		t.Fatalf("tool data changed: %v", enc.wire)
	}
	part := array(10, A{"lookup", A{A{A{"id", A{nil, json.Number(record)}}, A{"", A{nil, 5}}}}, "a"})
	data, err := json.Marshal(A{A{A{A{A{A{A{part}, "model"}, 1}}}}})
	must(t, err)
	for _, mode := range []string{"gemini", "openai", "stream"} {
		recorder := httptest.NewRecorder()
		out := output{w: recorder, gemini: mode == "gemini", stream: mode == "stream", sse: mode == "stream", upstream: m.Name, cache: &signatures{}}
		must(t, consume(t.Context(), strings.NewReader(string(data)), out.accept))
		must(t, out.complete())
		if !strings.Contains(recorder.Body.String(), record) {
			t.Fatalf("%s changed id: %s", mode, recorder.Body.String())
		}
	}
	if unpack(at(part, 10, 1))[""] != 5 {
		t.Fatal("empty property name lost")
	}
}

func TestProtocolFidelityToolDepth(t *testing.T) {
	m := protocolFidelityModel(t)
	var v any = "end"
	for i := 1; i <= 65; i++ {
		v = M{"x": v}
		for _, part := range []M{{"functionCall": M{"name": "f", "args": v}}, {"functionResponse": M{"name": "f", "response": v}}, {"toolCall": M{"toolType": "SEARCH", "args": v}}} {
			wire, err := encodePart(part, m)
			if i < 64 {
				must(t, err)
				if !strings.Contains(string(mustProtocolJSON(t, wire)), "end") {
					t.Fatal("lost payload")
				}
			} else if err == nil || classify(err).Code != 400 {
				t.Fatalf("depth %d: %v", i, err)
			}
		}
	}
}

func mustProtocolJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	must(t, err)
	return b
}

func TestProtocolFidelityAliases(t *testing.T) {
	m := protocolFidelityModel(t)
	for _, outer := range []string{"extra_content", "extraContent", "direct"} {
		for _, inner := range []string{"thought_signature", "thoughtSignature"} {
			tc := M{"function": M{"name": "lookup"}, "id": "a"}
			for _, sig := range []string{"valid", " AY89-foreign", "   "} {
				if outer == "direct" {
					tc[inner] = sig
				} else {
					tc[outer] = M{"google": M{inner: sig}}
				}
				req := M{"messages": A{M{"role": "user", "content": "hi"}, M{"role": "assistant", "tool_calls": A{tc}}}}
				wire, _, _, err := encode(req, m, "", false, &signatures{})
				must(t, err)
				want := "valid"
				if sig != "valid" {
					want = "context_engineering_is_the_way_to_go"
				}
				if at(wire, 1, 1, 0, 0, 14) != want {
					t.Fatalf("%s/%s: %v", outer, inner, wire)
				}
			}
		}
	}
	var req M
	must(t, decodeProtocolJSON([]byte(`{"contents":[{"parts":[{"text":"question"}]},{"role":"model","parts":[{"functionCall":null,"function_call":{"name":"f","args":{"top_p":3}},"thoughtSignature":null,"thought_signature":"sig"}]}],"generationConfig":null,"generation_config":{"max_output_tokens":5,"topP":0,"top_p":0.5,"thinking_config":{"includeThoughts":false,"include_thoughts":true}},"tools":[{"functionDeclarations":null,"function_declarations":[{"name":"f"}]}]}`), &req))
	wire, _, _, err := encode(req, m, "", true, &signatures{})
	must(t, err)
	if number(at(wire, 3, 3)) != 5 || at(wire, 3, 5) != json.Number("0") || number(at(wire, 3, 16, 0)) != 0 || at(wire, 6, 0, 1, 0, 0) != "f" || at(wire, 1, 1, 0, 0, 14) != "sig" || at(wire, 1, 1, 0, 0, 10, 1, 0, 0, 0) != "top_p" {
		t.Fatalf("aliases: %v", wire)
	}
}

func TestProtocolFidelityNativeToolParts(t *testing.T) {
	m := protocolFidelityModel(t)
	for _, names := range [][2]string{{"toolCall", "toolResponse"}, {"tool_call", "tool_response"}} {
		input := M{"contents": A{M{"parts": A{M{"text": "q"}}}, M{"role": "model", "parts": A{M{names[0]: M{"toolType": "GOOGLE_SEARCH", "args": M{"q": "demo"}}}, M{names[1]: M{"toolType": "GOOGLE_SEARCH", "response": M{"result": "r"}}}}}, M{"parts": A{M{"text": "continue"}}}}}
		body, err := prepareIntermediateGemini(input, true, nil)
		must(t, err)
		result, err := encodeIntermediate(body, m, "", true, &signatures{})
		must(t, err)
		if len(arr(at(result.wire, 1))) != 3 || at(result.wire, 1, 1, 0, 0, 25, 1) != "google_search" || at(result.wire, 1, 1, 0, 1, 26, 1) != "google_search" {
			t.Fatalf("lost server history: %v", result.wire)
		}
	}
}

func TestProtocolFidelityZeroOutputLimit(t *testing.T) {
	for _, name := range []string{"gemini-4-neon", "gemini-4-hydrogen", "gemini-helium", "gemini-4-carbon"} {
		m, _ := builtInModel(name)
		for _, native := range []bool{false, true} {
			req := M{"messages": A{M{"role": "user", "content": "test"}}, "max_completion_tokens": 0}
			if native {
				req = M{"contents": A{M{"parts": A{M{"text": "test"}}}}, "generationConfig": M{"maxOutputTokens": 0}}
			}
			wire, _, _, err := encode(req, m, "", native, &signatures{})
			must(t, err)
			send := func(body A) (*http.Response, error) {
				if at(body, 3, 3) == nil || number(at(body, 3, 3)) != 0 || at(body, 3, 45) != nil {
					t.Fatalf("%s native=%v: %v", name, native, body)
				}
				return response(200, sampleStream("ok", 1)), nil
			}
			must(t, new(roundSeries).run(t.Context(), m, wire, signed{}, send, func(chunk) error { return nil }, &Event{}, nil))
		}
	}
}

func TestProtocolFidelitySchemas(t *testing.T) {
	for _, raw := range []string{
		`{"anyOf":[{"type":"integer"},{"type":"null"}],"minimum":5,"maximum":8,"description":"code"}`,
		`{"oneOf":[{"type":"integer"},{"type":"null"}],"minimum":5,"maximum":8,"description":"code"}`,
	} {
		var m M
		must(t, decodeProtocolJSON([]byte(raw), &m))
		s, err := schema(m)
		must(t, err)
		if number(at(s, 0)) != 3 || at(s, 3) != true || at(s, 2) != "code" || number(at(s, 10)) != 5 || number(at(s, 11)) != 8 {
			t.Fatalf("lost constraints: %v", s)
		}
	}
	var m M
	must(t, decodeProtocolJSON([]byte(`{"anyOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"null"}],"required":["a","invalid"]}`), &m))
	s, err := schema(m)
	must(t, err)
	if at(s, 7, 0) != "a" || len(arr(at(s, 7))) != 1 || at(s, 6, 0, 0) != "a" {
		t.Fatalf("required: %v", s)
	}
	s, err = schema(M{"type": A{"integer", "string", "null"}})
	must(t, err)
	if at(s, 3) != true || number(at(s, 17, 0, 0)) != 3 || number(at(s, 17, 1, 0)) != 1 {
		t.Fatalf("truncated type union: %v", s)
	}
	s, err = schema(M{"allOf": A{M{"properties": M{"x": M{"type": "integer", "minimum": 0}}}, M{"properties": M{"x": M{"maximum": 12}}}}})
	must(t, err)
	x := at(s, 6, 0, 1)
	if number(at(x, 0)) != 3 || at(x, 10) == nil || number(at(x, 11)) != 12 {
		t.Fatalf("allOf: %v", s)
	}
}

func TestProtocolFidelityCatalog(t *testing.T) {
	if _, err := readCatalog(`[[["unexpected"]]]`); err == nil {
		t.Fatal("malformed catalog accepted")
	}
	empty, err := readCatalog(`[[]]`)
	must(t, err)
	if len(empty) != 0 {
		t.Fatal(empty)
	}
	model := array(0, "models/demo", 7, A{"generateContent"}, 8, "0", 9, "0.37", 10, "17", 64, A{1}, 82, A{1}, 95, 1)
	bad := array(0, "models/demo:invalid", 7, A{"generateContent"}, 64, A{1})
	models, err := readCatalog(string(mustProtocolJSON(t, A{A{model, model, bad}})))
	must(t, err)
	if len(models) != 1 {
		t.Fatal(models)
	}
	m := models[0]
	if m.DefaultTemperature == nil || m.DefaultTopP == nil || m.DefaultTopK == nil ||
		*m.DefaultTemperature != 0 || *m.DefaultTopP != 0.37 || *m.DefaultTopK != 17 {
		t.Fatal(m)
	}
	for _, tier := range []string{"ProTrial", "UltraTrial", "Pro", ""} {
		if tierAllows(Account{Tier: tier}, m) == isTrialTier(tier) {
			t.Fatalf("paid-only model, tier=%s", tier)
		}
	}
}

func TestProtocolFidelityUnknownFeedback(t *testing.T) {
	for code, want := range map[int]string{0: "BLOCK_REASON_UNSPECIFIED", 2: "OTHER", 15: "UNKNOWN_BLOCK_REASON_15"} {
		got := decodeFrame(A{nil, A{code, nil, "message"}})
		if got.feedback["blockReason"] != want || got.feedback["blockReasonMessage"] != "message" || got.blocked() != (code != 0) {
			t.Fatalf("feedback %d: %+v", code, got)
		}
	}
}

func TestProtocolFidelityBigIntegerInOfflineAPI(t *testing.T) {
	const record = "9007199254740993"
	result := array(10, A{"lookup", A{A{A{"id", A{nil, json.Number(record)}}}}, "a"})
	data := mustProtocolJSON(t, A{A{A{A{A{A{A{result}, "model"}, 1}}}}})
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		var wire A
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&wire); err != nil {
			t.Error(err)
		}
		if at(wire, 1, 1, 0, 0, 10, 1, 0, 0, 1, 1) != json.Number(record) {
			t.Errorf("rounded request id: %v", wire)
		}
		return response(200, string(data)), nil
	}, 1)
	w := apiCall(t, g, s, "/v1beta/models/pg-gemini-3.8-flash:generateContent", `{"contents":[{"parts":[{"text":"question"}]},{"role":"model","parts":[{"functionCall":{"id":"a","name":"lookup","args":{"id":9007199254740993}}}]},{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"id":9007199254740993}}}]}]}`)
	if w.Code != 200 || strings.Count(w.Body.String(), record) != 1 {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestProtocolFidelityOpenAIControlsAndMessageRoles(t *testing.T) {
	m := protocolFidelityModel(t)
	req := M{"messages": A{M{"role": "system", "content": "one"}, M{"role": "developer", "content": "two"}}, "thinking": M{"type": "future"}, "reasoning_effort": "high", "thinking_budget": -42}
	wire, _, _, err := encode(req, m, "", false, &signatures{})
	must(t, err)
	if at(wire, 5) != nil || len(arr(at(wire, 1))) != 2 || number(at(wire, 3, 16, 3)) != 2 {
		t.Fatalf("system-only history or unknown thinking controls changed: %v", wire)
	}
	req = M{"messages": A{M{"role": "Assistant", "content": "answer"}, M{"role": "user", "content": A{M{"type": "text", "text": ""}, M{"type": "image_url", "image_url": M{"url": "data:;base64,eA=="}}}}}}
	wire, _, _, err = encode(req, m, "", false, &signatures{})
	must(t, err)
	if at(wire, 1, 0, 1) != "model" || len(arr(at(wire, 1, 1, 0))) != 1 || at(wire, 1, 1, 0, 0, 2, 0) != "application/octet-stream" {
		t.Fatal(wire)
	}
}
