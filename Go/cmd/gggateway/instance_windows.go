package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// Winio creates the first pipe atomically and rejects remote clients. Reserve
// it before opening the database or creating credentials. No stale lock files.
func instanceName(dir string) (string, string, error) {
	path, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	if resolved, e := filepath.EvalSymlinks(path); e == nil {
		path = resolved
	}
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", "", err
	}
	sid := current.User.Sid.String()
	digest := sha256.Sum256([]byte(sid + "\n" + strings.ToLower(path)))
	return fmt.Sprintf("\\\\.\\pipe\\GGGateway-%x", digest[:16]), sid, nil
}

func localInstance(dir, sub string, desktop, quiet bool) (net.Listener, bool, error) {
	if sub != "" && sub != "serve" {
		return nil, false, nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, false, err
	}
	name, sid, err := instanceName(dir)
	if err != nil {
		return nil, false, err
	}
	ln, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")"})
	if err == nil {
		return ln, false, nil
	}
	if !desktop {
		return nil, false, errors.New("无法独占数据目录，请检查是否已运行 GG Gateway")
	}
	action := "open"
	if quiet {
		action = "ping"
	}
	err = checkInstanceActivation(instanceCommand(dir, action))
	return nil, err == nil, err
}

// ListenPipe is expected to fail when another instance owns the directory.
// Only the subsequent request tells us why activation failed.
func checkInstanceActivation(res *http.Response, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("本机实例响应超时，请稍后重新打开 GG Gateway")
	}
	if err != nil {
		return fmt.Errorf("无法连接本机实例，请检查 GG Gateway 是否正在启动：%w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New("此数据目录已由后台服务使用，请打开 Web 控制台")
	}
	return nil
}

func instanceCommand(dir, action string) (*http.Response, error) {
	name, _, err := instanceName(dir)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := winio.DialPipeContext(ctx, name)
		if err == nil && action == "open" {
			if handle, ok := conn.(interface{ Fd() uintptr }); ok {
				var pid uint32
				if windows.GetNamedPipeServerProcessId(windows.Handle(handle.Fd()), &pid) == nil {
					allowLoginForeground(int(pid))
				}
			}
		}
		return conn, err
	}}
	client := http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return client.Post("http://local/admin/"+action, "application/json", strings.NewReader("{}"))
}
