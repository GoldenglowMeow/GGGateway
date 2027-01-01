package gateway

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCitationRuneOffsets(t *testing.T) {
	text := strings.Repeat("a汉🙂e\u0301", 1800)
	var offsets runeOffsets
	var boundaries []int
	for pos := range text {
		if got := offsets.before(text, pos); got != len(boundaries) {
			t.Fatalf("byte %d: got %d runes, want %d", pos, got, len(boundaries))
		}
		boundaries = append(boundaries, pos)
	}
	if offsets.before(text, len(text)) != len(boundaries) || len(offsets.blocks) != 0 {
		t.Fatal("sequential positions should not allocate an index")
	}
	// Jump backward across block boundaries, then repeat in a different order.
	for _, step := range []int{1, 359} {
		for i := range boundaries {
			n := len(boundaries) - 1 - i*step%len(boundaries)
			if got := offsets.before(text, boundaries[n]); got != n {
				t.Fatalf("byte %d: got %d runes, want %d", boundaries[n], got, n)
			}
		}
	}
}

func TestResponsesCitationsResetBetweenItems(t *testing.T) {
	first := strings.Repeat("汉🙂", 900)
	n := utf8.RuneCountInString(first)
	for _, stream := range []bool{false, true} {
		o, _ := newStatelessRecorder(protocolResponses, stream)
		must(t, o.accept(chunk{parts: []M{{"text": first}, {"thought": true, "text": "thinking"}, {"text": "你🙂"}}}))
		// Metadata may arrive after an item closes. Keep source order, ignore
		// duplicate links, mismatched text and offsets inside a UTF-8 rune.
		must(t, o.accept(chunk{reason: "STOP", grounding: A{nil, A{A{A{"https://example.com", "site"}}}, A{
			A{A{0, len(first) - 4, len(first), "🙂"}, A{0, 0}},
			A{A{0, 2100, 2103, "汉"}, A{0}}, A{A{0, 1, 3}, A{0}},
			A{A{2, 0, 3, "错"}, A{0}}, A{A{2, 3, 7, "🙂"}, A{0}},
		}}}))
		must(t, o.complete())
		for item, expected := range map[int][][2]int{0: {{n - 1, n}, {600, 601}}, 2: {{1, 2}}} {
			notes := arr(obj(at(obj(o.stateless.items[item])["content"], 0))["annotations"])
			if len(notes) != len(expected) {
				t.Fatalf("item %d: %v", item, notes)
			}
			for j, want := range expected {
				got := obj(notes[j])
				if got["start_index"] != want[0] || got["end_index"] != want[1] {
					t.Fatalf("item %d: %v, want %v", item, got, want)
				}
			}
		}
	}
}
