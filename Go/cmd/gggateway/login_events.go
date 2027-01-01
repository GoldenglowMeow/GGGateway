package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const studioHost = "aistudio.google.com"
const studioPage = "https://aistudio.google.com/prompts/new_chat"

// Same Google country domains as the Android login view (google.com/supported_domains).
const regionalSuffixes = `
    ad ae al am as at az ba be bf bg bi bj bs bt by ca cat cd cf cg ch ci cl cm cn co.ao co.bw co.ck co.cr
    co.id co.il co.in co.jp co.ke co.kr co.ls co.ma co.mz co.nz co.th co.tz co.ug co.uk co.uz co.ve co.vi
    co.za co.zm co.zw com com.af com.ag com.ar com.au com.bd com.bh com.bn com.bo com.br com.bz com.co
    com.cu com.cy com.do com.ec com.eg com.et com.fj com.gh com.gi com.gt com.hk com.jm com.kh com.kw com.lb
    com.ly com.mm com.mt com.mx com.my com.na com.ng com.ni com.np com.om com.pa com.pe com.pg com.ph com.pk
    com.pr com.py com.qa com.sa com.sb com.sg com.sl com.sv com.tj com.tr com.tw com.ua com.uy com.vc com.vn
    cv cz de dj dk dm dz ee es fi fm fr ga ge gg gl gm gr gy hn hr ht hu ie im iq is it je jo kg ki kz la li
    lk lt lu lv md me mg mk ml mn mu mv mw ne nl no nr nu pl pn ps pt ro rs ru rw sc se sh si sk sm sn so sr
    st td tg tl tm tn to tt vu ws
`

var googleRegions = strings.Fields(regionalSuffixes)

// Treat a regional sign-in redirect as part of Google login, without
// accepting arbitrary suffixes or extending the origin allowed to save.
func loginHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "google.com" || strings.HasSuffix(host, ".google.com") || host == "accounts.youtube.com" {
		return host
	}
	if (host == "www.recaptcha.net" || host == "recaptcha.net") && strings.HasPrefix(u.Path, "/recaptcha/") {
		return host
	}
	service, region, ok := strings.Cut(host, ".google.")
	if ok && slices.Contains(googleRegions, region) {
		switch service {
		case "accounts", "consent", "myaccount":
			return host
		case "www":
			if strings.HasPrefix(u.Path, "/accounts/") || strings.HasPrefix(u.Path, "/sorry/") || strings.HasPrefix(u.Path, "/recaptcha/") {
				return host
			}
		}
	}
	return ""
}

const eventPrefix = "GG_LOGIN "

// No URL, query, user info, arbitrary message or browser exception is accepted
// from the helper. Unexpected WebKit and WebView2 stderr is discarded.
type loginEvent struct {
	WebView2  bool   `json:"webView2,omitempty"`
	InPrivate *bool  `json:"inPrivate,omitempty"`
	Stage     string `json:"stage"`
	Host      string `json:"host,omitempty"`
	ID        uint64 `json:"id,omitempty"`
	HTTP      int32  `json:"http,omitempty"`
	WebError  int32  `json:"webError,omitempty"`
	GTKError  int32  `json:"gtkError,omitempty"`
}

type loginEventWriter struct {
	report   func(string, string)
	line     []byte
	overflow bool
}

func (w *loginEventWriter) Write(data []byte) (int, error) {
	for _, b := range data {
		switch {
		case b == '\n':
			if !w.overflow {
				if body, ok := bytes.CutPrefix(w.line, []byte(eventPrefix)); ok {
					var event loginEvent
					if json.Unmarshal(body, &event) == nil {
						event.report(w.report)
					}
				}
			}
			w.line = w.line[:0]
			w.overflow = false
		case len(w.line) >= 512:
			w.overflow = true
		default:
			w.line = append(w.line, b)
		}
	}
	return len(data), nil
}

var diagnosticHost = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,100}[a-z0-9]$`)

func (e loginEvent) report(report func(string, string)) {
	level := "INFO"
	var text string
	switch e.Stage {
	case "window":
		text = "登录窗口已打开"
	case "ready":
		text = "登录浏览器已就绪 · DBSC=已禁用"
		if e.InPrivate != nil {
			if *e.InPrivate {
				text += " · InPrivate=true"
			} else {
				level = "WARN"
				text += " · InPrivate=false"
			}
		}
	case "start":
		text = "开始加载"
	case "redirect":
		text = "重定向"
	case "loaded":
		text = "页面已加载"
	case "blocked":
		level, text = "WARN", "已阻止跳转"
	case "popup":
		text = "已阻止打开新窗口"
	case "cancel":
		text = "导航已取消"
	case "stale":
		level, text = "DEBUG", "忽略已被替换的导航回调"
	case "failed":
		level, text = "WARN", "页面加载失败"
	case "aborted":
		text = "页面已响应，加载提前结束"
	case "studio":
		text = "前往 AI Studio"
	case "save":
		text = "用户确认保存登录状态"
	case "missing":
		level, text = "WARN", "未检测到可保存的登录状态"
	case "terminated":
		level, text = "WARN", "网页进程已退出"
	default:
		return
	}
	if e.ID != 0 {
		text += fmt.Sprintf(" #%d", e.ID)
	}
	if e.Host != "" {
		if diagnosticHost.MatchString(e.Host) && strings.Contains(e.Host, ".") {
			text += " · " + e.Host
		} else {
			text += " · 未知站点"
		}
	}
	if e.HTTP >= 100 && e.HTTP <= 599 {
		text += fmt.Sprintf(" · HTTP %d", e.HTTP)
	}
	if e.WebError != 0 || e.WebView2 && e.HTTP == 0 {
		text += fmt.Sprintf(" · WebView2 %d（%s）", e.WebError, webErrorText(e.WebError))
	}
	if e.GTKError != 0 {
		text += fmt.Sprintf(" · WebKitGTK %d", e.GTKError)
	}
	report(level, text)
}

// Values from COREWEBVIEW2_WEB_ERROR_STATUS in WebView2.h.
const (
	webConnectionAborted = 9
	webCancelled         = 14
)

func webErrorText(code int32) string {
	switch code {
	case 0:
		return "未提供具体原因"
	case 1, 2, 3, 4, 5:
		return "证书验证失败"
	case 6:
		return "服务器不可达"
	case 7:
		return "连接超时"
	case 8:
		return "响应无效"
	case webConnectionAborted:
		return "连接中止"
	case 10:
		return "连接被重置"
	case 11:
		return "网络已断开"
	case 12:
		return "无法连接"
	case 13:
		return "域名解析失败"
	case webCancelled:
		return "导航已取消"
	case 15:
		return "重定向失败"
	case 17:
		return "需要身份验证"
	case 18:
		return "代理需要身份验证"
	default:
		return "加载失败"
	}
}
