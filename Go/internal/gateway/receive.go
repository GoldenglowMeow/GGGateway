package gateway

import (
	"context"
	"io"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"
)

// This watch only separates a downstream close from the request's lifetime.
// Service shutdown, deadlines and upstream errors still stop the generation.
type receiverKey struct{}
type responseReceiver struct {
	g          *Gateway
	run        *run
	id         string
	cancel     context.CancelFunc
	downstream context.Context
	stopWatch  func() bool
	sent       atomic.Pointer[atomic.Bool]
	detached   atomic.Bool
	done       bool
	timer      *time.Timer

	// budget excludes the inline client request or its preview. staged
	// includes encrypted chunks for both requests and is upstream-only.
	budget, staged int
	upstreamBytes  atomic.Int64
	clientBytes    atomic.Int64
}

func receiver(ctx context.Context) *responseReceiver {
	r, _ := ctx.Value(receiverKey{}).(*responseReceiver)
	return r
}

// The peer can read the entire terminal frame and close the connection before
// Flush returns. From here on only an actual write/flush failure counts as a
// disconnect. Still honor a close that already happened before this write.
func (r *responseReceiver) beginFinalWrite() error {
	if r.stopWatch != nil {
		r.stopWatch()
	}
	if r.downstream.Err() != nil && !r.disconnect() {
		return context.Canceled
	}
	return nil
}

func (r *responseReceiver) disconnect() bool {
	if r == nil {
		return false
	}
	g := r.g
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.done {
		return false
	}
	if r.detached.Load() {
		return r.canSave()
	}
	sent := r.sent.Load()
	if sent == nil || !sent.Load() || g.current != r.run || r.run.ctx.Err() != nil || len(g.receiving) >= 4 ||
		!g.config.Options.Captures.Enabled || !g.config.Options.KeepReceiving {
		r.cancel()
		return false
	}
	r.detached.Store(true)
	// Check after publishing detached so a simultaneous buffer write can't
	// cross the limit without either side noticing.
	if !r.canSave() {
		r.cancel()
		return false
	}
	if g.receiving == nil {
		g.receiving = map[string]context.CancelFunc{}
	}
	g.receiving[r.id] = r.cancel
	r.timer = time.AfterFunc(10*time.Minute, r.cancel)
	g.store.updates.mark(runtimeChanged)
	return true
}
func (r *responseReceiver) close() {
	r.g.mu.Lock()
	defer r.g.mu.Unlock()
	r.done = true
	if r.timer != nil {
		r.timer.Stop()
		delete(r.g.receiving, r.id)
		r.g.store.updates.mark(runtimeChanged)
	}
}
func (r *responseReceiver) lost() bool {
	return r != nil && (r.detached.Load() || r.downstream.Err() != nil)
}

// Each generation gets its own flag. A late transport callback from a failed
// attempt must not make a retry or continuation eligible for background work.
func (r *responseReceiver) traceSend(ctx context.Context, capture *upstreamCapture) context.Context {
	r.staged = capture.archive.size + capture.request.Len()
	if capture.archive.err != nil {
		r.staged = max(0, r.budget)
	}
	r.upstreamBytes.Store(int64(r.staged + capture.response.Len()))
	sent := new(atomic.Bool)
	r.sent.Store(sent)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			sent.Store(info.Err == nil && ctx.Err() == nil && r.downstream.Err() == nil)
		},
	})
}

// Count retained bytes, not total traffic. In particular a truncated
// upstream preview doesn't invalidate a complete client response.
func (r *responseReceiver) canSave() bool {
	return r.upstreamBytes.Load()+r.clientBytes.Load() < int64(r.budget)
}

// Non-streaming output is encoded only at the end. Count a lower bound
// excluding parts that the client format can omit.
// Once it cannot fit, keep serving live clients but release detached work.
func (r *responseReceiver) buffered(parts []M, protocol clientProtocol) error {
	n := r.clientBytes.Load()
	for _, p := range parts {
		if media := obj(p["inlineData"]); media != nil {
			if protocol == protocolGemini || protocol == protocolInteractions ||
				!truth(p["thought"]) && strings.HasPrefix(strings.ToLower(str(media["mimeType"])), "image/") {
				n += int64(len(str(media["data"])))
			}
		} else if value := str(p["text"]); value != "" && (protocol != protocolChat || strings.TrimSpace(value) != "") {
			n += int64(len(value))
		}
	}
	return r.checkClient(n, n > captureBufferLimit)
}

func (r *responseReceiver) checkClient(n int64, truncated bool) error {
	if truncated {
		n = int64(max(0, r.budget))
	}
	r.clientBytes.Store(n)
	if r.detached.Load() && !r.canSave() {
		r.cancel()
		return fail(499, "响应超过保存上限")
	}
	return nil
}

type receiveCapture struct {
	src   io.Reader
	buf   *captureBuffer
	watch *responseReceiver
}

func (c receiveCapture) Read(p []byte) (int, error) {
	n, err := c.src.Read(p)
	if n == 0 {
		return n, err
	}
	c.buf.Write(p[:n])
	r := c.watch
	r.upstreamBytes.Store(int64(r.staged + c.buf.Len()))
	if r.detached.Load() && !r.canSave() {
		r.cancel()
		// Stop the decoder immediately, even in the middle of a large
		// frame. A decoder may defer errors that arrive alongside data.
		return 0, context.Canceled
	}
	return n, err
}
