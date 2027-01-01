package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"unsafe"
)

// NavigationStarting can occur several times with the same ID on redirects.
// Completion of an older navigation can also arrive after its replacement.
type loginNavigation struct {
	id      uint64
	target  string
	pending bool
	shown   string
}

func (n loginNavigation) canSave() bool { return !n.pending && n.shown == studioHost }

func diagnosticURLHost(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return strings.ToLower(u.Hostname())
	}
	return ""
}

func (n *loginNavigation) begin(id uint64, raw string, redirect bool) loginEvent {
	host := loginHost(raw)
	n.id, n.target, n.pending = id, host, host != ""
	e := loginEvent{Stage: "start", Host: host, ID: id}
	if host == "" {
		e.Stage = "blocked"
		e.Host = diagnosticURLHost(raw)
	} else if redirect {
		e.Stage = "redirect"
	}
	return e
}

func (n *loginNavigation) complete(id uint64, source string, success bool, code, httpStatus int32) loginEvent {
	e := loginEvent{ID: id, WebError: code, HTTP: httpStatus}
	if !n.pending || id != n.id {
		e.Stage = "stale"
		return e
	}
	n.pending = false
	e.Host = n.target
	current := loginHost(source)
	switch {
	case !success && code == webCancelled:
		e.Stage = "cancel"
		// A cancelled navigation leaves the previous document in place. Never
		// promote a cancelled attempt to a successfully loaded Studio page.
		if n.shown != current {
			n.shown = ""
		}
	case httpStatus >= 400:
		e.Stage = "failed"
		n.shown = ""
	case current != "" && current == n.target && (success || (code == webConnectionAborted && httpStatus >= 200 && httpStatus < 300)):
		n.shown = current
		e.Stage = "loaded"
		if !success {
			e.Stage = "aborted"
		}
	default:
		e.Stage = "failed"
		n.shown = ""
	}
	return e
}

func (ui *loginWindow) record(e loginEvent) {
	if e.Stage == "failed" {
		e.WebView2 = true
	}
	data, err := json.Marshal(e)
	if err == nil {
		_, _ = fmt.Fprintf(os.Stderr, "%s%s\n", eventPrefix, data)
	}
}

func (ui *loginWindow) showNavigation(e loginEvent) {
	ui.record(e)
	if e.Stage == "stale" || ui.saving != "" {
		return
	}
	text := e.Host
	ui.statusFailed = e.Stage == "failed" || e.Stage == "blocked"
	switch e.Stage {
	case "blocked":
		text = "已阻止跳转到其他站点"
		if diagnosticHost.MatchString(e.Host) {
			text = "已阻止跳转至 " + e.Host
		}
	case "cancel":
		text = ui.navigation.shown
		if text == "" {
			text = "页面跳转已取消"
		}
	case "failed":
		if e.HTTP >= 400 {
			text += fmt.Sprintf(" · HTTP %d", e.HTTP)
		} else if e.WebError != 0 {
			text += fmt.Sprintf(" · %s（%d）", webErrorText(e.WebError), e.WebError)
		} else {
			text += " · 页面加载失败"
		}
	}
	ui.status(text, ui.navigation.canSave())
}

func navigationHTTPStatus(args *webInterface[navigationCompletedTable]) int32 {
	// Older runtimes may not implement NavigationCompletedEventArgs2.
	iid := loginGUID("fdf8b738-ee1e-4db2-a329-8d7d7b74d792")
	var extra *webInterface[navigationCompleted2Table]
	if int32(args.vtbl.queryInterface.call(args.addr(), uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&extra)))) < 0 || extra == nil {
		return 0
	}
	defer extra.vtbl.release.call(extra.addr())
	var status int32
	if int32(extra.vtbl.getHTTPStatus.call(extra.addr(), uintptr(unsafe.Pointer(&status)))) < 0 {
		return 0
	}
	return status
}
