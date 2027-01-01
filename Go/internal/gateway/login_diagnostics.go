package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// Only presence bits enter the history. Never retain cookies, arbitrary names or digests.
var loginCookieNames = [...]string{
	"SID", "__Secure-1PSID", "__Secure-3PSID", "HSID", "SSID",
	"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID",
}

type loginCookies uint8

func loginBit(name string) loginCookies {
	for i, known := range loginCookieNames {
		if name == known {
			return 1 << i
		}
	}
	return 0
}

func (mask loginCookies) String() string {
	if mask == 0 {
		return "八项均无"
	}
	var missing []string
	for i, name := range loginCookieNames {
		if mask&(1<<i) == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return "八项齐全"
	}
	return "缺 " + strings.Join(missing, ",")
}

func loginPresence(items []Cookie, target *url.URL) loginCookies {
	var mask loginCookies
	for _, c := range items {
		if bit := loginBit(c.Name); bit != 0 && c.matches(target.Hostname(), target.Path) && c.valid() {
			mask |= bit
		}
	}
	return mask
}

type loginSnapshot struct {
	cookies loginCookies
	auth    bool
	index   int
}

func sentLogin(r *http.Request) loginSnapshot {
	state := loginSnapshot{auth: r.Header.Get("Authorization") != "", index: -1}
	if index, err := strconv.Atoi(r.Header.Get("X-Goog-AuthUser")); err == nil && index >= 0 && index <= 9999 {
		state.index = index
	}
	for _, line := range r.Header.Values("Cookie") {
		for part := range strings.SplitSeq(line, ";") {
			name, value, ok := strings.Cut(part, "=")
			if ok && strings.TrimSpace(value) != "" {
				state.cookies |= loginBit(strings.TrimSpace(name))
			}
		}
	}
	return state
}

func (s loginSnapshot) String() string {
	auth, user := "无", "?"
	if s.auth {
		auth = "有"
	}
	if s.index >= 0 {
		user = strconv.Itoa(s.index)
	}
	return fmt.Sprintf("%s auth=%s user=%s", s.cookies, auth, user)
}

// Each session owns a separate history, keyed solely by endpointForLog's fixed labels.
type loginHistory struct {
	mu      sync.Mutex
	entries map[string]loginBaseline
}

type loginBaseline struct {
	success       loginSnapshot
	known, failed bool
}

func (h *loginHistory) previous(endpoint string) loginBaseline {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entries[endpoint]
}

func (h *loginHistory) record(endpoint string, sent loginSnapshot, status int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.entries == nil {
		h.entries = make(map[string]loginBaseline)
	}
	old := h.entries[endpoint]
	if status == http.StatusUnauthorized {
		old.failed = true
		h.entries[endpoint] = old
		return true
	}
	if status != http.StatusOK {
		return false
	}
	h.entries[endpoint] = loginBaseline{success: sent, known: true}
	return !old.known || old.failed || old.success != sent
}

func (s *session) loginAfter(r *http.Request, resp *http.Response, sent loginSnapshot) string {
	touched := false
	for _, line := range resp.Header.Values("Set-Cookie") {
		name, _, _ := strings.Cut(line, "=")
		if loginBit(strings.TrimSpace(name)) != 0 {
			touched = true
			break
		}
	}
	if !touched && resp.StatusCode != http.StatusUnauthorized {
		return "未涉及八项"
	}
	if s.jar == nil || !s.jar.mu.TryLock() {
		return "未观测"
	}
	after := loginPresence(s.jar.items, r.URL)
	s.jar.mu.Unlock()
	if touched && after != sent.cookies {
		s.report(r.Context(), "Session", "DEBUG", fmt.Sprintf("认证诊断 %s 回写 · 发出[%s] 响应后[%s]", endpointForLog(r.URL.String()), sent.cookies, after))
	}
	return after.String()
}

func loginFailureKind(message string) string {
	text := strings.ToLower(message[:min(4096, len(message))])
	switch {
	case strings.Contains(text, "missing required authentication credential"):
		return "missing"
	case strings.Contains(text, "invalid authentication credential"):
		return "invalid"
	case strings.Contains(text, "unauthorized_client"):
		return "unauthorized_client"
	default:
		return "other"
	}
}

func (s *session) observeLogin(ctx context.Context, endpoint string, prev loginBaseline, sent loginSnapshot, after string, status int, message string) {
	if !s.login.record(endpoint, sent, status) {
		return
	}
	if status == http.StatusUnauthorized {
		last := "无记录"
		if prev.known {
			last = prev.success.String()
		}
		line := fmt.Sprintf("认证诊断 %s 401 · 上次成功[%s] 本次发出[%s] 响应后[%s] 类型=%s", endpoint, last, sent, after, loginFailureKind(message))
		if d := diagnosticsFor(ctx); d != nil {
			d.login = line
		}
		s.diagnostic(ctx, "Session", line)
		return
	}
	s.report(ctx, "Session", "DEBUG", fmt.Sprintf("认证诊断 %s 200 · 成功[%s]", endpoint, sent))
}
