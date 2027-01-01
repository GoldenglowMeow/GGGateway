package gateway

import (
	"fmt"
	"strings"
	"testing"
)

func TestOversizedTemporaryEventPreservesHistory(t *testing.T) {
	for _, tc := range []struct {
		kind string
		mb   int
		warm bool
	}{
		{"calls", 1, true}, {"calls", 1, false}, {"logs", 100, true},
	} {
		t.Run(fmt.Sprintf("%s/%dMB/warm=%t", tc.kind, tc.mb, tc.warm), func(t *testing.T) {
			s, err := OpenStore(t.TempDir())
			must(t, err)
			defer s.Close()
			limit := Limits{Days: 1, MB: tc.mb, Enabled: false}
			must(t, s.append(tc.kind, Event{ID: "first", Time: 1}, limit))
			prior := s.bytes[tc.kind]
			if tc.warm {
				_, err = s.history(tc.kind)
				must(t, err)
			}
			huge := Event{ID: "oversized", Time: 2, Message: strings.Repeat("x", min(8, limit.MB)<<20)}
			must(t, s.append(tc.kind, huge, limit))
			if s.bytes[tc.kind] != prior || len(s.temporary[tc.kind]) != 1 {
				t.Fatal("oversized event changed queue or byte accounting")
			}
			rows, err := s.history(tc.kind)
			must(t, err)
			if len(rows) != 1 || rows[0].ID != "first" {
				t.Fatalf("history changed after oversized event: %d rows", len(rows))
			}
			if _, err := s.detail(tc.kind, "first"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.detail(tc.kind, "oversized"); err == nil {
				t.Fatal("oversized detail was retained")
			}
			must(t, s.append(tc.kind, Event{ID: "last", Time: 3}, limit))
			rows, err = s.history(tc.kind)
			must(t, err)
			if len(rows) != 2 || rows[1].ID != "last" {
				t.Fatal("queue no longer accepts new records")
			}
		})
	}
}

func TestThinkingPriorityByProtocol(t *testing.T) {
	m := Model{Name: "gemini-4-neon", Levels: []string{"low", "high"}, Capabilities: []int{35, 52}}
	for _, tc := range []struct {
		gem           bool
		config        M
		suffix        string
		level, budget any
	}{
		{true, M{"thinkingLevel": "high", "thinkingBudget": 0}, "", 1, nil},
		{false, M{"thinkingLevel": "high", "thinkingBudget": 0}, "", 3, nil},
		{false, M{"thinking_level": "HIGH", "thinking_budget": 0}, "", 3, nil},
		{false, M{"reasoning_effort": "high", "thinking_budget": 0}, "", 1, nil},
		{false, M{"reasoning_effort": "high", "thinking_budget": 1024}, "", nil, int64(1024)},
		{true, M{"thinkingBudget": 0}, "high", 3, nil},
		{false, M{"thinkingBudget": -1}, "", nil, int64(-1)},
	} {
		wire, e := thinking(tc.config, m, tc.suffix, tc.gem)
		must(t, e)
		if at(wire, 3) != tc.level || at(wire, 1) != tc.budget {
			t.Errorf("%+v => %v", tc, wire)
		}
	}
	for _, v := range []any{-5, -2.0, "-9", "-1.1"} {
		for _, gem := range []bool{false, true} {
			if _, err := thinking(M{"thinkingBudget": v}, m, "", gem); err == nil || classify(err).Code != 400 {
				t.Errorf("accepted %v", v)
			}
		}
	}
	for _, gem := range []bool{false, true} {
		cfg := M{"thinkingLevel": "high", "thinkingBudget": 0}
		req := M{"contents": A{M{"parts": A{M{"text": "sample"}}}}, "generationConfig": M{"thinkingConfig": cfg}}
		expected := int64(1)
		if !gem {
			expected = 3
			req = M{"messages": A{M{"role": "user", "content": "sample"}}, "extra_body": M{"google": M{"thinking_config": cfg}}}
		}
		wire, _, _, err := encode(req, m, "", gem, &signatures{})
		must(t, err)
		if number(at(wire, 3, 16, 3)) != expected || at(wire, 3, 16, 1) != nil {
			t.Errorf("unexpected wire config (gemini=%v): %v", gem, at(wire, 3, 16))
		}
	}
}

func TestChallengeStringRepresentations(t *testing.T) {
	for _, v := range []any{"sample", A{nil, 42, "", "sample", "other"}} {
		if firstText(v) != "sample" {
			t.Errorf("could not read %v", v)
		}
	}
	for _, v := range []any{"", nil, 42, A{}, A{nil, ""}} {
		if firstText(v) != "" {
			t.Errorf("unexpected field value for %v", v)
		}
	}
}
