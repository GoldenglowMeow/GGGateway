package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Cookie struct {
	Name, Value, Domain, Path string
	Expires                   int64
	HostOnly                  bool
}
type cookieJar struct {
	mu     sync.Mutex
	items  []Cookie
	update func([]Cookie) bool
	dirty  bool
}

func domainOK(host string) bool {
	return host == "google.com" || strings.HasSuffix(host, ".google.com")
}
func (c Cookie) matches(host, path string) bool {
	if host != c.Domain && (c.HostOnly || !strings.HasSuffix(host, "."+c.Domain)) {
		return false
	}
	return path == c.Path || strings.HasPrefix(path, strings.TrimSuffix(c.Path, "/")+"/")
}
func (c Cookie) valid() bool {
	if c.Value == "" || c.Expires > 0 && c.Expires <= time.Now().Unix() || !domainOK(c.Domain) || !strings.HasPrefix(c.Path, "/") {
		return false
	}
	return (&http.Cookie{Name: c.Name, Value: c.Value}).Valid() == nil
}
func parseCookies(input string) ([]Cookie, error) {
	raw := strings.TrimSpace(input)
	var out []Cookie
	add := func(name, value, domain, path string, expires int64, hostOnly bool) {
		if domain == "" {
			domain = ".google.com"
		}
		if path == "" {
			path = "/"
		}
		if expires > 253402300799 {
			expires /= 1000
		}
		if expires > 253402300799 || (expires < 0 && expires != -1) {
			return
		}
		if expires == -1 {
			expires = 0
		}
		c := Cookie{strings.TrimSpace(name), strings.TrimSpace(value), strings.TrimPrefix(strings.ToLower(domain), "."), path, expires, hostOnly}
		if c.valid() {
			out = append(out, c)
		}
	}
	addHeader := func(line string) {
		line = strings.TrimSpace(line)
		if len(line) > 7 && strings.EqualFold(line[:7], "cookie:") {
			line = line[7:]
		}
		for _, pair := range strings.Split(line, ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(pair), "="); ok {
				add(k, v, "", "", 0, false)
			}
		}
	}
	if strings.HasPrefix(raw, "[") || strings.HasPrefix(raw, "{") {
		var x any
		if json.Unmarshal([]byte(raw), &x) != nil {
			return nil, errors.New("Cookie JSON 格式无效")
		}
		if m := obj(x); m != nil {
			if items := arr(m["cookies"]); items != nil {
				x = items
			} else if m["name"] != nil && m["value"] != nil {
				x = A{m}
			} else if header, ok := m["cookie"].(string); ok {
				addHeader(header)
			} else if header, ok := m["cookies"].(string); ok {
				addHeader(header)
			} else {
				for k, v := range m {
					add(k, str(v), "", "", 0, false)
				}
			}
		}
		// Browser exports can repeat the exact same cookie slot. Keep
		// distinct paths and domains, and prefer the later expiry on a tie.
		type scope struct {
			name, domain, path string
			hostOnly           bool
		}
		positions := make(map[scope]int)
		for _, v := range arr(x) {
			m := obj(v)
			value := field(m, "expirationDate", "expires", "expiresAt")
			exp := number(value)
			// Browser exports often include sub-second timestamps. An expired
			// fractional timestamp must never be treated as a session cookie.
			if f, ok := value.(float64); ok {
				exp = int64(f)
			} else if raw, ok := value.(string); ok {
				if f, e := strconv.ParseFloat(raw, 64); e == nil {
					exp = int64(f)
				}
			}
			if truth(m["session"]) {
				exp = 0
			} else if value != nil && exp == 0 && m["expirationDate"] == nil {
				// In Playwright, expires=0 is the epoch. Session exports use -1.
				continue
			}
			if m["partitionKey"] != nil || truth(m["partitioned"]) {
				continue
			}
			start := len(out)
			add(str(m["name"]), str(m["value"]), str(m["domain"]), str(m["path"]), exp, truth(m["hostOnly"]))
			if len(out) == start {
				continue
			}
			c := out[start]
			k := scope{c.Name, c.Domain, c.Path, c.HostOnly}
			if prior, ok := positions[k]; ok {
				if c.Expires > out[prior].Expires {
					out[prior] = c
				}
				out = out[:start]
			} else {
				positions[k] = start
			}
		}
	} else {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "#HttpOnly_"))
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.SplitN(line, "\t", 7)
			if len(fields) == 7 && (strings.EqualFold(fields[1], "true") || strings.EqualFold(fields[1], "false")) {
				add(fields[5], fields[6], fields[0], fields[2], number(fields[4]), strings.EqualFold(fields[1], "false"))
				continue
			}
			addHeader(line)
		}
	}
	u, _ := url.Parse(rpcBase + "/GenerateContent")
	if authValues((&cookieJar{items: out}).Cookies(u))[0] == "" {
		return nil, errors.New("未找到可用的 Google 登录 Cookie，请检查导出范围和有效期")
	}
	return out, nil
}
func (j *cookieJar) Cookies(u *url.URL) []*http.Cookie {
	if u.Scheme != "https" || !domainOK(u.Hostname()) {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	var matched []Cookie
	for _, c := range j.items {
		if c.valid() && c.matches(u.Hostname(), u.Path) {
			matched = append(matched, c)
		}
	}
	sort.SliceStable(matched, func(i, k int) bool {
		a, b := matched[i], matched[k]
		if len(a.Path) != len(b.Path) {
			return len(a.Path) > len(b.Path)
		}
		return a.Expires > b.Expires
	})
	out := make([]*http.Cookie, 0, len(matched))
	for _, c := range matched {
		out = append(out, &http.Cookie{Name: c.Name, Value: c.Value})
	}
	return out
}
func (j *cookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if len(cookies) == 0 || u.Scheme != "https" || !domainOK(u.Hostname()) {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	changed := false
	for _, v := range cookies {
		if v.Partitioned {
			continue
		}
		host := strings.TrimPrefix(strings.ToLower(v.Domain), ".")
		if host == "" {
			host = u.Hostname()
		}
		if !domainOK(host) || host != u.Hostname() && !strings.HasSuffix(u.Hostname(), "."+host) {
			continue
		}
		path := v.Path
		if !strings.HasPrefix(path, "/") {
			path = "/"
			if i := strings.LastIndex(u.Path, "/"); i > 0 {
				path = u.Path[:i]
			}
		}
		c := Cookie{v.Name, v.Value, host, path, 0, v.Domain == ""}
		if !v.Expires.IsZero() {
			c.Expires = v.Expires.Unix()
		}
		if v.MaxAge > 0 {
			c.Expires = time.Now().Unix() + int64(v.MaxAge)
		}
		ok := v.MaxAge >= 0 && c.valid()
		for k, old := range j.items {
			if old.Name == c.Name && old.Path == path && old.Domain == host {
				if !ok {
					j.items = append(j.items[:k], j.items[k+1:]...)
					changed = true
				} else if old != c {
					j.items[k] = c
					changed = true
				}
				ok = false
				break
			}
		}
		if ok {
			j.items = append(j.items, c)
			changed = true
		}
	}
	if (changed || j.dirty) && j.update != nil {
		j.dirty = !j.update(append([]Cookie(nil), j.items...))
	}
}
func authValues(cookies []*http.Cookie) [3]string {
	m := map[string]string{}
	for _, c := range cookies {
		if m[c.Name] == "" {
			m[c.Name] = c.Value
		}
	}
	a, b, c := m["SAPISID"], m["__Secure-1PAPISID"], m["__Secure-3PAPISID"]
	if a == "" {
		a = b
	}
	if a == "" {
		a = c
	}
	if b == "" {
		b = a
	}
	if c == "" {
		c = a
	}
	return [3]string{a, b, c}
}
