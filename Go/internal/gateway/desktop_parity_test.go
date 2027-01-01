package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDesktopThinkingAndMedia(t *testing.T) {
	encodeTest := func(request M, gem bool, suffix string) A {
		t.Helper()
		wire, _, _, err := encode(request, defaultCatalog[0], suffix, gem, &signatures{})
		must(t, err)
		return wire
	}
	for _, tc := range []struct {
		thinking       M
		effort, suffix string
		budget, level  any
	}{
		{M{"type": "enabled", "budget_tokens": 2048}, "", "", nil, 1},
		{M{"type": "enabled", "budgetTokens": 1024}, "", "", nil, 1},
		{M{"type": "enabled"}, "", "", nil, 3},
		{M{"type": "adaptive"}, "", "", nil, 3},
		{M{"type": "adaptive"}, "low", "", nil, 1},
		{M{"type": "disabled"}, "", "high", nil, 3},
	} {
		wire := encodeTest(M{"messages": A{M{"role": "user", "content": "ok"}}, "thinking": tc.thinking, "reasoning_effort": tc.effort}, false, tc.suffix)
		if at(wire, 3, 16, 1) != tc.budget || at(wire, 3, 16, 3) != tc.level {
			t.Fatalf("%v => %v", tc, at(wire, 3, 16))
		}
	}
	for _, tc := range []struct {
		audio M
		mime  string
	}{
		{M{"data": "YQ=="}, "audio/wav"},
		{M{"data": "YQ==", "mime_type": "audio/ogg"}, "audio/ogg"},
		{M{"data": "data:audio/flac;base64,YQ==", "format": "wav"}, "audio/flac"},
	} {
		wire := encodeTest(M{"messages": A{M{"role": "user", "content": A{M{"type": "input_audio", "input_audio": tc.audio}}}}, "extra_body": M{"thinking": M{"type": "enabled", "budgetTokens": 100}}}, false, "")
		if at(wire, 1, 0, 0, 0, 2, 0) != tc.mime || at(wire, 1, 0, 0, 0, 2, 1) != "YQ==" || number(at(wire, 3, 16, 3)) != 1 || at(wire, 3, 16, 1) != nil {
			t.Fatal("incorrect audio or nested thinking configuration", wire)
		}
	}
	wire := encodeTest(M{"contents": A{M{"parts": A{M{"executable_code": M{"code": "x"}}, M{"code_execution_result": M{"output": "ok"}}}}}, "generation_config": M{"response_modalities": A{"IMAGE", "text"}}}, true, "")
	if at(wire, 1, 0, 0, 0, 7, 1) != "x" || at(wire, 1, 0, 0, 1, 8, 1) != "ok" || at(wire, 3, 14, 0) != 2 || at(wire, 3, 14, 1) != 1 {
		t.Fatal(wire)
	}
}

func TestUnicodeCitationsAcrossFrames(t *testing.T) {
	for _, stream := range []bool{false, true} {
		w := httptest.NewRecorder()
		o := output{w: w, stream: stream, sse: stream, search: true}
		for _, c := range []chunk{
			{parts: []M{{"text": "想法", "thought": true}, {"text": "A🙂", "thoughtSignature": "s"}, {"text": "你好"}}},
			{parts: []M{{"text": "世界", "thoughtSignature": "t"}}, grounding: A{nil, nil, A{
				A{A{2, 6, 12, "世界"}, A{0, 0}}, A{A{0, 0, 6, "想法"}, A{0}}, A{A{2, 1, 5}, A{0}}, A{A{2, 6, 12, "不匹配"}, A{0}}, A{A{2, 0, 6}, A{-1}},
			}}},
			{grounding: A{nil, A{A{A{"https://example.com", "Example"}}}}, reason: "STOP"},
		} {
			must(t, o.accept(c))
		}
		must(t, o.complete())
		body := w.Body.String()
		if strings.Count(body, "url_citation\":") != 1 || !strings.Contains(body, "\"start_index\":4") || !strings.Contains(body, "\"end_index\":6") {
			t.Fatal(body)
		}
	}
}

func TestGeminiMergedPartsAndGrounding(t *testing.T) {
	w := httptest.NewRecorder()
	o := output{w: w, gemini: true}
	first := M{"text": "你"}
	must(t, o.accept(chunk{parts: []M{first, {"text": "好"}}, grounding: A{A{"entry", "sdk"}, nil, A{A{A{0, 6, 12, "世界"}, A{0, 1}, A{0.25, 0.95}}}, nil, A{"q"}}}))
	must(t, o.accept(chunk{parts: []M{{"text": "世界"}, {"text": "!", "thoughtSignature": "sig"}, {"text": "…"}, {"text": "thought", "thought": true}}, reason: "STOP", grounding: A{nil, A{nil, A{A{"https://example.com", "Example"}}}, nil, nil, A{"q", "next"}}}))
	must(t, o.complete())
	var result M
	must(t, json.Unmarshal(w.Body.Bytes(), &result))
	candidate := obj(at(result["candidates"], 0))
	parts := arr(obj(candidate["content"])["parts"])
	if len(parts) != 4 || obj(parts[0])["text"] != "你好世界" || obj(parts[1])["thoughtSignature"] != "sig" || first["text"] != "你" {
		t.Fatal(parts)
	}
	m := obj(candidate["groundingMetadata"])
	if len(arr(m["webSearchQueries"])) != 2 || obj(m["searchEntryPoint"])["sdkBlob"] != "sdk" || at(obj(at(m["groundingSupports"], 0))["confidenceScores"], 0) != 0.95 {
		t.Fatal(m)
	}
}
