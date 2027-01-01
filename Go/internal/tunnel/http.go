package tunnel

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

const (
	upgradeHeader   = "Cf-Cloudflared-Proxy-Connection-Upgrade"
	requestHeaders  = "Cf-Cloudflared-Request-Headers"
	responseHeaders = "Cf-Cloudflared-Response-Headers"
	metaHeader      = "Cf-Cloudflared-Response-Meta"
	originMeta      = `{"src":"origin"}`
	maxBody         = 32 << 20
	maxTotalBody    = 256 << 20
)

func (s *edgeSession) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	group := &s.serving
	if r.Header.Get(upgradeHeader) == "" {
		group = &s.client.requests
	}
	group.Add(1)
	s.mu.Unlock()
	defer group.Done()
	c := s.client
	if c.ctx.Err() != nil {
		http.Error(w, "tunnel stopped", 503)
		return
	}
	switch r.Header.Get(upgradeHeader) {
	case "control-stream":
		s.control(w, r)
		return
	case "update-configuration":
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(15 * time.Second))
		raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if e != nil {
			http.Error(w, "invalid configuration", 400)
			return
		}
		before := c.Status()
		reply := c.apply(raw)
		c.reportRoutes(before.Version, reply)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(metaHeader, originMeta)
		_ = json.NewEncoder(w).Encode(reply)
		return
	case "":
	default:
		http.Error(w, "unsupported stream type", 400)
		return
	}
	c.proxy(w, r, s.registered.Load())
}

func (c *Client) reportRoutes(before int64, reply configReply) {
	if reply.Error != "" {
		c.log("WARN", "路由配置未应用 · "+reply.Error)
	} else if reply.Version > before {
		c.log("INFO", fmt.Sprintf("已应用公网路由 v%d", reply.Version))
	}
}

func internalHeader(name string) bool {
	name = strings.ToLower(name)
	if strings.HasPrefix(name, "cf-cloudflared-") || strings.HasPrefix(name, "cf-int-") || strings.HasPrefix(name, "cf-proxy-") {
		return true
	}
	switch name {
	case "connection", "upgrade", "transfer-encoding", "proxy-connection", "te", "expect", "trailer", "keep-alive", "x-gg-tunnel-origin":
		return true
	}
	return false
}

// Only the unwrapped edge headers may select a control stream. Never pass
// those headers to API authentication or request captures.
func decodeHeaders(r *http.Request) int {
	h := make(http.Header)
	size := 0
	add := func(name, value string) int {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return 400
		}
		if internalHeader(name) {
			return 0
		}
		if strings.EqualFold(name, "host") {
			if r.Host == "" {
				r.Host = value
			}
			return 0
		}
		if strings.EqualFold(name, "content-length") {
			n, e := strconv.ParseInt(value, 10, 64)
			if e != nil || n < 0 || r.ContentLength >= 0 && n != r.ContentLength {
				return 400
			}
			r.ContentLength = n
			return 0
		}
		size += len(name) + len(value) + 4
		if size > 65536 {
			return 431
		}
		h.Add(name, value)
		return 0
	}
	for name, values := range r.Header {
		if strings.EqualFold(name, requestHeaders) {
			continue
		}
		for _, v := range values {
			if status := add(name, v); status != 0 {
				return status
			}
		}
	}
	for _, line := range r.Header.Values(requestHeaders) {
		for pair := range strings.SplitSeq(line, ";") {
			if pair == "" {
				continue
			}
			key, value, ok := strings.Cut(pair, ":")
			if !ok {
				return 400
			}
			k, e1 := base64.RawStdEncoding.DecodeString(strings.TrimRight(key, "="))
			v, e2 := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
			if e1 != nil || e2 != nil {
				return 400
			}
			if status := add(string(k), string(v)); status != 0 {
				return status
			}
		}
	}
	r.Header = h
	return 0
}

func encodeHeaders(h http.Header) string {
	var result strings.Builder
	for name, values := range h {
		if internalHeader(name) {
			continue
		}
		for _, v := range values {
			if result.Len() != 0 {
				result.WriteByte(';')
			}
			result.WriteString(base64.RawStdEncoding.EncodeToString([]byte(name)))
			result.WriteByte(':')
			result.WriteString(base64.RawStdEncoding.EncodeToString([]byte(v)))
		}
	}
	return result.String()
}

type response struct {
	raw     http.ResponseWriter
	headers http.Header
	sent    bool
}

func (w *response) Unwrap() http.ResponseWriter { return w.raw }
func (w *response) Header() http.Header         { return w.headers }
func (w *response) WriteHeader(status int) {
	if w.sent {
		return
	}
	w.sent = true
	// Bound responses that bypass the streaming writer (including model
	// lists). Waiting for the upstream's first byte has a separate timeout.
	_ = http.NewResponseController(w.raw).SetWriteDeadline(time.Now().Add(60 * time.Second))
	dest := w.raw.Header()
	dest.Set(metaHeader, originMeta)
	dest.Set(responseHeaders, encodeHeaders(w.headers))
	if n := w.headers.Get("Content-Length"); n != "" {
		dest.Set("Content-Length", n)
	}
	w.raw.WriteHeader(status)
}
func (w *response) Write(p []byte) (int, error) {
	if !w.sent {
		w.WriteHeader(200)
	}
	return w.raw.Write(p)
}
func (w *response) FlushError() error {
	if !w.sent {
		w.WriteHeader(200)
	}
	return http.NewResponseController(w.raw).Flush()
}
func (w *response) Flush() { _ = w.FlushError() }

var ErrBusy = errors.New("隧道请求体缓冲已满，请稍后重试")

// Bound all concurrent body reads across all connections. Do not copy the
// body here: the gateway reads from this stream only after authentication.
type limitedBody struct {
	io.ReadCloser
	client   *Client
	read     int64
	held     int64
	released bool
}

func (b *limitedBody) releaseBudget() {
	if !b.released && b.held > 0 {
		b.client.budget.Add(-b.held)
		b.held = 0
		b.released = true
	}
}

func (b *limitedBody) Close() error {
	b.releaseBudget()
	return b.ReadCloser.Close()
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		if b.read+int64(n) > maxBody {
			return 0, &http.MaxBytesError{Limit: maxBody}
		}
		b.read += int64(n)
		if !b.released {
			if b.client.budget.Add(int64(n)) > maxTotalBody {
				b.client.budget.Add(-int64(n))
				return 0, ErrBusy
			}
			b.held += int64(n)
		}
	}
	return n, err
}

func (c *Client) proxy(raw http.ResponseWriter, r *http.Request, registered bool) {
	w := &response{raw: raw, headers: make(http.Header)}
	c.forward(w, r, registered)
	if !w.sent && r.Context().Err() == nil {
		w.WriteHeader(200)
	}
}

func (c *Client) forward(w http.ResponseWriter, r *http.Request, registered bool) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(90 * time.Second))
	_ = rc.SetWriteDeadline(time.Now().Add(60 * time.Second))
	c.mu.Lock()
	ingress := c.routes
	c.mu.Unlock()
	if !registered || ingress == nil || c.ctx.Err() != nil {
		http.Error(w, "tunnel not ready", 503)
		return
	}
	if r.Header.Get("Cf-Cloudflared-Proxy-Src") != "" || r.Method == "CONNECT" {
		http.Error(w, "unsupported stream", 400)
		return
	}
	if status := decodeHeaders(r); status != 0 {
		http.Error(w, http.StatusText(status), status)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/") || strings.ContainsAny(r.URL.Path, "\x00\r\n\\") {
		http.NotFound(w, r)
		return
	}
	for part := range strings.SplitSeq(r.URL.Path, "/") {
		if part == "." || part == ".." {
			http.NotFound(w, r)
			return
		}
	}
	dest := ingress.match(r.Host, r.URL.Path)
	if dest.status != 0 {
		w.WriteHeader(dest.status)
		return
	}
	if dest.hello {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "Hello World")
		return
	}
	if r.ContentLength > maxBody {
		http.Error(w, "request body too large", 413)
		return
	}
	if r.Method != "POST" && r.ContentLength > 0 {
		http.Error(w, "unexpected request body", 400)
		return
	}
	b := &limitedBody{ReadCloser: r.Body, client: c}
	defer b.releaseBudget()
	r.Body = b
	// Writing a first byte may take minutes. Each actual write gets its own deadline.
	_ = rc.SetWriteDeadline(time.Time{})
	c.handler.ServeHTTP(w, r)
}
