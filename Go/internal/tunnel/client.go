package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudflare/cloudflared/tlsconfig"
	"github.com/google/uuid"
	"github.com/quic-go/quic-go"
	"golang.org/x/net/http2"
)

const edgeSNI = "h2.cftunnel.com"

type Protocol string

const (
	Auto  Protocol = "auto"
	QUIC  Protocol = "quic"
	HTTP2 Protocol = "http2"
)

func (p Protocol) Valid() bool { return p == Auto || p == QUIC || p == HTTP2 }

func (p Protocol) Label() string {
	switch p {
	case QUIC:
		return "QUIC"
	case HTTP2:
		return "HTTP/2"
	default:
		return "自动"
	}
}

type Status struct {
	Phase     string     `json:"phase"`
	Target    int        `json:"target"`
	Active    int        `json:"active"`
	Locations []string   `json:"locations,omitempty"`
	Protocols []Protocol `json:"protocols,omitempty"`
	Hosts     []string   `json:"hosts,omitempty"`
	Error     string     `json:"error,omitempty"`
	Version   int64      `json:"version"`
}

type slot struct {
	location, message string
	protocol          Protocol
	failed            bool
}
type Client struct {
	id                uuid.UUID
	ctx               context.Context
	cancel            context.CancelFunc
	port              int
	token             Token
	handler           http.Handler
	log               func(level, message string)
	dial              func(context.Context, int, int) (net.Conn, string)
	dialQUIC          func(context.Context, int, int) (*quic.Conn, string)
	mode              Protocol
	registerTimeout   time.Duration
	budget            atomic.Int64
	requests          sync.WaitGroup
	mu                sync.Mutex
	slots             []slot
	version, rejected int64
	configError       string
	routes            *routes
}

func New(parent context.Context, raw string, port, n int, mode Protocol, handler http.Handler, report func(string, string)) (*Client, error) {
	_, token, e := ParseToken(raw)
	if e != nil {
		return nil, e
	}
	if n < 1 || n > 4 || port < 1 || port > 65535 {
		return nil, errors.New("隧道连接数或端口无效")
	}
	if !mode.Valid() {
		return nil, errors.New("隧道协议无效")
	}
	ctx, cancel := context.WithCancel(parent)
	c := &Client{id: uuid.New(), ctx: ctx, cancel: cancel, port: port, token: token, handler: handler, log: report, slots: make([]slot, n), version: -1, rejected: -1, registerTimeout: 15 * time.Second}
	c.dial = dialEdge
	c.dialQUIC = dialQUICEdge
	c.mode = mode
	return c, nil
}

func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := Status{Phase: "connecting", Target: len(c.slots), Version: c.version}
	if c.ctx.Err() != nil {
		st.Phase = "idle"
		return st
	}
	failed := 0
	for _, s := range c.slots {
		if s.location != "" {
			st.Active++
			st.Locations = append(st.Locations, s.location)
			st.Protocols = append(st.Protocols, s.protocol)
		}
		if s.failed {
			failed++
		}
		if s.message != "" {
			st.Error = s.message
		}
	}
	switch {
	case st.Active > 0:
		st.Phase = "connected"
	case failed == len(c.slots):
		st.Phase = "failed"
	case st.Error != "":
		st.Phase = "reconnecting"
	}
	if c.configError != "" {
		st.Error = c.configError
	}
	if st.Active > 0 && c.routes != nil {
		st.Hosts = slices.Clone(c.routes.hosts)
	}
	return st
}
func (c *Client) connected(index int, location string, protocol Protocol) {
	c.mu.Lock()
	c.slots[index] = slot{location: location, protocol: protocol}
	c.mu.Unlock()
	c.log("INFO", fmt.Sprintf("连接 %d 已注册 · %s · %s", index+1, protocol.Label(), location))
}
func (c *Client) Stop() { c.cancel() }
func (c *Client) Run() {
	var wg sync.WaitGroup
	for i := range c.slots {
		wg.Go(func() { c.worker(i) })
	}
	wg.Wait()
	// All slots have stopped admitting requests. A detached generation may
	// outlive its edge connection, but must not outlive the connector.
	c.requests.Wait()
}
func (c *Client) worker(index int) {
	protocol := c.mode
	if protocol == Auto {
		protocol = QUIC
	}
	// Rotate edge regions once per round. Incrementing on the immediate
	// fallback would otherwise pin QUIC and HTTP/2 to opposite regions.
	for attempt := 0; c.ctx.Err() == nil; {
		s := &edgeSession{client: c, index: index, attempts: attempt, protocol: protocol}
		var message string
		if protocol == QUIC {
			s.quicConn, message = c.dialQUIC(c.ctx, index, attempt)
		} else {
			s.conn, message = c.dial(c.ctx, index, attempt)
		}
		var retry time.Duration
		var permanent bool
		if s.conn != nil || s.quicConn != nil {
			s.serve()
			switch {
			case s.failure != nil:
				message = s.failure.reason
				permanent = s.failure.permanent
				retry = s.failure.after
			case s.registered.Load():
				message = "边缘连接已断开"
				attempt = 0
			case s.timeout.Load():
				message = "已连接，但等待隧道注册超时"
			default:
				message = "隧道注册中断，请检查网络和 Tunnel Token"
			}
		}
		if c.ctx.Err() != nil {
			return
		}
		// Only failures while establishing QUIC warrant an immediate TCP
		// fallback. A registered slot starts its next round with QUIC, and
		// an explicit rejection is authoritative across both transports.
		fallback := c.mode == Auto && protocol == QUIC && !s.registered.Load() && s.failure == nil
		message = protocol.Label() + " · " + message
		if fallback {
			message += "，正在切换到 HTTP/2"
		}
		c.mu.Lock()
		last := c.slots[index]
		c.slots[index] = slot{message: message, failed: permanent}
		if last.location != "" && !slices.ContainsFunc(c.slots, func(v slot) bool { return v.location != "" }) {
			c.routes, c.version, c.rejected, c.configError = nil, -1, -1, ""
		}
		c.mu.Unlock()
		if last.message != message || attempt%8 == 0 {
			c.log("WARN", fmt.Sprintf("连接 %d · %s", index+1, message))
		}
		if permanent {
			return
		}
		if fallback {
			protocol = HTTP2
			continue
		}
		if c.mode == Auto {
			protocol = QUIC
		}
		delay := max(time.Second<<min(attempt, 5), min(retry, 5*time.Minute))
		attempt++
		select {
		case <-c.ctx.Done():
			return
		case <-time.After(delay + rand.N(time.Second)):
		}
	}
}

func edgeHosts(ctx context.Context) []string {
	q, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, records, _ := net.DefaultResolver.LookupSRV(q, "v2-origintunneld", "tcp", "argotunnel.com")
	var hosts []string
	for _, record := range records {
		host := strings.TrimSuffix(strings.ToLower(record.Target), ".")
		if strings.HasSuffix(host, ".argotunnel.com") && record.Port == 7844 && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	if len(hosts) == 0 {
		return []string{"region1.v2.argotunnel.com", "region2.v2.argotunnel.com"}
	}
	slices.Sort(hosts)
	return hosts
}
func dialEdge(ctx context.Context, index, attempt int) (net.Conn, string) {
	host, offset := edgeTarget(edgeHosts(ctx), index, attempt)
	return dialHost(ctx, host, offset, nil)
}

// Increment the address once per visit to the same region. Using the full
// attempt number for both rotations skips IPs for even-sized address sets.
func edgeTarget(hosts []string, index, attempt int) (string, int) {
	n := len(hosts) // edgeHosts always supplies a non-empty fallback
	return hosts[(index+attempt)%n], index/n + attempt/n
}

// Check the edge protocol without registering or sending any credentials.
// A successful TCP handshake alone is inconclusive with a local TUN proxy.
func Probe(ctx context.Context) map[string]string {
	result := map[string]string{}
	hosts := edgeHosts(ctx)
	var udp map[string]string
	var wg sync.WaitGroup
	wg.Go(func() {
		udp = map[string]string{"QUIC 服务器名": quicSNI}
		q, why := dialQUICHost(ctx, hosts[0], 0, udp)
		if q != nil {
			udp["UDP 7844"] = "QUIC 握手成功"
			udp["QUIC"] = tls.VersionName(q.ConnectionState().TLS.Version) + " · 证书有效 · " + q.ConnectionState().TLS.NegotiatedProtocol
			_ = q.CloseWithError(0, "")
		} else {
			udp["UDP 7844"] = why
		}
	})
	conn, message := dialHost(ctx, hosts[0], 0, result)
	if conn != nil {
		if checkControl(ctx, conn) {
			result["HTTP/2"] = "已收到 Cloudflare 控制流"
		} else {
			message = "TLS 已连接，但未收到 Cloudflare 的 HTTP/2 控制流"
		}
	}
	if message != "" {
		result["HTTP/2 检测"] = message
		if result["TCP 7844"] != "" {
			result["代理嗅探排查"] = sniffingHint
		}
	}
	wg.Wait()
	for k, v := range udp {
		result[k] = v
	}
	switch {
	case result["QUIC"] != "" && result["HTTP/2"] != "":
		result["连接建议"] = "两种协议均可用，建议使用自动模式。"
	case result["QUIC"] != "":
		result["连接建议"] = "QUIC 握手正常，HTTP/2 检查失败，建议使用自动或 QUIC。"
	case result["HTTP/2"] != "":
		result["连接建议"] = "HTTP/2 可用。请检查代理是否支持 UDP 7844，或固定使用 HTTP/2。"
	default:
		result["连接建议"] = "两种协议均未连通，请检查网络、防火墙和代理的 7844 出站规则。"
	}
	return result
}

const sniffingHint = "若代理开启了域名嗅探，可能改写了连接目标。请让代理跳过 h2.cftunnel.com 的嗅探，或关闭目标地址覆盖后重试。"

func checkControl(ctx context.Context, conn net.Conn) bool {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	var seen atomic.Bool
	server := http2.Server{MaxConcurrentStreams: 1}
	server.ServeConn(conn, &http2.ServeConnOpts{Context: ctx,
		BaseConfig: &http.Server{MaxHeaderBytes: 65536, ErrorLog: log.New(io.Discard, "", 0)},
		Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			seen.Store(r.Header.Get(upgradeHeader) == "control-stream")
			_ = conn.Close()
		})})
	return seen.Load()
}

func edgeAddresses(ctx context.Context, host string, offset int, info map[string]string) []string {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil
	}
	if info != nil {
		info["边缘 DNS"] = fmt.Sprintf("%s · %d 个地址", host, len(addrs))
	}
	// Use different edge IPs for parallel slots. Fallback to the other address
	// family if the machine only has one working route.
	var v4, v6 []string
	for _, a := range addrs {
		if a.IP.To4() != nil {
			v4 = append(v4, a.String())
		} else {
			v6 = append(v6, a.String())
		}
	}
	slices.Sort(v4)
	slices.Sort(v6)
	var endpoints []string
	for _, group := range [][]string{v4, v6} {
		if len(group) != 0 {
			endpoints = append(endpoints, net.JoinHostPort(group[offset%len(group)], "7844"))
		}
	}
	return endpoints
}

func dialHost(ctx context.Context, host string, offset int, info map[string]string) (net.Conn, string) {
	ctx, cancel := context.WithTimeout(ctx, 13*time.Second)
	defer cancel()
	endpoints := edgeAddresses(ctx, host, offset, info)
	if len(endpoints) == 0 {
		return nil, "无法解析 Cloudflare 边缘节点，请检查 DNS"
	}
	var conn net.Conn
	for _, address := range endpoints {
		d := net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}
		var err error
		conn, err = d.DialContext(ctx, "tcp", address)
		if err == nil {
			break
		}
	}
	if conn == nil {
		return nil, "无法连接 Cloudflare 边缘节点，请检查 TCP 7844 出站连接"
	}
	if info != nil {
		info["TCP 7844"] = "已连接"
		info["TLS 服务器名"] = edgeSNI
		if a, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
			info["目标 IP"] = a.IP.String()
			if v := a.IP.To4(); v != nil && v[0] == 198 && (v[1] == 18 || v[1] == 19) {
				info["DNS 提示"] = "目标属于 198.18.0.0/15，可能由代理分配了虚拟 IP。"
			}
		}
	}
	cfg, err := tlsconfig.CreateTunnelConfig("", edgeSNI)
	if err != nil {
		conn.Close()
		return nil, "无法加载边缘节点证书"
	}
	cfg.MinVersion = tls.VersionTLS12
	// cloudflared's reverse HTTP/2 transport uses SNI without ALPN.
	edge := tls.Client(conn, cfg)
	if err = edge.HandshakeContext(ctx); err != nil {
		conn.Close()
		var verify *tls.CertificateVerificationError
		if errors.As(err, &verify) {
			return nil, "Cloudflare 边缘证书校验失败，请检查系统时间和代理设置"
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, "TCP 7844 已连接，边缘 TLS 握手超时，请检查网络或代理嗅探设置"
		}
		return nil, "TCP 7844 已连接，TLS 握手中断，请检查网络或代理是否通过嗅探改写了 h2.cftunnel.com"
	}
	if info != nil {
		info["边缘 TLS"] = tls.VersionName(edge.ConnectionState().Version) + " · 证书有效"
	}
	return edge, ""
}

type edgeSession struct {
	client                       *Client
	index, attempts              int
	conn                         net.Conn
	quicConn                     *quic.Conn
	protocol                     Protocol
	claimed, registered, timeout atomic.Bool
	failure                      *registrationFailure
	mu                           sync.Mutex
	closed                       bool
	serving                      sync.WaitGroup // control, configuration and unclassified streams
}

func (s *edgeSession) close() {
	if s.quicConn != nil {
		_ = s.quicConn.CloseWithError(0, "")
	} else {
		_ = s.conn.Close()
	}
}

func (s *edgeSession) serve() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer := time.AfterFunc(s.client.registerTimeout, func() {
		if !s.registered.Load() {
			s.timeout.Store(true)
			s.close()
		}
	})
	defer timer.Stop()
	stop := context.AfterFunc(s.client.ctx, func() {
		if s.registered.Load() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(1500 * time.Millisecond):
			}
		}
		s.close()
	})
	defer stop()
	if s.quicConn != nil {
		s.serveQUIC(ctx)
	} else {
		// The edge initiates the HTTP/2 preface and opens the control stream.
		h := http2.Server{MaxConcurrentStreams: 64, MaxUploadBufferPerStream: 256 << 10, MaxUploadBufferPerConnection: 2 << 20,
			ReadIdleTimeout: 30 * time.Second, PingTimeout: 15 * time.Second, WriteByteTimeout: 60 * time.Second}
		srv := &http.Server{MaxHeaderBytes: 128 << 10, ErrorLog: log.New(io.Discard, "", 0)}
		h.ServeConn(s.conn, &http2.ServeConnOpts{Context: ctx, Handler: s, BaseConfig: srv})
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	cancel()
	s.close()
	s.serving.Wait()
}
