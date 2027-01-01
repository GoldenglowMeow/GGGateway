package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"unsafe"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

func graphicalSession() bool {
	var session uint32
	return windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) == nil && session != 0
}
func loginAvailable(context.Context) bool {
	return webViewAvailable(webviewloader.GetAvailableCoreWebView2BrowserVersionString(""))
}

func webViewAvailable(version string, err error) bool {
	return err == nil && version != "" && version != "0.0.0.0"
}

const loginChildFlag = "--internal-login-window"

// Disable Chromium/Edge device-bound session registration and existing-cookie
// binding upgrades in the ephemeral sign-in window so exported session cookies
// remain usable by the Go HTTP client after the temporary profile is deleted.
const loginBrowserArgs = "--disable-features=DeviceBoundSessions,PersistDeviceBoundSessions,DeviceBoundSessionsFederatedRegistration,DeviceBoundSessionsForRestrictedSites,EnableBoundSessionCredentials,EnableBoundSessionCredentialsContinuity,EnableCookieBindingCookieUpgrade,EnableChromeRefreshTokenBinding,EnableChromeRefreshTokenBindingUpgrade,EnableOAuthMultiloginCookiesBinding"

func loginCommand() (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.Command(exe, loginChildFlag), nil
}

func init() {
	if len(os.Args) == 2 && os.Args[1] == loginChildFlag {
		if !loginChild() {
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func loginChild() bool {
	// Never use the default profile, a caller-provided profile, or the terminal.
	out, err := os.Stdout.Stat()
	if err != nil || out.Mode()&os.ModeNamedPipe == 0 {
		return false
	}
	dir, err := os.Getwd()
	if err != nil || !strings.HasPrefix(filepath.Base(dir), "gggateway-login-") {
		return false
	}
	stamp, err := io.ReadAll(io.LimitReader(os.Stdin, 32))
	if err != nil || string(stamp) != "GGGateway login\n" {
		return false
	}
	profile := filepath.Join(dir, "WebView")
	if os.Mkdir(profile, 0700) != nil {
		return false
	}
	runtime.LockOSThread()
	// S_FALSE means the thread already joined this apartment.
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != windows.Errno(1) {
		return false
	}
	defer windows.CoUninitialize()
	ui := &loginWindow{}
	ok := ui.run(profile)
	runtime.KeepAlive(ui)
	return ok && json.NewEncoder(os.Stdout).Encode(ui.result) == nil
}

// WebView2 owns references to these callbacks until the controller closes.
// The window keeps the callback objects alive for the lifetime of the STA.
type loginCallback struct {
	table *[4]uintptr
	iid   windows.GUID
	refs  atomic.Uint32
}

var unknownID = loginGUID("00000000-0000-0000-C000-000000000046")

func loginGUID(s string) windows.GUID {
	id, err := windows.GUIDFromString("{" + s + "}")
	if err != nil {
		panic("invalid WebView2 interface identifier")
	}
	return id
}

func (ui *loginWindow) callback(iid string, invoke any) *loginCallback {
	return webCallback(&ui.callbacks, iid, invoke)
}

func webCallback(callbacks *[]*loginCallback, iid string, invoke any) *loginCallback {
	cb := &loginCallback{iid: loginGUID(iid)}
	cb.refs.Store(1)
	cb.table = &[4]uintptr{
		windows.NewCallback(func(this *loginCallback, id *windows.GUID, out **loginCallback) uintptr {
			*out = nil
			if *id != this.iid && *id != unknownID {
				return 0x80004002
			}
			*out = this
			this.refs.Add(1)
			return 0
		}),
		windows.NewCallback(func(this *loginCallback) uintptr { return uintptr(this.refs.Add(1)) }),
		windows.NewCallback(func(this *loginCallback) uintptr { return uintptr(this.refs.Add(^uint32(0))) }),
		windows.NewCallback(invoke),
	}
	*callbacks = append(*callbacks, cb)
	return cb
}

type loginWindow struct {
	hwnd, site, studio, save, cancel, instance uintptr
	dpi, toolbarHeight                         int
	palette                                    colors
	statusText                                 string
	statusFailed                               bool
	hovered                                    uintptr
	navigation                                 loginNavigation
	controller                                 *webInterface[controllerTable]
	web                                        *webInterface[viewTable]
	manager                                    *webInterface[cookieManagerTable]
	callbacks                                  []*loginCallback
	cookieCallback                             *loginCallback
	saving                                     string
	inPrivate                                  bool
	confirming                                 bool
	failed                                     bool
	result                                     gateway.DesktopSession
}

func (ui *loginWindow) stop(failed bool) uintptr {
	ui.failed = ui.failed || failed
	user32.NewProc("PostQuitMessage").Call(0)
	return 0
}

func (ui *loginWindow) requestClose() uintptr {
	if ui.saving != "" || ui.confirming {
		return 0
	}
	if ui.navigation.canSave() {
		ui.confirming = true
		const idYes = 6 // Win32 IDYES
		answer, err := windows.MessageBox(windows.HWND(ui.hwnd),
			wide("直接退出将不会保存本次登录。确定退出吗？"), wide("登录状态尚未保存"),
			windows.MB_YESNO|windows.MB_ICONWARNING|windows.MB_DEFBUTTON2)
		ui.confirming = false
		if err != nil || answer != idYes {
			return 0
		}
	}
	return ui.stop(false)
}

func (ui *loginWindow) createWindow() bool {
	ui.instance, _, _ = kernel32.NewProc("GetModuleHandleW").Call(0)
	ui.palette = systemColors()
	ui.dpi = 96
	class := wide("GGGatewayAccountLogin")
	wc := wndClass{callback: windows.NewCallback(ui.wndProc), instance: ui.instance, name: class, icon: appIcon(ui.instance, 32)}
	wc.cursor, _, _ = user32.NewProc("LoadCursorW").Call(0, 32512)
	if ok, _, _ := user32.NewProc("RegisterClassW").Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		return false
	}
	area := loginWorkArea()
	create := user32.NewProc("CreateWindowExW")
	ui.hwnd, _, _ = create.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(wide("网页登录 · GG Gateway"))), 0x02cf0000, uintptr(area.Left), uintptr(area.Top), 480, 400, 0, 0, ui.instance, 0)
	if ui.hwnd == 0 {
		return false
	}
	ui.dpi = windowDPI(ui.hwnd)
	ui.applyTheme()
	setWindowIcons(ui.hwnd, ui.instance, ui.dpi)
	ui.center(area)
	control := func(class, text string, id, style uintptr) uintptr {
		hwnd, _, _ := create.Call(0, uintptr(unsafe.Pointer(wide(class))), uintptr(unsafe.Pointer(wide(text))), 0x50000000|style, 0, 0, 1, 1, ui.hwnd, id, ui.instance, 0)
		return hwnd
	}
	const button, disabled = 0x1000b, 0x08000000 // WS_TABSTOP | BS_OWNERDRAW, WS_DISABLED
	ui.statusText = "正在打开 Google 登录页…"
	ui.site = control("STATIC", ui.statusText, 1, 0x000d) // SS_OWNERDRAW
	ui.studio = control("BUTTON", studioLabel, 4, button|disabled)
	ui.cancel = control("BUTTON", cancelLabel, 2, button)
	ui.save = control("BUTTON", saveLabel, 3, button|disabled)
	if ui.site == 0 || ui.save == 0 || ui.cancel == 0 || ui.studio == 0 {
		user32.NewProc("DestroyWindow").Call(ui.hwnd)
		return false
	}
	ui.trackButtons()
	ui.layout()
	return true
}

func (ui *loginWindow) run(profile string) bool {
	defer releaseIcons()
	if !ui.createWindow() {
		return false
	}
	defer user32.NewProc("DestroyWindow").Call(ui.hwnd)
	defer ui.releaseController()
	showAppWindow(ui.hwnd)
	ui.record(loginEvent{Stage: "window"})
	user32.NewProc("SetTimer").Call(ui.hwnd, 1, 20000, 0)
	if err := webviewloader.CreateCoreWebView2EnvironmentWithOptions(ui,
		webviewloader.WithUserDataFolder(profile),
		webviewloader.WithAdditionalBrowserArguments(loginBrowserArgs),
		webviewloader.WithAllowSingleSignOnUsingOSPrimaryAccount(false),
		webviewloader.WithExclusiveUserDataFolderAccess(true)); err != nil {
		return false
	}
	var msg message
	for {
		if status := msg.next(); status <= 0 {
			ui.failed = ui.failed || status < 0
			break
		}
		if ui.buttonKey(msg) {
			continue
		}
		msg.dispatch()
	}
	return !ui.failed
}

func (ui *loginWindow) releaseController() {
	ctrl, view, manager := ui.controller, ui.web, ui.manager
	ui.controller, ui.web, ui.manager = nil, nil, nil
	if manager != nil {
		manager.vtbl.release.call(manager.addr())
	}
	releaseWebView(ctrl, view)
}

func (ui *loginWindow) layout() {
	if ui.save == 0 {
		return
	}
	var bounds windows.Rect
	user32.NewProc("GetClientRect").Call(ui.hwnd, uintptr(unsafe.Pointer(&bounds)))
	bounds.Top = int32(ui.placeToolbar(int(bounds.Right)))
	if ui.controller != nil && bounds.Bottom > bounds.Top {
		ui.controller.vtbl.putBounds.call(ui.controller.addr(), uintptr(unsafe.Pointer(&bounds)))
	}
}

func (ui *loginWindow) wndProc(hwnd uintptr, id uint32, w, l uintptr) uintptr {
	if result, ok := ui.toolbarMessage(hwnd, id, w, l); ok {
		return result
	}
	switch id {
	case 0x0005: // WM_SIZE
		ui.layout()
		return 0
	case 0x0010: // WM_CLOSE
		return ui.requestClose()
	case 0x0113: // WM_TIMER
		if w == 1 && ui.manager == nil {
			return ui.stop(true)
		}
	case 0x0111: // WM_COMMAND
		if w>>16 != 0 || l == 0 {
			break
		} // BN_CLICKED from a child control
		if l == ui.cancel {
			return ui.requestClose()
		}
		if l == ui.studio && ui.web != nil && ui.saving == "" {
			ui.record(loginEvent{Stage: "studio", Host: studioHost})
			if int32(ui.web.vtbl.navigate.call(ui.web.addr(), uintptr(unsafe.Pointer(wide(studioPage))))) < 0 {
				ui.record(loginEvent{Stage: "failed", Host: studioHost})
				ui.statusFailed = true
				ui.status("无法打开 AI Studio，请重试。", false)
			}
			return 0
		}
		if l == ui.save && ui.saving == "" && ui.manager != nil && ui.navigation.canSave() {
			uri := webString(ui.web.vtbl.getSource, ui.web.addr())
			if loginHost(uri) != "aistudio.google.com" {
				return 0
			}
			ui.saving = uri
			ui.record(loginEvent{Stage: "save"})
			ui.status("正在保存登录状态…", false)
			// Pass nullptr to inspect all domains (including accounts.google.com)
			// so bound-session refresh cookies such as __Secure-1PSIDRTS are visible.
			hr := ui.manager.vtbl.getCookies.call(ui.manager.addr(), 0, uintptr(unsafe.Pointer(ui.cookieCallback)))
			if int32(hr) < 0 {
				return ui.stop(true)
			}
			return 0
		}
	}
	result, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(id), w, l)
	return result
}

func (ui *loginWindow) status(text string, ready bool) {
	ui.statusText = text
	user32.NewProc("SetWindowTextW").Call(ui.site, uintptr(unsafe.Pointer(wide(text))))
	var enable uintptr
	if ready && ui.saving == "" {
		enable = 1
	}
	user32.NewProc("EnableWindow").Call(ui.save, enable)
	var canOpen uintptr
	if ui.web != nil && ui.saving == "" && !ready {
		canOpen = 1
	}
	user32.NewProc("EnableWindow").Call(ui.studio, canOpen)
	ui.repaintToolbar()
}

func (ui *loginWindow) createInPrivateController(e *webInterface[environmentTable], cb *loginCallback) bool {
	env10ID := loginGUID("ee0eb9df-6f12-46ce-b53f-3f47b9c928e0")
	var env10 *webInterface[environment10Table]
	if int32(e.vtbl.queryInterface.call(e.addr(), uintptr(unsafe.Pointer(&env10ID)), uintptr(unsafe.Pointer(&env10)))) < 0 || env10 == nil {
		return false
	}
	defer env10.vtbl.release.call(env10.addr())
	var opts *webInterface[controllerOptionsTable]
	if int32(env10.vtbl.createControllerOptions.call(env10.addr(), uintptr(unsafe.Pointer(&opts)))) < 0 || opts == nil {
		return false
	}
	defer opts.vtbl.release.call(opts.addr())
	if int32(opts.vtbl.putIsInPrivateModeEnabled.call(opts.addr(), 1)) < 0 {
		return false
	}
	return int32(env10.vtbl.createControllerWithOptions.call(env10.addr(), ui.hwnd, opts.addr(), uintptr(unsafe.Pointer(cb)))) >= 0
}

func (ui *loginWindow) EnvironmentCompleted(code webviewloader.HRESULT, env *webviewloader.ICoreWebView2Environment) webviewloader.HRESULT {
	if code < 0 || env == nil {
		ui.stop(true)
		return 0
	}
	e := (*webInterface[environmentTable])(unsafe.Pointer(env))
	cb := ui.callback("6c4819f3-c9b7-4260-8127-c9f5bde7f68c", ui.created)
	if ui.createInPrivateController(e, cb) {
		ui.inPrivate = true
		return 0
	}
	hr := e.vtbl.createController.call(e.addr(), ui.hwnd, uintptr(unsafe.Pointer(cb)))
	if int32(hr) < 0 {
		ui.stop(true)
	}
	return 0
}

func (ui *loginWindow) created(_ *loginCallback, code uintptr, controller *webInterface[controllerTable]) uintptr {
	if int32(code) < 0 || controller == nil {
		return ui.stop(true)
	}
	controller.vtbl.addRef.call(controller.addr())
	ui.controller = controller
	var view *webInterface[viewTable]
	if int32(controller.vtbl.getView.call(controller.addr(), uintptr(unsafe.Pointer(&view)))) < 0 || view == nil {
		return ui.stop(true)
	}
	ui.web = view
	var settings *webInterface[settingsTable]
	if int32(view.vtbl.getSettings.call(view.addr(), uintptr(unsafe.Pointer(&settings)))) < 0 || settings == nil {
		return ui.stop(true)
	}
	defer settings.vtbl.release.call(settings.addr())
	settings.vtbl.putWebMessageEnabled.call(settings.addr(), 0)
	settings.vtbl.putHostObjectsAllowed.call(settings.addr(), 0)
	settings.vtbl.putDevToolsEnabled.call(settings.addr(), 0)
	var advanced *webInterface[settings4Table]
	settingsID := loginGUID("cb56846c-4168-4d53-b04f-03b6d6796ff2")
	settings.vtbl.queryInterface.call(settings.addr(), uintptr(unsafe.Pointer(&settingsID)), uintptr(unsafe.Pointer(&advanced)))
	if advanced != nil {
		defer advanced.vtbl.release.call(advanced.addr())
		advanced.vtbl.putPasswordAutosave.call(advanced.addr(), 0)
		advanced.vtbl.putAutofill.call(advanced.addr(), 0)
	}
	var extended *webInterface[web2Table]
	view2ID := loginGUID("9E8F0CF8-E670-4B5E-B2BC-73E061E3184C")
	if int32(view.vtbl.queryInterface.call(view.addr(), uintptr(unsafe.Pointer(&view2ID)), uintptr(unsafe.Pointer(&extended)))) < 0 || extended == nil {
		return ui.stop(true)
	}
	defer extended.vtbl.release.call(extended.addr())
	if int32(extended.vtbl.getCookieManager.call(extended.addr(), uintptr(unsafe.Pointer(&ui.manager)))) < 0 || ui.manager == nil {
		return ui.stop(true)
	}
	user32.NewProc("KillTimer").Call(ui.hwnd, 1)
	ui.cookieCallback = ui.callback("5a4f5069-5c15-47c3-8646-f4de1c116670", ui.saved)
	events := []struct {
		add    webMethod
		id     string
		invoke any
	}{
		{view.vtbl.addNavigationStarting, "9adbe429-f36d-432b-9ddc-f8881fbd76e3", ui.starting},
		{view.vtbl.addNavigationCompleted, "d33a35bf-1c49-4f98-93ab-006e0533fe1c", ui.completed},
		{view.vtbl.addNewWindowRequested, "d4c185fe-c81c-4989-97af-2d3fa7ab5651", ui.popup},
	}
	for _, event := range events {
		var token int64
		hr := event.add.call(view.addr(), uintptr(unsafe.Pointer(ui.callback(event.id, event.invoke))), uintptr(unsafe.Pointer(&token)))
		if int32(hr) < 0 {
			return ui.stop(true)
		}
	}
	ui.layout()
	inPrivate := ui.inPrivate
	ui.record(loginEvent{Stage: "ready", InPrivate: &inPrivate})
	controller.vtbl.putVisible.call(controller.addr(), 1)
	if int32(view.vtbl.navigate.call(view.addr(), uintptr(unsafe.Pointer(wide(studioLoginURL))))) < 0 {
		return ui.stop(true)
	}
	return 0
}

func webString(get webMethod, object uintptr) string {
	var p *uint16
	hr := get.call(object, uintptr(unsafe.Pointer(&p)))
	if int32(hr) < 0 || p == nil {
		return ""
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(p))
	return windows.UTF16PtrToString(p)
}

func (ui *loginWindow) starting(_ *loginCallback, _ *webInterface[viewTable], args *webInterface[navigationStartingTable]) uintptr {
	var id uint64
	var redirect int32
	args.vtbl.getNavigationID.call(args.addr(), uintptr(unsafe.Pointer(&id)))
	args.vtbl.getRedirected.call(args.addr(), uintptr(unsafe.Pointer(&redirect)))
	event := ui.navigation.begin(id, webString(args.vtbl.getURI, args.addr()), redirect != 0)
	if event.Stage == "blocked" {
		args.vtbl.putCancel.call(args.addr(), 1)
	}
	ui.showNavigation(event)
	return 0
}
func (ui *loginWindow) popup(_ *loginCallback, _ *webInterface[viewTable], args *webInterface[newWindowTable]) uintptr {
	args.vtbl.putHandled.call(args.addr(), 1)
	ui.record(loginEvent{Stage: "popup", Host: diagnosticURLHost(webString(args.vtbl.getURI, args.addr()))})
	return 0
}
func (ui *loginWindow) completed(_ *loginCallback, view *webInterface[viewTable], args *webInterface[navigationCompletedTable]) uintptr {
	var id uint64
	var success, code int32
	args.vtbl.getNavigationID.call(args.addr(), uintptr(unsafe.Pointer(&id)))
	args.vtbl.getSuccess.call(args.addr(), uintptr(unsafe.Pointer(&success)))
	args.vtbl.getWebError.call(args.addr(), uintptr(unsafe.Pointer(&code)))
	source := webString(view.vtbl.getSource, view.addr())
	ui.showNavigation(ui.navigation.complete(id, source, success != 0, code, navigationHTTPStatus(args)))
	return 0
}

func (ui *loginWindow) saved(_ *loginCallback, code uintptr, list *webInterface[cookieListTable]) uintptr {
	if int32(code) < 0 || list == nil {
		return ui.stop(true)
	}
	var count uint32
	if int32(list.vtbl.getCount.call(list.addr(), uintptr(unsafe.Pointer(&count)))) < 0 || count > 1024 {
		return ui.stop(true)
	}
	var rows []gateway.Cookie
	valid := false
	for i := uint32(0); i < count; i++ {
		var item *webInterface[cookieTable]
		hr := list.vtbl.getValueAtIndex.call(list.addr(), uintptr(i), uintptr(unsafe.Pointer(&item)))
		if int32(hr) < 0 || item == nil {
			return ui.stop(true)
		}
		row := gateway.Cookie{
			Name:   webString(item.vtbl.getName, item.addr()),
			Value:  webString(item.vtbl.getValue, item.addr()),
			Domain: webString(item.vtbl.getDomain, item.addr()),
			Path:   webString(item.vtbl.getPath, item.addr()),
		}
		// Chromium's canonical cookie domain starts with '.' for domain cookies
		// and omits the leading '.' for host-only cookies.
		row.HostOnly = !strings.HasPrefix(row.Domain, ".")
		var session int32
		var expiry float64
		e1 := item.vtbl.getIsSession.call(item.addr(), uintptr(unsafe.Pointer(&session)))
		e2 := item.vtbl.getExpires.call(item.addr(), uintptr(unsafe.Pointer(&expiry)))
		item.vtbl.release.call(item.addr())
		if int32(e1) < 0 || int32(e2) < 0 {
			return ui.stop(true)
		}
		if session == 0 {
			row.Expires = int64(expiry)
		}
		if strings.TrimPrefix(row.Domain, ".") == "google.com" && row.Value != "" && (row.Name == "SAPISID" || row.Name == "__Secure-1PAPISID" || row.Name == "__Secure-3PAPISID") {
			valid = true
		}
		rows = append(rows, row)
	}
	if !valid || ui.saving == "" || ui.saving != webString(ui.web.vtbl.getSource, ui.web.addr()) {
		ui.saving = ""
		ui.record(loginEvent{Stage: "missing"})
		ui.status("请先完成 Google 登录，进入 AI Studio 后再保存。", ui.navigation.canSave())
		return 0
	}
	ui.result = gateway.DesktopSession{URL: ui.saving, Cookies: rows}
	return ui.stop(false)
}
