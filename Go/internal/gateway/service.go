package gateway

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
	"github.com/GoldenglowMeow/GGGateway/Go/internal/tunnel"
)

type Account struct {
	CooldownKinds map[string]string `json:"cooldownKinds,omitempty"`
	ClearedAt     int64             `json:"clearedAt,omitempty"`
	ID            string            `json:"id"`
	Label         string            `json:"label"`
	Email         string            `json:"email,omitempty"`
	Tier          string            `json:"tier,omitempty"`
	Enabled       bool              `json:"enabled"`
	AuthUser      int               `json:"authUser"`
	LoginRequired bool              `json:"loginRequired,omitempty"`
	Verify        string            `json:"verify,omitempty"`
	Cooldowns     map[string]int64  `json:"cooldowns,omitempty"`
	Cookies       []Cookie          `json:"cookies,omitempty"`
	Models        []Model           `json:"models,omitempty"`
}
type Key struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Value   string `json:"value,omitempty"`
	Enabled bool   `json:"enabled"`
}
type ModelListing struct {
	Thinking bool `json:"thinking"`
	Search   bool `json:"search"`
	Combined bool `json:"combined"`
}

type Options struct {
	KeepReceiving      bool            `json:"keepReceiving"`
	Port               int             `json:"port"`
	WebEnabled         bool            `json:"webEnabled"`
	WebLAN             bool            `json:"webLAN"`
	DualPort           bool            `json:"dualPort"`
	AdminPort          int             `json:"adminPort"`
	LAN                bool            `json:"lan"`
	MDNS               bool            `json:"mdns"`
	MDNSName           string          `json:"mdnsName"`
	AutoCheckUpdates   bool            `json:"autoCheckUpdates"`
	IPv6               bool            `json:"ipv6"`
	CompatibleRoutes   bool            `json:"compatibleRoutes"`
	ModelListing       ModelListing    `json:"modelListing"`
	Sticky             bool            `json:"sticky"`
	Retry              bool            `json:"retry"`
	Retries            int             `json:"retries"`
	RetryMS            int             `json:"retryMs"`
	RetryPolicy        RetryPolicy     `json:"retryPolicy"`
	Heartbeat          bool            `json:"heartbeat"`
	PreHeaderHeartbeat HeartbeatScope  `json:"preHeaderHeartbeat"`
	TunnelEnabled      bool            `json:"tunnelEnabled"`
	TunnelProtocol     tunnel.Protocol `json:"tunnelProtocol"`
	TunnelConnections  int             `json:"tunnelConnections"`
	TunnelConsole      bool            `json:"tunnelConsole"`
	Proxy              string          `json:"proxy"`
	IdleMinutes        int             `json:"idleMinutes"`
	Calls              Limits          `json:"calls"`
	Captures           Limits          `json:"captures"`
	Logs               Limits          `json:"logs"`
}
type Config struct {
	KeyVersions map[string]string `json:"keyVersions,omitempty"`
	// Loaded with the encrypted row, independent of the per-console draft ID.
	diskRevision int64
	ShowStartup  bool         `json:"showStartup,omitempty"`
	SetupPending bool         `json:"setupPending,omitempty"`
	MDNSDefault  string       `json:"mdnsDefault"`
	TunnelToken  string       `json:"tunnelToken,omitempty"`
	PauseReason  string       `json:"pauseReason,omitempty"`
	Quota        LimitsByTier `json:"quota,omitempty"`
	Options      Options      `json:"options"`
	Accounts     []Account    `json:"accounts"`
	Keys         []Key        `json:"keys"`
	Paused       bool         `json:"paused"`
	Running      bool         `json:"running"`
}

func defaults() Config {
	return Config{MDNSDefault: newMDNSName(), Options: Options{AutoCheckUpdates: true, Port: 18080, AdminPort: 18081, IPv6: true, CompatibleRoutes: true, Sticky: true, Heartbeat: true, PreHeaderHeartbeat: HeartbeatTunnel, TunnelProtocol: tunnel.Auto, TunnelConnections: 2, Retries: 1, RetryMS: 5000, RetryPolicy: defaultRetryPolicy(), IdleMinutes: 10, Calls: Limits{Days: 30, MB: 100, Enabled: true}, Logs: Limits{Days: 30, MB: 100, Enabled: true}, Captures: Limits{Days: 7, MB: 200}}, Keys: []Key{{secret(9), "默认 API Key", NewKey(), true}}, Accounts: []Account{}}
}
func (o Options) check() error {
	if o.MDNSName != "" && !validMDNSName.MatchString(o.MDNSName) {
		return errors.New("域名需为 1–63 个英文字母、数字或连字符，首尾不能是连字符")
	}
	switch o.PreHeaderHeartbeat {
	case HeartbeatTunnel, HeartbeatAll, HeartbeatOff:
	default:
		return errors.New("首包前保活范围应为仅内置隧道、所有流式请求或关闭")
	}
	if !o.TunnelProtocol.Valid() {
		return errors.New("隧道协议应为自动、QUIC 或 HTTP/2")
	}
	if o.TunnelConnections < 1 || o.TunnelConnections > 4 {
		return errors.New("隧道连接数应为 1 到 4")
	}
	if o.Port < 1025 || o.Port > 65535 {
		return errors.New("端口应在 1025 到 65535 之间")
	}
	if o.AdminPort < 1025 || o.AdminPort > 65535 {
		return errors.New("控制台端口应在 1025 到 65535 之间")
	}
	if o.DualPort && o.Port == o.AdminPort {
		return errors.New("双端口模式下，控制台和 API 需要使用不同的端口")
	}
	if o.Retries < 1 || o.Retries > 10 || o.RetryMS < 0 || o.RetryMS > 60000 {
		return errors.New("重试次数应在 1 到 10 之间，间隔应在 0 到 60000 毫秒之间")
	}
	if err := o.RetryPolicy.check(); err != nil {
		return err
	}
	if o.Captures.Hours > 0 && o.Captures.Hours > 24*365 {
		return errors.New("保留时间不合法")
	}
	if o.IdleMinutes < 0 || o.IdleMinutes > 1440 {
		return errors.New("休眠时间应在 0 到 1440 分钟之间")
	}
	if o.Proxy != "" && o.Proxy != "direct" {
		u, e := url.Parse(o.Proxy)
		if e != nil || u.Hostname() == "" || !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, u.Scheme) {
			return errors.New("请填写有效的 HTTP 或 SOCKS5 代理地址")
		}
	}
	for _, l := range []Limits{o.Calls, o.Captures, o.Logs} {
		if l.Hours < 0 || l.Hours > 8760 || l.MB < 1 || l.MB > 8192 || l.Days < 1 || l.Days > 365 {
			return errors.New("保留时间为 1 到 365 天，存储上限为 1 到 8192 MB")
		}
	}
	return nil
}
func (c Config) index(id string) int {
	return slices.IndexFunc(c.Accounts, func(a Account) bool { return a.ID == id })
}
func (c Config) clone() Config {
	c.Accounts = slices.Clone(c.Accounts)
	c.Keys = slices.Clone(c.Keys)
	return c
}
func (c Config) limits(kind string) Limits {
	switch kind {
	case "logs":
		return c.Options.Logs
	case "calls":
		return c.Options.Calls
	default:
		return c.Options.Captures
	}
}
func equal(s, t string) bool { return t != "" && subtle.ConstantTimeCompare([]byte(s), []byte(t)) == 1 }

// A region pause stops upstream work only. Local replay requests still
// belong to this listener and must be cancelled on stop or restart.
type run struct {
	id       string
	local    context.Context
	cancel   context.CancelFunc
	ctx      context.Context
	pause    context.CancelFunc
	client   *http.Client
	pool     *browser.Pool
	sessions map[string]*session
	started  time.Time
	ready    bool
}

func newRun(parent context.Context, pool *browser.Pool, client *http.Client) *run {
	local, stop := context.WithCancel(parent)
	upstream, pause := context.WithCancel(local)
	return &run{id: secret(9), local: local, cancel: stop, ctx: upstream, pause: pause, pool: pool, client: client, sessions: map[string]*session{}, started: time.Now()}
}

type Gateway struct {
	replay          *replayTicket
	receiving       map[string]context.CancelFunc
	releases        releaseChecker
	console         consoleCache
	store           *Store
	mu              sync.Mutex
	config          Config
	current         *run
	profiles        profileSync
	failure         string
	storageError    string
	launch          string
	launchTime      int64
	settingsVersion string
	active          map[string]Event
	signatures      signatures
	cache           scriptCache
	next            int
	lifecycle       sync.Mutex
	ctx             context.Context
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	transport       http.RoundTripper
	Docker          bool
	Startup         StartupSetting
	desktop         *desktopLogin
	httpServer      *HTTPServer
	connector       *tunnel.Client
	publication     *lanPublication
	mdnsDone        <-chan struct{}
	loginTarget     string // protected by mu while an existing account is being reauthenticated
}

var ErrStartupMismatch = errors.New("现有启动项与当前程序或数据目录不符，开启后将替换该启动项")

func New(s *Store) (*Gateway, error) {
	cfg, err := s.Load()
	if err != nil {
		return nil, err
	}
	if err = cfg.Options.check(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &Gateway{config: cfg, store: s, ctx: ctx, cancel: cancel, launch: secret(12), settingsVersion: secret(12), launchTime: time.Now().UnixMilli(), active: map[string]Event{}, cache: scriptCache{mu: make(chan struct{}, 1), store: s}}
	g.wg.Add(1)
	go g.maintenance()
	g.log("INFO", "GG Gateway 已初始化")
	return g, nil
}
func (g *Gateway) Snapshot() Config { g.mu.Lock(); defer g.mu.Unlock(); return g.config.clone() }
func (g *Gateway) Running() bool    { g.mu.Lock(); defer g.mu.Unlock(); return g.current != nil }

// Keep the terminal welcome independent from the console guide. CLI queries
// and failed binds must not consume the first successful startup.
func (g *Gateway) AcknowledgeStartup() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.config.ShowStartup {
		return nil
	}
	c := g.config.clone()
	c.ShowStartup = false
	return g.commitLocked(c)
}

func (g *Gateway) finishSetup() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.config.SetupPending {
		return nil
	}
	c := g.config.clone()
	c.SetupPending = false
	return g.commitLocked(c)
}

// DesktopStatus is a point-in-time view for the tray, without account data or credentials.
type DesktopStatus struct {
	Running, Starting, Paused, HasKey      bool
	Port                                   int
	LANEnabled, MDNSEnabled, TunnelEnabled bool
	LANURL, MDNSURL, PublicURL             string
}

func (g *Gateway) DesktopStatus() DesktopStatus {
	g.mu.Lock()
	s := g.current
	connector := g.connector
	status := DesktopStatus{
		Running:       s != nil,
		Starting:      s != nil && !s.ready,
		Paused:        s != nil && g.config.Paused,
		Port:          g.config.Options.Port,
		LANEnabled:    g.config.Options.LAN,
		MDNSEnabled:   g.config.Options.MDNS,
		TunnelEnabled: g.config.Options.TunnelEnabled,
		HasKey:        slices.ContainsFunc(g.config.Keys, func(k Key) bool { return k.Enabled && k.Value != "" }),
	}
	var publishedIP, hostname string
	if pub := g.publication; pub != nil && pub.state == "ready" {
		publishedIP, hostname = pub.ip, pub.name+".local"
	}
	g.mu.Unlock()
	if status.LANEnabled {
		if ip := localIP(); ip != "" {
			status.LANURL = fmt.Sprintf("http://%s:%d", ip, status.Port)
			if ip == publishedIP {
				status.MDNSURL = fmt.Sprintf("http://%s:%d", hostname, status.Port)
			}
		}
	}
	if status.TunnelEnabled && connector != nil {
		status.PublicURL = firstPublicURL(connector.Status().Hosts)
	}
	return status
}

// Match the overview: a wildcard ingress is not a copyable public address.
func firstPublicURL(hosts []string) string {
	for _, host := range hosts {
		if host != "" && !strings.Contains(host, "*") {
			return "https://" + host
		}
	}
	return ""
}

func (g *Gateway) commitLocked(c Config) error {
	if !slices.Equal(c.Keys, g.config.Keys) {
		versions := make(map[string]string)
		previous := make(map[string]string, len(g.config.Keys))
		for _, key := range g.config.Keys {
			previous[key.ID] = key.Value
		}
		for _, k := range c.Keys {
			if old, ok := previous[k.ID]; ok {
				if k.Value != old {
					versions[k.ID] = secret(12)
				} else if version := g.config.KeyVersions[k.ID]; version != "" {
					versions[k.ID] = version
				}
			}
		}
		c.KeyVersions = versions
	}
	if e := g.store.saveGatewayConfig(g.config, &c); e != nil {
		if errors.Is(e, errConfigConflict) {
			g.storageError = e.Error()
			g.store.updates.mark(runtimeChanged)
			return e
		}
		g.storageError = "配置保存失败，请检查数据目录和剩余空间"
		g.store.updates.mark(runtimeChanged)
		return errors.New(g.storageError)
	}
	var changes change
	if g.config.Paused != c.Paused || g.config.PauseReason != c.PauseReason || c.Running != g.config.Running || c.SetupPending != g.config.SetupPending {
		changes |= runtimeChanged
	}
	if !reflect.DeepEqual(g.config.Accounts, c.Accounts) {
		changes |= accountsChanged | runtimeChanged
	}
	if g.config.Options != c.Options || g.config.TunnelToken != c.TunnelToken || !slices.Equal(g.config.Keys, c.Keys) || !reflect.DeepEqual(g.config.Quota, c.Quota) {
		g.settingsVersion = secret(12)
		changes |= settingsChanged | environmentChanged | tunnelChanged | runtimeChanged
	}
	g.config = c
	g.validateReplayLocked()
	if !c.Options.Captures.Enabled || !c.Options.KeepReceiving {
		for _, cancel := range g.receiving {
			cancel()
		}
	}
	if changes != 0 {
		g.store.updates.mark(changes)
	}
	return nil
}
func (g *Gateway) trackError(err error) {
	if err != nil {
		g.mu.Lock()
		g.storageError = "记录保存失败，请检查数据目录和剩余空间"
		g.store.updates.mark(runtimeChanged)
		g.mu.Unlock()
	}
}

var secretPattern = regexp.MustCompile(`(?i)(?:bearer\s+|(?:[^\s;]*SID\w*|cookie|authorization|x-api-key|x-goog-api-key|[?&]key)\s*[:=]\s*)[^\s;]+`)

func sanitize(s string) string {
	s = secretPattern.ReplaceAllString(s, "[已隐藏]")
	if len(s) > 2048 {
		return strings.ToValidUTF8(s[:2048], "") + "…"
	}
	return s
}
func (g *Gateway) log(level, text string) { g.logFrom("App", level, text) }
func (g *Gateway) logFrom(source, level, text string) {
	g.mu.Lock()
	limits := g.config.Options.Logs
	g.mu.Unlock()
	g.archiveLog(Event{ID: secret(12), Time: time.Now().UnixMilli(), Protocol: level, Source: source, Message: sanitize(text), Launch: g.launch, Details: Details{LaunchTime: g.launchTime}}, limits)
}
func (g *Gateway) maintenance() {
	defer g.wg.Done()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		c := g.Snapshot()
		for _, k := range []string{"calls", "logs", "captures"} {
			g.trackError(g.store.prune(k, c.limits(k)))
		}
		g.checkReplayRetention()
		g.mu.Lock()
		svc := g.current
		idle := len(g.active) == 0 && len(g.receiving) == 0
		g.mu.Unlock()
		if idle {
			g.store.shrinkIdleCache(time.Now())
		}
		if svc != nil && c.Options.IdleMinutes > 0 {
			svc.pool.Idle(time.Duration(c.Options.IdleMinutes) * time.Minute)
		}
		select {
		case <-g.ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (g *Gateway) Close() {
	g.lifecycle.Lock()
	g.cancel()
	g.stop(false)
	if g.httpServer != nil {
		_ = g.httpServer.server.Close()
	}
	g.lifecycle.Unlock()
	g.wg.Wait()
	_ = g.store.archives.wait(context.Background(), "", "")
}
func (g *Gateway) Stop() { g.lifecycle.Lock(); defer g.lifecycle.Unlock(); g.stop(true) }
func (g *Gateway) stop(save bool) {
	defer g.store.updates.mark(runtimeChanged | environmentChanged | tunnelChanged)
	g.mu.Lock()
	g.profiles.cancelAll()
	s := g.current
	g.current = nil
	g.resetReplayLocked()
	g.syncMDNSLocked()
	g.stopTunnelLocked()
	g.failure = ""
	if save && g.httpServer != nil {
		if err := g.httpServer.bindLocked(g.config.Options, false); err != nil {
			g.failure = err.Error()
		}
	}
	if save && g.config.Running {
		c := g.config.clone()
		c.Running = false
		_ = g.commitLocked(c)
	}
	g.mu.Unlock()
	if s != nil {
		s.cancel()
		s.pool.Close()
		s.client.CloseIdleConnections()
		g.logFrom("HTTP", "INFO", "本地服务已停止")
	}
}
func (g *Gateway) Start() error { g.lifecycle.Lock(); defer g.lifecycle.Unlock(); return g.start() }
func (g *Gateway) start() error {
	g.mu.Lock()
	if g.current != nil {
		g.mu.Unlock()
		return nil
	}
	if g.ctx.Err() != nil {
		g.mu.Unlock()
		return context.Canceled
	}
	cfg := g.config.clone()
	o := cfg.Options
	if g.httpServer == nil {
		g.mu.Unlock()
		return errors.New("请先启动控制台")
	}
	if err := g.httpServer.bindLocked(o, true); err != nil {
		g.failure = err.Error()
		g.store.updates.mark(runtimeChanged)
		g.mu.Unlock()
		g.logFrom("HTTP", "ERROR", err.Error())
		return err
	}
	cfg.Running = true
	if err := g.commitLocked(cfg); err != nil {
		_ = g.httpServer.bindLocked(o, false)
		g.mu.Unlock()
		return err
	}
	g.startRunLocked(o)
	g.restartTunnelLocked()
	g.mu.Unlock()
	g.logFrom("HTTP", "INFO", "本地服务已启动，端口 "+strconv.Itoa(o.Port))
	return nil
}

func (g *Gateway) upstreamClient(o Options) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 300 * time.Second
	tr.MaxIdleConnsPerHost = 10
	if o.Proxy == "direct" {
		tr.Proxy = nil
	} else if o.Proxy != "" {
		p, _ := url.Parse(o.Proxy)
		tr.Proxy = http.ProxyURL(p)
	}
	observeProxy(tr)
	client := &http.Client{Transport: tr}
	if g.transport != nil {
		client.Transport = g.transport
	}
	return client
}

func (g *Gateway) startRunLocked(o Options) {
	g.profiles.cancelAll()
	client := g.upstreamClient(o)
	pool := &browser.Pool{OnLaunch: func(level, message string) { g.logFrom("Session", level, message) }}
	s := newRun(g.ctx, pool, client)
	g.current = s
	g.syncMDNSLocked()
	g.store.updates.mark(runtimeChanged | environmentChanged)
	g.failure = ""
	g.next = 0
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		g.refreshAll(s)
		g.mu.Lock()
		if s == g.current {
			s.ready = true
			g.store.updates.mark(runtimeChanged | environmentChanged)
		}
		g.mu.Unlock()
	}()
}
func (g *Gateway) Configure(o Options) error {
	return g.configure(nil, nil, func(c *Config) error { c.Options = o; return nil })
}

func (o Options) requiresRestart(next Options) bool {
	return o.Port != next.Port || o.LAN != next.LAN || o.IPv6 != next.IPv6 || o.Proxy != next.Proxy
}

func (g *Gateway) configure(autoStart *bool, restartRun *string, edit func(*Config) error) error {
	g.lifecycle.Lock()
	defer g.lifecycle.Unlock()
	g.mu.Lock()
	old := g.config.clone()
	c := old.clone()
	if err := edit(&c); err != nil {
		g.mu.Unlock()
		return err
	}
	c.Options.MDNSName = normalizeMDNSName(c.Options.MDNSName)
	if c.Options.MDNSName == c.MDNSDefault {
		c.Options.MDNSName = ""
	}
	if s := g.httpServer; s != nil && s.panel && !s.webEnabled(c.Options) {
		c.Options.TunnelConsole = false
		if c.Options.Port == c.Options.AdminPort {
			c.Options.DualPort = false
		}
	}
	o := c.Options
	if err := o.check(); err != nil {
		g.mu.Unlock()
		return err
	}
	if old.Options.RetryPolicy.DailyCooldown && !o.RetryPolicy.DailyCooldown {
		for i := range c.Accounts {
			c.Accounts[i].clearDailyCooldowns()
		}
	}
	if o.TunnelEnabled && c.TunnelToken == "" {
		g.mu.Unlock()
		return errors.New("请先配置 Tunnel Token")
	}
	if autoStart != nil && g.Startup == nil {
		g.mu.Unlock()
		return errors.New("开机自动启动仅适用于 Windows 桌面版")
	}
	ports := g.httpServer
	if ports != nil && ports.fixedPort != 0 && (old.Options.AdminPort != o.AdminPort || old.Options.DualPort != o.DualPort) {
		g.mu.Unlock()
		return errors.New("控制台监听地址已由启动参数指定")
	}
	// A settings revision doesn't change when another window starts the
	// service. Check the confirmed instance before touching the listeners.
	if s := g.current; restartRun != nil && s != nil && old.Options.requiresRestart(o) && (*restartRun == "" || *restartRun != s.id) {
		g.mu.Unlock()
		return restartRequired(s.id)
	}
	listenerChange := old.Options.Port != o.Port || old.Options.LAN != o.LAN || old.Options.IPv6 != o.IPv6 || old.Options.ConsolePort() != o.ConsolePort() ||
		old.Options.WebEnabled != o.WebEnabled || old.Options.WebLAN != o.WebLAN ||
		(ports != nil && ports.webFailure != "" && o.WebEnabled)
	if listenerChange && ports != nil {
		if err := ports.applySettingsLocked(old.Options, o, g.current != nil); err != nil {
			g.mu.Unlock()
			return err
		}
	}
	var undoStartup func() error
	var err error
	if autoStart != nil {
		undoStartup, err = g.Startup.SetEnabled(*autoStart)
		if err != nil {
			err = errors.New("无法更改开机自动启动，请检查 Windows 启动项权限")
		}
	}
	if err == nil {
		err = g.commitLocked(c)
	}
	if err != nil {
		if undoStartup != nil && undoStartup() != nil {
			err = fmt.Errorf("%w，开机自动启动状态未能恢复，请刷新设置后检查", err)
		}
		if listenerChange && ports != nil {
			_ = ports.bindLocked(old.Options, g.current != nil)
		}
		g.mu.Unlock()
		return err
	}
	if undoStartup != nil {
		// Registry-only changes must also invalidate older console drafts.
		g.store.updates.mark(settingsChanged | environmentChanged)
		g.settingsVersion = secret(12)
	}
	if listenerChange && g.current == nil {
		g.failure = ""
		g.store.updates.mark(runtimeChanged)
	}
	if g.current == nil && old.Options.Proxy != o.Proxy {
		g.profiles.cancelAll()
	}
	var previous *run
	if g.current != nil && old.Options.requiresRestart(o) {
		previous = g.current
		g.resetReplayLocked()
		previous.cancel()
		g.startRunLocked(o)
		g.failure = ""
	}
	g.syncMDNSLocked()
	if old.Options.TunnelEnabled != o.TunnelEnabled || old.Options.TunnelConnections != o.TunnelConnections ||
		old.Options.Port != o.Port || old.TunnelToken != c.TunnelToken || old.Options.TunnelProtocol != o.TunnelProtocol {
		g.restartTunnelLocked()
	}
	g.mu.Unlock()
	if previous != nil {
		previous.pool.Close()
		previous.client.CloseIdleConnections()
		g.logFrom("HTTP", "INFO", "本地服务已重启，端口 "+strconv.Itoa(o.Port))
	}
	for _, k := range []string{"calls", "logs", "captures"} {
		if before, next := old.limits(k), c.limits(k); before != next {
			g.trackError(g.store.prune(k, next))
			if k == "captures" {
				g.checkReplayRetention()
			}
		}
	}
	return nil
}

func (g *Gateway) sessionLocked(s *run, a Account) *session {
	if ss := s.sessions[a.ID]; ss != nil {
		return ss
	}
	var ss *session
	ss = newSession(a, s.client, s.pool, func(cookies []Cookie) bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		i := g.config.index(ss.id)
		if s != g.current || s.sessions[ss.id] != ss || i < 0 {
			return true // retired session, discard this write
		}
		c := g.config.clone()
		c.Accounts[i].Cookies = cookies
		if err := g.commitLocked(c); err == nil || errors.Is(err, errConfigConflict) {
			return true
		}
		// The live jar already changed. Keep the latest snapshot for the next
		// config save and retry on an identical notification after an I/O error.
		g.config = c
		g.store.updates.mark(accountsChanged | runtimeChanged)
		return false
	})
	ss.logDiagnostic = g.logFrom
	ss.updates = &g.store.updates
	s.sessions[a.ID] = ss
	return ss
}
func (g *Gateway) update(s *run, ss *session, f func(*Account)) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s != g.current || s.sessions[ss.id] != ss {
		return false
	}
	c := g.config.clone()
	i := c.index(ss.id)
	if i < 0 {
		return false
	}
	f(&c.Accounts[i])
	return g.commitLocked(c) == nil
}
func (g *Gateway) refreshAll(s *run) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, a := range g.Snapshot().Accounts {
		if !eligible(a) {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-s.ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func() { defer wg.Done(); defer func() { <-sem }(); _ = g.refreshAccount(s, a.ID, false) }()
	}
	wg.Wait()
}
func (g *Gateway) refresh(s *run, id string) error {
	return g.refreshAccount(s, id, true)
}

func (g *Gateway) refreshAccount(s *run, id string, manual bool) error {
	g.mu.Lock()
	idx := g.config.index(id)
	if s != g.current || g.config.Paused || idx < 0 || !g.config.Accounts[idx].Enabled {
		g.mu.Unlock()
		return errors.New("当前无法刷新账号")
	}
	a := g.config.Accounts[idx]
	if s == nil {
		job := g.syncProfileLocked(a, nil)
		g.mu.Unlock()
		if job == nil {
			return errors.New("当前无法刷新账号")
		}
		<-job.done
		return job.err
	}
	ss := g.sessionLocked(s, a)
	var profile *profileJob
	if manual || a.Email == "" {
		profile = g.syncProfileLocked(a, ss)
	}
	g.mu.Unlock()
	ctx, cancel := ss.requestContext(s.ctx)
	defer cancel()
	var observe probeObserver
	if cfg := g.Snapshot(); cfg.Options.Captures.Enabled {
		observe = func(method string, start time.Time, raw []byte, err error) {
			g.captureProbe(a, method, start, raw, err, cfg.Options.Captures)
		}
	}
	tier, models, err := ss.probeWithCapture(ctx, observe)
	if ctx.Err() != nil {
		return errors.New("账号或服务已变更")
	}
	if tier != "" {
		g.logFrom("Upstream", "INFO", fmt.Sprintf("[%s] 检测到账号等级 %s", a.Label, knownTier(tier)))
	}
	if err != nil {
		// The tier RPC can succeed even when the subsequent catalog request fails.
		if tier != "" && tier != a.Tier {
			if !g.update(s, ss, func(cur *Account) { cur.Tier = tier }) {
				return errors.New("账号或服务已变更")
			}
		}
		p := classify(err)
		if p.Kind == "region" {
			g.pause(s, p.RawReason)
		}
		if p.Kind == "verify" {
			g.update(s, ss, func(a *Account) { a.Verify = p.Message })
		}
		g.logFrom("Upstream", "WARN", "["+a.Label+"] 模型目录加载失败 · "+p.Message)
		return p
	}
	if !g.update(s, ss, func(cur *Account) {
		if tier != "" {
			cur.Tier = tier
		}
		cur.Models = models
		cur.LoginRequired = false
		cur.Verify = ""
	}) {
		return errors.New("账号或服务已变更")
	}
	g.logFrom("Upstream", "INFO", fmt.Sprintf("[%s] 已加载 %d 个文本模型", a.Label, len(models)))
	if manual && profile != nil {
		select {
		case <-ctx.Done():
			return errors.New("账号或服务已变更")
		case <-profile.done:
		}
	}
	return nil
}
func (g *Gateway) pause(s *run, reason string) {
	g.mu.Lock()
	if g.current != s || g.config.Paused {
		g.mu.Unlock()
		return
	}
	c := g.config.clone()
	c.Paused = true
	c.PauseReason = sanitize(reason)
	if g.commitLocked(c) != nil {
		g.config.Paused = true
	}
	s.pause()
	g.profiles.cancelAll()
	g.mu.Unlock()
	g.logFrom("Upstream", "WARN", regionMessage)
}
func (g *Gateway) Resume() error {
	g.lifecycle.Lock()
	defer g.lifecycle.Unlock()
	g.mu.Lock()
	c := g.config.clone()
	c.Paused = false
	c.PauseReason = ""
	restart := g.current != nil
	err := g.commitLocked(c)
	g.mu.Unlock()
	if err != nil {
		return err
	}
	if restart {
		g.stop(false)
		return g.start()
	}
	return nil
}
func (g *Gateway) sendingAccount(s *run, ss *session, m Model) (Account, bool) {
	a, ok := g.responseAccount(s, ss)
	return a, ok && m.availableTo(a) && max(a.Cooldowns[m.Name], a.Cooldowns["*"]) <= time.Now().UnixMilli()
}

func (g *Gateway) valid(s *run, ss *session, m Model) bool {
	_, ok := g.sendingAccount(s, ss, m)
	return ok
}

// Cooldowns gate new sends. A concurrent failure must not discard a response
// already in flight or suppress a more specific denial from the same session.
func (g *Gateway) responseAccount(s *run, ss *session) (Account, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.current != s || s.ctx.Err() != nil || g.config.Paused || s.sessions[ss.id] != ss {
		return Account{}, false
	}
	i := g.config.index(ss.id)
	if i < 0 {
		return Account{}, false
	}
	a := g.config.Accounts[i]
	return a, eligible(a)
}
func (g *Gateway) choose(s *run, m Model) ([]*session, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.current != s {
		return nil, fail(503, "本地服务已停止")
	}
	if g.config.Paused {
		return nil, fail(403, regionMessage)
	}
	var list, missing, unlisted []*session
	var unavailable int64
	var signed bool
	var verification string
	now := time.Now().UnixMilli()
	for _, a := range g.config.Accounts {
		listed := slices.Contains(m.Accounts, a.ID)
		usable := m.availableTo(a)
		if !eligible(a) {
			if verification == "" && a.Enabled && !a.LoginRequired && !a.expiredLogin() && a.Verify != "" && usable {
				verification = a.Verify
			}
			continue
		}
		signed = true
		if !usable {
			continue
		}
		if t := max(a.Cooldowns[m.Name], a.Cooldowns["*"]); t > now {
			if unavailable == 0 || unavailable > t {
				unavailable = t
			}
			continue
		}
		ss := g.sessionLocked(s, a)
		switch {
		case listed:
			list = append(list, ss)
		case len(a.Models) == 0:
			missing = append(missing, ss)
		default:
			unlisted = append(unlisted, ss)
		}
	}
	if len(list) == 0 {
		list, missing = missing, nil
	}
	if len(list) == 0 {
		list, unlisted = unlisted, nil
	}
	if len(list) == 0 {
		if unavailable != 0 {
			seconds := retryAfterSeconds(unavailable)
			wait := cooldownDuration(seconds)
			return nil, &problem{Code: 429, Message: "所有可用账号都在冷却中，请在 " + wait + "后重试，或在「账号池」中清除冷却。", RetryAfter: seconds, Until: unavailable}
		}
		if verification != "" {
			return nil, fail(403, verification)
		}
		if signed {
			if m.Tier != "" {
				if m.PaidOnly {
					return nil, fail(403, "此模型需要正式付费 "+m.Tier+" 账号（试用订阅不可用）。")
				}
				return nil, fail(403, "此模型需要 "+m.Tier+" 账号。")
			}
			return nil, fail(403, "现有账号无法使用该模型")
		}
		return nil, fail(503, "没有可用账号，请先导入 Cookie 或检查账号状态")
	}
	if len(list) > 1 && !g.config.Options.Sticky {
		i := g.next % len(list)
		g.next = (i + 1) % len(list)
		list = append(list[i:], list[:i]...)
	}
	return append(append(list, missing...), unlisted...), nil
}
func (g *Gateway) account(s *run, ss *session) (Account, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := g.config.index(ss.id)
	if g.current != s || i < 0 || s.sessions[ss.id] != ss {
		return Account{}, false
	}
	return g.config.Accounts[i], true
}

func (g *Gateway) BaseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", g.Snapshot().Options.Port)
}
