package main

import (
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
)

func TestCommandReflectsActualConsole(t *testing.T) {
	for _, tc := range []struct {
		name string
		base string
		data gateway.M
		want string
	}{
		{"disabled", "", gateway.M{"desktopPanel": true, "webRunning": false, "consolePort": float64(18080)}, "Web 管理未开启，请使用内置面板 · API 未运行"},
		{"other port", "", gateway.M{"desktopPanel": true, "webRunning": true, "consolePort": float64(18081), "webHost": "127.0.0.1", "started": 1}, "控制台 http://127.0.0.1:18081 · API 运行中"},
		{"fixed ipv6", "", gateway.M{"webRunning": true, "webHost": "[::1]", "consolePort": float64(28081), "started": 1, "starting": true}, "控制台 http://[::1]:28081 · API 启动中"},
		{"conflict", "", gateway.M{"webRunning": false, "webFailure": "端口被占用", "started": 1, "paused": true}, "Web 管理启动失败，端口被占用 · API 已暂停"},
		{"paused while stopped", "http://127.0.0.1:18080", gateway.M{"paused": true}, "控制台 http://127.0.0.1:18080 · API 未运行"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := statusLine(tc.base, tc.data); got != tc.want {
				t.Fatalf("got %s, expected %s", got, tc.want)
			}
		})
	}
}

func TestInstanceStatusUsesLightweightCommand(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer serveInstance(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/status" {
			t.Errorf("unexpected command %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}), nil)()
	for action, want := range map[string]int{adminAction("status"): 204, "state": 404} {
		res, err := http.Post("http://"+ln.Addr().String()+"/admin/"+action, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s: got %d", action, res.StatusCode)
		}
	}
}
