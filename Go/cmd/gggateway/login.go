package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browserproc"
	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
)

const studioLoginURL = "https://accounts.google.com/ServiceLogin?continue=https%3A%2F%2Faistudio.google.com%2Fprompts%2Fnew_chat"

func desktopEnvironment() bool {
	for _, name := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY", "GG_RENDERER_SOCKET"} {
		if os.Getenv(name) != "" {
			return false
		}
	}
	return os.Getenv("GG_CONTAINER") != "1" && graphicalSession()
}

func loginEnvironment() []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(strings.ToUpper(entry), "=")
		if !strings.HasPrefix(name, "GG_") && !strings.HasPrefix(name, "WEBVIEW2_") && !strings.HasPrefix(name, "WEBKIT_INSPECTOR_") {
			env = append(env, entry)
		}
	}
	return env
}

// No command-line URL, account data or existing browser profile is accepted.
// A short-lived child owns a new WebView session. It can only return a result
// to this process over its inherited pipe after the native save action.
func nativeLogin(ctx context.Context, report func(string, string)) (gateway.DesktopSession, error) {
	var result gateway.DesktopSession
	if !desktopEnvironment() {
		return result, errors.New("本机桌面不可用")
	}
	cmd, err := loginCommand()
	if err != nil {
		return result, err
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	dir, err := os.MkdirTemp("", "gggateway-login-")
	if err != nil {
		return result, err
	}
	var pipe bytes.Buffer
	cmd.Dir = dir
	cmd.Env = loginEnvironment()
	cmd.Stdin = strings.NewReader("GGGateway login\n")
	cmd.Stdout = &pipe
	// stdout contains the private login result. Only the typed events from
	// the diagnostic pipe are eligible to enter the runtime log.
	cmd.Stderr = &loginEventWriter{report: report}
	child, err := browserproc.Start(cmd, dir)
	if err != nil {
		return result, err
	}
	allowLoginForeground(cmd.Process.Pid)
	select {
	case <-ctx.Done():
		child.Stop(0)
		return result, ctx.Err()
	case <-child.Done():
	}
	if !cmd.ProcessState.Success() {
		report("WARN", fmt.Sprintf("登录窗口进程退出，退出码 %d", cmd.ProcessState.ExitCode()))
		return gateway.DesktopSession{}, errors.New("无法完成网页登录")
	}
	if pipe.Len() > 1<<20 || json.Unmarshal(pipe.Bytes(), &result) != nil {
		return gateway.DesktopSession{}, errors.New("无法完成网页登录")
	}
	return result, ctx.Err()
}
