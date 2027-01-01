package browser

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLauncherPicksWorkingBrowserAcrossIdle(t *testing.T) {
	edge := filepath.Join("automatic", "msedge.exe")
	chrome := filepath.Join("private-directory", "chrome.exe")
	var log []string
	run := func(ctx context.Context, bin string) (*process, error) {
		log = append(log, bin)
		if bin == edge {
			return nil, errors.New("等待调试端口时退出，退出码 0")
		}
		return &process{}, nil
	}
	p, err := tryBrowsers(t.Context(), []string{edge, chrome}, "", run)
	if err != nil || !slices.Equal(log, []string{edge, chrome}) {
		t.Fatal(log, err)
	}
	var b Pool
	b.selected.Store(&p.startedWith)
	if b.BrowserName() != "chrome.exe" || !strings.Contains(b.PreviousFailure(), "msedge.exe") ||
		strings.Contains(b.PreviousFailure(), "automatic") {
		t.Fatal(b.BrowserName(), b.PreviousFailure())
	}
	log = nil
	_, err = tryBrowsers(t.Context(), []string{edge, chrome}, p.startedWith.bin, run)
	if err != nil || !slices.Equal(log, []string{chrome}) {
		t.Fatal(log, err)
	}
}

func TestBrowserSearchRespectsManualSelection(t *testing.T) {
	t.Setenv("GG_RENDERER_SOCKET", "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GG_BROWSER", exe)
	if paths := candidates(false); len(paths) != 1 || !strings.EqualFold(paths[0], exe) {
		t.Fatal(paths)
	}
	t.Setenv("GG_BROWSER", filepath.Join(t.TempDir(), "does-not-exist.exe"))
	if bins := candidates(false); len(bins) != 0 {
		t.Fatal(bins)
	}
	if _, err := start(t.Context()); err == nil || !strings.Contains(err.Error(), "GG_BROWSER") {
		t.Fatal(err)
	}
}

func TestBrowserFallbackHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	count := 0
	_, err := tryBrowsers(ctx, []string{"msedge.exe", "chrome.exe"}, "", func(ctx context.Context, bin string) (*process, error) {
		count++
		cancel()
		return nil, disconnected
	})
	if !errors.Is(err, context.Canceled) || count != 1 {
		t.Fatalf("tries=%d err=%v", count, err)
	}
}

func TestBrowserLaunchTimeoutAndExit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	global, _ := ctx.Deadline()
	_, err := tryBrowsers(ctx, []string{"msedge.exe", "chrome.exe"}, "", func(ctx context.Context, bin string) (*process, error) {
		until, _ := ctx.Deadline()
		if bin == "msedge.exe" {
			if !until.Before(global) {
				t.Fatal("no time reserved for a second browser")
			}
			return nil, atStage("等待调试端口", time.Now(), context.DeadlineExceeded)
		}
		if !until.Equal(global) {
			t.Fatal("last browser did not get remaining time")
		}
		return nil, errors.New("初始化失败")
	})
	var startup *StartError
	if !errors.As(err, &startup) || !strings.Contains(err.Error(), "msedge.exe 等待调试端口超时") || !strings.Contains(err.Error(), "chrome.exe 初始化失败") {
		t.Fatal(err)
	}
}

func TestExitBeforeControlChannel(t *testing.T) {
	if os.Getenv("GG_TEST_BROWSER_EXIT") == "yes" {
		os.Stderr.WriteString("example private data with no known error pattern")
		os.Exit(23)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestExitBeforeControlChannel$")
	cmd.Env = append(os.Environ(), "GG_TEST_BROWSER_EXIT=yes")
	var log startupLog
	cmd.Stderr = &log
	if err := cmd.Run(); err == nil {
		t.Fatal("expected exit")
	}
	detail := log.exited(cmd.ProcessState, "等待调试端口").Error()
	if !strings.Contains(detail, "退出码 23") || !strings.Contains(detail, "等待调试端口") ||
		strings.Contains(detail, "private") || strings.Contains(detail, "沙箱") {
		t.Fatal(detail)
	}
}

func TestBrowserLaunchArgumentsAndRedaction(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "测试 空格")
	for _, name := range []string{"msedge.exe", "chrome.exe", "chrome-headless-shell"} {
		args := browserArgs(name, dir)
		if !slices.Contains(args, "--user-data-dir="+dir) || !slices.Contains(args, "--remote-debugging-address=127.0.0.1") ||
			!slices.Contains(args, "--disable-blink-features=AutomationControlled") ||
			slices.Contains(args, "--no-sandbox") || slices.Contains(args, "--disable-web-security") {
			t.Fatal(args)
		}
		if (name == "msedge.exe") != (args[0] == "--headless=new") {
			t.Fatal(args)
		}
	}
	for input, want := range map[string]string{
		"Remote debugging is disabled":        "本地调试",
		"Failed to create a ProcessSingleton": "临时用户目录",
		"access is denied":                    "权限",
		"unknown":                             "启动未完成",
	} {
		var l startupLog
		l.Write([]byte(input + " SECRET_USER_DIRECTORY"))
		if text := l.failure().Error(); !strings.Contains(text, want) || strings.Contains(text, "SECRET") {
			t.Fatal(text)
		}
	}
}

func TestConcurrentStartupFailureIsNotPermanent(t *testing.T) {
	var b Pool
	previous := errors.New("first failure")
	b.failure = previous
	b.failedAt = time.Now().Add(time.Second)
	if _, err := b.enter(t.Context()); err != previous {
		t.Fatal("queued caller relaunched the process", err)
	}
	b.failedAt = time.Now().Add(-time.Second)
	t.Setenv("GG_RENDERER_SOCKET", "")
	t.Setenv("GG_BROWSER", filepath.Join(t.TempDir(), "missing"))
	if _, err := b.enter(t.Context()); err == nil || err == previous {
		t.Fatal("later retry blocked", err)
	}
}
