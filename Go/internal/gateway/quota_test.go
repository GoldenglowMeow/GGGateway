package gateway

import "testing"

func TestNeonBuiltInCaps(t *testing.T) {
	caps := builtInCaps()
	for tier, want := range map[string]Cap{"Ultra": {100, 15_000_000}, "Pro": {50, 15_000_000}, "Free": {}} {
		if got, ok := caps[tier]["pg-gemini-4-neon"]; !ok || got != want {
			t.Errorf("Neon %s: got %+v, want %+v", tier, got, want)
		}
	}
	if got := caps["Ultra"]["pg-gemini-4-carbon"]; got != (Cap{150, 20_000_000}) {
		t.Errorf("unexpected Carbon Ultra cap: %+v", got)
	}
	if _, exists := caps["Ultra"]["pg-gemini-4-argon"]; exists {
		t.Error("retired pg-gemini-4-argon should not remain in builtInCaps")
	}
	for _, tier := range []string{"Free", "Pro", "Ultra"} {
		if got, want := caps[tier]["pg-gemini-helium"], caps[tier]["pg-gemini-4-hydrogen"]; got != want {
			t.Errorf("Helium %s cap = %+v, want same as Hydrogen %+v", tier, got, want)
		}
	}
}

func TestRequiresFunctionCallSignature(t *testing.T) {
	if !requiresFunctionCallSignature(Model{Name: "gemini-4-neon", Levels: []string{}}) {
		t.Fatal("gemini-4-neon must still require thought_signature fallback even when cap 52 levels are empty")
	}
	if !requiresFunctionCallSignature(Model{Name: "gemini-3-flash-preview", Levels: []string{}}) {
		t.Fatal("gemini-3-flash-preview must still require thought_signature fallback even when cap 52 levels are empty")
	}
	if !requiresFunctionCallSignature(Model{Name: "gemini-helium", Levels: []string{}}) {
		t.Fatal("gemini-helium must still require thought_signature fallback even when cap 52 levels are empty")
	}
	if !requiresFunctionCallSignature(Model{Name: "gemini-helium", Levels: []string{"minimal", "low", "medium", "high", "xhigh"}}) {
		t.Fatal("gemini-helium with thinking levels must require thought_signature fallback")
	}
	if !requiresFunctionCallSignature(Model{Name: "gemini-lithium", Levels: []string{"low", "high"}}) {
		t.Fatal("future codename Gemini model with cap 52 levels must require thought_signature fallback")
	}
	if requiresFunctionCallSignature(Model{Name: "gemini-lithium", Levels: []string{}}) {
		t.Fatal("unknown codename Gemini model with explicitly empty levels must not inject thought_signature fallback")
	}
	if !requiresFunctionCallSignature(Model{Name: "gemini-helium"}) {
		t.Fatal("gemini-helium without explicit Levels must still fall back to requiring thought_signature")
	}
	if requiresFunctionCallSignature(Model{Name: "gemini-2.5-pro", Levels: []string{}}) {
		t.Fatal("gemini-2.5-pro without cap 52 levels must not inject thought_signature fallback")
	}
	if requiresFunctionCallSignature(Model{Name: "gemini-2.5-pro", Levels: []string{"low"}}) {
		t.Fatal("gemini-2.5-pro must never inject thought_signature fallback")
	}
	if requiresFunctionCallSignature(Model{Name: "gemini-omni-1.2-flash"}) {
		t.Fatal("gemini-omni must not inject thought_signature fallback")
	}
	if requiresFunctionCallSignature(Model{Name: "gemma-4-31b-it", Levels: []string{"minimal", "high"}}) {
		t.Fatal("gemma-4 must not inject thought_signature fallback")
	}
}
