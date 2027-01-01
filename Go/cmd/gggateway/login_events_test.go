package main

import (
	"strings"
	"testing"
)

func TestGoogleSignInDestinations(t *testing.T) {
	for _, host := range []string{"accounts.google.com", "accounts.youtube.com", "accounts.google.com.hk", "accounts.google.co.jp", "consent.google.co.uk", "gds.google.com", "myaccount.google.com", "aistudio.google.com"} {
		if got := loginHost("https://" + host + "/accounts/SetSID?continue=not-logged"); got != host {
			t.Errorf("%q rejected", host)
		}
	}
	for _, raw := range []string{"https://accounts.google.test", "https://accounts.google.com.hk.example.com", "https://other.google.com.hk/", "http://accounts.youtube.com", "https://accounts.youtube.com:444/", "https://user:pass@accounts.google.com", "https://google.com.example.org", "https://recaptcha.net/outside", "https://www.google.co.jp/other", "https://accounts.youtube.com.invalid/", "file:///tmp/login"} {
		if loginHost(raw) != "" {
			t.Errorf("unexpected login origin %q", raw)
		}
	}
}

func TestLoginEventPipeOnlyRecordsStructuredDiagnostics(t *testing.T) {
	var messages []string
	w := &loginEventWriter{report: func(level, text string) { messages = append(messages, level+" "+text) }}
	data := "WebView: session=private\nGG_LOGIN {\"stage\":\"start\",\"id\":41,\"host\":\"accounts.google.com\",\"cookie\":\"private\"}\r\n" +
		"GG_LOGIN {\"stage\":\"failed\",\"id\":42,\"host\":\"accounts.youtube.com\",\"http\":503,\"webError\":13}\n" +
		"GG_LOGIN {\"stage\":\"blocked\",\"host\":\"https://accounts.google.com/?email=private@example.net\"}\n" +
		"GG_LOGIN {\"stage\":\"invalid private\"}\nGG_LOGIN {\"stage\":\"loaded\",\"host\":\"" + strings.Repeat("x", 700) + ".test\"}\n" +
		"GG_LOGIN {\"stage\":\"redirect\",\"id\":43,\"host\":\"aistudio.google.com\"}\n"
	for i := 0; i < len(data); i += 7 {
		end := min(len(data), i+7)
		if n, err := w.Write([]byte(data[i:end])); err != nil || n != end-i {
			t.Fatal("short write")
		}
	}
	log := strings.Join(messages, "\n")
	if len(messages) != 4 || strings.Contains(log, "private") || strings.Contains(log, "?") {
		t.Fatal("unexpected browser content in login diagnostic output")
	}
	for _, token := range []string{"#41", "accounts.google.com", "WARN", "#42", "accounts.youtube.com", "HTTP 503", "WebView2 13", "域名解析失败", "#43", "aistudio.google.com"} {
		if !strings.Contains(log, token) {
			t.Errorf("missing %s in %s", token, log)
		}
	}
	messages = nil
	_, _ = w.Write([]byte("GG_LOGIN {\"stage\":\"ready\",\"inPrivate\":true}\nGG_LOGIN {\"stage\":\"ready\",\"inPrivate\":false}\n"))
	readyLog := strings.Join(messages, "\n")
	if len(messages) != 2 || !strings.Contains(messages[0], "INFO 登录浏览器已就绪 · DBSC=已禁用 · InPrivate=true") ||
		!strings.Contains(messages[1], "WARN 登录浏览器已就绪 · DBSC=已禁用 · InPrivate=false") {
		t.Fatalf("unexpected ready diagnostics: %s", readyLog)
	}
}
