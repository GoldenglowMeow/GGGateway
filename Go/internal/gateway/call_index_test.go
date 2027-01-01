package gateway

import (
	"fmt"
	"testing"
	"time"
)

// Retention uses the last attempt. Recent calls use start time. The ten newest
// starts need not include the ten most recent completions.
func TestColdOverviewBoundsAndUpgrades(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	s, err := OpenStore(t.TempDir())
	must(t, err)
	defer s.Close()
	l := Limits{Days: 30, MB: 8, Enabled: true}
	now := time.Now()
	prev, start, _ := cycleBounds(now)
	for i := range 40 {
		v := Event{ID: fmt.Sprint(i), Time: prev - 1000 + int64(i), Status: 200}
		if i < 15 {
			v.Charges = []Charge{{AccountID: "a", Time: prev - 10, Tokens: 1}}
		}
		must(t, s.append("calls", v, l))
	}
	v := Event{ID: "late", Time: prev - 2000, Status: 200, Capture: "", Message: "valid", Details: Details{Charges: []Charge{{AccountID: "a", Time: start + 2, Accepted: true, Tokens: 25}}, Timeline: []Step{{Name: "detail"}}, Diagnosis: "diagnostic"}}
	must(t, s.append("calls", v, l))
	out := M{}
	must(t, s.callOverview(out, nil, now))
	idx := s.indexes["calls"]
	if idx.partialFrom == 0 || len(idx.rows) >= 41 {
		t.Fatal("cold overview loaded unrelated history")
	}
	if rows := out["recent"].([]*Event); len(rows) != 10 || rows[0].ID != "39" || rows[9].ID != "30" {
		t.Fatal("wrong recent window", rows)
	}
	if idx.rows[0].ID != "late" || idx.rows[0].Diagnosis != "" || len(idx.rows[0].Timeline) != 0 || len(idx.rows[0].Charges) != 1 {
		t.Fatalf("invalid summary: %+v", idx.rows[0])
	}
	if rows := out["stats"].([]M); len(rows) != 1 || number(rows[0]["spent"]) != 25 {
		t.Fatalf("lost late charge %+v", rows)
	}
	rows, err := s.history("calls")
	must(t, err)
	if len(rows) != 41 || s.indexes["calls"].partialFrom != 0 {
		t.Fatal("full history not restored")
	}
	detail, err := s.detail("calls", "late")
	must(t, err)
	if detail.Diagnosis != "diagnostic" || len(detail.Timeline) != 1 {
		t.Fatal("lost detail")
	}
}

func TestColdCallIndexReconcilesWritesAndClear(t *testing.T) {
	for _, wipe := range []bool{false, true} {
		t.Run(fmt.Sprint(wipe), func(t *testing.T) {
			t.Setenv("GG_MASTER_KEY", "")
			s, err := OpenStore(t.TempDir())
			must(t, err)
			defer s.Close()
			limit := Limits{Enabled: true, MB: 1}
			must(t, s.append("calls", Event{ID: "a", Time: 1}, limit))
			s.reader.SetMaxOpenConns(1)
			con, err := s.reader.Conn(t.Context())
			must(t, err)
			defer con.Close()
			locked := make(chan struct{})
			loaded := make(chan error, 1)
			go func() { s.mu.Lock(); close(locked); _, e := s.indexLocked("calls"); s.mu.Unlock(); loaded <- e }()
			<-locked
			wrote := make(chan error, 1)
			go func() {
				if wipe {
					if e := s.clear("calls"); e != nil {
						wrote <- e
						return
					}
				}
				wrote <- s.append("calls", Event{ID: "b", Time: 2}, limit)
			}()
			select {
			case e := <-wrote:
				must(t, e)
			case <-time.After(5 * time.Second):
				t.Fatal("WAL reader blocked writes")
			}
			must(t, con.Close())
			must(t, <-loaded)
			rows, e := s.history("calls")
			must(t, e)
			want := 2
			if wipe {
				want = 1
			}
			if len(rows) != want || rows[len(rows)-1].ID != "b" {
				t.Fatalf("lost or duplicated concurrent change: %+v", rows)
			}
		})
	}
}
