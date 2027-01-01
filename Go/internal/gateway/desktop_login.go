package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DesktopSession comes only from the app's private sign-in window, never from
// the web console. An empty result means that the user closed the window.
type DesktopSession struct {
	URL     string
	Cookies []Cookie
}

type LoginOpener func(context.Context, func(level, message string)) (DesktopSession, error)

type desktopLogin struct {
	ctx               context.Context
	open              LoginOpener
	available         func() bool
	adminPort         int
	address, instance string

	window         sync.Mutex
	mu             sync.Mutex
	origin, ticket string
	probeServer    *http.Server
	expires        time.Time
}

// A forwarded console port can have a local peer AND a localhost Origin.
// Require independent access to this instance's random loopback port. Neither
// a state request nor a probe may open a window or carry the management key.
func (g *Gateway) EnableDesktopLogin(ctx context.Context, admin net.Addr, open LoginOpener) (func(), error) {
	addr, ok := admin.(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() || g.Docker || open == nil {
		return nil, errors.New("网页登录仅支持本机控制台")
	}
	ctx, cancel := context.WithCancel(ctx)
	d := &desktopLogin{ctx: ctx, open: open, adminPort: addr.Port, instance: secret(18)}
	if !d.configureProbe(true) {
		cancel()
		return nil, errors.New("无法监听本机登录验证端口")
	}
	g.desktop = d
	return func() { cancel(); d.configureProbe(false) }, nil
}

// The native panel proves locality through the private transport. A second,
// independent loopback check is needed only for a browser using the web UI.
func (g *Gateway) EnablePanelLogin(ctx context.Context, open LoginOpener, available func() bool) func() {
	d := &desktopLogin{ctx: ctx, open: open, instance: secret(18), available: available}
	g.desktop = d
	return func() { d.configureProbe(false) }
}

func (d *desktopLogin) probeAddress() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.address
}

func (d *desktopLogin) configureProbe(enabled bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if enabled == (d.probeServer != nil) {
		return true
	}
	if !enabled {
		server := d.probeServer
		d.probeServer, d.address, d.ticket = nil, "", ""
		_ = server.Close()
		return true
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return false
	}
	server := &http.Server{Handler: http.HandlerFunc(d.probe), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 4 * time.Second, WriteTimeout: 4 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	d.probeServer, d.address = server, listener.Addr().String()
	go func() { _ = server.Serve(listener) }()
	return true
}

func localBrowser(r *http.Request) bool {
	if fromTunnel(r) {
		return false
	}
	addr, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if addr == nil || !addr.IP.IsLoopback() || err != nil || !net.ParseIP(peer).IsLoopback() {
		return false
	}
	for name := range r.Header {
		name = strings.ToLower(name)
		if strings.HasPrefix(name, "x-forwarded") || name == "forwarded" || name == "via" || name == "x-real-ip" || name == "cf-connecting-ip" || name == "true-client-ip" {
			return false
		}
	}
	return true
}
func (d *desktopLogin) setAdminPort(port int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if port != d.adminPort {
		d.ticket = ""
		d.adminPort = port
	}
}

func (d *desktopLogin) validOrigin(origin string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, host := range []string{"127.0.0.1", "localhost", "[::1]"} {
		if d.adminPort != 80 {
			host += ":" + strconv.Itoa(d.adminPort)
		}
		if origin == "http://"+host {
			return true
		}
	}
	return false
}
func samePort(host string, port int) bool {
	_, value, err := net.SplitHostPort(host)
	if err != nil {
		return port == 80
	}
	return value == strconv.Itoa(port)
}

func (d *desktopLogin) allowed(r *http.Request) bool {
	if d == nil || d.ctx.Err() != nil || recoveryConsole(r) || (d.available != nil && !d.available()) {
		return false
	}
	if nativePanel(r) {
		return true
	}
	if d.probeAddress() == "" || !localBrowser(r) || len(r.Header.Values("Origin")) != 1 {
		return false
	}
	origin := r.Header.Get("Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	return (site == "" || site == "same-origin") && d.validOrigin(origin) && origin == "http://"+r.Host && samePort(r.Host, r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr).Port)
}
func (d *desktopLogin) probe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	origin := r.Header.Get("Origin")
	if d.ctx.Err() != nil || r.Method != http.MethodGet || r.Host != d.probeAddress() || !localBrowser(r) || len(r.Header.Values("Origin")) != 1 || !d.validOrigin(origin) || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	result := M{"instance": d.instance}
	switch r.URL.Path {
	case "/desktop/check":
	case "/desktop/ticket":
		d.mu.Lock()
		d.origin, d.ticket, d.expires = origin, secret(32), time.Now().Add(30*time.Second)
		result["ticket"] = d.ticket
		d.mu.Unlock()
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
	respond(w, 200, result)
}

func (d *desktopLogin) consume(r *http.Request, ticket string) bool {
	if nativePanel(r) {
		return d.allowed(r)
	}
	if !d.allowed(r) || ticket == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.origin != r.Header.Get("Origin") || !time.Now().Before(d.expires) || !equal(d.ticket, ticket) {
		return false
	}
	d.ticket = ""
	return true
}

func studioIndex(raw string) (int, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Host != "aistudio.google.com" && u.Host != "aistudio.google.com:443") {
		return 0, errors.New("请在 Google AI Studio 中完成登录")
	}
	index := u.Query().Get("authuser")
	if rest, ok := strings.CutPrefix(u.Path, "/u/"); ok {
		index, _, _ = strings.Cut(rest, "/")
	}
	if index == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(index, 10, 14)
	if err != nil || n > 9999 {
		return 0, errors.New("无法识别 Google 账号序号")
	}
	return int(n), nil
}

// Only retain valid entries scoped to the Studio and API URLs used by this app.
func (s DesktopSession) validCookies() ([]Cookie, error) {
	studio, _ := url.Parse("https://aistudio.google.com/prompts/new_chat")
	api, _ := url.Parse(rpcBase + "/GenerateContent")
	var cookies []Cookie
	for _, c := range s.Cookies {
		c.Domain = strings.TrimPrefix(strings.ToLower(c.Domain), ".")
		if c.Expires >= 0 && c.valid() && (c.matches(studio.Host, studio.Path) || c.matches(api.Host, api.Path)) {
			cookies = append(cookies, c)
		}
	}
	if authValues((&cookieJar{items: cookies}).Cookies(api))[0] == "" {
		return nil, errors.New("未检测到有效登录，请完成 Google 登录后再保存，或导入 Cookie")
	}
	return cookies, nil
}

// Report only boolean issuance of Google timestamp and DBSC bound-refresh
// cookies. Never log cookie values or arbitrary cookie names.
func cookieBindingSummary(cookies []Cookie) (string, bool) {
	now := time.Now().Unix()
	var ts1, ts3, rts1, rts3, otherRTS bool
	for _, c := range cookies {
		if strings.TrimSpace(c.Value) == "" || c.Expires < 0 || (c.Expires > 0 && c.Expires <= now) {
			continue
		}
		switch c.Name {
		case "__Secure-1PSIDTS":
			ts1 = true
		case "__Secure-3PSIDTS":
			ts3 = true
		case "__Secure-1PSIDRTS":
			rts1 = true
		case "__Secure-3PSIDRTS":
			rts3 = true
		default:
			if strings.HasSuffix(strings.ToUpper(c.Name), "PSIDRTS") {
				otherRTS = true
			}
		}
	}
	flag := func(ok bool) string {
		if ok {
			return "已签发"
		}
		return "未签发"
	}
	summary := fmt.Sprintf("__Secure-1PSIDTS(%s) __Secure-3PSIDTS(%s) __Secure-1PSIDRTS(%s) __Secure-3PSIDRTS(%s)",
		flag(ts1), flag(ts3), flag(rts1), flag(rts3))
	if otherRTS && !rts1 && !rts3 {
		summary += " 其他PSIDRTS(已签发)"
	}
	return summary, rts1 || rts3 || otherRTS
}

func (g *Gateway) browserLogin(w http.ResponseWriter, r *http.Request, req M) {
	d := g.desktop
	if !d.consume(r, str(req["ticket"])) {
		respond(w, 403, M{"error": "请在运行 GG Gateway 的电脑上打开控制台，或导入 Cookie"})
		return
	}
	if !d.window.TryLock() {
		respond(w, 409, M{"error": "已有登录窗口，请先完成或取消登录"})
		return
	}
	defer d.window.Unlock()
	id, label := str(req["id"]), strings.TrimSpace(str(req["label"]))
	if err := validateAccountLabel(label); err != nil {
		respond(w, 400, M{"error": err.Error()})
		return
	}
	if id != "" {
		g.mu.Lock()
		if g.config.index(id) < 0 {
			g.mu.Unlock()
			respond(w, 404, M{"error": "找不到账号"})
			return
		}
		g.loginTarget = id
		g.mu.Unlock()
		defer func() { g.mu.Lock(); g.loginTarget = ""; g.mu.Unlock() }()
	}
	const wait = 10 * time.Minute
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(wait + 15*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	detach := context.AfterFunc(d.ctx, cancel)
	defer detach()
	if ctx.Err() != nil || d.ctx.Err() != nil {
		return
	}
	// One identifier per interactive attempt. Do not include account names,
	// the management ticket, or any of the browser session's contents.
	attempt := "[" + secret(5) + "] "
	report := func(level, message string) { g.logFrom("网页登录", level, attempt+message) }
	if id == "" {
		report("INFO", "开始添加账号")
	} else {
		report("INFO", "开始重新登录")
	}
	session, err := d.open(ctx, report)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		report("WARN", "网页登录超时")
		respond(w, 408, M{"error": "登录已超时，请重试"})
		return
	}
	if ctx.Err() != nil || d.ctx.Err() != nil {
		report("INFO", "控制台已断开或取消登录")
		return
	}
	if err != nil {
		report("WARN", "登录窗口启动失败或异常退出")
		respond(w, 503, M{"error": "无法使用本机登录窗口，请检查浏览器组件或导入 Cookie"})
		return
	}
	if session.URL == "" && len(session.Cookies) == 0 {
		report("INFO", "已关闭登录窗口，未保存")
		respond(w, 200, M{"cancelled": true})
		return
	}
	index, err := studioIndex(session.URL)
	if err == nil {
		err = g.applyAccount(M{"action": "import", "id": id, "label": label, "index": index}, &session)
	}
	if err != nil {
		report("WARN", "登录状态验证或保存失败")
		respond(w, 400, M{"error": sanitize(err.Error())})
		return
	}
	summary, hasRTS := cookieBindingSummary(session.Cookies)
	if hasRTS {
		report("WARN", "登录状态已保存 · "+summary+" · 检测到设备绑定刷新凭证")
	} else {
		report("INFO", "登录状态已保存 · "+summary)
	}
	respond(w, 200, M{"ok": true})
}
