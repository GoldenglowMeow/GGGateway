package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/web"
)

func TestPanelLocalAssetsOnly(t *testing.T) {
	h := web.Handler()
	for _, p := range []string{"", "panel.js", "app.js", "style.css", "records.js", "fonts/Inter.woff2", "pages.css", "icon.png"} {
		r := panelFile(h, panelURL+p)
		if r.status != 200 || r.Len() == 0 || r.header.Get("Content-Type") == "" || r.header.Get("Content-Security-Policy") == "" {
			t.Fatalf("%s not served, %d", p, r.status)
		}
	}
	for _, raw := range []string{"https://example.net/", "https://panel.gggateway.invalid.example.net/", panelURL + "admin/state", panelURL + "x/../app.js", panelURL + "%61pp.js", panelURL + "?token=xx", "file:///tmp/index.html"} {
		if panelDocument(raw) || panelFile(h, raw).status != 404 {
			t.Errorf("unexpected local request %s", raw)
		}
	}
}
func TestPanelStreamBoundedExportCancelAndReopen(t *testing.T) {
	data := bytes.Repeat([]byte("GG 大报文🍬\n"), 180000)
	replies := make(chan panelResponse, 16)
	exited := make(chan string, 4)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { exited <- r.URL.Path }()
		switch r.URL.Path {
		case "/admin/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: ready\n\n")
			if http.NewResponseController(w).Flush() != nil {
				panic("flush")
			}
			<-r.Context().Done()
		case "/admin/exportCapture":
			_, _ = w.Write(data)
		case "/admin/start":
			http.Error(w, "busy", 400)
		default:
			panic(r.URL.Path)
		}
	})
	bridge := newBridge(t.Context(), h, func(_ context.Context, m panelResponse) error {
		m.Data = bytes.Clone(m.Data)
		replies <- m
		return nil
	})
	defer bridge.close()
	read := func() panelResponse {
		t.Helper()
		select {
		case m := <-replies:
			return m
		case <-time.After(4 * time.Second):
			t.Fatal("missing response")
			return panelResponse{}
		}
	}
	call := func(id string) {
		bridge.receive(panelRequest{ID: id, Op: "call", Action: id, Body: json.RawMessage("{}")})
	}
	call("../admin/start")
	call("events")
	if msg := read(); msg.Status != 200 || msg.Type != "text/event-stream" {
		t.Fatal("missing stream headers")
	}
	if msg := read(); !strings.HasPrefix(string(msg.Data), "event: ready") {
		t.Fatal("missing flush")
	}
	bridge.receive(panelRequest{ID: "events", Op: "cancel"})
	if id := <-exited; id != "/admin/events" {
		t.Fatal(id)
	}
	call("exportCapture")
	if read().Status != 200 {
		t.Fatal("missing response status")
	}
	var got bytes.Buffer
	blocks := 0
	for {
		msg := read()
		if msg.Failed || len(msg.Data) > panelBlock {
			t.Fatal("unbounded chunk")
		}
		if msg.Done {
			break
		}
		got.Write(msg.Data)
		blocks++
		if blocks >= 4 {
			bridge.receive(panelRequest{ID: msg.ID, Op: "ack"})
		}
	}
	if !bytes.Equal(data, got.Bytes()) {
		t.Fatal("export truncated")
	}
	<-exited
	call("start")
	if read().Status != 400 || string(read().Data) != "busy\n" || !read().Done {
		t.Fatal("error not delivered")
	}
	<-exited
	call("exportCapture")
	for range 5 {
		read()
	}
	bridge.close()
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("closing the panel did not cancel blocked export")
	}
}

func TestPanelBootLocationsAndDiagnostics(t *testing.T) {
	for _, p := range []string{panelURL, strings.TrimSuffix(panelURL, "/")} {
		if !panelLocation(p, false) || panelLocation(p, true) {
			t.Fatalf("unrecognized memory page %q", p)
		}
	}
	if !panelLocation(mappedPanelURL, true) || panelLocation(mappedPanelURL, false) {
		t.Fatal("mapping origin")
	}
	for _, p := range []string{panelURL + "#access=secret", mappedPanelURL + "?x=1", panelURL + "data.html", "https://other.invalid/index.html"} {
		if panelLocation(p, true) || panelLocation(p, false) {
			t.Fatalf("untrusted document %q", p)
		}
	}
	if result := panelScriptError(panelRequest{File: "app.js", Fault: "TypeError", Line: 75}); result != "app.js 第 75 行 · TypeError" {
		t.Fatal(result)
	}
	if result := panelScriptError(panelRequest{File: "secret.html#private.js", Fault: "user-data", Line: 0}); result != "页面脚本 执行失败" {
		t.Fatal(result)
	}
	var boot panelBoot
	boot.begin("等待本地页面导航")
	boot.resources = 23
	boot.fault = "未收到主题消息"
	text := boot.detail()
	if !strings.Contains(text, "23") || !strings.Contains(text, "等待本地页面导航") || !strings.Contains(text, boot.fault) {
		t.Fatal(text)
	}
	boot.begin("备用")
	if boot.ready || boot.resources != 0 || boot.fault != "" {
		t.Fatal("stale panel boot state")
	}
}
