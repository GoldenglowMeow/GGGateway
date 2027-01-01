package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/GoldenglowMeow/GGGateway/Go/web"
)

// All resources and bridge messages are local. This reserved hostname is
// never bound or resolved. Only the single bundled document can send commands.
const panelHost = "panel.gggateway.invalid"
const panelURL = "https://" + panelHost + "/"
const mappedPanelURL = panelURL + "index.html"
const panelBlock = 48 << 10

func panelDocument(raw string) bool {
	return raw == panelURL || raw == strings.TrimSuffix(panelURL, "/") || raw == mappedPanelURL
}
func panelAsset(raw string) bool {
	if !strings.HasPrefix(raw, panelURL) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || strings.Contains(u.Path, "..") {
		return false
	}
	path := u.Path
	return path == "/" || path == "/icon.png" ||
		strings.Count(path, "/") == 1 && (strings.HasSuffix(path, ".css") || strings.HasSuffix(path, ".js")) ||
		strings.HasPrefix(path, "/fonts/") && strings.HasSuffix(path, ".woff2")
}

type panelResource struct {
	header http.Header
	status int
	bytes.Buffer
}

func (r *panelResource) Header() http.Header    { return r.header }
func (r *panelResource) WriteHeader(status int) { r.status = status }
func panelFile(assets http.Handler, raw string) *panelResource {
	r := &panelResource{header: make(http.Header), status: 404}
	if !panelAsset(raw) {
		return r
	}
	req, err := http.NewRequest("GET", raw, nil)
	if err != nil {
		return r
	}
	r.status = 200
	assets.ServeHTTP(r, req)
	r.header.Del("Content-Length")
	r.header.Del("Last-Modified")
	r.header.Set("Cache-Control", "no-store")
	r.header.Set("Content-Security-Policy", web.PanelPolicy+"; frame-ancestors 'none'")
	r.header.Set("X-Content-Type-Options", "nosniff")
	return r
}

type panelRequest struct {
	ID     string          `json:"id"`
	Op     string          `json:"op"`
	Action string          `json:"action"`
	Body   json.RawMessage `json:"body"`
	Dark   bool            `json:"dark"`
	Dirty  bool            `json:"dirty"`
	Color  string          `json:"color"`
	Mode   string          `json:"mode"`
	File   string          `json:"file"`
	Line   int             `json:"line"`
	Fault  string          `json:"fault"`
}
type panelResponse struct {
	ID     string `json:"id"`
	Status int    `json:"status,omitempty"`
	Type   string `json:"type,omitempty"`
	Data   []byte `json:"data,omitempty"`
	Done   bool   `json:"done,omitempty"`
	Failed bool   `json:"failed,omitempty"`
}
type panelBridge struct {
	ctx   context.Context
	close context.CancelFunc
	admin http.Handler
	send  func(context.Context, panelResponse) error
	mu    sync.Mutex
	calls map[string]*panelCall
}

func newBridge(ctx context.Context, admin http.Handler, send func(context.Context, panelResponse) error) *panelBridge {
	life, close := context.WithCancel(ctx)
	return &panelBridge{ctx: life, close: close, admin: admin, send: send, calls: make(map[string]*panelCall)}
}

var panelAction = regexp.MustCompile("^[A-Za-z][A-Za-z0-9-]{0,40}$")

func (b *panelBridge) receive(m panelRequest) {
	if m.ID == "" || len(m.ID) > 64 || b.ctx.Err() != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	call := b.calls[m.ID]
	switch m.Op {
	case "cancel":
		if call != nil {
			call.cancel()
		}
	case "ack":
		if call != nil {
			select {
			case <-call.pending:
			default:
			}
		}
	case "call":
		if call != nil || !panelAction.MatchString(m.Action) {
			return
		}
		ctx, cancel := context.WithCancel(b.ctx)
		c := &panelCall{ctx: ctx, cancel: cancel, id: m.ID, bridge: b, header: make(http.Header), pending: make(chan struct{}, 4)}
		b.calls[m.ID] = c
		go c.run(m)
	}
}

// Stream the existing admin API including SSE and multi-MiB exports. A slow
// renderer can own at most four unacknowledged blocks per request.
type panelCall struct {
	ctx     context.Context
	cancel  context.CancelFunc
	id      string
	bridge  *panelBridge
	header  http.Header
	status  int
	writer  *bufio.Writer
	pending chan struct{}
}

func (c *panelCall) send(res panelResponse) error {
	res.ID = c.id
	return c.bridge.send(c.ctx, res)
}
func (c *panelCall) run(m panelRequest) {
	defer func() {
		failed := recover() != nil
		if c.ctx.Err() == nil {
			if !failed {
				failed = c.FlushError() != nil
			}
			_ = c.send(panelResponse{Done: true, Failed: failed})
		}
		c.cancel()
		c.bridge.mu.Lock()
		delete(c.bridge.calls, c.id)
		c.bridge.mu.Unlock()
	}()
	c.writer = bufio.NewWriterSize(panelSink{c}, panelBlock)
	req, err := http.NewRequestWithContext(c.ctx, "POST", panelURL+"admin/"+m.Action, bytes.NewReader(m.Body))
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	req.Header.Set("Content-Type", "application/json")
	c.bridge.admin.ServeHTTP(c, req)
}
func (c *panelCall) Header() http.Header { return c.header }
func (c *panelCall) WriteHeader(code int) {
	if c.status != 0 {
		return
	}
	c.status = code
	if c.send(panelResponse{Status: code, Type: c.header.Get("Content-Type")}) != nil {
		c.cancel()
	}
}
func (c *panelCall) Write(p []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.writer.Write(p)
}
func (c *panelCall) FlushError() error {
	c.WriteHeader(http.StatusOK)
	if err := c.ctx.Err(); err != nil {
		return err
	}
	return c.writer.Flush()
}

type panelSink struct{ c *panelCall }

func (s panelSink) Write(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		select {
		case <-s.c.ctx.Done():
			return n, s.c.ctx.Err()
		case s.c.pending <- struct{}{}:
		}
		end := min(len(p), n+panelBlock)
		if err := s.c.send(panelResponse{Data: p[n:end]}); err != nil {
			return n, err
		}
		n = end
	}
	return n, nil
}

var errPanelClosed = errors.New("管理面板已关闭")
