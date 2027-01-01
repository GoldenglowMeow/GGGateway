package gateway

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

// Start one worker only while large captures are being archived. Count the
// in-flight job as well as waiting jobs. Leave space for small calls and logs.
const (
	maxArchiveJobs      = 8
	maxArchiveBytes     = 128 << 20
	maxHistoryJobs      = 256
	historyReserveBytes = 4 << 20
)

type archiveTask struct {
	call, capture, log string
	summary            *Event
	version            historyGeneration
	bytes              int
	run                func()
	done               chan struct{}
}

type archiveWriter struct {
	mu                 sync.Mutex
	jobs               []archiveTask
	bytes, captures    int
	closed             bool
	callsGeneration    atomic.Uint64
	capturesGeneration atomic.Uint64
	logsGeneration     atomic.Uint64
}

type historyGeneration struct {
	source *atomic.Uint64
	value  uint64
}

func (q *archiveWriter) generation(kind string) historyGeneration {
	ptr := &q.callsGeneration
	switch kind {
	case "logs":
		ptr = &q.logsGeneration
	case "captures":
		ptr = &q.capturesGeneration
	}
	return historyGeneration{ptr, ptr.Load()}
}

func (v historyGeneration) cleared() bool { return v.source != nil && v.source.Load() != v.value }

var errHistoryCleared = errors.New("记录已清空")

// Small writes stay synchronous when the writer is idle. No store or gateway
// lock may be held by the caller when invoking work.
func (q *archiveWriter) submit(task archiveTask, force bool) bool {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	if !force && len(q.jobs) == 0 {
		q.mu.Unlock()
		task.run()
		return true
	}
	limit := maxArchiveBytes + historyReserveBytes
	if task.capture != "" {
		limit = maxArchiveBytes
	}
	if task.bytes < 0 || len(q.jobs) >= maxHistoryJobs || task.bytes > limit-q.bytes ||
		task.capture != "" && q.captures >= maxArchiveJobs {
		q.mu.Unlock()
		return false
	}
	task.done = make(chan struct{})
	q.jobs = append(q.jobs, task)
	q.bytes += task.bytes
	if task.capture != "" {
		q.captures++
	}
	start := len(q.jobs) == 1
	q.mu.Unlock()
	if start {
		go q.drain()
	}
	return true
}

func (q *archiveWriter) drain() {
	q.mu.Lock()
	for len(q.jobs) > 0 {
		task := q.jobs[0]
		q.mu.Unlock()
		task.run()
		q.mu.Lock()
		close(task.done)
		q.bytes -= task.bytes
		if task.capture != "" {
			q.captures--
		}
		q.jobs[0] = archiveTask{}
		q.jobs = q.jobs[1:]
	}
	q.mu.Unlock()
}

// Wait for a fixed boundary. A steady stream of new requests cannot starve a
// reader, and a detail read never waits for an unrelated queued capture.
func (q *archiveWriter) wait(ctx context.Context, kind, id string) error {
	q.mu.Lock()
	var done chan struct{}
	for i := len(q.jobs) - 1; i >= 0; i-- {
		job := q.jobs[i]
		key := job.call
		switch kind {
		case "captures":
			key = job.capture
		case "logs":
			key = job.log
		}
		if kind == "" || key != "" && (id == "" || key == id) {
			done = job.done
			break
		}
	}
	q.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (q *archiveWriter) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	_ = q.wait(context.Background(), "", "")
}

func (q *archiveWriter) idle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.closed && len(q.jobs) == 0
}

// Keep quota totals stable during the handoff from the active map to disk.
// The overview already de-duplicates these rows against committed calls.
func (q *archiveWriter) pendingCalls(active []Event) []Event {
	q.mu.Lock()
	defer q.mu.Unlock()
	var positions map[string]int
	for _, task := range q.jobs {
		if task.summary == nil || task.version.cleared() {
			continue
		}
		if positions == nil {
			active = append([]Event(nil), active...)
			positions = make(map[string]int, len(active))
			for i := range active {
				positions[active[i].ID] = i
			}
		}
		if i, ok := positions[task.call]; ok {
			active[i] = *task.summary
		} else {
			active = append(active, *task.summary)
		}
	}
	return active
}

func (g *Gateway) archiveBusy(message string) {
	g.mu.Lock()
	if g.storageError != message {
		g.storageError = message
		g.store.updates.mark(runtimeChanged)
	}
	g.mu.Unlock()
}

// A queued completion owns the staged encrypted file and immutable request
// bytes. It never keeps the HTTP writer, request, or the full account config.
type callArchive struct {
	call                        Event
	capture                     *Event
	raw                         []byte
	calls, captures             Limits
	callVersion, captureVersion historyGeneration
}

func (a *callArchive) releaseCapture() {
	if a.capture != nil {
		a.capture.archive.close()
		a.capture = nil
		a.raw = nil
	}
}

func (g *Gateway) archiveCall(a *callArchive, captureBytes int) {
	q := &g.store.archives
	a.callVersion = q.generation("calls")
	a.captureVersion = q.generation("captures")
	// Bound the already sanitized call metadata as well as the raw buffers.
	cost := 2048 + len(a.call.Message) + len(a.call.Diagnosis)
	for _, step := range a.call.Timeline {
		cost += len(step.Name) + len(step.Note) + 64
	}
	for _, charge := range a.call.Charges {
		cost += len(charge.AccountID) + len(charge.Label) + len(charge.Tier) + 96
	}
	for _, name := range a.call.ToolNames {
		cost += len(name) + 32
	}
	job := archiveTask{call: a.call.ID, bytes: cost, summary: a.call.historyRow(), version: a.callVersion,
		run: func() { g.persistCall(a) }}
	if job.summary.ResponseSaved {
		job.summary.ResponseSaved = false
		job.summary.Message = "客户端已断开，正在保存响应"
	}
	if a.capture != nil {
		job.capture = a.capture.ID
		job.bytes += captureBytes
	}
	if q.submit(job, captureBytes > requestPreviewBytes) {
		return
	}
	if a.capture != nil {
		a.releaseCapture()
		g.archiveBusy("请求与响应待写入容量已满，已跳过本次抓包。")
		job.capture = ""
		job.bytes = cost
		if q.submit(job, false) {
			return
		}
	}
	// Never silently lose call accounting if even the reserved queue is full.
	g.persistCall(a)
}

func (g *Gateway) persistCall(a *callArchive) {
	defer a.releaseCapture()
	if capt := a.capture; capt != nil && !a.captureVersion.cleared() {
		preview := capt.archive.clientPreview
		if preview == "" {
			// Small requests and requests rejected before generation.
			preview = capt.archive.record(0, a.raw)
		}
		obj(capt.Data)["request"] = preview
		if retained, err := g.store.appendVersion("captures", *capt, a.captures, a.captureVersion); err == nil {
			if retained {
				a.call.Capture = capt.ID
			}
			g.checkReplayRetention()
		} else if !errors.Is(err, errHistoryCleared) {
			g.logFrom("Request", "WARN", "请求与响应未保存 · "+err.Error())
		}
	}
	if a.call.ResponseSaved && a.call.Capture == "" {
		a.call.ResponseSaved = false
		a.call.Message = "客户端已断开，响应未保存"
	}
	if _, err := g.store.appendVersion("calls", a.call, a.calls, a.callVersion); !errors.Is(err, errHistoryCleared) {
		g.trackError(err)
	}
}

func (g *Gateway) archiveLog(v Event, limits Limits) {
	version := g.store.archives.generation("logs")
	task := archiveTask{log: v.ID, bytes: 512 + len(v.Message) + len(v.Source), run: func() {
		if _, err := g.store.appendVersion("logs", v, limits, version); !errors.Is(err, errHistoryCleared) {
			g.trackError(err)
		}
	}}
	if !g.store.archives.submit(task, false) {
		g.archiveBusy("运行日志待写入容量已满，已跳过部分日志。")
	}
}

func (g *Gateway) archiveControl(v Event, limits Limits, responseBytes int) {
	if !limits.Enabled {
		return
	}
	version := g.store.archives.generation("captures")
	// Allow for the bounded request/response header snapshots as well.
	task := archiveTask{capture: v.ID, bytes: responseBytes + 40<<10, run: func() {
		if _, err := g.store.appendVersion("captures", v, limits, version); !errors.Is(err, errHistoryCleared) {
			g.trackError(err)
			g.checkReplayRetention()
		}
	}}
	if !g.store.archives.submit(task, responseBytes > requestPreviewBytes) {
		g.archiveBusy("请求与响应待写入容量已满，已跳过本次抓包。")
	}
}
