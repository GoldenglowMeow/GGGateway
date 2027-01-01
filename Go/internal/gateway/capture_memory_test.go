package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func TestLargeCaptureStagingAndReplay(t *testing.T) {
	var sent atomic.Int32
	g, run := testGateway(t, func(*http.Request) (*http.Response, error) {
		sent.Add(1)
		return response(200, sampleStream("ok", 1)), nil
	}, 1)
	q := &g.store.archives
	resume := pauseArchiveWriter(t, q)
	const path = "/v1/chat/completions"
	body := strings.Replace(openAIRequest, "你好", strings.Repeat("中文", 180000), 1)
	original := apiCall(t, g, run, path, body)
	if original.Code != 200 {
		t.Fatal(original.Code)
	}
	q.mu.Lock()
	var id string
	var cost int
	for _, task := range q.jobs {
		if task.capture != "" {
			id, cost = task.capture, task.bytes
		}
	}
	q.mu.Unlock()
	if id == "" || cost <= requestPreviewBytes || cost >= archiveChunkBytes {
		t.Fatalf("expected a queued preview, capture=%q, cost=%d", id, cost)
	}
	resume()
	capture, err := g.store.detail("captures", id)
	must(t, err)
	var saved bytes.Buffer
	must(t, g.store.writePart(t.Context(), &saved, capture, 0, false))
	if saved.String() != body || capture.RequestParts[0] != 5 || capture.RequestParts[1] == 0 {
		t.Fatalf("unexpected client or upstream chunks: %v, client length %d", capture.RequestParts, saved.Len())
	}
	preview := str(obj(capture.Data)["request"])
	if !strings.HasSuffix(preview, requestPreviewSuffix) || !strings.HasPrefix(body, strings.TrimSuffix(preview, requestPreviewSuffix)) {
		t.Fatal("preview was lost or split a UTF-8 character")
	}
	armCaptured(t, g, id)
	replay := apiCall(t, g, run, path, body)
	history, err := g.store.history("captures")
	must(t, err)
	if replay.Code != 200 || !bytes.Equal(replay.Body.Bytes(), original.Body.Bytes()) || sent.Load() != 1 || len(history) != 1 {
		t.Fatalf("replay HTTP %d, sent %d, captures %d", replay.Code, sent.Load(), len(history))
	}
}

func TestWriterCacheIdleReclaim(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	must(t, err)
	t.Cleanup(func() { s.Close() })
	var writer, reader int
	must(t, s.db.QueryRow("PRAGMA cache_size").Scan(&writer))
	must(t, s.reader.QueryRow("PRAGMA cache_size").Scan(&reader))
	if writer != -8192 || reader != -16000 {
		t.Fatalf("writer=%d reader=%d", writer, reader)
	}
	cacheBytes := func() int {
		c, err := s.db.Conn(t.Context())
		must(t, err)
		defer c.Close()
		var cur int
		must(t, c.Raw(func(conn any) error {
			cur, _, err = conn.(sqlite.DBStatus).Status(sqlite.DBStatusCacheUsed, false)
			return err
		}))
		return cur
	}
	lim := Limits{Enabled: true, MB: 16, Days: 1}
	now := time.Now()
	small := Event{ID: "small", Time: now.UnixMilli(), Data: M{"request": "test"}}
	must(t, s.append("captures", small, lim))
	if !s.shrinkAfter.IsZero() {
		t.Fatal("small capture triggered a shrink")
	}
	a := &captureArchive{store: s, id: "large", budget: lim.MB << 20}
	defer a.close()
	raw := bytes.Repeat([]byte("abcd"), 1<<20)
	ev := Event{ID: a.id, Time: now.UnixMilli(), archive: a, Data: M{"request": a.record(0, raw)}}
	must(t, s.append("captures", ev, lim))
	before := cacheBytes()
	if s.shrinkAfter.Before(now.Add(time.Minute)) {
		t.Fatal("large capture did not schedule an idle shrink")
	}
	s.shrinkAfter = now
	must(t, s.append("calls", Event{ID: "another", Time: now.UnixMilli()}, lim))
	deadline := s.shrinkAfter
	if !deadline.After(now) {
		t.Fatal("subsequent activity did not postpone the shrink")
	}
	s.shrinkIdleCache(now)
	r, err := s.reader.Conn(t.Context())
	must(t, err)
	s.shrinkIdleCache(deadline)
	must(t, r.Close())
	resume := pauseArchiveWriter(t, &s.archives)
	s.shrinkIdleCache(deadline)
	resume()
	must(t, s.archives.wait(t.Context(), "", ""))
	if s.shrinkAfter != deadline {
		t.Fatal("reclaimed early or while the database was busy")
	}
	s.shrinkIdleCache(deadline)
	if after := cacheBytes(); !s.shrinkAfter.IsZero() || after >= before {
		t.Fatalf("idle writer cache was not released: %d -> %d", before, after)
	}
	stored, err := s.detail("captures", a.id)
	must(t, err)
	var got bytes.Buffer
	must(t, s.writePart(t.Context(), &got, stored, 0, false))
	if !bytes.Equal(got.Bytes(), raw) {
		t.Fatal("stored request changed after cache shrink")
	}
}

func TestMarshalGenerationMatchesJSON(t *testing.T) {
	media := strings.Repeat("a+/B", 128<<10)
	wire := A{nil, M{"z": true, "a": "<>&\n\u2028\u2029汉字\xff", "count": json.Number("9007199254740993")}, A{"image/png", media}, 1.5, false, nil}
	want, err := json.Marshal(wire)
	must(t, err)
	for _, hint := range []int{0, 256<<10 - 1, len(media), 32<<20 + 1} {
		got, err := marshalGeneration(wire, hint)
		must(t, err)
		if !bytes.Equal(got, want) {
			t.Fatalf("wire encoding changed for hint %d", hint)
		}
	}
	if got, err := marshalGeneration(A{media, json.Number("invalid")}, len(media)); err == nil || got != nil {
		t.Fatal("invalid number produced a partial body")
	}
}
