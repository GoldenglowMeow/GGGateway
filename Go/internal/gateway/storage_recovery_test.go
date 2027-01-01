package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Park the WAL reader pool at a deterministic point. No duration assertion
// about SQLite or the build machine is needed to exercise a cold refresh.
func TestColdLogReadAllowsConcurrentWritesAndClear(t *testing.T) {
	for _, clear := range []bool{false, true} {
		t.Run(fmt.Sprintf("clear=%v", clear), func(t *testing.T) {
			t.Setenv("GG_MASTER_KEY", "")
			s, e := OpenStore(t.TempDir())
			must(t, e)
			defer s.Close()
			limits := Limits{Days: 30, MB: 1, Enabled: true}
			must(t, s.append("logs", Event{ID: "first", Time: 1, Message: "before"}, limits))
			s.reader.SetMaxOpenConns(1)
			connection, e := s.reader.Conn(context.Background())
			must(t, e)
			defer connection.Close()
			locked, read := make(chan struct{}), make(chan error, 1)
			go func() {
				s.mu.Lock()
				close(locked)
				_, err := s.indexLocked("logs")
				s.mu.Unlock()
				read <- err
			}()
			<-locked
			written := make(chan error, 1)
			go func() {
				written <- s.append("calls", Event{ID: "unrelated", Time: 2}, limits)
			}()
			select {
			case err := <-written:
				must(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("cold log scan blocked another history writer")
			}
			if clear {
				must(t, s.clear("logs"))
			}
			must(t, s.append("logs", Event{ID: "second", Time: 3, Message: "concurrent"}, limits))
			must(t, connection.Close())
			must(t, <-read)
			logs, err := s.history("logs")
			must(t, err)
			ids := []string{}
			for _, r := range logs {
				ids = append(ids, r.ID)
			}
			want := []string{"first", "second"}
			if clear {
				want = want[1:]
			}
			if !slices.Equal(ids, want) {
				t.Fatalf("stale or duplicate rows: %v", ids)
			}
		})
	}
}

func TestUnreadableRowDoesNotHideHealthyCalls(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	dir := t.TempDir()
	s, err := OpenStore(dir)
	must(t, err)
	lim := Limits{Days: 30, MB: 2, Enabled: true}
	for _, id := range []string{"before", "damaged", "after"} {
		must(t, s.append("calls", Event{ID: id, Time: time.Now().UnixMilli(), Status: 200}, lim))
	}
	_, err = s.db.Exec("UPDATE events SET payload = ? WHERE id='calls:damaged'", []byte{})
	must(t, err)
	must(t, s.Close())
	s, err = OpenStore(dir)
	must(t, err)
	defer s.Close()
	g := &Gateway{store: s}
	result, err := g.queryRecords("calls", M{})
	must(t, err)
	if len(result["items"].([]Event)) != 2 || !strings.Contains(s.historyWarning(), "1 条") {
		t.Fatal("missing records or damage warning")
	}
	overview := M{}
	must(t, s.callOverview(overview, nil, time.Now()))
	if overview["metrics"].(Metrics).Total != 2 {
		t.Fatal("healthy calls disappeared from overview")
	}
	if number(obj(s.sizes()["calls"])["count"]) != 3 {
		t.Fatal("unreadable record was deleted")
	}
	must(t, s.clear("calls"))
	if s.historyWarning() != "" {
		t.Fatal("stale warning")
	}
}

func pauseArchiveWriter(t *testing.T, q *archiveWriter) func() {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	if !q.submit(archiveTask{run: func() { close(started); <-release }}, true) {
		t.Fatal("failed to start writer")
	}
	<-started
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	return resume
}

func TestLargeCaptureIsQueuedAndClearCannotResurrectIt(t *testing.T) {
	g, r := testGateway(t, nil, 0)
	resume := pauseArchiveWriter(t, &g.store.archives)
	body := `{"model":"invalid model","payload":"` + strings.Repeat("x", 1<<20) + `"}`
	if w := apiCall(t, g, r, "/v1/chat/completions", body); w.Code != 400 {
		t.Fatal(w.Code)
	}
	q := &g.store.archives
	q.mu.Lock()
	tasks := slices.Clone(q.jobs)
	q.mu.Unlock()
	if len(tasks) < 2 || tasks[1].capture == "" {
		t.Fatal("handler waited for storage or lost its capture")
	}
	overview := M{}
	must(t, g.store.callOverview(overview, []Event{{ID: tasks[1].call}}, time.Now()))
	if got := overview["metrics"].(Metrics); got.Total != 1 || got.Errors != 1 {
		t.Fatalf("queued completion was omitted or double-counted: %+v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.store.detailContext(ctx, "captures", tasks[1].capture); !errors.Is(err, context.Canceled) {
		t.Fatalf("not cancellable: %v", err)
	}
	must(t, g.store.clear("captures"))
	must(t, g.store.clear("calls"))
	must(t, g.store.clear("logs"))
	must(t, g.store.callOverview(overview, nil, time.Now()))
	if overview["metrics"].(Metrics).Total != 0 {
		t.Fatal("cleared call is still visible while queued")
	}
	resume()
	must(t, q.wait(context.Background(), "", ""))
	for _, kind := range []string{"captures", "calls", "logs"} {
		rows, err := g.store.history(kind)
		must(t, err)
		if len(rows) != 0 {
			t.Fatalf("%s reappeared after clear", kind)
		}
	}
}

func TestAlreadyStagedPayloadDoesNotConsumeQueueRAM(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	q := &g.store.archives
	resume := pauseArchiveWriter(t, q)
	// Leave room for the preview and index, but not a second copy of the file.
	if !q.submit(archiveTask{capture: "occupied", bytes: maxArchiveBytes - (256 << 10), run: func() {}}, true) {
		t.Fatal("could not reserve writer capacity")
	}
	up := &upstreamCapture{archive: &captureArchive{store: g.store, id: "large", budget: 4 << 20}}
	large := strings.Repeat("x", 1<<20)
	up.begin()
	up.request.Write([]byte(up.archive.record(1, []byte(large))))
	must(t, up.archive.err)
	g.finish(Event{ID: "example", Time: time.Now().UnixMilli(), Status: 200}, []byte("{}"), &captureBuffer{}, up,
		g.Snapshot(), httptest.NewRequest("POST", "/", nil), httptest.NewRecorder())
	resume()
	record, err := g.store.detail("captures", "large")
	must(t, err)
	var full strings.Builder
	must(t, g.store.writePart(t.Context(), &full, record, 1, false))
	if full.String() != large {
		t.Fatal("staged upstream body did not round-trip")
	}
}

func TestArchiveOverloadCleansStagingAndKeepsCall(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	q := &g.store.archives
	resume := pauseArchiveWriter(t, q)
	for i := 0; i < maxArchiveJobs; i++ {
		if !q.submit(archiveTask{capture: fmt.Sprint(i), bytes: 1, run: func() {}}, true) {
			t.Fatal("early queue rejection")
		}
	}
	if q.submit(archiveTask{capture: "overflow", bytes: 1, run: func() {}}, true) {
		t.Fatal("count bound ignored")
	}
	if q.submit(archiveTask{bytes: maxArchiveBytes + historyReserveBytes, run: func() {}}, true) {
		t.Fatal("byte bound ignored")
	}
	a := &captureArchive{store: g.store, id: "skipped", budget: 2 << 20}
	a.record(1, []byte(strings.Repeat("x", 1<<20)))
	must(t, a.err)
	path := a.file.Name()
	g.archiveCall(&callArchive{call: Event{ID: "kept", Status: 200, Time: time.Now().UnixMilli()},
		capture: &Event{ID: a.id, archive: a, Data: M{}}, calls: g.Snapshot().Options.Calls}, a.size)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("staged file was not removed")
	}
	g.mu.Lock()
	message := g.storageError
	g.mu.Unlock()
	if !strings.Contains(message, "跳过") {
		t.Fatal("missing overload warning")
	}
	resume()
	call, err := g.store.detail("calls", "kept")
	must(t, err)
	if call.Capture != "" {
		t.Fatal("linked to dropped capture")
	}
}

func TestStoreCloseDrainsLargeCapture(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	dir := t.TempDir()
	s, err := OpenStore(dir)
	must(t, err)
	g := &Gateway{store: s}
	lim := Limits{Enabled: true, MB: 5}
	body := []byte(strings.Repeat("x", 1<<20))
	a := &captureArchive{store: s, id: "image", budget: 5 << 20}
	now := time.Now().UnixMilli()
	g.archiveCall(&callArchive{call: Event{ID: "invocation", Time: now, Status: 200}, raw: body,
		capture: &Event{ID: a.id, Time: now, archive: a, Data: M{}}, calls: lim, captures: lim}, len(body))
	must(t, s.Close())
	s, err = OpenStore(dir)
	must(t, err)
	defer s.Close()
	call, err := s.detail("calls", "invocation")
	must(t, err)
	if call.Capture != "image" {
		t.Fatal("missing capture link after shutdown")
	}
	capture, err := s.detail("captures", "image")
	must(t, err)
	var raw bytes.Buffer
	must(t, s.writePart(t.Context(), &raw, capture, 0, false))
	if !bytes.Equal(body, raw.Bytes()) {
		t.Fatal("incomplete archive")
	}
}
