// Package browser runs a local, credential-free signing page in a dedicated
// disposable Chromium profile. All document responses come from embedded data.
package browser

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browserproc"
	"github.com/gorilla/websocket"
)

//go:embed bridge.js
var bridge string

//go:embed host.js
var hostJS string

type obj = map[string]any

var unavailable = errors.New("找不到浏览器，请安装 Chrome、Edge 或 Chromium Headless Shell")

type rpcResult struct {
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Session string `json:"sessionId"`
	Params  struct {
		Name, SessionID, FrameID, LoaderID string
		ID                                 string `json:"requestId"`
		ResourceType                       string `json:"resourceType"`
		Request                            struct {
			URL string `json:"url"`
		} `json:"request"`
	} `json:"params"`
	Result json.RawMessage     `json:"result"`
	Error  *struct{ Code int } `json:"error"`
}

// A canceled target creation can still succeed in the browser. The reader
// keeps its reply handler until it receives the ID and can close that tab.
type rpcWaiter struct {
	reply     chan rpcResult
	abandoned chan struct{}
}

type process struct {
	startedWith launchInfo
	child       *browserproc.Child
	ws          *websocket.Conn
	pipe        net.Conn
	tabs        sync.Map // flattened CDP session ID -> *tab
	spare       *tab     // startup tab, protected by slotMu
	ua          string
	send        sync.Mutex
	seq         atomic.Int64
	waiting     sync.Map
	done        chan struct{}

	once      sync.Once
	slotMu    sync.Mutex
	idleSlots []string
}

// Browser.close runs on the browser connection, not the page session. The
// reader signals done before calling close, so a remote disconnect cannot
// deadlock the graceful shutdown path.
func (p *process) close() {
	p.once.Do(func() {
		select {
		case <-p.done:
		default:
			if (p.pipe != nil || p.ws != nil) && p.send.TryLock() {
				err := p.writeLocked(obj{"id": p.seq.Add(1), "method": "Browser.close"}, 300*time.Millisecond)
				p.send.Unlock()
				if err == nil {
					select {
					case <-p.done:
					case <-time.After(time.Second):
					}
				}
			}
		}
		if p.ws != nil {
			_ = p.ws.Close()
		}
		if p.pipe != nil {
			_ = p.pipe.Close()
		}
		if p.child != nil {
			p.child.Stop(400 * time.Millisecond)
		}
	})
}
func (p *process) write(id int64, session, method string, params obj) error {
	msg := obj{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if session != "" {
		msg["sessionId"] = session
	}
	p.send.Lock()
	defer p.send.Unlock()
	return p.writeLocked(msg, 5*time.Second)
}
func (p *process) writeLocked(msg obj, timeout time.Duration) error {
	if p.pipe != nil {
		raw, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		_ = p.pipe.SetWriteDeadline(time.Now().Add(timeout))
		_, err = p.pipe.Write(append(raw, 0))
		return err
	}
	_ = p.ws.SetWriteDeadline(time.Now().Add(timeout))
	return p.ws.WriteJSON(msg)
}
func (p *process) read() {
	defer p.close()
	defer p.waiting.Clear()
	defer p.tabs.Clear()
	defer close(p.done)
	var pipe *bufio.Scanner
	if p.pipe != nil {
		pipe = bufio.NewScanner(p.pipe)
		pipe.Buffer(make([]byte, 65536), 8<<20)
		pipe.Split(splitFrame)
	}
	for {
		var r rpcResult
		if pipe != nil {
			if !pipe.Scan() || json.Unmarshal(pipe.Bytes(), &r) != nil {
				return
			}
		} else if p.ws.ReadJSON(&r) != nil {
			return
		}
		if r.ID != 0 {
			if v, ok := p.waiting.LoadAndDelete(r.ID); ok {
				w := v.(rpcWaiter)
				select {
				case w.reply <- r:
				case <-w.abandoned:
					var target struct{ TargetID string }
					if json.Unmarshal(r.Result, &target) == nil && target.TargetID != "" {
						go p.closeTarget(target.TargetID)
					}
				}
			}
			continue
		}
		if r.Method == "Fetch.requestPaused" {
			if p.respondToFetch(r) != nil {
				return
			}
		} else {
			p.handleTabEvent(&r)
		}
	}
}

var disconnected = errors.New("浏览器进程已退出")

func (p *process) call(ctx context.Context, sid, method string, params obj, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var closed <-chan struct{}
	if sid != "" {
		t := p.tab(sid)
		if t == nil {
			return errTabClosed
		}
		closed = t.done
	}
	select {
	case <-p.done:
		return disconnected
	default:
	}
	id := p.seq.Add(1)
	w := rpcWaiter{reply: make(chan rpcResult, 1)}
	if method == "Target.createTarget" {
		// Transfer ownership of the new ID only if the caller is still waiting.
		w.reply = make(chan rpcResult)
		w.abandoned = make(chan struct{})
		defer close(w.abandoned)
	} else {
		defer p.waiting.Delete(id)
	}
	p.waiting.Store(id, w)
	if p.write(id, sid, method, params) != nil {
		p.waiting.Delete(id)
		p.close()
		return disconnected
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.done:
		return disconnected
	case <-closed:
		return errTabClosed
	case r := <-w.reply:
		if r.Error != nil {
			return fmt.Errorf("浏览器操作 %s 失败（CDP %d）", method, r.Error.Code)
		}
		if out != nil {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	}
}
func (t *tab) eval(ctx context.Context, expr string, out any) error {
	var reply struct {
		Result           struct{ Value json.RawMessage }
		ExceptionDetails *struct{ Exception struct{ Description string } }
	}
	args := obj{"expression": expr, "awaitPromise": true, "returnByValue": true}
	if t.world != 0 {
		args["contextId"] = t.world
	}
	if err := t.call(ctx, "Runtime.evaluate", args, &reply); err != nil {
		return err
	}
	if reply.ExceptionDetails != nil {
		return scriptFailure(reply.ExceptionDetails.Exception.Description)
	}
	if out != nil {
		return json.Unmarshal(reply.Result.Value, out)
	}
	return nil
}
func splitFrame(data []byte, eof bool) (int, []byte, error) {
	for i, c := range data {
		if c == 0 {
			return i + 1, data[:i], nil
		}
	}
	return 0, nil, nil
}
func start(ctx context.Context) (*process, error) {
	return startPreferred(ctx, "")
}

func startPreferred(ctx context.Context, preferred string) (*process, error) {
	if sock := os.Getenv("GG_RENDERER_SOCKET"); sock != "" {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
		if err != nil {
			return nil, errors.New("无法连接签名容器，请检查 renderer 状态")
		}
		return initialize(ctx, &process{pipe: conn, done: make(chan struct{}), startedWith: launchInfo{bin: "chromium-headless-shell"}})
	}
	return tryBrowsers(ctx, candidates(false), preferred, func(ctx context.Context, bin string) (*process, error) {
		p, err := launch(ctx, bin)
		if err != nil {
			return nil, err
		}
		return initialize(ctx, p)
	})
}

func initialize(ctx context.Context, p *process) (*process, error) {
	go p.read()
	first, err := p.newTab(ctx)
	if err != nil {
		p.close()
		return nil, err
	}
	p.ua = first.ua
	p.spare = first
	return p, nil
}
func expr(fn string, args ...any) string {
	data, _ := json.Marshal(args)
	return fn + "(..." + string(data) + ")"
}

// Pool locks only process startup and retirement. Each account owns its own
// Slot and serializes its own work. Other accounts may issue RPCs concurrently.
type Pool struct {
	// OnLaunch receives only locally generated diagnostics, outside the pool lock.
	OnLaunch func(level, message string)
	selected atomic.Pointer[launchInfo]
	failedAt time.Time
	failure  error
	agent    atomic.Value // last verified browser UA, retained across idle shutdown
	mu       sync.Mutex
	p        *process
	last     time.Time
	active   int
	closing  bool
}

func (b *Pool) enter(ctx context.Context) (*process, error) {
	queued := time.Now()
	var level, notice string
	defer func() {
		if notice != "" && b.OnLaunch != nil {
			b.OnLaunch(level, notice)
		}
	}()
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if b.closing {
		return nil, context.Canceled
	}
	if b.p != nil {
		select {
		case <-b.p.done:
			b.p = nil
		default:
		}
	}
	if b.p == nil {
		// All accounts warming up at once share a launch attempt. A later
		// manual retry still gets a fresh attempt, with no cooldown.
		if b.failure != nil && queued.Before(b.failedAt) {
			return nil, b.failure
		}
		var preferred string
		if prev := b.selected.Load(); prev != nil {
			preferred = prev.bin
		}
		child, cancel := context.WithTimeout(ctx, StartupTimeout())
		defer cancel()
		p, err := startPreferred(child, preferred)
		if err != nil {
			if ctx.Err() == nil {
				b.failure, b.failedAt = err, time.Now()
			}
			return nil, err
		}
		b.failure = nil
		b.p = p
		info := p.startedWith
		info.handoff = p.child != nil && p.child.LauncherStatus() == browserproc.JobHasChildren
		b.selected.Store(&info)
		if info.previous != "" {
			level = "WARN"
			notice = info.previous + "，已改用 " + browserName(info.bin)
		}
		if info.handoff {
			if notice == "" {
				level = "INFO"
				notice = browserName(info.bin)
			}
			notice += " 启动器已退出，浏览器子进程已就绪"
		}
		b.agent.Store(p.ua)
	}
	b.active++
	return b.p, nil
}
func (b *Pool) leave() { b.mu.Lock(); b.last = time.Now(); b.active--; b.mu.Unlock() }
func (b *Pool) Idle(since time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.p != nil && b.active == 0 && time.Since(b.last) >= since {
		b.p.close()
		b.p = nil
	}
}
func (b *Pool) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closing = true
	if b.p != nil {
		b.p.close()
		b.p = nil
	}
}
func validAgent(ua string) bool {
	if len(ua) == 0 || len(ua) > 1024 {
		return false
	}
	for _, ch := range ua {
		if ch < 0x20 || ch > 0x7e {
			return false
		}
	}
	return true
}

func (b *Pool) UserAgent(ctx context.Context) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if ua, ok := b.agent.Load().(string); ok {
		return ua, nil
	}
	p, err := b.enter(ctx)
	if err != nil {
		return "", err
	}
	defer b.leave()
	return p.ua, nil
}

func (b *Pool) Check(ctx context.Context) error {
	_, err := b.enter(ctx)
	if err == nil {
		b.leave()
	}
	return err
}

type Slot struct {
	AuthUser int
	p        *process
	id       string
	layout   *pageLayout
}

type pageLayout struct {
	Width, Height, Editor, Child int
	Top                          bool
	WebDriver                    *bool
}

// LayoutSummary is read only by the owning session while it holds its gate.
func (s *Slot) LayoutSummary() string {
	l := s.layout
	if l == nil {
		return ""
	}
	status := "未检测到"
	switch l.Child {
	case 1:
		status = "加载中"
	case 2:
		status = "已加载"
	}
	driver := "unknown"
	if l.WebDriver != nil {
		driver = fmt.Sprint(*l.WebDriver)
	}
	return fmt.Sprintf("topLevel=%t webdriver=%s viewport=%d×%d editorWidth=%d bscframe=%s", l.Top, driver, l.Width, l.Height, l.Editor, status)
}

// Ready is called with the owning session's gate held.
func (s *Slot) Ready() bool {
	p := s.p
	if p == nil || p.tab(s.id) == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
	}
	p.slotMu.Lock()
	defer p.slotMu.Unlock()
	for _, id := range p.idleSlots {
		if id == s.id {
			return true
		}
	}
	return false
}

// Slots are owned by one account at a time. Only idle slots are eligible
// for eviction. A transient burst can run in parallel without retaining a
// separate JS VM per imported account for the rest of the process lifetime.
const maxIdleSlots = 3

func (p *process) claim(id string) bool {
	p.slotMu.Lock()
	defer p.slotMu.Unlock()
	for i, key := range p.idleSlots {
		if key == id {
			p.idleSlots = append(p.idleSlots[:i], p.idleSlots[i+1:]...)
			return true
		}
	}
	return false
}

func (p *process) returnSlot(id string) string {
	p.slotMu.Lock()
	defer p.slotMu.Unlock()
	// A tab may have detached just after its final response was delivered.
	// Never let a dead entry evict a healthy idle page.
	if p.tab(id) == nil {
		return ""
	}
	p.idleSlots = append(p.idleSlots, id)
	if len(p.idleSlots) <= maxIdleSlots {
		return ""
	}
	oldest := p.idleSlots[0]
	p.idleSlots = p.idleSlots[1:]
	return oldest
}

func (s *Slot) Release() {
	if s.p == nil {
		return
	}
	p, id := s.p, s.id
	s.p = nil
	s.id = ""
	s.layout = nil
	p.dispose(id)
}
func (p *process) dispose(id string) {
	if t := p.tab(id); t != nil {
		t.close()
	}
}

func validSnapshot(value, digest, sample string) bool {
	if digest == "" && sample == "" {
		return value != ""
	}
	return strings.HasPrefix(value, "!")
}

func (b *Pool) Sign(ctx context.Context, s *Slot, digest, sample string, prepare func() (map[string]any, error)) (string, error) {
	started := time.Now()
	p, err := b.enter(ctx)
	if err != nil {
		return "", atStage("启动签名浏览器", started, err)
	}
	defer b.leave()
	var t *tab
	if s.p == p && p.claim(s.id) {
		t = p.tab(s.id)
	}
	if t == nil {
		s.Release()
		params, e := prepare()
		if e != nil {
			return "", e
		}
		started = time.Now()
		t, e = p.openSigner(ctx, s.AuthUser)
		if e != nil {
			return "", atStage("加载签名页", started, e)
		}
		s.id, s.p = t.session, p
		started = time.Now()
		if e = t.eval(ctx, expr("invokeSlot", "install", params), nil); e != nil {
			failure := atStage("WAA VM 初始化", started, e)
			s.Release()
			return "", failure
		}
	}
	var result struct {
		Proof  string
		Layout *pageLayout
	}
	stage := "WAA 签名计算"
	if digest == "" && sample == "" {
		stage = "WAA 续签快照计算"
	}
	started = time.Now()
	if err = t.eval(ctx, expr("signSlot", obj{"digest": digest, "promptSample": sample}), &result); err != nil {
		failure := atStage(stage, started, err)
		s.Release()
		return "", failure
	}
	// Only renewal requests omit both the digest and the prompt sample.
	if !validSnapshot(result.Proof, digest, sample) {
		failure := atStage(stage, started, errors.New("WAA 签名结果无效"))
		s.Release()
		return "", failure
	}
	s.layout = result.Layout
	if old := p.returnSlot(s.id); old != "" {
		p.dispose(old)
	}
	return result.Proof, nil
}

func launch(ctx context.Context, bin string) (*process, error) {
	dir, err := os.MkdirTemp("", "gggateway-browser-")
	if err != nil {
		return nil, launchSystemError("无法创建浏览器临时目录", err)
	}
	cmd := exec.Command(bin, browserArgs(bin, dir)...)
	// The renderer has no use for the gateway's encryption keys or proxy.
	for _, env := range os.Environ() {
		k, _, _ := strings.Cut(env, "=")
		if k = strings.ToUpper(k); !strings.HasPrefix(k, "GG_") && !strings.HasSuffix(k, "_PROXY") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	var startup startupLog
	cmd.Stderr = &startup
	child, err := browserproc.StartBrowser(cmd, dir)
	if err != nil {
		return nil, launchSystemError("无法创建或管理浏览器进程", err)
	}
	p := &process{child: child, done: make(chan struct{})}
	ok := false
	defer func() {
		if !ok {
			p.close()
		}
	}()
	tick := time.NewTicker(60 * time.Millisecond)
	defer tick.Stop()
	started := time.Now()
	stage := "等待调试端口"
	for p.ws == nil {
		select {
		case <-ctx.Done():
			if child.LauncherStatus() == browserproc.JobHasChildren {
				stage = "启动进程已退出（退出码 0），子进程" + stage
			}
			return nil, atStage(stage, started, ctx.Err())
		case <-child.Done():
			err := startup.exited(cmd.ProcessState, stage)
			switch child.LauncherStatus() {
			case browserproc.JobEmpty:
				return nil, fmt.Errorf("%w，进程组已空", err)
			case browserproc.JobQueryFailed:
				return nil, fmt.Errorf("%w，无法确认子进程状态", err)
			case browserproc.ChildrenExited:
				return nil, fmt.Errorf("%w，子进程也已退出", err)
			}
			return nil, err
		case <-tick.C:
		}
		raw, readErr := os.ReadFile(filepath.Join(dir, "DevToolsActivePort"))
		if readErr != nil {
			if !os.IsNotExist(readErr) {
				stage = "读取调试端口文件"
			}
			continue
		}
		stage = "解析调试端口文件"
		lines := strings.Fields(string(raw))
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "/devtools/browser/") {
			continue
		}
		port, err := strconv.ParseUint(lines[0], 10, 16)
		if err != nil || port == 0 {
			continue
		}
		stage = "连接本机调试端口"
		dial := websocket.Dialer{HandshakeTimeout: time.Second}
		ws, _, err := dial.DialContext(ctx, "ws://"+net.JoinHostPort("127.0.0.1", lines[0])+lines[1], nil)
		if err == nil {
			p.ws = ws
		}
	}
	child.Connected()
	p.ws.SetReadLimit(8 << 20)

	ok = true
	return p, nil
}
