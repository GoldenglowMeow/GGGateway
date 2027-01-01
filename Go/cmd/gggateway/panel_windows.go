package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
	"github.com/GoldenglowMeow/GGGateway/Go/web"
	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

const (
	panelOpen = 0x8002 + iota
	panelReply
	panelError
	panelReady
	panelConfirmClose
	panelRetry
	panelLogin
	panelRequestClose
)
const panelClass = "GGGatewayControlPanel"

var postPanelMessage = user32.NewProc("PostMessageW")

type panelPacket struct {
	generation uintptr
	data       []byte
}
type panelUI struct {
	ctx                               context.Context
	boot                              panelBoot
	report                            func(string, string)
	mappedDir                         string
	retryQueued, filtered, testHidden bool
	comErr                            error
	mode                              string
	profile                           string
	http, admin                       http.Handler
	password                          func() string
	ready                             chan struct{}
	tray, instance                    uintptr // published by closing ready
	replies                           chan panelPacket

	// The rest of the state belongs to the tray's COM apartment.
	registered, comReady, shown, closing bool
	disposing                            bool
	exitCheck                            panelCloseCheck
	hwnd, generation                     uintptr
	caption                              panelCaption
	bg                                   uint32
	dark                                 bool
	env                                  *webInterface[panelEnvironmentTable]
	controller                           *webInterface[controllerTable]
	view                                 *webInterface[viewTable]
	callbacks                            []*loginCallback
	events                               []panelEvent
	createTable, probeTable              *loginCallback
	pending                              map[*loginCallback]uintptr
	bridge                               *panelBridge
	fallbackServer                       *http.Server
	fallbackBase                         string
	recovering                           bool
	runtimeReady                         atomic.Bool
}
type panelEvent struct {
	add      func(*viewTable) webMethod
	callback *loginCallback
}

func newPanel(ctx context.Context, dir string, admin http.Handler, password func() string) *panelUI {
	profile, _ := filepath.Abs(filepath.Join(dir, "PanelWebView"))
	ui := &panelUI{ctx: ctx, profile: profile, http: admin, admin: gateway.PanelHandler(admin), password: password, ready: make(chan struct{}), replies: make(chan panelPacket, 32), pending: make(map[*loginCallback]uintptr)}
	ui.runtimeReady.Store(loginAvailable(ctx))
	return ui
}

func (ui *panelUI) canLogin() bool { return ui.runtimeReady.Load() }

// The runtime can be installed or removed while the tray stays running.
// Only a successful probe without a version justifies a download prompt.
func (ui *panelUI) recordRuntimeVersion(version string, err error) (missing bool) {
	available := webViewAvailable(version, err)
	ui.runtimeReady.Store(available)
	return err == nil && !available
}

func (ui *panelUI) attach(hwnd, instance uintptr) {
	ui.tray, ui.instance = hwnd, instance
	close(ui.ready)
}
func (ui *panelUI) open() {
	select {
	case <-ui.ctx.Done():
		return
	case <-ui.ready:
	}
	postPanelMessage.Call(ui.tray, panelOpen, 0, 0)
}

// NewCallback cannot be freed. Register exactly one set for the process,
// including when the user repeatedly closes and reopens the panel.
func (ui *panelUI) register() bool {
	if ui.registered {
		return true
	}
	wc := wndClass{callback: windows.NewCallback(ui.wndProc), instance: ui.instance, name: wide(panelClass), icon: appIcon(ui.instance, 32)}
	wc.cursor, _, _ = user32.NewProc("LoadCursorW").Call(0, 32512)
	if ok, _, _ := user32.NewProc("RegisterClassW").Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		return false
	}
	webCallback(&ui.callbacks, "6c4819f3-c9b7-4260-8127-c9f5bde7f68c", ui.created)
	ui.createTable = ui.callbacks[0]
	webCallback(&ui.callbacks, "49511172-cc67-4bca-9923-137112f4c4cc", ui.probed)
	ui.probeTable = ui.callbacks[1]
	bind := func(get func(*viewTable) webMethod, iid string, invoke any) {
		ui.events = append(ui.events, panelEvent{get, webCallback(&ui.callbacks, iid, invoke)})
	}
	bind(func(t *viewTable) webMethod { return t.addNavigationStarting }, "9adbe429-f36d-432b-9ddc-f8881fbd76e3", ui.starting)
	bind(func(t *viewTable) webMethod { return t.addNavigationCompleted }, "d33a35bf-1c49-4f98-93ab-006e0533fe1c", ui.completed)
	bind(func(t *viewTable) webMethod { return t.addNewWindowRequested }, "d4c185fe-c81c-4989-97af-2d3fa7ab5651", ui.popup)
	bind(func(t *viewTable) webMethod { return t.addWebResourceRequested }, "ab00b74c-15f1-4646-80e8-e76341d25d71", ui.resource)
	bind(func(t *viewTable) webMethod { return t.addWebMessageReceived }, "57213f19-00e6-49fa-8e07-898ea01ecbd2", ui.message)
	bind(func(t *viewTable) webMethod { return t.addProcessFailed }, "79e0aea4-990b-42d9-aa1d-0fcc2e5bc7f1", ui.failed)
	ui.registered = true
	return true
}

func (ui *panelUI) show() {
	if ui.closing || ui.disposing || ui.ctx.Err() != nil || ui.recovering {
		return
	}
	if ui.hwnd != 0 {
		if iconic, _, _ := user32.NewProc("IsIconic").Call(ui.hwnd); iconic != 0 {
			user32.NewProc("ShowWindow").Call(ui.hwnd, windows.SW_RESTORE)
		}
		setForeground.Call(ui.hwnd)
		return
	}
	ui.boot.begin("初始化窗口")
	if !ui.comReady {
		ui.boot.fault = systemError("初始化 COM", ui.comErr)
		ui.fallback()
		return
	}
	if ui.recordRuntimeVersion(webviewloader.GetAvailableCoreWebView2BrowserVersionString("")) {
		ui.boot.fault = "未检测到 WebView2 运行时"
		ui.recover(true)
		return
	}
	if !ui.register() {
		ui.boot.fault = "无法注册窗口"
		ui.fallback()
		return
	}
	area := loginWorkArea()
	var createErr error
	ui.hwnd, _, createErr = user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(wide(panelClass))), uintptr(unsafe.Pointer(wide("GG Gateway"))), 0x02cf0000, uintptr(area.Left), uintptr(area.Top), 600, 400, 0, 0, ui.instance, 0)
	if ui.hwnd == 0 {
		ui.boot.fault = systemError("创建窗口", createErr)
		ui.fallback()
		return
	}
	ui.generation++
	dpi := windowDPI(ui.hwnd)
	setWindowIcons(ui.hwnd, ui.instance, dpi)
	ui.caption.attach(ui.hwnd, ui.instance)
	width, height := int(area.Right-area.Left), int(area.Bottom-area.Top)
	w, h := min(width*93/100, dp(dpi, 1360)), min(height*93/100, dp(dpi, 892))
	x, y := int(area.Left)+(width-w)/2, int(area.Top)+(height-h)/2
	setWindowPos.Call(ui.hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), noZOrder|noActivate|frameChanged)
	ui.layout()
	ui.setTheme(ui.initialDark(), "")
	// Do not wait for a hidden renderer to start before making its parent
	// visible. The first paint uses the last selected desktop appearance.
	if !ui.testHidden {
		showAppWindow(ui.hwnd)
	}
	ui.boot.progress("等待 WebView2 环境")
	user32.NewProc("SetTimer").Call(ui.hwnd, 1, 20000, 0)
	if err := webviewloader.CreateCoreWebView2EnvironmentWithOptions(&panelEnvironment{ui, ui.generation},
		webviewloader.WithUserDataFolder(ui.profile),
		webviewloader.WithAllowSingleSignOnUsingOSPrimaryAccount(false)); err != nil {
		ui.fail(systemError("创建 WebView2 环境", err))
	}
}

type panelEnvironment struct {
	ui         *panelUI
	generation uintptr
}

func (e *panelEnvironment) EnvironmentCompleted(code webviewloader.HRESULT, env *webviewloader.ICoreWebView2Environment) webviewloader.HRESULT {
	ui := e.ui
	if e.generation != ui.generation || ui.hwnd == 0 {
		return 0
	}
	if code < 0 || env == nil {
		ui.failHR("初始化 WebView2 环境", uintptr(code))
		return 0
	}
	ui.runtimeReady.Store(true)
	ui.pruneCallbacks()
	ui.env = (*webInterface[panelEnvironmentTable])(unsafe.Pointer(env))
	ui.env.vtbl.addRef.call(ui.env.addr())
	cb := &loginCallback{table: ui.createTable.table, iid: ui.createTable.iid}
	cb.refs.Store(1)
	ui.pending[cb] = ui.generation
	ui.boot.progress("等待 WebView2 控件")
	if hr := ui.env.vtbl.createController.call(ui.env.addr(), ui.hwnd, uintptr(unsafe.Pointer(cb))); int32(hr) < 0 {
		delete(ui.pending, cb)
		ui.failHR("创建 WebView2 控件", hr)
	}
	return 0
}

func (ui *panelUI) created(cb *loginCallback, code uintptr, ctrl *webInterface[controllerTable]) uintptr {
	generation := ui.pending[cb]
	ui.pending[cb] = 0
	if ui.hwnd == 0 || ui.generation != generation {
		// The callback only borrows ctrl. With no AddRef or event handlers
		// the loader's final release closes it after this callback returns.
		return 0
	}
	if int32(code) < 0 || ctrl == nil {
		return ui.failHR("初始化 WebView2 控件", code)
	}
	ui.controller = ctrl
	ctrl.vtbl.addRef.call(ctrl.addr())
	if hr := ctrl.vtbl.getView.call(ctrl.addr(), uintptr(unsafe.Pointer(&ui.view))); int32(hr) < 0 || ui.view == nil {
		return ui.failHR("获取 WebView2 视图", hr)
	}
	view := ui.view
	var settings *webInterface[settingsTable]
	if hr := view.vtbl.getSettings.call(view.addr(), uintptr(unsafe.Pointer(&settings))); int32(hr) < 0 || settings == nil {
		return ui.failHR("获取 WebView2 设置", hr)
	}
	defer settings.vtbl.release.call(settings.addr())
	if hr := settings.vtbl.putWebMessageEnabled.call(settings.addr(), 1); int32(hr) < 0 {
		return ui.failHR("启用页面通信", hr)
	}
	settings.vtbl.putHostObjectsAllowed.call(settings.addr(), 0)
	settings.vtbl.putDevToolsEnabled.call(settings.addr(), 0)
	var advanced *webInterface[settings4Table]
	id := loginGUID("cb56846c-4168-4d53-b04f-03b6d6796ff2")
	settings.vtbl.queryInterface.call(settings.addr(), uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&advanced)))
	if advanced != nil {
		advanced.vtbl.putPasswordAutosave.call(advanced.addr(), 0)
		advanced.vtbl.putAutofill.call(advanced.addr(), 0)
		advanced.vtbl.release.call(advanced.addr())
	}
	for i, event := range ui.events {
		var token int64
		if hr := event.add(view.vtbl).call(view.addr(), uintptr(unsafe.Pointer(event.callback)), uintptr(unsafe.Pointer(&token))); int32(hr) < 0 {
			return ui.failHR(fmt.Sprintf("注册窗口事件 %d", i+1), hr)
		}
	}
	ui.setTheme(ui.dark, "")
	ui.layout()
	if hr := ctrl.vtbl.putVisible.call(ctrl.addr(), 1); int32(hr) < 0 {
		return ui.failHR("显示面板控件", hr)
	}
	ui.boot.progress("等待本地页面导航")
	if hr := view.vtbl.addResourceFilter.call(view.addr(), uintptr(unsafe.Pointer(wide("*"))), 0); int32(hr) < 0 {
		return ui.retry(fmt.Sprintf("注册本地资源处理器 · 0x%08X", uint32(hr)))
	}
	ui.filtered = true
	user32.NewProc("SetTimer").Call(ui.hwnd, 1, 10000, 0)
	user32.NewProc("SetTimer").Call(ui.hwnd, 4, 1500, 0)
	user32.NewProc("SetTimer").Call(ui.hwnd, 3, 3000, 0)
	if hr := view.vtbl.navigate.call(view.addr(), uintptr(unsafe.Pointer(wide(panelURL)))); int32(hr) < 0 {
		return ui.retry(fmt.Sprintf("打开本地页面 · 0x%08X", uint32(hr)))
	}
	return 0
}

func systemError(step string, err error) string {
	var code windows.Errno
	if errors.As(err, &code) && code != 0 {
		return fmt.Sprintf("%s · 0x%08X", step, uint32(code))
	}
	return step + "失败"
}
func (ui *panelUI) failHR(step string, hr uintptr) uintptr {
	return ui.fail(fmt.Sprintf("%s · 0x%08X", step, uint32(hr)))
}
func (ui *panelUI) fail(reason string) uintptr {
	if ui.boot.fault == "" {
		ui.boot.fault = reason
	}
	// Never close a controller or run a modal dialog inside a WebView2 callback.
	postPanelMessage.Call(ui.tray, panelError, ui.generation, 0)
	return 0
}
func (ui *panelUI) failed(_ *loginCallback, view *webInterface[viewTable], args *webInterface[processFailureTable]) uintptr {
	var kind int32
	if ui.sameView(view) && int32(args.vtbl.getKind.call(args.addr(), uintptr(unsafe.Pointer(&kind)))) >= 0 && kind <= 1 {
		return ui.fail(fmt.Sprintf("浏览器进程异常退出 · 类型 %d", kind))
	}
	return 0
}

func (ui *panelUI) requestClose(quit func()) {
	if ui.closing || ui.ctx.Err() != nil {
		return
	}
	if !ui.shown || ui.view == nil || ui.hwnd == 0 {
		if quit != nil {
			quit()
		} else {
			ui.close()
		}
		return
	}
	id, send := ui.exitCheck.begin(quit)
	if !send {
		return
	}
	// IDs 1–4 belong to the initial document. Use a new timer per query so
	// a late timeout or renderer reply cannot dismiss the next draft.
	request := wide(fmt.Sprintf(`{"op":"closeQuery","id":"%d"}`, id))
	if int32(ui.view.vtbl.postWebMessageAsJSON.call(ui.view.addr(), uintptr(unsafe.Pointer(request)))) >= 0 {
		if ok, _, _ := user32.NewProc("SetTimer").Call(ui.hwnd, id, 1500, 0); ok != 0 {
			return
		}
	}
	ui.confirmClose(id, true)
}

func (ui *panelUI) confirmClose(id uintptr, dirty bool) {
	if !ui.exitCheck.waiting(id) {
		return
	}
	user32.NewProc("KillTimer").Call(ui.hwnd, id)
	ui.exitCheck.resolve(id, dirty, func(quit bool) bool {
		ui.show()
		message := "关闭面板可能会丢失尚未保存的更改。确定关闭吗？"
		if quit {
			message = "退出将停止服务，尚未保存的更改可能会丢失。确定退出 GG Gateway 吗？"
		}
		answer, _ := windows.MessageBox(windows.HWND(ui.hwnd), wide(message), wide("GG Gateway"), windows.MB_ICONWARNING|windows.MB_YESNO|windows.MB_DEFBUTTON2)
		return answer == 6
	}, ui.close)
}

// An abandoned operation may release its callback without invoking it. Keep
// old callbacks rooted until only the Go owner's reference remains.
func (ui *panelUI) pruneCallbacks() {
	for cb, gen := range ui.pending {
		if gen != ui.generation && cb.refs.Load() == 1 {
			delete(ui.pending, cb)
		}
	}
}

func (ui *panelUI) close() {
	if ui.disposing {
		return
	}
	ui.disposing = true
	defer func() { ui.disposing = false }()

	// Native teardown may synchronously send messages to the parent.
	// Invalidate the whole window before destroying even its first child.
	hwnd, view, ctrl, env := ui.hwnd, ui.view, ui.controller, ui.env
	ui.hwnd, ui.view, ui.controller, ui.env = 0, nil, nil, nil
	ui.shown = false
	ui.generation++
	ui.exitCheck.reset()
	if ui.bridge != nil {
		ui.bridge.close()
		ui.bridge = nil
	}
	ui.caption.close()
	releaseWebView(ctrl, view)
	if env != nil {
		env.vtbl.release.call(env.addr())
	}
	ui.pruneCallbacks()
	if hwnd != 0 {
		user32.NewProc("DestroyWindow").Call(hwnd)
	}
	if ui.mappedDir != "" {
		_ = os.RemoveAll(ui.mappedDir)
		ui.mappedDir = ""
	}
	ui.retryQueued, ui.filtered = false, false
}
func (ui *panelUI) shutdown() {
	if ui.closing {
		return
	}
	ui.closing = true
	ui.close()
	if ui.fallbackServer != nil {
		_ = ui.fallbackServer.Close()
	}
}

func (ui *panelUI) fallback() {
	ui.recover(false)
}

func (ui *panelUI) recover(missing bool) {
	if ui.recovering {
		return
	}
	ui.recovering = true
	defer func() { ui.recovering = false }()
	detail := ui.boot.detail()
	if ui.boot.attempt != "" {
		detail = ui.boot.attempt + "\n备用加载 · " + detail
	}
	ui.close()
	if ui.report != nil {
		ui.report("WARN", "打开失败 · "+detail)
	}
	downloading := false
	for !ui.closing && ui.ctx.Err() == nil {
		action := askPanelRecovery(ui.tray, panelRecovery(missing, downloading, detail))
		if ui.closing || ui.ctx.Err() != nil {
			return
		}
		switch action {
		case recoveryDownload:
			downloading = true
			go openURL(webViewDownload)
		case recoveryRetry:
			// Queue a new attempt once the previous dialog has unwound.
			postPanelMessage.Call(ui.tray, panelOpen, 0, 0)
			return
		case recoveryBrowser:
			ui.openTemporaryBrowser()
			return
		default:
			return
		}
	}
}

// Only an explicit user choice creates this temporary loopback listener.
func (ui *panelUI) openTemporaryBrowser() {
	if ui.fallbackServer == nil {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			windows.MessageBox(0, wide("无法监听本机临时端口，未能打开临时控制台。"), wide("GG Gateway"), windows.MB_ICONERROR)
			return
		}
		srv := &http.Server{Handler: gateway.RecoveryHandler(ui.http), ReadHeaderTimeout: 8 * time.Second, IdleTimeout: 60 * time.Second, ReadTimeout: 90 * time.Second, MaxHeaderBytes: 65536}
		ui.fallbackServer = srv
		ui.fallbackBase = "http://" + ln.Addr().String() + "/"
		go func() { _ = srv.Serve(ln) }()
	}
	go openURL(ui.fallbackBase + "#access=" + url.QueryEscape(ui.password()))
}

func (ui *panelUI) layout() {
	if ui.hwnd == 0 {
		return
	}
	var rect windows.Rect
	user32.NewProc("GetClientRect").Call(ui.hwnd, uintptr(unsafe.Pointer(&rect)))
	rect.Top = int32(ui.caption.layout(int(rect.Right)))
	if c := ui.controller; c != nil && rect.Right > 0 && rect.Bottom > rect.Top {
		c.vtbl.putBounds.call(c.addr(), uintptr(unsafe.Pointer(&rect)))
	}
}

func (ui *panelUI) setTheme(dark bool, color string) {
	ui.dark = dark
	bg, fg, immersive := uint32(0xf3f4f8), uint32(0x15181f), uint32(0)
	if dark {
		bg, fg, immersive = 0x0d0e11, 0xf0f2f6, 1
	}
	if len(color) == 7 && color[0] == '#' {
		if n, err := strconv.ParseUint(color[1:], 16, 24); err == nil {
			bg = uint32(n)
		}
	}
	ui.bg = bg
	ui.caption.color(dark, bg)
	attr := func(id uint32, n uint32) {
		_ = windows.DwmSetWindowAttribute(windows.HWND(ui.hwnd), id, unsafe.Pointer(&n), 4)
	}
	if windows.DwmSetWindowAttribute(windows.HWND(ui.hwnd), 20, unsafe.Pointer(&immersive), 4) != nil {
		// Early Windows 10 builds used the older immersive-dark attribute.
		attr(19, immersive)
	}
	if systemColors().contrast {
		for _, id := range []uint32{34, 35, 36} {
			attr(id, 0xffffffff)
		} // DWMWA_COLOR_DEFAULT
	} else {
		attr(34, bgr(bg)) // DWMWA_BORDER_COLOR
		attr(35, bgr(bg)) // DWMWA_CAPTION_COLOR
		attr(36, bgr(fg))
	}
	if c := ui.controller; c != nil {
		var ext *webInterface[controller2Table]
		iid := loginGUID("c979903e-d4ca-4228-92eb-47ee3fa96eab")
		c.vtbl.queryInterface.call(c.addr(), uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&ext)))
		if ext != nil {
			// COREWEBVIEW2_COLOR is a four-byte value in A,R,G,B order.
			ext.vtbl.putBackground.call(ext.addr(), uintptr(255|bgr(bg)<<8))
			ext.vtbl.release.call(ext.addr())
		}
	}
	user32.NewProc("InvalidateRect").Call(ui.hwnd, 0, 1)
}
func (ui *panelUI) wndProc(hwnd uintptr, id uint32, w, l uintptr) uintptr {
	if ui.caption.custom && hwnd == ui.caption.owner {
		if result, handled := ui.caption.handle(id, w, l); handled {
			return result
		}
	}
	switch id {
	case 0x112: // WM_SYSCOMMAND
		if w&0xfff0 == pinCommand && hwnd == ui.caption.owner {
			if !ui.caption.apply(!ui.caption.pinned, ui.caption.suspended) && ui.report != nil {
				ui.report("WARN", "无法更改窗口置顶状态")
			}
			return 0
		}
	case 0x15, 0x1a, 0x031a:
		if hwnd == ui.caption.owner {
			ui.caption.color(ui.dark, ui.bg)
			ui.layout()
		}
	case 0x10: // WM_CLOSE
		// A sent WM_CLOSE can interrupt a controller call during startup.
		// Let that call finish before querying drafts or releasing the view.
		if hwnd == ui.hwnd && !ui.exitCheck.pending {
			postPanelMessage.Call(hwnd, panelRequestClose, ui.generation, 0)
		}
		return 0
	case panelRequestClose:
		if hwnd == ui.hwnd && w == ui.generation {
			ui.requestClose(nil)
		}
		return 0
	case panelConfirmClose:
		if hwnd == ui.hwnd {
			ui.confirmClose(l, w != 0)
		}
		return 0
	case 0x113:
		if hwnd == ui.hwnd && ui.exitCheck.waiting(w) {
			ui.confirmClose(w, true)
			return 0
		}
		if hwnd == ui.hwnd && !ui.boot.ready {
			if w == 4 && ui.view != nil {
				user32.NewProc("KillTimer").Call(hwnd, 4)
				ui.probePage()
				return 0
			}
			if w == 3 && ui.mappedDir == "" && ui.view != nil {
				user32.NewProc("KillTimer").Call(hwnd, 3)
				return ui.retry("3 秒内未收到首个状态请求")
			}
			if w == 1 {
				return ui.fail("启动超时")
			}
		}
	case 0x14: // WM_ERASEBKGND
		var bounds windows.Rect
		user32.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&bounds)))
		if hwnd == ui.caption.owner {
			ui.caption.paintTitle(w)
			bounds.Top = int32(ui.caption.bar.height)
		}
		fillRect(w, bounds, ui.bg)
		if ui.controller == nil && ui.hwnd == hwnd {
			c := canvas{dc: w, dpi: windowDPI(hwnd)}
			c.text("正在打开管理面板…", 0, int(bounds.Right), 0, int(bounds.Bottom), 15, 400, desktopColors(ui.dark).sub, true)
		}
		return 1
	case 5: // WM_SIZE
		if w != 1 && hwnd == ui.hwnd {
			ui.layout()
		}
		if c := ui.controller; c != nil {
			if w == 1 {
				c.vtbl.putVisible.call(c.addr(), 0)
			} else {
				c.vtbl.putVisible.call(c.addr(), 1)
			}
		}
		return 0
	case 3: // WM_MOVE
		if c := ui.controller; c != nil {
			c.vtbl.notifyPosition.call(c.addr())
		}
	case 7:
		if c := ui.controller; c != nil && ui.shown {
			c.vtbl.moveFocus.call(c.addr(), 0)
		}
	case 0x02e0:
		var r windows.Rect
		kernel32.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&r)), l, unsafe.Sizeof(r))
		setWindowPos.Call(hwnd, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), noZOrder|noActivate)
		setWindowIcons(hwnd, ui.instance, windowDPI(hwnd))
		ui.layout()
		return 0
	}
	result, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(id), w, l)
	return result
}

// A sender and get_CoreWebView2 may be distinct COM interface pointers.
// Compare canonical IUnknown identities on the uncommon path. Old windows
// must never be able to issue commands to a newly opened panel.
func (ui *panelUI) sameView(v *webInterface[viewTable]) bool {
	if v == nil || ui.view == nil {
		return false
	}
	if v == ui.view {
		return true
	}
	var a, b *webInterface[unknownTable]
	if int32(v.vtbl.queryInterface.call(v.addr(), uintptr(unsafe.Pointer(&unknownID)), uintptr(unsafe.Pointer(&a)))) < 0 || a == nil {
		return false
	}
	defer a.vtbl.release.call(a.addr())
	if int32(ui.view.vtbl.queryInterface.call(ui.view.addr(), uintptr(unsafe.Pointer(&unknownID)), uintptr(unsafe.Pointer(&b)))) < 0 || b == nil {
		return false
	}
	defer b.vtbl.release.call(b.addr())
	return a == b
}

// Never run a second navigation from inside a WebView2 callback. The first
// path serves resources from memory. If it stalls, let WebView2 resolve its
// own local virtual host once. Neither path opens a TCP port.
func (ui *panelUI) retry(reason string) uintptr {
	if ui.boot.ready || ui.mappedDir != "" {
		return ui.fail(reason)
	}
	if !ui.retryQueued {
		ui.retryQueued = true
		ui.boot.fault = reason
		postPanelMessage.Call(ui.tray, panelRetry, ui.generation, 0)
	}
	return 0
}

func (ui *panelUI) mapAndRetry() {
	ui.retryQueued = false
	v := ui.view
	if ui.boot.ready || v == nil || ui.mappedDir != "" {
		return
	}
	user32.NewProc("KillTimer").Call(ui.hwnd, 3)
	attempt := ui.boot.detail()
	ui.boot.begin("启用本地文件映射")
	ui.boot.attempt = attempt
	var ext *webInterface[web3Table]
	id := loginGUID("a0d6df20-3b92-416d-aa0c-437a9c727857")
	if hr := v.vtbl.queryInterface.call(v.addr(), uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&ext))); int32(hr) < 0 || ext == nil {
		ui.failHR("获取 WebView2 文件映射接口", hr)
		return
	}
	defer ext.vtbl.release.call(ext.addr())
	root, err := web.TemporaryPanelFiles()
	if err != nil {
		ui.fail(systemError("准备本地界面资源", err))
		return
	}
	ui.mappedDir = root
	// COREWEBVIEW2_HOST_RESOURCE_ACCESS_KIND_DENY prevents other origins
	// from loading the mapped assets. It does not expose a directory server.
	if hr := ext.vtbl.setVirtualHostMapping.call(ext.addr(), uintptr(unsafe.Pointer(wide(panelHost))), uintptr(unsafe.Pointer(wide(root))), 0); int32(hr) < 0 {
		ui.failHR("设置 WebView2 本地映射", hr)
		return
	}
	if ui.filtered {
		if hr := v.vtbl.removeResourceFilter.call(v.addr(), uintptr(unsafe.Pointer(wide("*"))), 0); int32(hr) < 0 {
			ui.failHR("切换本地加载方式", hr)
			return
		}
		ui.filtered = false
	}
	if ui.bridge != nil {
		ui.bridge.close()
		ui.bridge = nil
	}
	ui.generation++
	ui.boot.progress("等待映射页面导航")
	user32.NewProc("SetTimer").Call(ui.hwnd, 4, 1500, 0)
	user32.NewProc("SetTimer").Call(ui.hwnd, 1, 10000, 0)
	if hr := v.vtbl.navigate.call(v.addr(), uintptr(unsafe.Pointer(wide(mappedPanelURL)))); int32(hr) < 0 {
		ui.failHR("打开映射页面", hr)
	}
}

// This check runs only on slow loads. ExecuteScript has a separate COM
// callback so a broken JS-to-host message channel can still be diagnosed.
// The script returns a small integer and never reads user or network data.
func (ui *panelUI) probePage() {
	v := ui.view
	if v == nil {
		return
	}
	const check = `(() => {
        if (location.origin !== "https://panel.gggateway.invalid") return 1;
        if (!document.querySelector('script[src="/panel.js"]')) return 2;
        if (!window.chrome || !window.chrome.webview) return 3;
        if (!window.ggPanel) return 4;
        if (typeof refresh !== "function") return 5;
        return 6;
    })()`
	cb := &loginCallback{table: ui.probeTable.table, iid: ui.probeTable.iid}
	cb.refs.Store(1)
	ui.pending[cb] = ui.generation
	ui.boot.probe = "脚本检查未返回"
	if hr := v.vtbl.executeScript.call(v.addr(), uintptr(unsafe.Pointer(wide(check))), uintptr(unsafe.Pointer(cb))); int32(hr) < 0 {
		delete(ui.pending, cb)
		ui.boot.probe = fmt.Sprintf("脚本检查 · 0x%08X", uint32(hr))
	}
}
func (ui *panelUI) probed(cb *loginCallback, code uintptr, value *uint16) uintptr {
	gen := ui.pending[cb]
	ui.pending[cb] = 0
	if gen != ui.generation || ui.boot.ready || ui.hwnd == 0 {
		return 0
	}
	labels := [...]string{"脚本检查无结果", "页面未切换", "首页内容不完整", "WebView2 消息接口不可用", "通信脚本未就绪", "主程序脚本未就绪", "主程序脚本已加载"}
	if int32(code) < 0 {
		ui.boot.probe = fmt.Sprintf("脚本检查 · 0x%08X", uint32(code))
		return 0
	}
	index := 0
	if value != nil {
		index, _ = strconv.Atoi(windows.UTF16PtrToString(value))
	}
	if index < 0 || index >= len(labels) {
		index = 0
	}
	ui.boot.probe = labels[index]
	return 0
}

func (ui *panelUI) initialDark() bool {
	if ui.mode == "" {
		value, _ := os.ReadFile(filepath.Join(ui.profile, "gg-appearance"))
		ui.mode = string(value)
	}
	switch ui.mode {
	case "dark":
		return true
	case "light":
		return false
	default:
		return systemColors().dark
	}
}

func (ui *panelUI) starting(_ *loginCallback, v *webInterface[viewTable], args *webInterface[navigationStartingTable]) uintptr {
	if !ui.sameView(v) || !panelLocation(webString(args.vtbl.getURI, args.addr()), ui.mappedDir != "") {
		args.vtbl.putCancel.call(args.addr(), 1)
		return 0
	}
	ui.boot.progress("等待首页内容")
	if ui.bridge != nil {
		ui.boot.document = false
		ui.bridge.close()
		ui.generation++
	}
	generation := ui.generation
	ui.bridge = newBridge(ui.ctx, ui.admin, func(ctx context.Context, res panelResponse) error {
		data, err := json.Marshal(res)
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ui.replies <- panelPacket{generation, data}:
		}
		if ok, _, _ := postPanelMessage.Call(ui.tray, panelReply, 0, 0); ok == 0 {
			return errPanelClosed
		}
		return nil
	})
	return 0
}
func (ui *panelUI) completed(_ *loginCallback, v *webInterface[viewTable], args *webInterface[navigationCompletedTable]) uintptr {
	var success int32
	if !ui.sameView(v) {
		return 0
	}
	if int32(args.vtbl.getSuccess.call(args.addr(), uintptr(unsafe.Pointer(&success)))) < 0 || success == 0 {
		var status int32
		args.vtbl.getWebError.call(args.addr(), uintptr(unsafe.Pointer(&status)))
		// Blocking an external navigation leaves the bundled document intact.
		if status != 14 { // COREWEBVIEW2_WEB_ERROR_STATUS_OPERATION_CANCELED
			return ui.retry(fmt.Sprintf("页面加载失败 · WebView2 %d（%s）", status, webErrorText(status)))
		}
	} else if !ui.boot.script {
		ui.boot.progress("首页已加载，等待页面通信")
	}
	return 0
}

func (ui *panelUI) popup(_ *loginCallback, v *webInterface[viewTable], args *webInterface[newWindowTable]) uintptr {
	args.vtbl.putHandled.call(args.addr(), 1)
	raw := webString(args.vtbl.getURI, args.addr())
	if u, e := url.Parse(raw); ui.sameView(v) && e == nil && u.Scheme == "https" && u.Host == "github.com" && u.User == nil {
		go openURL(raw)
	}
	return 0
}

var memStream = windows.NewLazySystemDLL("shlwapi.dll").NewProc("SHCreateMemStream")

func (ui *panelUI) resource(_ *loginCallback, v *webInterface[viewTable], args *webInterface[resourceArgsTable]) uintptr {
	if !ui.sameView(v) || ui.env == nil || ui.mappedDir != "" {
		return 0
	}
	var req *webInterface[resourceRequestTable]
	if hr := args.vtbl.getRequest.call(args.addr(), uintptr(unsafe.Pointer(&req))); int32(hr) < 0 || req == nil {
		return ui.retry(fmt.Sprintf("读取资源请求 · 0x%08X", uint32(hr)))
	}
	defer req.vtbl.release.call(req.addr())
	raw := webString(req.vtbl.getURI, req.addr())
	if raw == strings.TrimSuffix(panelURL, "/") {
		raw = panelURL
	}
	if webString(req.vtbl.getMethod, req.addr()) != "GET" {
		raw = ""
	}
	r := panelFile(ui.admin, raw)
	var headers strings.Builder
	_ = r.header.Write(&headers)
	var stream uintptr
	if r.Len() > 0 {
		stream, _, _ = memStream.Call(uintptr(unsafe.Pointer(&r.Bytes()[0])), uintptr(r.Len()))
		if stream == 0 {
			return ui.retry("创建资源内存流失败")
		}
		defer releaseMemStream(stream)
	}
	var response *webInterface[unknownTable]
	hr := ui.env.vtbl.createResponse.call(ui.env.addr(), stream, uintptr(r.status), uintptr(unsafe.Pointer(wide(http.StatusText(r.status)))), uintptr(unsafe.Pointer(wide(headers.String()))), uintptr(unsafe.Pointer(&response)))
	if int32(hr) < 0 || response == nil {
		return ui.retry(fmt.Sprintf("创建本地响应 · 0x%08X", uint32(hr)))
	}
	defer response.vtbl.release.call(response.addr())
	if hr := args.vtbl.putResponse.call(args.addr(), response.addr()); int32(hr) < 0 {
		return ui.retry(fmt.Sprintf("写入本地响应 · 0x%08X", uint32(hr)))
	}
	if r.status == 200 {
		ui.boot.resources++
		if raw == panelURL {
			ui.boot.document = true
			ui.boot.progress("首页已响应，等待界面脚本")
		}
	}
	return 0
}
func releaseMemStream(p uintptr) {
	var table *unknownTable
	kernel32.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&table)), p, unsafe.Sizeof(table))
	table.release.call(p)
}
func (ui *panelUI) message(_ *loginCallback, v *webInterface[viewTable], args *webInterface[messageArgsTable]) uintptr {
	if !ui.sameView(v) || ui.bridge == nil {
		ui.boot.progress("收到消息，窗口或导航已失效")
		return 0
	}
	if !panelLocation(webString(args.vtbl.getSource, args.addr()), ui.mappedDir != "") {
		ui.boot.progress("收到消息，页面地址校验未通过")
		return 0
	}
	// An unsolicited network response must not be able to use the bridge
	// even if its URL matches the reserved hostname.
	if ui.mappedDir == "" && !ui.boot.document {
		ui.boot.progress("收到消息，未能确认首页来源")
		return 0
	}
	raw := webString(args.vtbl.getString, args.addr())
	if raw == "" {
		raw = webString(args.vtbl.getJSON, args.addr())
	}
	var m panelRequest
	if json.Unmarshal([]byte(raw), &m) != nil {
		ui.boot.progress("页面消息格式异常")
		return 0
	}
	switch m.Op {
	case "closeReply":
		if id := ui.exitCheck.id; ui.exitCheck.waiting(id) && m.ID == strconv.FormatUint(uint64(id), 10) {
			var dirty uintptr
			if m.Dirty {
				dirty = 1
			}
			postPanelMessage.Call(ui.hwnd, panelConfirmClose, dirty, id)
		}
	case "boot":
		ui.boot.script = true
		ui.boot.progress("页面通信已建立，等待界面脚本")
	case "bootError":
		if !ui.boot.ready {
			return ui.retry(panelScriptError(m))
		}
	case "theme":
		ui.setTheme(m.Dark, m.Color)
		if m.Mode != ui.mode && (m.Mode == "system" || m.Mode == "light" || m.Mode == "dark") {
			ui.mode = m.Mode
			_ = os.WriteFile(filepath.Join(ui.profile, "gg-appearance"), []byte(ui.mode), 0600)
		}
		ui.boot.progress("主题已加载，等待状态请求")
	default:
		if !ui.boot.ready && m.Op == "call" && m.Action == "state" {
			ui.boot.progress("面板已启动")
			ui.boot.fault, ui.boot.probe = "", ""
			ui.boot.ready = true
			user32.NewProc("KillTimer").Call(ui.hwnd, 4)
			ui.shown = true
			user32.NewProc("KillTimer").Call(ui.hwnd, 1)
			user32.NewProc("KillTimer").Call(ui.hwnd, 3)
			if ui.report != nil && ui.boot.attempt != "" {
				ui.report("INFO", "已改用本地文件映射 · 首次加载 · "+ui.boot.attempt)
			}
			postPanelMessage.Call(ui.tray, panelReady, ui.generation, 0)
		}
		ui.bridge.receive(m)
	}
	return 0
}

func (ui *panelUI) deliver() {
	select {
	case packet := <-ui.replies:
		if packet.generation == ui.generation && ui.view != nil {
			if hr := ui.view.vtbl.postWebMessageAsJSON.call(ui.view.addr(), uintptr(unsafe.Pointer(wide(string(packet.data))))); int32(hr) < 0 {
				ui.failHR("发送面板数据", hr)
			}
		}
	default:
	}
}
