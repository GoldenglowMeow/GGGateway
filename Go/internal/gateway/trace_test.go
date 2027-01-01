package gateway

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestThinkingDescriptionUsesFinalGenerationLevel(t *testing.T) {
	m := Model{Name: "gemini-4-neon", Levels: levels}
	for _, level := range levels {
		thought, err := thinking(nil, m, level, false)
		must(t, err)
		var event Event
		event.resolveWire(encodedRequest{wire: array(3, array(16, thought))}, m)
		label := strings.ToUpper(level)
		if event.Thinking != label || len(event.Timeline) != 1 || event.Timeline[0].Note != m.Name+" · "+label {
			t.Fatalf("level %q: %q, %+v", level, event.Thinking, event.Timeline)
		}
	}
	for _, tc := range []struct {
		config A
		want   string
	}{
		{nil, "模型默认"}, {array(1, -1), "模型默认"},
		{array(1, 0), "关闭"}, {array(1, 1024), "预算 1024 tokens"},
		{array(3, 5), "模型默认"}, {array(3, 6), "XHIGH"},
		{array(1, 0, 3, 1), "LOW"},
	} {
		if got := thinkingDescription(tc.config); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.config, got, tc.want)
		}
	}
}

func TestStoredThinkingLabelForListAndDetail(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	store, err := OpenStore(t.TempDir())
	must(t, err)
	defer store.Close()
	const model = "pg-gemini-4-neon-search-high"
	const diagnosis = "GG Gateway v0.1.0 · windows/amd64 · [test] " + model + " · high · 流式=true\nmessage · high"
	row := Event{ID: "test", Model: model, Time: time.Now().UnixMilli(), Details: Details{
		Thinking: "high", Diagnosis: diagnosis, Timeline: []Step{
			{Name: "解析模型", Note: "gemini-4-neon · high"},
			{Name: "其他", Note: "unrelated · high"},
		},
	}}
	must(t, store.append("calls", row, Limits{Enabled: true, Days: 1, MB: 1}))
	history, err := store.history("calls")
	must(t, err)
	if len(history) != 1 || history[0].Thinking != "HIGH" || history[0].Model != model {
		t.Fatalf("unexpected history: %+v", history)
	}
	detail, err := store.detail("calls", row.ID)
	must(t, err)
	if detail.Thinking != "HIGH" || detail.Model != model || detail.Timeline[0].Note != "gemini-4-neon · HIGH" ||
		detail.Timeline[1].Note != row.Timeline[1].Note ||
		detail.Diagnosis != strings.Replace(diagnosis, " · high · ", " · HIGH · ", 1) {
		t.Fatalf("unexpected detail: %+v", detail)
	}
	// Reading a previous version's record must not migrate or rewrite it.
	var payload []byte
	must(t, store.db.QueryRow("SELECT payload FROM events WHERE id=?", "calls:"+row.ID).Scan(&payload))
	var original Event
	must(t, store.open("calls:"+row.ID, payload, &original))
	if original.Thinking != "high" || original.Diagnosis != diagnosis {
		t.Fatal("reading a record changed its stored contents")
	}
}

func TestRequestDigestAcrossPartsAndChunkBoundaries(t *testing.T) {
	// The multi-byte character straddles the first chunk boundary.
	long := strings.Repeat("x", (16<<10)-1) + "🌿 尾"
	image := strings.Repeat("YWJj", 8192)
	for _, mime := range []string{"image/png", "audio/wav"} {
		body := M{"contents": A{
			M{"role": "model", "parts": A{M{"text": long}, M{"functionCall": M{"name": "lookup"}}}},
			M{"role": "user", "parts": A{M{"text": "  hello  "}, M{"inlineData": M{"mimeType": mime, "data": image}}, M{"text": "  "}}},
		}}
		m, _ := builtInModel("gemini-4-neon")
		encoded, err := encodeIntermediate(body, m, "high", true, &signatures{})
		must(t, err)
		content := strings.Join([]string{long, "", "  hello  ", image, "  "}, " ")
		want := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		if encoded.digest != want || encoded.sample != "hello" || encoded.imageInput != (mime == "image/png") ||
			at(encoded.wire, 1, 1, 0, 1, 2, 1) != image {
			t.Errorf("unexpected encoding for %s: %s %q image=%v", mime, encoded.digest, encoded.sample, encoded.imageInput)
		}
	}
}
