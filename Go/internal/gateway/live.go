package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// Each group is a replacement, not a series of actions to replay. A suspended
// tab or slow reader only needs the latest revision of each group.
type change uint16

const (
	runtimeChanged change = 1 << iota
	accountsChanged
	settingsChanged
	environmentChanged
	tunnelChanged
	progressChanged
	callsChanged
	storageChanged
	accessChanged
	allChanges = accessChanged - 1
)

const (
	consoleBatch     = 100 * time.Millisecond
	consoleHeartbeat = 25 * time.Second
)

type consoleUpdates struct {
	mu      sync.Mutex
	seq     uint64
	last    map[change]uint64
	readers int
	wake    chan struct{}
	timer   *time.Timer
}

// No JSON work, store reads or waiting on the network on a publisher's path.
func (u *consoleUpdates) mark(groups change) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.seq++
	if u.last == nil {
		u.last = make(map[change]uint64)
	}
	for bit := change(1); bit <= accessChanged; bit <<= 1 {
		if bit&groups != 0 {
			u.last[bit] = u.seq
		}
	}
	if u.readers > 0 && u.timer == nil {
		u.timer = time.AfterFunc(consoleBatch, func() {
			u.mu.Lock()
			close(u.wake)
			u.wake = make(chan struct{})
			u.timer = nil
			u.mu.Unlock()
		})
	}
}

func (u *consoleUpdates) subscribe() func() {
	u.mu.Lock()
	if u.wake == nil {
		u.wake = make(chan struct{})
	}
	u.readers++
	u.mu.Unlock()
	return func() {
		u.mu.Lock()
		u.readers--
		u.mu.Unlock()
	}
}

// Read the cursor and the notification channel under the same lock so an
// update between computing a patch and waiting for the next cannot get lost.
func (u *consoleUpdates) since(cursor uint64) (uint64, change, <-chan struct{}) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var mask change
	for bit, seq := range u.last {
		if seq > cursor {
			mask |= bit
		}
	}
	return u.seq, mask, u.wake
}

type consoleCache struct {
	mu       sync.Mutex
	revision uint64
	mask     change
	data     []byte
	probeMu  sync.Mutex
	probedAt time.Time
	external []byte
}

// No caller-specific fields here. The initial /state response carries local
// login capabilities, the console's origin and password source separately.
func (g *Gateway) consolePatch(seq uint64, mask change) ([]byte, error) {
	c := &g.console
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data != nil && c.revision == seq && c.mask == mask {
		return c.data, nil
	}
	state := g.stateParts(mask)
	state["revision"] = seq
	data, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	c.revision, c.mask, c.data = seq, mask, data
	return data, nil
}

// These values can change without a gateway action (network interfaces,
// registry, browser exit). Probe only while the console is in use.
func (g *Gateway) checkConsoleEnvironment() {
	c := &g.console
	c.probeMu.Lock()
	defer c.probeMu.Unlock()
	if time.Since(c.probedAt) < time.Second {
		return
	}
	c.probedAt = time.Now()
	probe, err := json.Marshal(g.stateParts(environmentChanged | runtimeChanged))
	if err == nil && !bytes.Equal(probe, c.external) {
		if c.external != nil {
			g.store.updates.mark(environmentChanged | runtimeChanged)
		}
		c.external = probe
	}
}

func (g *Gateway) consoleBoundary() time.Time {
	now := time.Now()
	next := midnight(now)
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, a := range g.config.Accounts {
		for _, ts := range a.Cooldowns {
			if t := time.UnixMilli(ts); t.After(now) && t.Before(next) {
				next = t
			}
		}
		for _, cookie := range a.Cookies {
			switch cookie.Name {
			case "SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID":
				if t := time.Unix(cookie.Expires, 0); t.After(now) && t.Before(next) {
					next = t
				}
			}
		}
	}
	return next
}

func (g *Gateway) streamAllowed(r *http.Request) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ctx.Err() != nil {
		return false
	}
	if nativePanel(r) || recoveryConsole(r) {
		return g.httpServer == nil || !g.httpServer.closed
	}
	if fromTunnel(r) {
		return g.current != nil && g.config.Options.TunnelEnabled && g.config.Options.TunnelConsole && (g.httpServer == nil || g.httpServer.webEnabled(g.config.Options))
	}
	return g.httpServer == nil || (!g.httpServer.closed && g.httpServer.allowsConsole(r, g.config.Options))
}

// The same cursor is used for automatic reconnect, fallback polling and
// explicit refreshes following a user action.
func (g *Gateway) consoleCursor(req M) (uint64, bool) {
	n, ok := integer(req["revision"])
	if !ok || n < 0 || str(req["launch"]) != g.launch {
		return 0, false
	}
	cursor := uint64(n)
	updates := &g.store.updates
	seq, _, _ := updates.since(cursor)
	if cursor > seq {
		return 0, false
	}
	g.checkConsoleEnvironment()
	// No listeners (and therefore no timers) remain while all tabs are
	// hidden. Catch up if a quota day, login or cooldown expired meanwhile.
	if ts := number(req["recheckAt"]); ts > 0 && ts <= time.Now().UnixMilli() {
		updates.mark(accountsChanged | callsChanged)
	}
	return cursor, true
}

func (g *Gateway) consoleStream(w http.ResponseWriter, r *http.Request, password *AdminPassword, auth string, req M) {
	updates := &g.store.updates
	unsubscribe := updates.subscribe()
	defer unsubscribe()
	cursor, ok := g.consoleCursor(req)
	if !ok {
		respond(w, http.StatusConflict, M{"error": "控制台已重新启动"})
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(prefix string, data []byte) bool {
		if r.Context().Err() != nil || (!nativePanel(r) && !equal(auth, password.Current())) || !g.streamAllowed(r) {
			return false
		}
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		defer rc.SetWriteDeadline(time.Time{})
		if _, err := w.Write([]byte(prefix)); err != nil {
			return false
		}
		if len(data) > 0 {
			if _, err := w.Write(data); err != nil {
				return false
			}
		}
		if _, err := w.Write([]byte("\n\n")); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	// Arm the first wake-up before flushing ready. Events produced as soon
	// as the browser observes ready belong to the first coalesced batch.
	seq, mask, wake := updates.since(cursor)
	if !send("event: ready\ndata: {}", nil) {
		return
	}
	heartbeat := time.NewTicker(consoleHeartbeat)
	defer heartbeat.Stop()
	boundary := time.NewTimer(time.Until(g.consoleBoundary()))
	defer boundary.Stop()
	for {
		if mask != 0 {
			if (!nativePanel(r) && !equal(auth, password.Current())) || !g.streamAllowed(r) {
				return
			}
			if mask&accountsChanged != 0 {
				boundary.Reset(time.Until(g.consoleBoundary()))
			}
			if groups := mask & allChanges; groups != 0 {
				data, err := g.consolePatch(seq, groups)
				if err != nil || !send("event: patch\ndata: ", data) {
					return
				}
			}
			cursor = seq
		}
		select {
		case <-r.Context().Done():
			return
		case <-g.ctx.Done():
			return
		case <-wake:
		case <-boundary.C:
			updates.mark(accountsChanged | callsChanged)
		case <-heartbeat.C:
			g.checkConsoleEnvironment()
			if !send(": keepalive", nil) {
				return
			}
		}
		seq, mask, wake = updates.since(cursor)
	}
}
