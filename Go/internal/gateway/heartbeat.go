package gateway

import "time"

type HeartbeatScope string

const (
	HeartbeatTunnel HeartbeatScope = "tunnel"
	HeartbeatAll    HeartbeatScope = "all"
	HeartbeatOff    HeartbeatScope = "off"
)

// The first heartbeat commits HTTP 200, even if the upstream later fails.
// After the first payload, only the normal idle heartbeat switch applies.
type heartbeat struct {
	idle  bool
	timer *time.Timer
	next  <-chan time.Time
}

func newHeartbeat(stream, viaTunnel bool, o Options) *heartbeat {
	h := &heartbeat{idle: stream && o.Heartbeat}
	if stream && (o.PreHeaderHeartbeat == HeartbeatAll || (viaTunnel && o.PreHeaderHeartbeat == HeartbeatTunnel)) {
		h.arm(100 * time.Second)
	}
	return h
}
func (h *heartbeat) arm(delay time.Duration) {
	if h.timer == nil {
		h.timer = time.NewTimer(delay)
	} else {
		h.timer.Reset(delay)
	}
	h.next = h.timer.C
}
func (h *heartbeat) stop() {
	if h.timer != nil {
		h.timer.Stop()
	}
	h.next = nil
}
func (h *heartbeat) afterFrame() {
	if h.idle {
		h.arm(25 * time.Second)
	} else if h.next != nil {
		h.stop()
	}
}

// The heartbeat carries neither model output nor usage or finish metadata.
const geminiHeartbeat = `{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"index":0}]}`

func (h *heartbeat) send(o *output) error {
	h.arm(25 * time.Second)
	if o.sse {
		return o.writePayload([]byte(": keepalive\n\n"))
	}
	return o.writePayload([]byte(geminiHeartbeat))
}
