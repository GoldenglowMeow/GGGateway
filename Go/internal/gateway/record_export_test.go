package gateway

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type exportWriter struct {
	*httptest.ResponseRecorder
	firstWrite func()
}

func (w *exportWriter) Write(b []byte) (int, error) {
	if f := w.firstWrite; f != nil {
		w.firstWrite = nil
		f()
	}
	return w.ResponseRecorder.Write(b)
}

func TestRecordExportKeepsSortedSnapshotAsCallFinishes(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	limit := Limits{Days: 3, MB: 8}
	ts := time.Now().UnixMilli() - 5000
	for i := 1; i <= 500; i++ {
		v := Event{ID: fmt.Sprintf("C%04d", i), Status: 200, Time: ts + int64(i), Duration: int64(i), Message: strings.Repeat("record", 40)}
		must(t, g.store.append("calls", v, limit))
	}
	live := Event{ID: "ACTIVE", Time: ts + 1000, Details: Details{Diagnosis: "internal", Timeline: []Step{{}}}}
	g.publish(live)
	w := &exportWriter{httptest.NewRecorder(), func() {
		live.Status = 200
		live.Duration = 3000
		must(t, g.store.append("calls", live, limit))
		g.mu.Lock()
		delete(g.active, live.ID)
		g.mu.Unlock()
	}}
	_, err := g.readRecords(t.Context(), "calls", M{"period": "all", "sort": "total", "direction": "asc", "limit": 500}, w)
	must(t, err)
	var rows []Event
	must(t, json.Unmarshal(w.Body.Bytes(), &rows))
	if w.firstWrite != nil || len(rows) != 501 || rows[0].ID != "ACTIVE" || rows[0].Status != 0 || len(rows[0].Timeline) > 0 || rows[0].Diagnosis != "" {
		t.Fatal("expected 501 summary rows with the live call first")
	}
	for i, row := range rows[1:] {
		if row.ID != fmt.Sprintf("C%04d", i+1) {
			t.Fatalf("out of order or missing row %d: %s", i+1, row.ID)
		}
	}
	w.ResponseRecorder = httptest.NewRecorder()
	_, err = g.readRecords(t.Context(), "calls", M{"period": "all", "status": "fail"}, w)
	must(t, err)
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Fatal("empty result should not trigger a file download")
	}
}

func TestLogExportAndSparseCursor(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	must(t, err)
	defer s.Close()
	g := &Gateway{store: s, launch: "run"}
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for i := 0; i <= 2000; i++ {
		v := Event{ID: fmt.Sprint(i), Time: ts + int64(i), Protocol: "INFO", Source: "HTTP", Launch: "run", Message: fmt.Sprint("match ", i)}
		switch i {
		case 5:
			v.Protocol = "DEBUG"
		case 6:
			v.Source = "App"
		case 7:
			v.Launch = "old"
		default:
			if i%1000 != 0 {
				v.Message = "unrelated"
			}
		}
		must(t, s.append("logs", v, Limits{Days: 1, MB: 4}))
	}
	opts := M{"launch": "current", "sources": A{"HTTP"}, "level": "INFO", "search": "Match", "timezone": "Asia/Shanghai", "logWindow": true, "limit": 1}
	res, err := g.queryRecords("logs", opts)
	must(t, err)
	if res["stats"].(Metrics).Total != 3 || res["items"].([]Event)[0].ID != "2000" {
		t.Fatal("wrong filtered total")
	}
	for _, i := range []int{1000, 0} {
		opts["beforeRow"] = M{"id": fmt.Sprint(i + 1000), "time": ts + int64(i+1000)}
		res, err = g.queryRecords("logs", opts)
		must(t, err)
		rows := res["items"].([]Event)
		if len(rows) != 1 || rows[0].ID != fmt.Sprint(i) || res["more"] != (i != 0) {
			t.Fatalf("wrong page %+v", res)
		}
	}
	w := httptest.NewRecorder()
	_, err = g.readRecords(t.Context(), "logs", opts, w)
	must(t, err)
	want := "2026/1/1 08:00:02 [INFO] [HTTP] match 2000\n2026/1/1 08:00:01 [INFO] [HTTP] match 1000\n2026/1/1 08:00:00 [INFO] [HTTP] match 0"
	if w.Body.String() != want {
		t.Fatalf("wrong export %q", w.Body)
	}
}

func TestMobileWindowResetsWhenActiveRowMoves(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	limit := Limits{Days: 3, MB: 8}
	ts := time.Now().UnixMilli() - 5000
	for i := 1; i <= 520; i++ {
		v := Event{ID: fmt.Sprintf("C%04d", i), Status: 200, Time: ts + int64(i), Duration: int64(i)}
		must(t, g.store.append("calls", v, limit))
	}
	live := Event{ID: "ACTIVE", Time: ts + 1000}
	g.publish(live)
	opts := M{"window": true, "limit": 500, "sort": "total", "direction": "asc", "period": "all"}
	res, err := g.queryRecords("calls", opts)
	must(t, err)
	if res["windowOffset"] != 0 || len(res["items"].([]Event)) != 500 || res["items"].([]Event)[0].ID != "ACTIVE" {
		t.Fatal("wrong first window")
	}
	opts["windowCursor"], opts["offset"], opts["limit"] = res["windowCursor"], 500, 0
	unchanged, err := g.queryRecords("calls", opts)
	must(t, err)
	if unchanged["windowOffset"] != 500 || unchanged["before"] != 500 || len(unchanged["items"].([]Event)) > 0 || unchanged["stats"].(Metrics).Total != 521 {
		t.Fatal("unchanged prefix was retransmitted")
	}
	opts["limit"] = 20
	tail, err := g.queryRecords("calls", opts)
	must(t, err)
	if tail["windowOffset"] != 500 || tail["before"] != 520 || len(tail["items"].([]Event)) != 20 || tail["items"].([]Event)[0].ID != "C0500" {
		t.Fatal("prefix should be reused")
	}
	live.Status = 200
	live.Duration = 3000
	must(t, g.store.append("calls", live, limit))
	g.mu.Lock()
	delete(g.active, live.ID)
	g.mu.Unlock()
	fresh, err := g.queryRecords("calls", opts)
	must(t, err)
	if fresh["windowOffset"] != 0 || fresh["before"] != 500 || fresh["items"].([]Event)[499].ID != "C0500" {
		t.Fatal("the updated order was not reloaded")
	}
	opts["windowCursor"] = fresh["windowCursor"]
	tail, err = g.queryRecords("calls", opts)
	must(t, err)
	if tail["windowOffset"] != 500 || tail["items"].([]Event)[0].ID != "C0501" {
		t.Fatal("wrong last page after reset")
	}
}

func TestMobileWindowCursorChecksWholePrefix(t *testing.T) {
	rows := []*Event{{ID: "aa", Status: 200}, {ID: "b", Status: 200}, {ID: "c", Status: 200}}
	_, _, cursor := recordWindow(rows[:2], 0, "")
	rows[0].Status = 499
	if _, start, _ := recordWindow(rows, 2, cursor); start != 0 {
		t.Fatal("status change unnoticed")
	}
	rows[0].ID, rows[0].Status = "ab", 200
	if _, start, _ := recordWindow(rows, 2, cursor); start != 0 {
		t.Fatal("middle row changed without changing last row")
	}
	if got, start, _ := recordWindow(rows[:1], 2, cursor); start != 0 || len(got) != 1 {
		t.Fatal("prefix discarded after pruning")
	}
}
