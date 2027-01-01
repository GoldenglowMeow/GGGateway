package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRetentionUnitPatch(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	patch := func(p M) Limits {
		t.Helper()
		g.mu.Lock()
		version := g.settingsVersion
		g.mu.Unlock()
		data, err := json.Marshal(M{"version": version, "options": M{"captures": p}})
		must(t, err)
		must(t, g.savePreferences(data))
		return g.Snapshot().Options.Captures
	}
	hourly := patch(M{"hours": 1})
	if l := patch(M{"mb": 4}); l.Hours != 1 || l.MB != 4 {
		t.Fatalf("unrelated patch lost unit: %+v", l)
	}
	daily := patch(M{"days": 3})
	if daily.Hours != 0 || daily.Days != 3 {
		t.Fatalf("old hours take priority: %+v", daily)
	}
	current, err := g.store.Load()
	must(t, err)
	if current.Options.Captures != daily {
		t.Fatal("different policy after reload")
	}
	// A maintenance tick can take its snapshot before the user switches units.
	must(t, g.store.append("captures", Event{ID: "first", Time: time.Now().Add(-2 * time.Hour).UnixMilli()}, daily))
	must(t, g.store.prune("captures", hourly))
	if _, err := g.store.detail("captures", "first"); err != nil {
		t.Fatal(err)
	}
	if l := patch(M{"hours": 168}); l.Hours != 168 {
		t.Fatal(l)
	}
	if l := patch(M{"days": 1, "hours": 0}); l.Hours != 0 || l.Days != 1 {
		t.Fatal(l)
	}
}

func TestArchiveUsesCurrentLimits(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	limits := g.Snapshot().Options
	setLimit := func(mb int) {
		t.Helper()
		limits.Captures.MB = mb
		must(t, g.Configure(limits))
	}
	setLimit(1)
	stale := limits.Captures
	version := g.store.archives.generation("captures")
	setLimit(4)
	large := strings.Repeat("x", 700<<10)
	stamp := time.Now().UnixMilli()
	for _, id := range []string{"a", "b"} {
		must(t, g.store.append("captures", Event{ID: id, Time: stamp, Data: large}, limits.Captures))
	}
	inserted, err := g.store.appendVersion("captures", Event{ID: "late", Time: stamp - 1}, stale, version)
	must(t, err)
	rows, err := g.store.history("captures")
	must(t, err)
	if !inserted || len(rows) != 3 {
		t.Fatalf("old writer pruned new data, retained %d records", len(rows))
	}
	stale = limits.Captures
	setLimit(1)
	_, err = g.store.appendVersion("captures", Event{ID: "over", Time: stamp + 1, Data: large + large}, stale, version)
	if err == nil {
		t.Fatal("old writer exceeded new capacity")
	}
	limits.Captures.Enabled = false
	must(t, g.Configure(limits))
	inserted, err = g.store.appendVersion("captures", Event{ID: "disabled", Time: stamp + 2}, stale, version)
	must(t, err)
	if inserted {
		t.Fatal("capture saved after disabling persistence")
	}
}
