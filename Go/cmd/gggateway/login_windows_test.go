package main

import (
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// These must actually be registered on Windows. A cross-build alone cannot
// detect signatures rejected by the Go runtime's compileCallback.
func TestWindowsLoginCallbacks(t *testing.T) {
	ui := &loginWindow{}
	if windows.NewCallback(ui.wndProc) == 0 {
		t.Fatal("window procedure registration failed")
	}
	for _, fn := range []any{ui.created, ui.starting, ui.completed, ui.popup, ui.saved} {
		if ui.callback("00000000-0000-0000-C000-000000000046", fn) == nil {
			t.Fatalf("callback registration failed for %T", fn)
		}
	}
}

func TestWebView2MethodOffsets(t *testing.T) {
	// Slots in the published WebView2.h interfaces include IUnknown as
	// well as every inherited method, even those not used by the app.
	check := func(name string, offset, slot uintptr) {
		t.Helper()
		if got := offset / unsafe.Sizeof(webMethod(0)); got != slot {
			t.Errorf("%s is in slot %d, want %d", name, got, slot)
		}
	}
	check("CreateCoreWebView2Controller", unsafe.Offsetof(environmentTable{}.createController), 3)
	check("CreateCoreWebView2ControllerOptions", unsafe.Offsetof(environment10Table{}.createControllerOptions), 20)
	check("CreateCoreWebView2ControllerWithOptions", unsafe.Offsetof(environment10Table{}.createControllerWithOptions), 21)
	check("put_IsInPrivateModeEnabled", unsafe.Offsetof(controllerOptionsTable{}.putIsInPrivateModeEnabled), 6)
	for _, feature := range []string{
		"DeviceBoundSessions",
		"PersistDeviceBoundSessions",
		"EnableBoundSessionCredentials",
		"EnableCookieBindingCookieUpgrade",
		"EnableChromeRefreshTokenBindingUpgrade",
		"EnableOAuthMultiloginCookiesBinding",
	} {
		if !strings.Contains(loginBrowserArgs, feature) {
			t.Errorf("loginBrowserArgs missing %s", feature)
		}
	}
	check("put_IsVisible", unsafe.Offsetof(controllerTable{}.putVisible), 4)
	check("put_Bounds", unsafe.Offsetof(controllerTable{}.putBounds), 6)
	check("Close", unsafe.Offsetof(controllerTable{}.close), 24)
	check("get_CoreWebView2", unsafe.Offsetof(controllerTable{}.getView), 25)
	check("get_Settings", unsafe.Offsetof(viewTable{}.getSettings), 3)
	check("get_Source", unsafe.Offsetof(viewTable{}.getSource), 4)
	check("Navigate", unsafe.Offsetof(viewTable{}.navigate), 5)
	check("add_NavigationStarting", unsafe.Offsetof(viewTable{}.addNavigationStarting), 7)
	check("add_NavigationCompleted", unsafe.Offsetof(viewTable{}.addNavigationCompleted), 15)
	check("add_NewWindowRequested", unsafe.Offsetof(viewTable{}.addNewWindowRequested), 44)
	check("get_CookieManager", unsafe.Offsetof(web2Table{}.getCookieManager), 66)
	check("put_IsWebMessageEnabled", unsafe.Offsetof(settingsTable{}.putWebMessageEnabled), 6)
	check("put_AreDevToolsEnabled", unsafe.Offsetof(settingsTable{}.putDevToolsEnabled), 12)
	check("put_AreHostObjectsAllowed", unsafe.Offsetof(settingsTable{}.putHostObjectsAllowed), 16)
	check("put_IsPasswordAutosaveEnabled", unsafe.Offsetof(settings4Table{}.putPasswordAutosave), 26)
	check("put_IsGeneralAutofillEnabled", unsafe.Offsetof(settings4Table{}.putAutofill), 28)
	check("get_IsRedirected", unsafe.Offsetof(navigationStartingTable{}.getRedirected), 5)
	check("get_NavigationId (starting)", unsafe.Offsetof(navigationStartingTable{}.getNavigationID), 9)
	check("get_WebErrorStatus", unsafe.Offsetof(navigationCompletedTable{}.getWebError), 4)
	check("get_NavigationId (completed)", unsafe.Offsetof(navigationCompletedTable{}.getNavigationID), 5)
	check("get_HttpStatusCode", unsafe.Offsetof(navigationCompleted2Table{}.getHTTPStatus), 6)
	check("put_Cancel", unsafe.Offsetof(navigationStartingTable{}.putCancel), 8)
	check("get_IsSuccess", unsafe.Offsetof(navigationCompletedTable{}.getSuccess), 3)
	check("put_Handled", unsafe.Offsetof(newWindowTable{}.putHandled), 6)
	check("GetCookies", unsafe.Offsetof(cookieManagerTable{}.getCookies), 5)
	check("GetValueAtIndex", unsafe.Offsetof(cookieListTable{}.getValueAtIndex), 4)
	check("get_IsSession", unsafe.Offsetof(cookieTable{}.getIsSession), 16)
}

func TestRedirectAndLateCancellation(t *testing.T) {
	var n loginNavigation
	first := "https://accounts.google.com/signin"
	n.begin(1, first, false)
	n.complete(1, first, true, 0, 200)
	n.begin(2, first, false)
	youtube := "https://accounts.youtube.com/accounts/SetSID?continue=hidden"
	if event := n.begin(2, youtube, true); event.Stage != "redirect" || event.Host != "accounts.youtube.com" {
		t.Fatal(event)
	}
	region := "https://accounts.google.com.hk/accounts/SetSID"
	if event := n.begin(2, region, true); event.Stage != "redirect" {
		t.Fatal(event)
	}
	n.begin(3, studioPage, false)
	if event := n.complete(2, first, false, webCancelled, 0); event.Stage != "stale" || !n.pending || n.canSave() {
		t.Fatal(event, n)
	}
	if event := n.complete(3, studioPage, true, 0, 200); event.Stage != "loaded" || !n.canSave() {
		t.Fatal(event, n)
	}
	if event := n.complete(2, first, false, webCancelled, 0); event.Stage != "stale" || !n.canSave() {
		t.Fatal("late callback disabled save")
	}
	if event := n.begin(4, "https://other.test/?token=hidden", false); event.Stage != "blocked" || event.Host != "other.test" {
		t.Fatal(event)
	}
	if event := n.complete(4, studioPage, false, webCancelled, 0); event.Stage != "stale" || !n.canSave() {
		t.Fatal("blocked link replaced the current document")
	}
}

func TestLoginFailureAttributionAndRetry(t *testing.T) {
	var n loginNavigation
	const youtube = "https://accounts.youtube.com/accounts/SetSID"
	n.begin(1, youtube, true)
	failure := n.complete(1, "https://accounts.google.com/", false, 13, 0)
	if failure.Stage != "failed" || failure.Host != "accounts.youtube.com" || failure.WebError != 13 || n.canSave() {
		t.Fatal(failure)
	}
	n.begin(2, studioPage, false)
	if e := n.complete(2, studioPage, false, webCancelled, 0); e.Stage != "cancel" || n.canSave() {
		t.Fatal(e)
	}
	n.begin(3, studioPage, false)
	if e := n.complete(3, studioPage, false, webConnectionAborted, 403); e.Stage != "failed" || n.canSave() {
		t.Fatal(e)
	}
	n.begin(4, studioPage, false)
	if e := n.complete(4, studioPage, false, webConnectionAborted, 200); e.Stage != "aborted" || !n.canSave() {
		t.Fatal(e)
	}
	n.begin(5, youtube, false)
	if e := n.complete(5, studioPage, false, webCancelled, 0); e.Stage != "cancel" || !n.canSave() {
		t.Fatal("lost the previously loaded page")
	}
}
