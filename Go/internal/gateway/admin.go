package gateway

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
	"github.com/GoldenglowMeow/GGGateway/Go/internal/httpencoding"
)

func (g *Gateway) checkKey(id string) (string, error) {
	for _, k := range g.Snapshot().Keys {
		if k.ID == id {
			return k.Value, nil
		}
	}
	return "", errors.New("API Key 不存在")
}
func (g *Gateway) DefaultKey() string {
	for _, k := range g.Snapshot().Keys {
		if k.Enabled {
			return k.Value
		}
	}
	return ""
}
func (g *Gateway) editKey(req M) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.config.clone()
	id := str(req["id"])
	op := str(req["action"])
	idx := slices.IndexFunc(c.Keys, func(k Key) bool { return k.ID == id })
	if idx < 0 && op != "add" {
		return errors.New("API Key 不存在")
	}
	name := strings.TrimSpace(str(req["name"]))
	val := strings.TrimSpace(str(req["value"]))
	if len(name) > 120 {
		return errors.New("名称太长")
	}
	switch op {
	case "delete":
		c.Keys = slices.Delete(c.Keys, idx, idx+1)
	case "toggle":
		c.Keys[idx].Enabled = !c.Keys[idx].Enabled
	case "add", "update":
		if op == "add" && val == "" {
			val = NewKey()
		}
		if len(val) == 0 || len(val) > 512 || strings.IndexFunc(val, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
			return errors.New("API Key 只能使用英文字母、数字和英文符号")
		}
		if name == "" {
			return errors.New("请填写名称")
		}
		for i, x := range c.Keys {
			if i != idx && (x.Name == name || x.Value == val) {
				return errors.New("API Key 或名称已存在")
			}
		}
		if op == "add" {
			c.Keys = append(c.Keys, Key{secret(9), name, val, true})
		} else {
			c.Keys[idx].Name = name
			c.Keys[idx].Value = val
		}
	default:
		return errors.New("未知的 API Key 操作")
	}
	if !slices.ContainsFunc(c.Keys, func(k Key) bool { return k.Enabled }) {
		return errors.New("至少保留一个已启用的 API Key")
	}
	return g.commitLocked(c)
}

var cookieLabel = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])(?:__secure-(?:[13]p)?(?:apisid|sid(?:cc|ts|rts)?)|sapisid|apisid|[hsl]?sid(?:cc|ts|rts)?)\s*=|(?:^|\s)cookie\s*:|"(?:name|httpOnly|expirationDate|sameSite|domain)"\s*:|\.?google\.com\s+(?:true|false)\s+/`)

func validateAccountLabel(label string) error {
	if cookieLabel.MatchString(label) {
		return errors.New("账号名称中包含 Cookie，请粘贴到 Cookie 输入框")
	}
	if len(label) > 160 || strings.ContainsAny(label, "\r\n") || strings.Contains(label, "SID=") {
		return errors.New("请检查账号名称")
	}
	return nil
}

func (g *Gateway) editAccount(req M) error {
	return g.applyAccount(req, nil)
}

func (g *Gateway) applyAccount(req M, login *DesktopSession) error {
	op := str(req["action"])
	id := str(req["id"])
	label := strings.TrimSpace(str(req["label"]))
	if err := validateAccountLabel(label); err != nil {
		return err
	}
	var cookies []Cookie
	var err error
	if login != nil {
		cookies, err = login.validCookies()
		if err != nil {
			return err
		}
	} else if op == "import" {
		cookies, err = parseCookies(str(req["cookie"]))
		if err != nil {
			return err
		}
	}
	g.mu.Lock()
	if id != "" && login == nil && g.loginTarget == id && (op == "delete" || op == "import" || op == "rename") {
		g.mu.Unlock()
		return errors.New("该账号正在登录，请先完成或取消登录")
	}
	s := g.current
	c := g.config.clone()
	idx := c.index(id)
	if op == "refresh" {
		g.mu.Unlock()
		return g.refresh(s, id)
	}
	if op == "import" && id == "" {
		id = secret(12)
		idx = len(c.Accounts)
		c.Accounts = append(c.Accounts, Account{ID: id, Label: fmt.Sprintf("账号 %d", idx+1), Enabled: true})
	}
	if idx < 0 {
		g.mu.Unlock()
		return errors.New("找不到账号")
	}
	a := &c.Accounts[idx]
	invalidate := false
	refresh := false
	switch op {
	case "import":
		auth := number(req["index"])
		if auth < 0 || auth > 9999 {
			g.mu.Unlock()
			return errors.New("Google 账号序号无效")
		}
		if req["index"] == nil || req["index"] == "" {
			auth = int64(a.AuthUser)
		}
		*a = Account{ID: id, Label: or(label, a.Label), Enabled: a.Enabled, AuthUser: int(auth), Cookies: cookies}
		invalidate = true
		refresh = a.Enabled
	case "delete":
		c.Accounts = slices.Delete(c.Accounts, idx, idx+1)
		invalidate = true
	case "toggle":
		a.Enabled = !a.Enabled
		invalidate = !a.Enabled
		refresh = a.Enabled
	case "clearCooldowns":
		a.ClearedAt = time.Now().UnixMilli()
		a.CooldownKinds = nil
		a.Cooldowns = nil

	case "clearModels":
		a.ClearedAt = time.Now().UnixMilli()
		a.CooldownKinds = nil
		global := a.Cooldowns["*"]
		a.Cooldowns = nil
		if global > time.Now().UnixMilli() {
			a.Cooldowns = map[string]int64{"*": global}
		}
	case "clear":
		a.Verify = ""
		refresh = true
	case "rename":
		if label == "" {
			g.mu.Unlock()
			return errors.New("请输入账号名称")
		}
		a.Label = label
	case "move":
		to := max(0, min(len(c.Accounts)-1, int(number(req["to"]))))
		v := *a
		c.Accounts = slices.Delete(c.Accounts, idx, idx+1)
		c.Accounts = slices.Insert(c.Accounts, to, v)
	default:
		g.mu.Unlock()
		return errors.New("未知的账号操作")
	}
	err = g.commitLocked(c)
	if err == nil && invalidate {
		g.profiles.cancel(id)
	}
	if err == nil && s == nil && refresh && !c.Paused && (a.Email == "" || a.Tier == "") {
		g.syncProfileLocked(*a, nil)
	}
	if err == nil && s != nil {
		if invalidate {
			if ss := s.sessions[id]; ss != nil {
				delete(s.sessions, id)
				ss.retire()
				g.wg.Add(1)
				go func() { defer g.wg.Done(); ss.close() }()
			}
		}
		if refresh && !c.Paused {
			g.wg.Add(1)
			go func() { defer g.wg.Done(); _ = g.refreshAccount(s, id, false) }()
		}
	}
	g.mu.Unlock()
	if err == nil && op == "import" {
		target, _ := url.Parse(rpcBase + "/GenerateContent")
		source := "手动导入"
		if login != nil {
			source = "网页登录保存"
		}
		g.logFrom("Session", "DEBUG", fmt.Sprintf("[%s] 认证诊断 %s · user=%d [%s]", id[:min(6, len(id))], source, a.AuthUser, loginPresence(cookies, target)))
	}
	if err == nil && op == "import" && login == nil {
		summary, hasRTS := cookieBindingSummary(cookies)
		level, suffix := "INFO", ""
		if hasRTS {
			level, suffix = "WARN", " · 检测到设备绑定刷新凭证"
		}
		g.logFrom("Session", level, fmt.Sprintf("[%s] 已导入 Cookie · %s%s", id[:min(6, len(id))], summary, suffix))
	}
	return err
}
func (g *Gateway) state() M {
	// Capture the cursor first. A concurrent change can then be delivered
	// twice, but can never fall between the snapshot and the subscription.
	seq, _, _ := g.store.updates.since(0)
	result := g.stateParts(allChanges)
	result["revision"] = seq
	result["version"], result["os"], result["arch"] = Version, runtime.GOOS, runtime.GOARCH
	result["docker"], result["launch"], result["launchTime"] = g.Docker, g.launch, g.launchTime
	if !g.Docker && runtime.GOOS == "linux" && result["browser"] == "" {
		result["browserHint"] = browser.InstallHint()
	}
	if g.Docker {
		if port, err := strconv.Atoi(os.Getenv("GG_PUBLISHED_PORT")); err == nil && port > 0 && port <= 65535 {
			result["publishedPort"] = port
		}
	}
	result["builtInQuota"] = builtInCaps()
	return result
}

// The same small status is used by the command line and the installer.
// It never loads call history or model catalogs.
func (g *Gateway) commandStatus() M {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := M{}
	g.serviceStatusLocked(out)
	if s := g.httpServer; s != nil {
		out["consolePort"], out["webHost"] = s.consolePort(g.config.Options), s.webHost()
		out["desktopPanel"] = s.panel
		out["webRunning"] = s.webEnabled(g.config.Options) && s.webFailure == "" && !s.closed
		out["webFailure"] = s.webFailure
	}
	return out
}

func (s *HTTPServer) webHost() string {
	host := s.adminHost
	switch host {
	case "0.0.0.0":
		return "127.0.0.1"
	case "::":
		return "[::1]"
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func (g *Gateway) serviceStatusLocked(result M) {
	result["started"], result["starting"], result["paused"] = nil, false, g.config.Paused
	if s := g.current; s != nil {
		result["started"], result["starting"] = s.started.UnixMilli(), !s.ready
	}
}

func (g *Gateway) stateParts(mask change) M {
	result := M{}
	var c Config
	var publishedIP string
	var active []Event
	if mask&(runtimeChanged|accountsChanged|settingsChanged|environmentChanged|progressChanged|callsChanged) != 0 {
		g.mu.Lock()
		if mask&(accountsChanged|settingsChanged) != 0 {
			c = g.config.clone()
		} else {
			c.Options = g.config.Options
		}
		if mask&settingsChanged != 0 {
			result["settingsVersion"] = g.settingsVersion
			result["mdnsDefault"] = g.config.MDNSDefault
			if g.httpServer != nil {
				result["desktopPanel"] = g.httpServer.panel
				if g.httpServer.panel {
					result["webHost"] = g.httpServer.webHost()
				}
				result["fixedAdminPort"] = g.httpServer.fixedPort
				result["consolePort"] = g.httpServer.consolePort(c.Options)
			}
		}
		if mask&runtimeChanged != 0 {
			g.validateReplayLocked()
			result["replay"] = g.replayCopyLocked()
			ids := make([]string, 0, len(g.receiving))
			for id := range g.receiving {
				ids = append(ids, id)
			}
			result["receiving"] = ids
			result["setupPending"] = g.config.SetupPending
			g.serviceStatusLocked(result)
			result["pauseReason"] = g.config.PauseReason
			if s := g.httpServer; s != nil && s.panel {
				result["webFailure"] = s.webFailure
				result["webRunning"] = s.webEnabled(c.Options) && s.webFailure == "" && !s.closed
			}
			result["failure"], result["storageError"] = g.failure, g.storageError
			// A null start time also clears the last run in an incremental
			// update. The CLI uses the same nullable field for its status.
			result["runId"], result["signers"] = "", map[string]string{}
			if s := g.current; s != nil {
				result["runId"] = s.id
				signers := map[string]string{}
				for id, ss := range s.sessions {
					select {
					case ss.gate <- struct{}{}:
						if ss.slot.Ready() {
							signers[id] = "ready"
						}
						<-ss.gate // read-only probe, don't signal a signer state change
					default:
						signers[id] = "preparing"
					}
				}
				result["signers"] = signers
			}
		}
		if mask&environmentChanged != 0 {
			result["mdnsState"] = "stopped"
			if pub := g.publication; pub != nil {
				result["mdnsState"] = pub.state
				publishedIP = pub.ip
			}
		}
		if mask&environmentChanged != 0 && g.current != nil {
			result["browser"] = g.current.pool.BrowserName()
		}
		if mask&(progressChanged|callsChanged) != 0 {
			active = make([]Event, 0, len(g.active))
			for _, v := range g.active {
				active = append(active, v)
			}
		}
		g.mu.Unlock()
	}
	if mask&accountsChanged != 0 {
		models, fallback := catalog(c.Accounts)
		result["quotaAccess"] = quotaAccess(c.Accounts, models)
		now := time.Now().UnixMilli()
		for i, a := range c.Accounts {
			c.Accounts[i].LoginRequired = a.LoginRequired || a.expiredLogin()
			c.Accounts[i].Cookies = nil
			c.Accounts[i].Models = nil
			live := map[string]int64{}
			for m, t := range a.Cooldowns {
				if t > now {
					live[m] = t
				}
			}
			c.Accounts[i].Cooldowns = live
		}

		result["accounts"], result["models"], result["fallback"] = c.Accounts, models, fallback
		result["recheckAt"] = g.consoleBoundary().UnixMilli()
	}
	if mask&settingsChanged != 0 {
		result["privateProxy"] = false
		masks := map[string]string{}
		for i, k := range c.Keys {
			prefix := ""
			if strings.HasPrefix(k.Value, "gemini-") {
				prefix = "gemini-"
			}
			mask := prefix + "••••••••"
			if len(k.Value)-len(prefix) > 12 {
				mask = prefix + "••••••" + k.Value[len(k.Value)-4:]
			}
			masks[k.ID] = mask
			c.Keys[i].Value = ""
		}
		// Do not send proxy passwords to the browser on every state refresh.
		if u, e := url.Parse(c.Options.Proxy); e == nil && (u.User != nil || u.RawQuery != "" || u.Fragment != "") {
			c.Options.Proxy = u.Scheme + "://" + u.Host
			result["privateProxy"] = true
		}
		result["options"] = c.Options
		result["retryDefaults"] = defaultRetryPolicy()

		result["keys"], result["keyMasks"], result["quotaOverrides"] = c.Keys, masks, c.Quota
		limits := builtInCaps()
		for tier, rules := range c.Quota {
			if limits[tier] != nil {
				for k, v := range rules {
					limits[tier][k] = v
				}
			}
		}
		result["quota"] = limits
	}
	if mask&environmentChanged != 0 {
		result["lanIP"] = ""
		if c.Options.LAN || c.Options.WebEnabled && c.Options.WebLAN {
			result["lanIP"] = localIP()
			if result["mdnsState"] == "ready" && publishedIP != result["lanIP"] {
				result["mdnsState"] = "waiting"
			}
		}
		if result["browser"] == nil || result["browser"] == "" {
			result["browser"] = ""
			if p := browser.Find(); p != "" {
				result["browser"] = filepath.Base(p)
			}
		}
		if g.Startup != nil {
			result["autoStartError"] = ""
			if enabled, err := g.Startup.Enabled(); err == nil {
				result["autoStart"] = enabled
			} else if errors.Is(err, ErrStartupMismatch) {
				result["autoStart"] = false
				result["autoStartError"] = ErrStartupMismatch.Error()
			} else {
				if mask != allChanges {
					result["autoStart"] = nil
				}
				result["autoStartError"] = "无法读取 Windows 启动项"
			}
		}
	}
	if mask&tunnelChanged != 0 {
		result["tunnel"] = g.tunnelStatus()
	}
	if mask&(progressChanged|callsChanged) != 0 {
		slices.SortFunc(active, func(a, b Event) int { return order(&a, &b) })
		result["active"] = active
	}
	if mask&callsChanged != 0 {
		if err := g.store.callOverview(result, active, time.Now()); err != nil {
			result["storageError"] = "无法读取调用记录"
		}
	}
	if mask&storageChanged != 0 {
		result["sizes"] = g.store.sizes()
		result["activity"] = g.store.activity()
	}
	if mask&(runtimeChanged|storageChanged|callsChanged) != 0 {
		if warning := g.store.historyWarning(); warning != "" && str(result["storageError"]) == "" {
			result["storageError"] = warning
		}
	}
	return result
}

func (g *Gateway) diagnose(ctx context.Context) M {
	ctx, cancel := context.WithTimeout(ctx, browser.StartupTimeout()+7*time.Second)
	defer cancel()
	r := M{"系统": runtime.GOOS + " / " + runtime.GOARCH, "版本": Version, "存储": "正常", "浏览器": "未检测到支持的浏览器"}
	if err := g.store.db.PingContext(ctx); err != nil {
		r["存储"] = "不可用"
	}
	a := g.Snapshot()
	n := 0
	for _, acc := range a.Accounts {
		if eligible(acc) {
			n++
		}
	}
	r["可用账号"] = fmt.Sprintf("%d / %d", n, len(a.Accounts))
	if browser.Find() != "" || os.Getenv("GG_BROWSER") != "" {
		g.mu.Lock()
		svc := g.current
		g.mu.Unlock()
		var b *browser.Pool
		if svc == nil {
			b = &browser.Pool{}
			defer b.Close()
		} else {
			b = svc.pool
		}
		if err := b.Check(ctx); err != nil {
			r["浏览器"] = classify(err).Message
		} else {
			r["浏览器"] = b.BrowserName() + " · 可启动"
			if b.HandedOff() {
				r["启动方式"] = "浏览器子进程已接手"
			}
			if previous := b.PreviousFailure(); previous != "" {
				r["切换前的浏览器"] = previous
			}
		}
	}
	r["API 服务"] = "未运行"
	if g.Running() {
		r["API 服务"] = fmt.Sprintf("监听端口 %d", a.Options.Port)
	}
	if a.Paused {
		r["上游"] = "地区限制，已暂停"
	} else if g.Running() {
		r["上游"] = "等待请求"
		for _, v := range a.Accounts {
			if len(v.Models) > 0 {
				r["上游"] = "已获得模型目录"
				break
			}
		}
	}
	return r
}

func (g *Gateway) Admin(key string, assets http.Handler) http.Handler {
	return g.AdminWithPassword(&AdminPassword{value: key, source: "external"}, assets)
}

func (g *Gateway) AdminWithPassword(password *AdminPassword, assets http.Handler) http.Handler {
	policy := "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'; form-action 'self'"
	mux := http.NewServeMux()
	mux.Handle("/", assets)
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) {
		auth := adminCredential(r)
		if nativePanel(r) {
			auth = password.Current()
		}
		if !nativePanel(r) && !equal(auth, password.Current()) {
			respond(w, 401, M{"error": "管理密码无效"})
			return
		}
		if r.Method != "POST" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			respond(w, 405, M{"error": "请求格式无效"})
			return
		}
		var data json.RawMessage
		if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&data); e != nil {
			respond(w, 400, M{"error": "无效的管理请求"})
			return
		}
		var req M
		if json.Unmarshal(data, &req) != nil || req == nil {
			respond(w, 400, M{"error": "无效的管理请求"})
			return
		}
		var v any = M{"ok": true}
		var err error
		switch strings.TrimPrefix(r.URL.Path, "/admin/") {
		case "events":
			g.consoleStream(w, r, password, auth, req)
			return
		case "status":
			v = g.commandStatus()
		case "state":
			if cursor, ok := g.consoleCursor(req); ok {
				seq, mask, _ := g.store.updates.since(cursor)
				patch := g.stateParts(mask & allChanges)
				patch["revision"] = seq
				v = M{"changes": patch}
				break
			}
			status := g.state()
			status["adminPasswordSource"] = password.source
			if recoveryConsole(r) {
				status["recoveryConsole"] = true
			}
			if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				status["remoteConsole"] = !net.ParseIP(host).IsLoopback()
			}
			if fromTunnel(r) {
				status["remoteConsole"] = true
				status["viaTunnel"] = true
			}
			if !fromTunnel(r) && g.desktop.allowed(r) {
				if nativePanel(r) {
					status["browserLogin"] = M{"native": true}
				} else {
					status["browserLogin"] = M{"instance": g.desktop.instance, "address": g.desktop.probeAddress()}
				}
			}
			v = status
		case "password":
			if password.path == "" {
				respond(w, http.StatusForbidden, M{"error": "管理密码由外部配置指定，无法在控制台修改"})
				return
			}
			err = password.change(auth, str(req["password"]))
			if err == nil {
				g.store.updates.mark(accessChanged)
			}
		case "browser-login":
			if fromTunnel(r) {
				http.NotFound(w, r)
				return
			}
			g.browserLogin(w, r, req)
			return
		case "retry-web":
			if !nativePanel(r) && !recoveryConsole(r) {
				http.NotFound(w, r)
				return
			}
			err = g.retryWeb()
		case "start":
			err = g.Start()
		case "dismiss-setup":
			err = g.finishSetup()
		case "stop":
			g.Stop()
		case "resume":
			err = g.Resume()
		case "diagnose":
			v = g.diagnose(r.Context())
		case "updates":
			manual := req["manual"] == true
			g.mu.Lock()
			enabled := g.config.Options.AutoCheckUpdates
			g.mu.Unlock()
			if manual || enabled {
				v, err = g.releases.check(r.Context(), manual)
			}
		case "tunnel-retry":
			err = g.retryTunnel()
		case "tunnel-diagnose":
			v = g.diagnoseTunnel(r.Context())
		case "preferences":
			err = g.savePreferences(data)
			if conflict, ok := err.(restartRequired); ok {
				respond(w, http.StatusConflict, M{"error": conflict.Error(), "restartRun": string(conflict)})
				return
			}
		case "settings":
			o := g.Snapshot().Options
			before := o
			if json.Unmarshal(data, &o) != nil {
				err = errors.New("请检查设置值")
			} else {
				if g.Docker {
					o.Port = before.Port
					o.LAN = before.LAN
					o.MDNS, o.MDNSName = before.MDNS, before.MDNSName
					o.AdminPort, o.DualPort = before.AdminPort, before.DualPort
					o.IPv6 = before.IPv6
				}
				err = g.Configure(o)
			}
		case "account":
			err = g.editAccount(req)
		case "key":
			err = g.editKey(req)
		case "reveal":
			var value string
			value, err = g.checkKey(str(req["id"]))
			v = M{"value": value}
		case "quota":
			var q struct {
				Tiers LimitsByTier `json:"tiers"`
			}
			if json.Unmarshal(data, &q) != nil || q.Tiers == nil {
				err = errors.New("配额 JSON 格式无效")
			} else {
				err = g.setQuota(q.Tiers)
			}
		case "generate":
			v = M{"value": NewKey()}
		case "sizes":
			v = g.store.sizes()
		case "exportCapture":
			capture, readErr := g.store.detailContext(r.Context(), "captures", str(req["id"]))
			if readErr != nil {
				err = errors.New("记录已过期或不存在")
				break
			}
			if part, ok := req["part"].(float64); ok {
				index := int(part)
				if part != float64(index) || capture.RequestParts[index] == 0 {
					err = errors.New("完整请求已过期或不存在")
					break
				}
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				err = g.store.writePart(r.Context(), w, capture, index, false)
			} else {
				expandCapture(r.Context(), capture)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				err = g.store.exportCapture(r.Context(), w, capture)
			}
			if err != nil {
				panic(http.ErrAbortHandler)
			}
			return
		case "replay":
			v, err = g.replayCommand(r.Context(), req)
		case "records", "clear", "detail":
			kind := str(req["kind"])
			if kind != "logs" && kind != "calls" && kind != "captures" {
				err = errors.New("记录类型无效")
				break
			}
			switch r.URL.Path {
			case "/admin/records":
				started := time.Now()
				var result M
				if req["export"] == true {
					_, err = g.readRecords(r.Context(), kind, req, w)
					if err == nil {
						return
					}
					break
				}
				result, err = g.readRecords(r.Context(), kind, req, nil)
				if err == nil {
					result["queryMs"] = time.Since(started).Milliseconds()
					v = result
				}
			case "/admin/clear":
				if kind == "logs" && req["all"] != true {
					launch := str(req["launch"])
					if launch == "current" {
						launch = g.launch
					}
					err = g.store.clearLogLaunch(launch)
				} else {
					err = g.store.clear(kind)
					if kind == "captures" && err == nil {
						g.checkReplayRetention()
					}
				}
			case "/admin/detail":
				id := str(req["id"])
				if kind == "calls" {
					g.mu.Lock()
					live, ok := g.active[id]
					g.mu.Unlock()
					if ok {
						v = live
						break
					}
				}
				var record Event
				record, err = g.store.detailContext(r.Context(), kind, id)
				if err != nil {
					err = errors.New("记录已过期或不存在")
					break
				}
				v = record
				if kind == "captures" {
					v, err = captureDetail(r.Context(), record, req)
				}
			}
		default:
			respond(w, 404, M{"error": "找不到管理接口"})
			return
		}
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errConfigConflict) {
				status = http.StatusConflict
			}
			respond(w, status, M{"error": sanitize(err.Error())})
			return
		}
		respond(w, 200, v)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		csp := policy
		if g.desktop != nil && !nativePanel(r) {
			if addr := g.desktop.probeAddress(); addr != "" {
				csp += "; connect-src 'self' http://" + addr
			}
		}
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		compressible := r.URL.Path != "/admin/events" && r.URL.Path != "/admin/browser-login"
		if compressible {
			w.Header().Add("Vary", "Accept-Encoding")
			if r.Method != http.MethodHead && httpencoding.AcceptsGzip(r) {
				gw := &gzipResponseWriter{w: w}
				defer gw.abortCleanup()
				mux.ServeHTTP(gw, r)
				gw.finish()
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

const gzipMinBytes = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

func compressibleMediaType(ct string) bool {
	mime, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(ct)), ";")
	switch {
	case mime == "":
		return true
	case strings.HasPrefix(mime, "text/event-stream"):
		return false
	case strings.HasPrefix(mime, "text/"):
		return true
	case mime == "application/json", mime == "application/javascript", mime == "image/svg+xml":
		return true
	default:
		return false
	}
}

type gzipResponseWriter struct {
	w           http.ResponseWriter
	gz          *gzip.Writer
	buf         []byte
	status      int
	wroteHeader bool
	bypass      bool
}

func (g *gzipResponseWriter) Header() http.Header         { return g.w.Header() }
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.w }

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.status = code
	g.wroteHeader = true
	if code < 200 || code == http.StatusNoContent || code == http.StatusNotModified ||
		g.w.Header().Get("Content-Encoding") != "" || !compressibleMediaType(g.w.Header().Get("Content-Type")) {
		g.bypass = true
		g.w.WriteHeader(code)
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if g.bypass {
		return g.w.Write(p)
	}
	if g.gz != nil {
		return g.gz.Write(p)
	}
	if len(g.buf)+len(p) < gzipMinBytes {
		g.buf = append(g.buf, p...)
		return len(p), nil
	}
	h := g.w.Header()
	if h.Get("Content-Type") == "" {
		sample := append(append([]byte(nil), g.buf...), p[:min(len(p), 512)]...)
		h.Set("Content-Type", http.DetectContentType(sample))
	}
	if h.Get("Content-Encoding") != "" || !compressibleMediaType(h.Get("Content-Type")) {
		g.bypass = true
		g.w.WriteHeader(g.status)
		if len(g.buf) > 0 {
			if _, err := g.w.Write(g.buf); err != nil {
				return 0, err
			}
			g.buf = nil
		}
		return g.w.Write(p)
	}
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	g.w.WriteHeader(g.status)
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(g.w)
	g.gz = gz
	if len(g.buf) > 0 {
		if _, err := gz.Write(g.buf); err != nil {
			return 0, err
		}
		g.buf = nil
	}
	return gz.Write(p)
}

func (g *gzipResponseWriter) finish() {
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
		return
	}
	if !g.bypass && (g.wroteHeader || len(g.buf) > 0) {
		if g.status == 0 {
			g.status = http.StatusOK
		}
		g.w.WriteHeader(g.status)
		if len(g.buf) > 0 {
			_, _ = g.w.Write(g.buf)
			g.buf = nil
		}
	}
}

func (g *gzipResponseWriter) abortCleanup() {
	if g.gz != nil {
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
	}
}
