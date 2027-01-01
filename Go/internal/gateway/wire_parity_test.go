package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestGenerationDefaultsFromCatalogCacheAndClient(t *testing.T) {
	raw, err := json.Marshal(A{A{array(0, "models/gemini-3.8-flash", 6, 42000, 7, A{"generateContent"},
		8, 0, 9, 0.71, 10, 17, 64, A{1, 52, 64})}})
	must(t, err)
	models, err := readCatalog(string(raw))
	must(t, err)
	cached, err := json.Marshal(models)
	must(t, err)
	var restored []Model
	must(t, json.Unmarshal(cached, &restored))
	if len(restored) != 1 {
		t.Fatal(restored)
	}
	m := restored[0]
	encodeConfig := func(m Model, body M, gemini bool) any {
		t.Helper()
		wire, _, _, err := encode(body, m, "", gemini, &signatures{})
		must(t, err)
		return at(wire, 3)
	}
	native := M{"contents": A{M{"parts": A{M{"text": "x"}}}}}
	openAI := M{"messages": A{M{"role": "user", "content": "x"}}}
	for _, cfg := range []any{encodeConfig(m, native, true), encodeConfig(m, openAI, false)} {
		if number(at(cfg, 3)) != 42000 || at(cfg, 4) != 0.0 || at(cfg, 5) != 0.71 || number(at(cfg, 6)) != 17 {
			t.Fatal(cfg)
		}
	}
	openAI["max_tokens"], openAI["temperature"], openAI["top_p"], openAI["top_k"] = 123, 0.3, 0, 0
	cfg := encodeConfig(m, openAI, false)
	if number(at(cfg, 3)) != 123 || at(cfg, 4) != 0.3 || at(cfg, 5) != 0 || at(cfg, 6) != nil {
		t.Fatal(cfg)
	}
	for _, builtin := range defaultCatalog {
		cfg := encodeConfig(Model{Name: builtin.Name}, native, true)
		if number(at(cfg, 3)) != builtin.Output || at(cfg, 4) != 1.0 || at(cfg, 5) != 0.95 || number(at(cfg, 6)) != 64 {
			t.Errorf("%s: %v", builtin.Name, cfg)
		}
	}
}

func TestSchemaNeedsJSONAndRejectsOnlyStandaloneNullTypes(t *testing.T) {
	m, _ := builtInModel("gemini-3.8-flash")
	bad := M{"type": "object", "properties": M{"x": M{"type": "NULL"}}}
	cfg := M{"responseSchema": bad}
	body := M{"contents": A{M{"parts": A{M{"text": "x"}}}}, "generationConfig": cfg}
	for _, mime := range []string{"", "text/plain"} {
		cfg["responseMimeType"] = mime
		wire, _, _, err := encode(body, m, "", true, &signatures{})
		must(t, err)
		if at(wire, 3, 8) != nil {
			t.Fatal(wire)
		}
	}
	cfg["responseMimeType"] = "application/json"
	for _, invalid := range []M{bad, {"type": A{"null"}}, {"oneOf": A{M{"type": "null"}}}} {
		cfg["responseSchema"] = invalid
		if _, _, _, err := encode(body, m, "", true, &signatures{}); err == nil || classify(err).Code != 400 {
			t.Fatalf("unsupported schema: %v, got %v", invalid, err)
		}
	}
	cfg["responseSchema"] = M{"anyOf": A{M{"type": "string"}, M{"type": "null"}}}
	wire, _, _, err := encode(body, m, "", true, &signatures{})
	must(t, err)
	if number(at(wire, 3, 8, 0)) != 1 || at(wire, 3, 8, 3) != true {
		t.Fatal(wire)
	}
	body["tools"] = A{M{"functionDeclarations": A{M{"name": "f", "parameters": bad}}}}
	if _, _, _, err := encode(body, m, "", true, &signatures{}); err == nil || classify(err).Code != 400 {
		t.Fatal(err)
	}
	body["toolConfig"] = M{"functionCallingConfig": M{"mode": "NONE"}}
	_, _, _, err = encode(body, m, "", true, &signatures{})
	must(t, err)
}

func TestMaxTokensRequiresSameFrameCheckpoint(t *testing.T) {
	m, _ := builtInModel("gemini-4-neon")
	for _, position := range []int{-1, 0, 1} {
		calls := 0
		send := func(body A) (*http.Response, error) {
			calls++
			if calls > 1 {
				if calls > 2 || at(body, 16) != "same" {
					t.Fatal("unexpected checkpoint", body)
				}
				return response(200, sampleStream("B", 1)), nil
			}
			var data A
			must(t, parse(sampleStream("A", 2), &data))
			frames := arr(data[0])
			switch position {
			case -1:
				frames = append(A{array(0, A{array(8, "early")})}, frames...)
			case 0:
				arr(at(frames, 0, 0))[0] = put(arr(at(frames, 0, 0, 0)), 8, "same")
			case 1:
				frames = append(frames, array(0, A{array(8, "late")}))
			}
			data[0] = frames
			b, err := json.Marshal(data)
			must(t, err)
			return response(200, string(b)), nil
		}
		var reason string
		err := new(roundSeries).run(t.Context(), m, A{"models/" + m.Name, nil, nil, A{}, nil}, signed{}, send, func(c chunk) error {
			reason = c.reason
			return nil
		}, &Event{}, nil)
		must(t, err)
		if position == 0 && (calls != 2 || reason != "STOP") || position != 0 && (calls != 1 || reason != "MAX_TOKENS") {
			t.Fatalf("position %d: %d calls, finish %s", position, calls, reason)
		}
	}
}

func wireFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("../../../shared/testdata/" + name + ".json")
	must(t, err)
	return string(data)
}

func TestCommonRequestCases(t *testing.T) {
	var cases []M
	must(t, decodeProtocolJSON([]byte(wireFixture(t, "request-cases")), &cases))
	for i, c := range cases {
		body := obj(c["body"])
		selected := resolveRequest(defaultCatalog, or(str(body["model"]), "pg-gemini-3.8-flash"))
		cache := &signatures{}
		for id, sig := range obj(c["cachedSignatures"]) {
			cache.store(selected.model.Name, id, str(sig))
		}
		gemini := body["contents"] != nil
		native, err := selected.prepare(body, gemini, nil)
		var encoded encodedRequest
		if err == nil {
			encoded, err = encodeIntermediate(native, selected.model, selected.level, gemini, cache)
		}
		if c["error"] != nil {
			if err == nil || int64(classify(err).Code) != number(c["error"]) {
				t.Errorf("case %d: %v", i, err)
			}
			continue
		}
		must(t, err)
		wire := encoded.wire
		if expected := arr(c["signatures"]); expected != nil {
			turns := arr(at(wire, 1))
			if system := at(wire, 5); system != nil {
				turns = append(A{system}, turns...)
			}
			actual := make(A, len(turns))
			for j, turn := range turns {
				var sigs A
				for _, part := range arr(at(turn, 0)) {
					sigs = append(sigs, at(part, 14))
				}
				actual[j] = sigs
			}
			if !reflect.DeepEqual(actual, expected) {
				t.Errorf("case %d: signatures %v, want %v", i, actual, expected)
			}
		}
		for _, literal := range arr(c["preserve"]) {
			if !strings.Contains(fmt.Sprint(wire), str(literal)) {
				t.Errorf("case %d: lost %v", i, literal)
			}
		}
		for key, actual := range map[string]any{
			"responseSchema": at(wire, 3, 8), "turns": at(wire, 1), "systemTurn": at(wire, 5),
			"mediaResolution": at(wire, 3, 17), "thinking": at(wire, 3, 16),
		} {
			if expected := c[key]; expected != nil {
				got := mustProtocolJSON(t, actual)
				if want := mustProtocolJSON(t, expected); string(got) != string(want) {
					t.Errorf("case %d: %s %s, want %s", i, key, got, want)
				}
			}
		}
		if expected := arr(c["functions"]); expected != nil {
			names := A{}
			for _, tool := range arr(at(wire, 6)) {
				for _, declaration := range arr(at(tool, 1)) {
					names = append(names, at(declaration, 0))
				}
			}
			if !reflect.DeepEqual(names, expected) {
				t.Errorf("case %d: functions %v, want %v", i, names, expected)
			}
		}
		if c["search"] != nil {
			count := 0
			for _, tool := range arr(at(wire, 6)) {
				if at(tool, 3) != nil {
					count++
				}
			}
			if int64(count) != number(c["search"]) {
				t.Errorf("case %d: search count %d", i, count)
			}
		}
		if c["level"] != nil && (number(at(wire, 3, 16, 3)) != number(c["level"]) || at(wire, 3, 16, 1) != nil) {
			t.Errorf("case %d: %v", i, at(wire, 3, 16))
		}
		for j, v := range arr(c["sampling"]) {
			raw := at(wire, 3, 4+j)
			if _, stringValue := raw.(string); stringValue || fmt.Sprint(raw) != fmt.Sprint(v) {
				t.Errorf("case %d: %T %v", i, raw, raw)
			}
		}
	}
}

func TestCommonCookieImports(t *testing.T) {
	var cases []M
	must(t, json.Unmarshal([]byte(wireFixture(t, "cookie-import")), &cases))
	for i, c := range cases {
		raw := str(c["input"])
		if raw == "" {
			data, err := json.Marshal(c["input"])
			must(t, err)
			raw = string(data)
		}
		_, err := parseCookies(raw)
		if (err == nil) != truth(c["valid"]) {
			t.Errorf("case %d: accepted=%v", i, err == nil)
		}
	}
}

func TestThinkingBudgetWireLevels(t *testing.T) {
	var cases map[string]map[int]int
	must(t, json.Unmarshal([]byte(wireFixture(t, "thinking-levels")), &cases))
	if len(cases) == 0 {
		t.Fatal("missing budget cases")
	}
	for name, budgets := range cases {
		model, ok := builtInModel(name)
		if !ok {
			t.Fatal(name)
		}
		for budget, want := range budgets {
			for _, gemini := range []bool{false, true} {
				body := M{"messages": A{M{"role": "user", "content": "x"}}, "thinking_budget": budget}
				if gemini {
					body = M{
						"contents":         A{M{"parts": A{M{"text": "x"}}}},
						"generationConfig": M{"thinkingConfig": M{"thinkingBudget": budget}},
					}
				}
				wire, _, _, err := encode(body, model, "", gemini, &signatures{})
				must(t, err)
				cfg := at(wire, 3, 16)
				if at(cfg, 1) != nil || at(cfg, 3) != want {
					t.Errorf("%s gemini=%t budget=%d: got %v, want level %d without budget", name, gemini, budget, cfg, want)
				}
			}
		}
	}
}

func TestThinkingBudgetFallback(t *testing.T) {
	if thinkingBudgetTarget("gemini-helium", 40000) != "xhigh" || thinkingBudgetTarget("gemini-helium", 40001) != "max" {
		t.Fatal("MAX must remain distinct from XHIGH before clamping")
	}
	m := Model{Name: "gemini-future", Levels: []string{"low", "xhigh"}, Capabilities: []int{52}}
	for _, tc := range []struct {
		config M
		want   int
	}{
		{M{"thinkingBudget": 12000}, 1}, // Round down if HIGH is missing.
		{M{"thinkingBudget": 1, "thinkingLevel": "MAX"}, 6},
		{M{"thinkingBudget": 32000, "thinkingLevel": "LOW"}, 1},
	} {
		cfg, err := thinking(tc.config, m, "", true)
		must(t, err)
		if at(cfg, 1) != nil || at(cfg, 3) != tc.want {
			t.Errorf("%v => %v, want level %d", tc.config, cfg, tc.want)
		}
	}
}

func TestUltraHighResolutionIsPerPartAndRequiresCapability108(t *testing.T) {
	for _, level := range []any{"MEDIA_RESOLUTION_ULTRA_HIGH", 4} {
		part := M{"inlineData": M{"mimeType": "image/png", "data": "eA=="}, "mediaResolution": M{"level": level}}
		req := M{"contents": A{M{"parts": A{part}}}, "generationConfig": M{"mediaResolution": level}}
		model := Model{Name: "gemini-4-neon", Capabilities: []int{108}}
		wire, _, _, err := encode(req, model, "", true, &signatures{})
		must(t, err)
		if number(at(wire, 1, 0, 0, 0, 19, 0)) != 4 || at(wire, 3, 17) != nil {
			t.Fatalf("unexpected resolution for %v: %v", level, wire)
		}
		model.Capabilities = []int{}
		wire, _, _, err = encode(req, model, "", true, &signatures{})
		must(t, err)
		if at(wire, 1, 0, 0, 0, 19) != nil {
			t.Fatal("sent per-part resolution without capability 108")
		}
	}
}

func TestWebClientWireParity(t *testing.T) {
	models, err := readCatalog(wireFixture(t, "wire-catalog"))
	must(t, err)
	if len(models) != 1 {
		t.Fatal(models)
	}
	m := models[0]
	var input M
	must(t, parse(wireFixture(t, "wire-request"), &input))
	w, _, _, err := encode(input, m, "", true, &signatures{})
	must(t, err)
	p, c := at(w, 1, 0, 0), at(w, 3)
	if at(p, 0, 6, 0) != "video/*" || at(p, 0, 5) != nil || number(at(p, 0, 15, 0, 0)) != 2 || at(p, 1, 7, 1) != "print(7)" || at(p, 2, 8, 1) != "7" || number(at(p, 3, 19, 0)) != 3 || !truth(at(p, 4, 11, 3)) {
		t.Fatal(p)
	}
	if number(at(c, 16, 3)) != 6 || at(c, 18) != nil || !truth(at(c, 13)) || number(at(c, 14, 0)) != 2 || number(at(c, 14, 1)) != 1 || !truth(at(w, 13, 2)) || at(w, 10) != nil {
		t.Fatal(w)
	}
	s := at(c, 8)
	if len(arr(at(s, 16))) != 2 || at(s, 17) != nil || at(s, 19, 14) != "c" || at(s, 15, 2) != "x" || at(s, 3) != true || len(arr(at(s, 4))) != 1 {
		t.Fatal(s)
	}
	for _, item := range []struct {
		cfg    M
		suffix string
		level  int64
	}{
		{nil, "", 6}, {nil, "low", 1}, {M{"thinkingBudget": 8192}, "", 2}, {M{"thinkingBudget": 0}, "", 1}, {M{"thinkingLevel": "HIGH"}, "", 3},
	} {
		got, err := thinking(item.cfg, m, item.suffix, true)
		must(t, err)
		if number(at(got, 3)) != item.level || at(got, 1) != nil {
			t.Errorf("%+v => %v", item, got)
		}
	}
	m.Capabilities = append(m.Capabilities, 35)
	numeric, err := thinking(M{"thinkingBudget": 8192}, m, "", true)
	must(t, err)
	if number(at(numeric, 1)) != 8192 || at(numeric, 3) != nil {
		t.Fatal(numeric)
	}
	for _, model := range builtin() {
		config, e := thinking(nil, model, "", true)
		must(t, e)
		expected := int64(3)
		switch model.Name {
		case "gemini-4-carbon", "gemini-3.8-flash", "gemini-3.6-flash":
			expected = 2
		case "gemini-3.5-flash-lite", "gemini-3.1-flash-lite":
			expected = 4
		}
		if number(at(config, 3)) != expected {
			t.Errorf("%s %v", model.Name, config)
		}
	}
}
func TestWebClientNativeResponse(t *testing.T) {
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		return response(200, wireFixture(t, "wire-response")), nil
	}, 1)
	w := apiCall(t, g, s, "/v1beta/models/pg-gemini-4-neon:generateContent", `{"contents":[{"parts":[{"text":"x"}]}]}`)
	var res M
	must(t, json.Unmarshal(w.Body.Bytes(), &res))
	c := obj(at(res["candidates"], 0))
	p := obj(c["content"])["parts"]
	if obj(obj(at(p, 0))["executableCode"])["code"] != "print(7)" || obj(obj(at(p, 1))["codeExecutionResult"])["output"] != "7" || obj(obj(at(p, 2))["functionResponse"])["willContinue"] != true || obj(obj(at(p, 3))["toolCall"])["id"] != "s" {
		t.Fatal(w.Body.String())
	}
	if obj(at(c["safetyRatings"], 0))["probability"] != "LOW" || obj(at(obj(c["citationMetadata"])["citationSources"], 0))["license"] != "cc" || number(obj(at(obj(res["usageMetadata"])["candidatesTokensDetails"], 0))["tokenCount"]) != 2 {
		t.Fatal(w.Body.String())
	}
	for code, name := range map[int]string{5: "OTHER", 6: "LANGUAGE", 15: "IMAGE_OTHER", 16: "NO_IMAGE", 17: "IMAGE_RECITATION", 18: "MISSING_THOUGHT_SIGNATURE"} {
		if got := decodeFrame(A{A{A{nil, code}}}).reason; got != name {
			t.Errorf("%d: %s", code, got)
		}
	}
}

func TestStatelessWireSearchAndSparseUsage(t *testing.T) {
	raw := wireFixture(t, "wire-search-response")
	for _, protocol := range []clientProtocol{protocolResponses, protocolInteractions} {
		t.Run(protocol.label(), func(t *testing.T) {
			out, recorder := newStatelessRecorder(protocol, false)
			send := func(A) (*http.Response, error) { return response(200, raw), nil }
			must(t, new(roundSeries).run(t.Context(), Model{}, A{"model", nil, nil, A{}, nil}, signed{}, send, out.accept, &Event{}, nil))
			must(t, out.complete())
			var body M
			must(t, decodeProtocolJSON(recorder.Body.Bytes(), &body))
			items := arr(field(body, "output", "steps"))
			call := obj(at(items, 0))
			if call["id"] != "s1" || number(obj(body["usage"])["total_tokens"]) != 105 {
				t.Fatal(body)
			}
			if protocol == protocolResponses {
				if call["type"] != "web_search_call" || obj(call["action"])["query"] != "cats" {
					t.Fatal(call)
				}
			} else {
				result := obj(at(items, 1))
				details := obj(body["usage"])["output_tokens_by_modality"]
				if call["type"] != "google_search_call" || at(obj(call["arguments"])["queries"], 0) != "cats" ||
					result["type"] != "google_search_result" || result["call_id"] != "s1" || result["is_error"] != false ||
					obj(at(result["result"], 0))["title"] != "result" ||
					number(obj(at(details, 0))["tokens"]) != 2 || number(obj(at(details, 1))["tokens"]) != 3 {
					t.Fatal(body)
				}
			}
			history := statelessInputWire(t, protocol, M{"input": append(items, "more")}, &signatures{})
			if at(history, 1, 0, 0, 0, 25, 3) != "s1" {
				t.Fatal(history)
			}
		})
	}
}

func TestSparseUsagePreservesLargerTotalsAcrossRounds(t *testing.T) {
	first := Usage{Input: 100, Cached: 20, Output: 2, Total: 150}
	merged := first.merge(Usage{Output: 5, Tools: 3, Thoughts: 1})
	if merged.Total != 150 || merged.next(Usage{Input: 120, Output: 1, Thoughts: 2, Tools: 3}).Total != 156 {
		t.Fatal(merged)
	}
	if got := (Usage{Input: 100}).merge(Usage{Output: 5, Cached: 40, Tools: 3, Thoughts: 1}); got.Total != 109 {
		t.Fatal(got)
	}
}

func TestWebClientFrameLocalGrounding(t *testing.T) {
	for _, aggregate := range []bool{false, true} {
		var frames groundingFrames
		o := output{gemini: true}
		for _, id := range []string{"a", "b"} {
			f := A{nil, A{A{A{"https://" + id + ".test", id}}}, A{A{A{0, 0, 1, id}, A{0}}}, nil, nil, A{id}}
			if aggregate {
				frames.add(f)
			} else {
				o.ground(f)
			}
		}
		if aggregate {
			o.ground(frames.fields)
		}
		g, _ := o.grounding()
		if number(at(obj(at(g["groundingSupports"], 1))["groundingChunkIndices"], 0)) != 1 || len(arr(g["webSearchQueries"])) != 2 {
			t.Fatal(g)
		}
	}
}

func TestDetachedCitationAndPlainTextRemainStable(t *testing.T) {
	o := output{gemini: true}
	support := A{A{0, 0, 1, "x"}, A{0}}
	o.ground(array(2, A{support}))
	o.ground(array(1, A{A{A{"https://first.test"}}}))
	o.ground(array(1, A{A{A{"https://second.test"}}}, 2, A{support}))
	g, _ := o.grounding()
	if len(arr(g["groundingSupports"])) != 1 || number(at(obj(at(g["groundingSupports"], 0))["groundingChunkIndices"], 0)) != 0 {
		t.Fatal(g)
	}
	for _, p := range []A{A{1, "user-visible"}, array(0, true, 1, "user-visible", 12, 0)} {
		if out := decodePart(p); out["thought"] != nil || out["text"] != "user-visible" {
			t.Fatal(out)
		}
	}
}

func TestWireDecoderRetainsRatingsAndNonWebSources(t *testing.T) {
	o := output{gemini: true}
	o.ground(array(1, A{A{nil, A{"https://photo.test", "photo"}}}, 5, A{"second"}))
	meta, _ := o.grounding()
	if obj(obj(at(meta["groundingChunks"], 0))["image"])["sourceUri"] != "https://photo.test" {
		t.Fatal(meta)
	}
	c := decodeFrame(A{nil, A{1, A{A{nil, nil, 7, 2}}, "denied"}})
	if !c.blocked() || obj(at(c.feedback["safetyRatings"], 0))["probability"] != "LOW" {
		t.Fatal(c.feedback)
	}
}

func TestExplicitPriorResponseIsRequestScoped(t *testing.T) {
	model := resolveRequest(builtin(), "pg-gemini-4-neon").model
	for _, id := range []string{"abc123", ""} {
		req := M{"contents": A{M{"parts": A{M{"text": "x"}}}}}
		if id != "" {
			req["previousResponseId"] = id
		}
		w, _, _, e := encode(req, model, "", true, &signatures{})
		must(t, e)
		if str(at(w, 11)) != id {
			t.Fatal(w)
		}
	}
}
