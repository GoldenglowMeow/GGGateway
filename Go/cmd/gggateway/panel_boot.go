package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// A startup attempt ends on the first real state request. Neither showing
// the parent HWND nor receiving a theme change proves that the app started.
type panelBoot struct {
	start                        time.Time
	phase, attempt, fault, probe string
	resources                    int
	document, script, ready      bool
}

func (b *panelBoot) begin(phase string) {
	*b = panelBoot{start: time.Now(), phase: phase}
}
func (b panelBoot) detail() string {
	result := b.phase
	if b.fault != "" {
		result += " · " + b.fault
	}
	if b.probe != "" {
		result += " · " + b.probe
	}
	if b.resources > 0 {
		result += fmt.Sprintf(" · 已响应 %d 个本地资源", b.resources)
	}
	if !b.start.IsZero() {
		result += fmt.Sprintf(" · %d ms", time.Since(b.start).Milliseconds())
	}
	return result
}
func (b *panelBoot) progress(phase string) {
	if !b.ready {
		b.phase = phase
	}
}

var panelScript = regexp.MustCompile("^[a-zA-Z0-9._-]{1,48}\\.(js|css)$")

func panelScriptError(m panelRequest) string {
	name := "页面脚本"
	if panelScript.MatchString(m.File) {
		name = m.File
	}
	if m.Line > 0 && m.Line < 1000000 {
		name += fmt.Sprintf(" 第 %d 行", m.Line)
	}
	switch m.Fault {
	case "SyntaxError", "TypeError", "ReferenceError", "SecurityError", "InvalidStateError", "RangeError", "QuotaExceededError":
		return name + " · " + m.Fault
	case "load":
		return name + " 加载失败"
	}
	return name + " 执行失败"
}

func panelLocation(raw string, mapped bool) bool {
	if !panelDocument(raw) {
		return false
	}
	if mapped {
		return raw == mappedPanelURL
	}
	return strings.TrimSuffix(raw, "/") == strings.TrimSuffix(panelURL, "/")
}
