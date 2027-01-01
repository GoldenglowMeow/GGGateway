package browser

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Only allow known stage codes across the CDP boundary. Exception descriptions
// may contain a script, user input, or a stack with full URLs.
func scriptFailure(description string) error {
	line, _, _ := strings.Cut(description, "\n")
	code, kind, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, "Error: ")), "|")
	message := scriptMessage(code)
	switch kind {
	case "TypeError", "SyntaxError", "ReferenceError", "RangeError", "EvalError", "URIError", "SecurityError", "InvalidStateError", "NotSupportedError":
		return &scriptError{message, kind, false}
	}
	return &scriptError{message, "", code == "GG_SIGN_TIMEOUT" || code == "GG_INIT_TIMEOUT"}
}

type scriptError struct {
	error
	kind            string
	callbackTimeout bool
}

func scriptMessage(code string) error {
	switch code {
	case "GG_FRAME":
		return errors.New("签名页面加载失败")
	case "GG_CONNECT":
		return errors.New("无法连接签名页面")
	case "GG_CLOSED":
		return errors.New("签名页面已关闭")
	case "GG_ENTRY":
		return errors.New("WAA 解释器缺少初始化入口")
	case "GG_SOURCE":
		return errors.New("WAA 解释器为空")
	case "GG_INIT":
		return errors.New("WAA 解释器初始化失败")
	case "GG_INIT_TIMEOUT":
		return errors.New("WAA 解释器初始化超时")
	case "GG_SNAPSHOT":
		return errors.New("WAA 解释器未提供签名函数")
	case "GG_NOT_READY":
		return errors.New("WAA 解释器尚未就绪")
	case "GG_SIGN_TIMEOUT":
		return errors.New("WAA 签名计算超时")
	case "GG_SIGN":
		return errors.New("WAA 签名计算失败")
	}
	return errors.New("浏览器执行签名脚本失败")
}

// A stage wraps the original error without changing its public text or its
// cancellation/timeout identity. Never put CDP descriptions in diagnostics.
type stageError struct {
	error
	stage   string
	elapsed time.Duration
}

func (e *stageError) Unwrap() error { return e.error }
func atStage(stage string, started time.Time, err error) error {
	return &stageError{err, stage, time.Since(started)}
}

// FailureDiagnostic returns only locally generated labels.
func FailureDiagnostic(err error) string {
	var stage *stageError
	if !errors.As(err, &stage) {
		return ""
	}
	reason := "执行失败"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		reason = "等待浏览器返回超时"
	case errors.Is(err, disconnected):
		reason = "浏览器进程已退出"
	case errors.Is(err, errTabClosed):
		reason = "签名标签页已关闭"
	default:
		var script *scriptError
		if errors.As(err, &script) {
			switch {
			case script.callbackTimeout:
				reason = "15 秒内未收到脚本回调"
			case script.kind != "":
				reason = "JavaScript 异常 " + script.kind
			default:
				reason = script.Error()
			}
		}
	}
	return fmt.Sprintf("%s · %s elapsedMs=%d", stage.stage, reason, stage.elapsed.Milliseconds())
}

// exec.Cmd.Wait joins its stderr writer. Never expose the raw log.
type startupLog struct{ bytes []byte }

func (l *startupLog) Write(p []byte) (int, error) {
	const limit = 8192
	if len(l.bytes) < limit {
		l.bytes = append(l.bytes, p[:min(len(p), limit-len(l.bytes))]...)
	}
	return len(p), nil
}
func (l *startupLog) failure() error {
	reason := strings.ToLower(string(l.bytes))
	switch {
	case strings.Contains(reason, "cannot track application process"), strings.Contains(reason, "cannot run snap applications"):
		return errors.New("Snap 无法建立浏览器进程所需的用户会话，请改用非 Snap 版浏览器")
	case strings.Contains(reason, "cannot update snap namespace"), strings.Contains(reason, "snap-update-ns failed"):
		return errors.New("Snap 无法在当前用户环境中启动，请改用非 Snap 版浏览器")
	case strings.Contains(reason, "remote debugging is disabled"), strings.Contains(reason, "remote debugging is disallowed"):
		return errors.New("浏览器已禁用本地调试")
	case strings.Contains(reason, "non-default data directory"), strings.Contains(reason, "non-standard data directory"):
		return errors.New("浏览器未使用指定的独立数据目录")
	case strings.Contains(reason, "processsingleton"), strings.Contains(reason, "profile appears to be in use"):
		return errors.New("浏览器无法锁定临时用户目录")
	case strings.Contains(reason, "error writing devtools active port"), strings.Contains(reason, "failed to write devtoolsactiveport"):
		return errors.New("浏览器无法写入调试端口文件")
	case strings.Contains(reason, "cannot create user data directory"), strings.Contains(reason, "failed to create a user data directory"):
		return errors.New("浏览器无法创建临时用户目录")
	case strings.Contains(reason, "old headless mode has been removed"):
		return errors.New("浏览器不再支持旧版无界面模式")
	case strings.Contains(reason, "running as root"):
		return errors.New("无法以 root 身份启动浏览器，请使用普通用户运行")
	case strings.Contains(reason, "no usable sandbox"), strings.Contains(reason, "failed to move to new namespace"), strings.Contains(reason, "suid sandbox helper"):
		return errors.New("浏览器沙箱不可用，请检查系统沙箱配置或使用 Docker 版")
	case strings.Contains(reason, "error while loading shared libraries"):
		return errors.New("浏览器缺少必要的动态库，请检查浏览器安装")
	case strings.Contains(reason, "permission denied"), strings.Contains(reason, "access is denied"):
		return errors.New("浏览器启动失败，请检查执行权限和临时目录权限")
	}
	return errors.New("启动未完成")
}
