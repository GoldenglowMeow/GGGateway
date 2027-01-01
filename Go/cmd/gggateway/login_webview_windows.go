package main

import (
	"syscall"
	"unsafe"
)

// Keep the installed WebView2 loader, but do not import the generated
// pkg/webview2 package. Its init registers unrelated callbacks with Go string
// arguments, which Windows cannot pass in a single callback argument slot.
//
// The tables below follow the Windows SDK's WebView2.h. Unused methods are
// padding. Both windows register callbacks with scalar or pointer arguments only.
type webMethod uintptr

//go:uintptrescapes
func (method webMethod) call(args ...uintptr) uintptr {
	result, _, _ := syscall.SyscallN(uintptr(method), args...)
	return result
}

type webInterface[T any] struct{ vtbl *T }

// Detach both fields from the window before calling this. Controller.Close
// removes event handlers and can synchronously dispatch window messages.
func releaseWebView(ctrl *webInterface[controllerTable], view *webInterface[viewTable]) {
	if ctrl != nil {
		ctrl.vtbl.close.call(ctrl.addr())
	}
	if view != nil {
		view.vtbl.release.call(view.addr())
	}
	if ctrl != nil {
		ctrl.vtbl.release.call(ctrl.addr())
	}
}

// Only for interfaces allocated by WebView2. For Go buffers and callbacks,
// convert the pointer directly in the Call argument list so the compiler
// retains a stable address until the native call returns.
func (p *webInterface[T]) addr() uintptr { return uintptr(unsafe.Pointer(p)) }

type unknownTable struct {
	queryInterface, addRef, release webMethod
}

type environmentTable struct {
	unknownTable
	createController webMethod
}

type environment10Table struct {
	environmentTable
	_                           [16]webMethod
	createControllerOptions     webMethod
	createControllerWithOptions webMethod
}

type controllerOptionsTable struct {
	unknownTable
	_                         [3]webMethod
	putIsInPrivateModeEnabled webMethod
}

type controllerTable struct {
	unknownTable
	_              [1]webMethod
	putVisible     webMethod
	_              [1]webMethod
	putBounds      webMethod
	_              [5]webMethod
	moveFocus      webMethod
	_              [10]webMethod
	notifyPosition webMethod
	close, getView webMethod
}

type viewTable struct {
	unknownTable
	getSettings, getSource, navigate webMethod
	_                                [1]webMethod
	addNavigationStarting            webMethod
	_                                [7]webMethod
	addNavigationCompleted           webMethod
	_                                [9]webMethod
	addProcessFailed                 webMethod
	_                                [3]webMethod
	executeScript                    webMethod
	_                                [2]webMethod
	postWebMessageAsJSON             webMethod
	_                                [1]webMethod
	addWebMessageReceived            webMethod
	_                                [9]webMethod
	addNewWindowRequested            webMethod
	_                                [10]webMethod
	addWebResourceRequested          webMethod
	_                                [1]webMethod
	addResourceFilter                webMethod
	removeResourceFilter             webMethod
	_                                [2]webMethod
}

type web2Table struct {
	viewTable
	_                [5]webMethod
	getCookieManager webMethod
}

type web3Table struct {
	web2Table
	_                     [4]webMethod
	setVirtualHostMapping webMethod
}

type settingsTable struct {
	unknownTable
	_                     [3]webMethod
	putWebMessageEnabled  webMethod
	_                     [5]webMethod
	putDevToolsEnabled    webMethod
	_                     [3]webMethod
	putHostObjectsAllowed webMethod
	_                     [4]webMethod
}

type settings4Table struct {
	settingsTable
	_                                             [5]webMethod
	putPasswordAutosave, getAutofill, putAutofill webMethod
}

type navigationStartingTable struct {
	unknownTable
	getURI, getUserInitiated, getRedirected webMethod
	_                                       [2]webMethod
	putCancel, getNavigationID              webMethod
}

type navigationCompletedTable struct {
	unknownTable
	getSuccess, getWebError, getNavigationID webMethod
}

type navigationCompleted2Table struct {
	navigationCompletedTable
	getHTTPStatus webMethod
}

type newWindowTable struct {
	unknownTable
	getURI     webMethod
	_          [2]webMethod
	putHandled webMethod
}

type cookieManagerTable struct {
	unknownTable
	_          [2]webMethod
	getCookies webMethod
}

type cookieListTable struct {
	unknownTable
	getCount, getValueAtIndex webMethod
}

type cookieTable struct {
	unknownTable
	getName, getValue, putValue, getDomain, getPath, getExpires webMethod
	_                                                           [7]webMethod
	getIsSession                                                webMethod
}

type panelEnvironmentTable struct {
	environmentTable
	createResponse webMethod
}
type messageArgsTable struct {
	unknownTable
	getSource, getJSON, getString webMethod
}
type resourceArgsTable struct {
	unknownTable
	getRequest, getResponse, putResponse webMethod
}
type resourceRequestTable struct {
	unknownTable
	getURI, putURI, getMethod webMethod
}
type controller2Table struct {
	controllerTable
	getBackground, putBackground webMethod
}
type processFailureTable struct {
	unknownTable
	getKind webMethod
}
