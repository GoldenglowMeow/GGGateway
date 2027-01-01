package browser

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestStageDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		stage string
		err   error
		want  string
	}{
		{"WAA VM 初始化", scriptFailure("Error: GG_INIT_TIMEOUT\nprivate-script"), "15 秒内未收到脚本回调"},
		{"WAA 签名计算", scriptFailure("Error: GG_SIGN|TypeError\nprivate-input"), "JavaScript 异常 TypeError"},
		{"WAA 续签快照计算", scriptFailure("Error: GG_SIGN_TIMEOUT"), "15 秒内未收到脚本回调"},
		{"WAA 签名计算", context.DeadlineExceeded, "等待浏览器返回超时"},
		{"加载签名页", disconnected, "浏览器进程已退出"},
		{"WAA 签名计算", errTabClosed, "签名标签页已关闭"},
		{"加载签名页", scriptFailure("Error: GG_INIT|private-value"), "初始化失败"},
	} {
		got := atStage(tc.stage, time.Now().Add(-time.Second), tc.err)
		if !errors.Is(got, tc.err) || got.Error() != tc.err.Error() {
			t.Fatal("changed public error")
		}
		detail := FailureDiagnostic(got)
		if !strings.Contains(detail, tc.stage) || !strings.Contains(detail, tc.want) || !strings.Contains(detail, "elapsedMs=") || strings.Contains(detail, "private-") {
			t.Fatal(detail)
		}
	}
}
