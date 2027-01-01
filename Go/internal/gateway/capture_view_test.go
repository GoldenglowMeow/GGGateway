package gateway

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCaptureDetailWithWriteInProgress(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	store, err := OpenStore(t.TempDir())
	must(t, err)
	defer store.Close()
	limits := Limits{Days: 1, MB: 8, Enabled: true}
	archive := &captureArchive{store: store, id: "done", budget: limits.MB << 20}
	defer archive.close()
	raw := strings.Repeat("x", 3*archiveChunkBytes)
	must(t, store.append("captures", Event{ID: archive.id, archive: archive, Data: M{"request": archive.record(0, []byte(raw))}}, limits))
	rows, err := store.history("captures")
	must(t, err)
	want := rows[0].ByteSize
	if want < len(raw) {
		t.Fatalf("archived size %d", want)
	}
	// Hold both the writer mutex and the writer's only connection. Concurrent
	// readers must still see the committed snapshot (including its original size).
	store.mu.Lock()
	tx, err := store.db.Begin()
	if err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	defer store.mu.Unlock()
	defer tx.Rollback()
	_, err = tx.Exec("DELETE FROM events WHERE id='captures:done'")
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	type result struct {
		v   Event
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := store.detailContext(ctx, "captures", "done")
		ch <- result{v, err}
	}()
	select {
	case got := <-ch:
		must(t, got.err)
		if got.v.ByteSize != want || got.v.RequestParts[0] != 3 {
			t.Fatal("inconsistent committed capture")
		}
	case <-ctx.Done():
		t.Fatal("capture detail blocked by an uncommitted write")
	}
}

func TestCaptureClientAndRoundViews(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	limits := Limits{Days: 1, MB: 4, Enabled: true}
	a, b := sampleStream("first", 1), sampleStream("second", 1)
	must(t, g.store.append("captures", Event{ID: "multi", Time: time.Now().UnixMilli(), Data: M{
		"request": "request", "response": "reply", "upstreamRounds": A{
			M{"sent": "request1", "upstream": a}, M{"sent": "request2", "upstream": b},
		}}}, limits))
	must(t, g.store.append("captures", Event{ID: "large", Time: time.Now().UnixMilli(), Data: M{
		"upstream": sampleStream(strings.Repeat("q", 40<<10), 1),
	}}, limits))
	handler := g.Admin("test-console", http.NotFoundHandler())
	post := func(req M, status int) M {
		t.Helper()
		req["kind"] = "captures"
		data, err := json.Marshal(req)
		must(t, err)
		r := httptest.NewRequest("POST", "/admin/detail", strings.NewReader(string(data)))
		r.Header.Set("Authorization", "Bearer test-console")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("status %d; expected %d", w.Code, status)
		}
		var row M
		must(t, json.Unmarshal(w.Body.Bytes(), &row))
		return row
	}
	initial := obj(post(M{"id": "multi", "view": "client"}, 200)["data"])
	if initial["request"] != "request" || initial["response"] != "reply" {
		t.Fatal("missing client data")
	}
	rounds := arr(initial["upstreamRounds"])
	if len(rounds) != 2 {
		t.Fatal("missing upstream rounds")
	}
	for _, row := range rounds {
		part := obj(row)
		if part["deferredUpstream"] != true || part["upstream"] != nil || part["merged"] != nil || part["sent"] == nil {
			t.Fatal("incorrect initial round")
		}
	}
	got := post(M{"id": "multi", "view": "upstream", "round": 1}, 200)
	if got["upstream"] != b || !strings.Contains(str(got["merged"]), "second") || len(got) != 2 {
		t.Fatal("wrong upstream round")
	}
	for _, n := range (A{nil, -1, 0.5, 2, "1"}) {
		post(M{"id": "multi", "view": "upstream", "round": n}, 400)
	}
	large := obj(post(M{"id": "large", "view": "client"}, 200)["data"])
	if large["deferredUpstream"] != true || large["upstream"] != nil {
		t.Fatal("large response sent before the tab was selected")
	}
	single := post(M{"id": "large", "view": "upstream", "round": 0}, 200)
	if len(str(single["merged"])) < 40<<10 {
		t.Fatal("lost large response")
	}
	full := obj(post(M{"id": "multi"}, 200)["data"])
	first := obj(arr(full["upstreamRounds"])[0])
	if first["upstream"] != a || !strings.Contains(str(first["merged"]), "first") || first["deferredUpstream"] != nil {
		t.Fatal("full detail modified by lazy reads")
	}
}

func TestAdminGzipAndLegacyCaptureIndexBackfill(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	lim := Limits{Days: 1, MB: 8, Enabled: true}
	bigResp := strings.Repeat(`{"text":"可压缩的大段响应文本内容"}`, 400)
	must(t, g.store.append("captures", Event{
		ID: "big-gzip", Time: time.Now().UnixMilli(), Model: "pg-gemini-4-neon", Protocol: "OpenAI",
		Data: M{"request": `{"hello":"world"}`, "response": bigResp},
	}, lim))

	handler := g.Admin("test-console", http.NotFoundHandler())

	// 1. Large /admin/detail compresses cleanly when client advertises gzip.
	req := httptest.NewRequest("POST", "/admin/detail", strings.NewReader(`{"kind":"captures","id":"big-gzip","view":"client"}`))
	req.Header.Set("Authorization", "Bearer test-console")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("expected gzip + Vary header, got enc=%q vary=%q", w.Header().Get("Content-Encoding"), w.Header().Get("Vary"))
	}
	if w.Body.Len() >= len(bigResp)/4 {
		t.Fatalf("expected strong gzip compression, got %d bytes for %d byte body", w.Body.Len(), len(bigResp))
	}
	zr, err := gzip.NewReader(w.Body)
	must(t, err)
	plain, err := io.ReadAll(zr)
	must(t, err)
	must(t, zr.Close())
	var decoded M
	must(t, json.Unmarshal(plain, &decoded))
	if str(obj(decoded["data"])["response"]) != bigResp {
		t.Fatal("gzip-decoded response mismatch")
	}

	// 2. Small JSON responses stay uncompressed (< 1KB threshold).
	smallReq := httptest.NewRequest("POST", "/admin/generate", strings.NewReader(`{}`))
	smallReq.Header.Set("Authorization", "Bearer test-console")
	smallReq.Header.Set("Content-Type", "application/json")
	smallReq.Header.Set("Accept-Encoding", "gzip")
	sw := httptest.NewRecorder()
	handler.ServeHTTP(sw, smallReq)
	if sw.Code != 200 || sw.Header().Get("Content-Encoding") != "" {
		t.Fatalf("small response must not be gzipped: code=%d enc=%q", sw.Code, sw.Header().Get("Content-Encoding"))
	}

	// 3. Concurrent reader pool queries succeed cleanly.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ev, err := g.store.detailContext(context.Background(), "captures", "big-gzip")
			if err != nil || ev.ID != "big-gzip" {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent reader failed: %v", err)
		}
	}

	// 4. Legacy captures without capture_index are backfilled on first history scan.
	_, err = g.store.db.Exec("DELETE FROM capture_index")
	must(t, err)
	g.store.mu.Lock()
	delete(g.store.indexes, "captures")
	g.store.mu.Unlock()
	rows, err := g.store.history("captures")
	must(t, err)
	if len(rows) != 1 || rows[0].ByteSize <= 0 {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	var indexedCount int
	must(t, g.store.reader.QueryRow("SELECT count(*) FROM capture_index").Scan(&indexedCount))
	if indexedCount != 1 {
		t.Fatalf("expected legacy capture_index backfill count=1, got %d", indexedCount)
	}
}
