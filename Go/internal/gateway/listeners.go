package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The console outlives each API run. A single http.Server can serve several
// listeners, so a save can retire one port without dropping its own response.
type HTTPServer struct {
	gateway    *Gateway
	console    http.Handler
	adminHost  string
	fixedPort  int
	server     *http.Server
	desired    map[binding]bool         // last successfully applied plan, including degraded mode
	sockets    map[binding]net.Listener // guarded by gateway.mu
	failed     chan error
	closed     bool
	panel      bool
	webFailure string // guarded by gateway.mu
}

type binding struct {
	host string
	port int
}

func (o Options) ConsolePort() int {
	if o.DualPort {
		return o.AdminPort
	}
	return o.Port
}

func (s *HTTPServer) consolePort(o Options) int {
	if s.fixedPort != 0 {
		return s.fixedPort
	}
	return o.ConsolePort()
}

// ListenHTTP starts the management UI even if the API is stopped. An explicit
// --admin address pins the console independently of the saved port settings.
func (g *Gateway) ListenHTTP(host string, fixedPort int, console http.Handler) (*HTTPServer, error) {
	return g.listenHTTP(host, fixedPort, console, false)
}

// ListenDesktopHTTP keeps the in-process panel available even when no TCP
// listener can be opened. --admin explicitly opts into a pinned web listener.
func (g *Gateway) ListenDesktopHTTP(host string, fixedPort int, console http.Handler) (*HTTPServer, error) {
	return g.listenHTTP(host, fixedPort, console, true)
}

func (g *Gateway) listenHTTP(host string, fixedPort int, console http.Handler, panel bool) (*HTTPServer, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.httpServer != nil || g.ctx.Err() != nil {
		return nil, errors.New("控制台已启动或已关闭")
	}
	s := &HTTPServer{gateway: g, panel: panel, console: console, adminHost: host, fixedPort: fixedPort, failed: make(chan error, 1), sockets: make(map[binding]net.Listener)}
	s.server = &http.Server{Handler: s, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 65536}
	if err := s.bindLocked(g.config.Options, g.current != nil); err != nil {
		return nil, err
	}
	g.httpServer = s
	return s, nil
}

func (s *HTTPServer) Errors() <-chan error { return s.failed }

func (s *HTTPServer) Shutdown(ctx context.Context) error {
	s.gateway.mu.Lock()
	s.closed = true
	s.gateway.store.updates.mark(accessChanged)
	s.gateway.mu.Unlock()
	return s.server.Shutdown(ctx)
}

func (s *HTTPServer) serveLocked(b binding, ln net.Listener) {
	s.sockets[b] = ln
	s.gateway.wg.Add(1)
	go func() {
		defer s.gateway.wg.Done()
		s.serve(b, ln)
	}()
}

// Only the installed listener owns its binding. A failed, displaced
// listener must never remove its replacement or publish a stale failure.
func (s *HTTPServer) retryListener(b binding, ln net.Listener, err error) bool {
	if err == nil || errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return false
	}
	g := s.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	required, wanted := s.desired[b]
	if s.closed || g.ctx.Err() != nil || s.sockets[b] != ln || !wanted {
		return false
	}
	delete(s.sockets, b)
	if required {
		select {
		case s.failed <- fmt.Errorf("端口 %d 的主监听器意外停止：%w", b.port, err):
		default:
		}
		return false
	}
	return true
}

// Each listener has its own lifecycle. A retired socket, or an optional IPv6
// failure, must not take down the tray, the management panel or the IPv4 API.
func (s *HTTPServer) serve(b binding, ln net.Listener) {
	g := s.gateway
	retries := 0
	for {
		started := time.Now()
		err := s.server.Serve(ln)
		if !s.retryListener(b, ln, err) {
			return
		}
		if time.Since(started) > time.Minute {
			retries = 0
		}
		g.logFrom("HTTP", "WARN", fmt.Sprintf("IPv6 回环端口 %d 监听中断，IPv4 服务仍可用", b.port))
		for retries < 3 {
			delay := time.Second << retries
			retries++
			select {
			case <-g.ctx.Done():
				return
			case <-time.After(delay):
			}
			g.mu.Lock()
			required, wanted := s.desired[b]
			if s.closed || g.ctx.Err() != nil || required || !wanted || s.sockets[b] != nil {
				g.mu.Unlock()
				return
			}
			ln, err = b.listen()
			if err == nil {
				s.sockets[b] = ln
			}
			g.mu.Unlock()
			if err == nil {
				break
			}
		}
		if err != nil {
			g.logFrom("HTTP", "WARN", fmt.Sprintf("IPv6 回环端口 %d 未能恢复，可在设置中重新开启 localhost 访问", b.port))
			return
		}
		g.logFrom("HTTP", "INFO", fmt.Sprintf("IPv6 回环端口 %d 已恢复", b.port))
	}
}

func (b binding) listen() (net.Listener, error) {
	network := "tcp4"
	if strings.Contains(b.host, ":") {
		network = "tcp6"
	}
	return net.Listen(network, net.JoinHostPort(b.host, strconv.Itoa(b.port)))
}

func (s *HTTPServer) webEnabled(o Options) bool {
	return !s.panel || s.fixedPort != 0 || o.WebEnabled
}

func (s *HTTPServer) webLAN(o Options) bool {
	if s.panel {
		// A pinned loopback address must stay private even if the API
		// widens the shared socket to listen on the LAN.
		return s.fixedPort == 0 && o.WebLAN
	}
	return s.consolePort(o) == o.Port && o.LAN
}

func (s *HTTPServer) plan(o Options, active, web bool) map[binding]bool {
	// true marks required listeners. IPv6 loopback is optional on IPv4-only hosts.
	plan := make(map[binding]bool)
	adminPort := s.consolePort(o)
	shared := web && adminPort == o.Port
	host := s.adminHost
	if (s.webLAN(o) || shared && o.LAN && (active || !s.panel)) && host == "127.0.0.1" {
		host = "0.0.0.0"
	}
	if web {
		plan[binding{host, adminPort}] = true
	}
	if active || shared {
		if !shared || strings.Contains(host, ":") {
			apiHost := "127.0.0.1"
			if o.LAN || s.gateway.Docker {
				apiHost = "0.0.0.0"
			}
			plan[binding{apiHost, o.Port}] = true
		}
		if o.IPv6 && !(shared && strings.Contains(host, ":")) {
			plan[binding{"::1", o.Port}] = false
		}
	}
	return plan
}

func (s *HTTPServer) bindLocked(o Options, active bool) error {
	return s.bindWebLocked(o, active, true)
}

// A running API must survive a failed attempt to enable Web management.
// Only tolerate failures at launch, or when retrying an existing failed bind.
func (s *HTTPServer) applySettingsLocked(old, o Options, active bool) error {
	retry := s.webFailure != "" && old.WebEnabled == o.WebEnabled && old.WebLAN == o.WebLAN && s.consolePort(old) == s.consolePort(o)
	return s.bindWebLocked(o, active, retry)
}

func (s *HTTPServer) bindWebLocked(o Options, active, allowDegraded bool) error {
	enabled := s.webEnabled(o)
	err := s.reconcileLocked(s.plan(o, active, enabled))
	failure := ""
	if err != nil && enabled && s.panel && allowDegraded {
		failure = err.Error()
		err = s.reconcileLocked(s.plan(o, active, false))
	}
	if err != nil {
		return err
	}
	if s.webFailure != failure {
		s.webFailure = failure
		s.gateway.store.updates.mark(runtimeChanged | accessChanged)
	}
	if d := s.gateway.desktop; d != nil {
		d.setAdminPort(s.consolePort(o))
		if s.panel {
			d.configureProbe(enabled && failure == "" && net.ParseIP(s.adminHost).IsLoopback())
		}
	}
	return nil
}

// Open new ports before releasing old ones. An IPv4 wildcard and loopback on
// the same port overlap, so only that particular swap needs a close-and-retry.
func (s *HTTPServer) reconcileLocked(plan map[binding]bool) error {
	if s.closed || s.gateway.ctx.Err() != nil {
		return http.ErrServerClosed
	}
	added := make(map[binding]net.Listener)
	var displaced []binding
	rollback := func(cause error) error {
		for _, ln := range added {
			_ = ln.Close()
		}
		for _, b := range displaced {
			ln, err := b.listen()
			if err != nil {
				select {
				case s.failed <- fmt.Errorf("无法恢复端口 %d：%w", b.port, err):
				default:
				}
				continue
			}
			s.serveLocked(b, ln)
		}
		return cause
	}
	for b, required := range plan {
		if s.sockets[b] != nil {
			continue
		}
		ln, err := b.listen()
		if err != nil && required {
			for old, existing := range s.sockets {
				if _, keep := plan[old]; !keep && old.port == b.port && !strings.Contains(old.host, ":") && !strings.Contains(b.host, ":") && (old.host == "0.0.0.0" || b.host == "0.0.0.0") {
					_ = existing.Close()
					delete(s.sockets, old)
					displaced = append(displaced, old)
					ln, err = b.listen()
					break
				}
			}
		}
		if err != nil {
			if !required {
				continue
			}
			return rollback(fmt.Errorf("无法监听端口 %d，请检查地址或端口是否被占用", b.port))
		}
		added[b] = ln
	}
	for b, ln := range s.sockets {
		if _, keep := plan[b]; !keep {
			_ = ln.Close()
			delete(s.sockets, b)
		}
	}
	s.desired = plan
	for b, ln := range added {
		s.serveLocked(b, ln)
	}
	return nil
}

// Reserve management paths before applying the optional API suffix aliases.
// In particular, never put /admin/* under API CORS or traffic capture.
func consoleRoute(path string) bool {
	return path == "/admin" || strings.HasPrefix(path, "/admin/") || path == "/_desktop" || strings.HasPrefix(path, "/_desktop/")
}

const healthPath = "/health"

func apiRoute(path string) bool {
	if path == healthPath {
		return true
	}
	p := canonicalRoute(path, true)
	return p == "/v1" || p == "/v1beta" || strings.HasPrefix(p, "/v1/") || strings.HasPrefix(p, "/v1beta/")
}

func (s *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	local, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if local == nil {
		http.NotFound(w, r)
		return
	}
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	peerIP := net.ParseIP(peer)
	loopback := local.IP.IsLoopback() && peerIP.IsLoopback()
	g := s.gateway
	g.mu.Lock()
	o, run := g.config.Options, g.current
	adminPort := s.consolePort(o)
	consoleAllowed := s.allowsConsole(r, o)
	shared := s.webEnabled(o) && s.webFailure == "" && o.Port == adminPort
	g.mu.Unlock()
	remoteAdmin := !net.ParseIP(s.adminHost).IsLoopback()
	apiAllowed := local.Port == o.Port && (loopback || o.LAN || g.Docker || shared && remoteAdmin && !s.panel)
	if local.Port == o.Port && local.IP.To4() == nil && !o.IPv6 && s.adminHost != "::1" {
		apiAllowed = false
	}
	management := consoleRoute(r.URL.Path)
	apiPath := !management && apiRoute(r.URL.Path)
	if apiAllowed && !management && (!shared || apiPath) {
		g.api(run, w, r)
		return
	}
	if consoleAllowed && !apiPath {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(90 * time.Second))
		s.console.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Connection", "close")
	http.NotFound(w, r)
}

// Apply the same access rules to keep-alive requests and open event streams
// after changing ports or turning off LAN access.
func (s *HTTPServer) allowsConsole(r *http.Request, o Options) bool {
	local, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	adminPort := s.consolePort(o)
	shared := adminPort == o.Port
	if !s.webEnabled(o) || s.webFailure != "" || local == nil || local.Port != adminPort || shared && local.IP.To4() == nil && !o.IPv6 && s.adminHost != "::1" {
		return false
	}
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(peer)
	return local.IP.IsLoopback() && ip.IsLoopback() || s.webLAN(o) && (ip.IsPrivate() || ip.IsLinkLocalUnicast()) || !net.ParseIP(s.adminHost).IsLoopback()
}

func (g *Gateway) retryWeb() error {
	g.lifecycle.Lock()
	defer g.lifecycle.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.httpServer
	if s == nil || !s.panel || !s.webEnabled(g.config.Options) {
		return errors.New("Web 管理未开启")
	}
	return s.bindWebLocked(g.config.Options, g.current != nil, false)
}
