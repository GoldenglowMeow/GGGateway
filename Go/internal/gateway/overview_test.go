package gateway

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"
)

// Compare the incrementally maintained state with a chronological reference,
// including the finish hand-off, late arrivals and the 23-hour quota day.
func TestIncrementalConsoleOverview(t *testing.T) {
	// A running gateway would prune the fixed DST fixtures using today's date
	// between the reference scan and the incremental snapshot.
	t.Setenv("GG_MASTER_KEY", "")
	s, err := OpenStore(t.TempDir())
	must(t, err)
	defer s.Close()
	g := &Gateway{store: s}
	now := time.Date(2026, 3, 8, 12, 30, 0, 0, pacific)
	_, start, _ := cycleBounds(now)
	var live []Event
	check := func() {
		t.Helper()
		rows, err := g.snapshotRows("calls", slices.Clone(live))
		must(t, err)
		cur, prev := accumulate(rows, now)
		_, from, to := cycleBounds(now)
		var totals Metrics
		participants := accountParticipation{}
		trend := make([]Metrics, 18)
		for _, v := range rows {
			participants.add(v, from, to)
			if v.Time >= from && v.Time < to {
				totals.add(v)
				trend[min((v.Time-from)*18/max(1, now.UnixMilli()-from), 17)].add(v)
			}
		}
		out := M{}
		must(t, s.callOverview(out, live, now))
		if !reflect.DeepEqual(out["accountCounts"], participants) {
			t.Fatalf("account participation diverged: got %+v, want %+v", out["accountCounts"], participants)
		}
		if !reflect.DeepEqual(out["stats"], cur) || !reflect.DeepEqual(out["previousStats"], prev) || !reflect.DeepEqual(out["trend"], trend) || totals != out["metrics"] {
			t.Fatalf("summary diverged at %v, %d rows", now, len(rows))
		}
		recent := out["recent"].([]*Event)
		if len(recent) != min(10, len(rows)) {
			t.Fatal("wrong recent count")
		}
		for i, v := range recent {
			if !reflect.DeepEqual(v, rows[len(rows)-1-i]) {
				t.Fatal("recent order or data")
			}
		}
	}
	check()
	limits := Limits{MB: 8}
	for i := -128; i < 451; i++ {
		v := Event{ID: fmt.Sprint(i), Model: "pg-gemini-4-neon-high", AccountID: "a", Account: "account", Time: start + int64(i)*100000, Status: 200, Duration: 710, First: 100, Stream: true, Usage: Usage{Input: 73, Thoughts: 12, Output: 89}}
		switch i % 10 {
		case 0:
			v.Status = 429
		case 1:
			v.Status = 499
		}
		if i%7 == 0 {
			v.Charges = []Charge{{AccountID: "a", Accepted: true, Tokens: 174, Time: v.Time + 130000}}
		}
		must(t, s.append("calls", v, limits))
		if i%53 == 0 {
			check()
		}
	}
	x := Event{ID: "late", Model: "demo", Time: start + 20, AccountID: "b"}
	live = []Event{x, {ID: "last", Time: now.UnixMilli(), Model: "live"}}
	check()
	x.Status = 200
	must(t, s.append("calls", x, limits))
	check()
	live = nil
	now = now.AddDate(0, 0, 1)
	check()
	must(t, s.clear("calls"))
	check()
}

func TestQuotaCyclePagesSurviveSwitchesAndLateCompletions(t *testing.T) {
	idx := &eventIndex{}
	g := &Gateway{store: &Store{indexes: map[string]*eventIndex{"calls": idx}}}
	_, start, _ := cycleBounds(time.Now())
	check := func(period string, ids ...string) {
		t.Helper()
		result, err := g.queryRecords("calls", M{"period": period, "limit": 12})
		must(t, err)
		var got []string
		for _, v := range result["items"].([]Event) {
			got = append(got, v.ID)
		}
		if !slices.Equal(got, ids) || result["stats"].(Metrics).Total != len(ids) {
			t.Fatalf("%s: got %v, want %v", period, got, ids)
		}
	}
	idx.add(&Event{ID: "previous", Status: 200, Time: start - 2})
	idx.add(&Event{ID: "current", Status: 200, Time: start})
	check("day", "current")
	check("previous", "previous")
	day, previous := idx.page, idx.previousPage
	late := &Event{ID: "late", Status: 200, Time: start - 1}
	idx.add(late)
	idx.add(&Event{ID: "new", Status: 200, Time: start + 1})
	check("day", "new", "current")
	check("previous", "late", "previous")
	if day == nil || previous == nil || day != idx.page || previous != idx.previousPage {
		t.Fatal("alternating quota periods evicted a warm page")
	}
	idx.remove(late)
	check("previous", "previous")
	idx.removeIf(func(v *Event) bool { return v.Time < start })
	check("previous")
	check("day", "new", "current")
}

func TestRecentPageAndSizesAgreeWithFullScan(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	s := g.store
	now := time.Now().UnixMilli()
	limits := Limits{MB: 10, Days: 1, Enabled: true}
	compare := func(kind string, q M) {
		t.Helper()
		cached, e := g.queryRecords(kind, q)
		must(t, e)
		original := maps.Clone(q)
		// Explicit newest-first sorting by a field shared by every row
		// selects the general query path. Stable sorting preserves ties.
		original["sort"] = "user"
		general, e := g.queryRecords(kind, original)
		must(t, e)
		if !reflect.DeepEqual(cached, general) {
			t.Fatalf("%s results differ for %v", kind, q)
		}
	}
	initial := s.sizes()
	for _, kind := range []string{"calls", "logs", "captures"} {
		q := M{"limit": 12, "timezone": "America/Los_Angeles"}
		switch kind {
		case "logs":
			q["launch"] = "current"
		case "calls":
			q["period"] = "day"
		case "captures":
			q["category"] = "chat"
		}
		compare(kind, q)
		for i := 0; i < 36; i++ {
			v := Event{ID: fmt.Sprint(i), Time: now + int64(i), Status: 200, Launch: g.launch, AccountID: "a", Account: "A", Model: "pg-test", Source: "Session", Protocol: "INFO"}
			if i%3 == 0 {
				v.Launch = "previous"
				v.Category = "control"
			}
			if i == 33 {
				v.Time = now - 48*3600000
			}
			if kind == "captures" {
				v.Data = M{"response": "example"}
			}
			must(t, s.append(kind, v, limits))
			if i%9 == 0 {
				compare(kind, q)
			}
		}
		q["offset"] = 5
		compare(kind, q)
		sizes := s.sizes()
		if reflect.DeepEqual(sizes[kind], initial[kind]) {
			t.Fatal("published size snapshot was mutated")
		}
		s.mu.Lock()
		s.diskSizes = nil
		s.mu.Unlock()
		if !reflect.DeepEqual(sizes, s.sizes()) {
			t.Fatalf("incremental storage mismatch for %s", kind)
		}
		must(t, s.prune(kind, limits))
		compare(kind, q)
		if kind == "logs" {
			must(t, s.clearLogLaunch("previous"))
			compare(kind, q)
		}
		must(t, s.clear(kind))
		compare(kind, q)
	}
}
