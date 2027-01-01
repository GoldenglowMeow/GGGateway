package browser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

func managedLinuxService() bool {
	return runtime.GOOS == "linux" && os.Getenv("GG_MANAGED") == "1" &&
		os.Getenv("GG_CONTAINER") != "1" && os.Getenv("GG_RENDERER_SOCKET") == ""
}

// StartupTimeout covers cold process creation and the first tab. Earlier
// caller deadlines still apply. Warm tabs use the normal allocation timeout.
func StartupTimeout() time.Duration {
	if managedLinuxService() {
		return 35 * time.Second
	}
	return 15 * time.Second
}

// Find reports installation, not a successful handshake. Avoid walking every
// PATH entry on each console refresh when the first candidate is installed.
func Find() string {
	if sock := os.Getenv("GG_RENDERER_SOCKET"); sock != "" {
		if _, err := os.Stat(sock); err == nil {
			return "chromium-headless-shell"
		}
		return ""
	}
	if bins := candidates(true); len(bins) > 0 {
		return bins[0]
	}
	return ""
}

func candidates(firstOnly bool) []string {
	// An explicit choice must not silently switch to another application.
	if path := os.Getenv("GG_BROWSER"); path != "" {
		if bin, err := exec.LookPath(path); err == nil {
			return []string{bin}
		}
		return nil
	}
	var paths []string
	if runtime.GOOS == "windows" {
		for _, root := range []string{"PROGRAMFILES(X86)", "PROGRAMFILES", "LOCALAPPDATA"} {
			if base := os.Getenv(root); base != "" {
				for _, suffix := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`, `Chromium\Application\chrome.exe`} {
					paths = append(paths, filepath.Join(base, suffix))
				}
			}
		}
	}
	paths = append(paths, "chrome-headless-shell", "chromium-headless-shell", "headless_shell", "chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "msedge", "chrome")
	var bins, snaps []string
	for _, path := range paths {
		bin, err := exec.LookPath(path)
		if err != nil {
			continue
		}
		if runtime.GOOS == "linux" && isSnapBrowser(bin) {
			// A managed service has no Snap user session and cannot read
			// the browser's private /tmp. Keep desktop overrides possible.
			if !managedLinuxService() && len(snaps) == 0 {
				snaps = append(snaps, bin)
			}
			continue
		}
		if firstOnly {
			return []string{bin}
		}
		if !slices.ContainsFunc(bins, func(p string) bool { return sameBrowser(p, bin) }) {
			bins = append(bins, bin)
		}
	}
	return append(bins, snaps...)
}

func sameBrowser(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	left, err := os.Stat(a)
	right, other := os.Stat(b)
	return err == nil && other == nil && os.SameFile(left, right)
}

func isSnapBrowser(bin string) bool {
	if strings.HasPrefix(bin, "/snap/bin/") || strings.HasPrefix(bin, "/var/lib/snapd/snap/bin/") {
		return true
	}
	if target, err := filepath.EvalSymlinks(bin); err == nil && target == "/usr/bin/snap" {
		return true
	}
	// Ubuntu's transitional .deb installs a shell launcher in /usr/bin.
	if name := filepath.Base(bin); name != "chromium-browser" && name != "chromium" {
		return false
	}
	info, err := os.Stat(bin)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return false
	}
	f, err := os.Open(bin)
	if err != nil {
		return false
	}
	defer f.Close()
	script, _ := io.ReadAll(io.LimitReader(f, 8192))
	return bytes.HasPrefix(script, []byte("#!")) && bytes.Contains(script, []byte("/snap/bin/chromium"))
}

func browserName(bin string) string {
	name := strings.ToLower(filepath.Base(bin))
	switch strings.TrimSuffix(name, ".exe") {
	case "msedge", "chrome", "chromium", "chrome-headless-shell", "chromium-headless-shell", "headless_shell", "chromium-browser", "google-chrome", "google-chrome-stable":
		return name
	default:
		return "指定的浏览器"
	}
}

func browserArgs(bin, dir string) []string {
	mode := "--headless"
	if strings.EqualFold(filepath.Base(bin), "msedge.exe") {
		mode = "--headless=new"
	}
	return []string{
		mode, "--disable-blink-features=AutomationControlled", "--disable-background-networking", "--disable-sync", "--disable-extensions", "--disable-default-apps",
		"--disable-dev-shm-usage", "--no-first-run", "--mute-audio", "--no-proxy-server",
		"--host-resolver-rules=MAP * ~NOTFOUND", "--enable-logging=stderr", "--log-level=2",
		"--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0", "--user-data-dir=" + dir, "about:blank",
	}
}

// Only the pool retains the original path. Never expose the command line,
// profile directory, websocket address or raw browser stderr in a response.
type launchInfo struct {
	bin, previous string
	handoff       bool
}

func (b *Pool) HandedOff() bool {
	selected := b.selected.Load()
	return selected != nil && selected.handoff
}

func (b *Pool) BrowserName() string {
	if selected := b.selected.Load(); selected != nil {
		return browserName(selected.bin)
	}
	return ""
}

func (b *Pool) PreviousFailure() string {
	if selected := b.selected.Load(); selected != nil {
		return selected.previous
	}
	return ""
}

type StartError struct {
	detail string
	cause  error
}

func (e *StartError) Error() string { return e.detail }
func (e *StartError) Unwrap() error { return e.cause }

func tryBrowsers(ctx context.Context, bins []string, preferred string, run func(context.Context, string) (*process, error)) (*process, error) {
	if len(bins) == 0 {
		if os.Getenv("GG_BROWSER") != "" {
			return nil, &StartError{detail: "找不到 GG_BROWSER 指定的浏览器，请检查可执行文件路径", cause: unavailable}
		}
		msg := unavailable.Error()
		if managedLinuxService() {
			msg = "未找到可用的原生浏览器，" + InstallHint()
		}
		return nil, &StartError{detail: msg, cause: unavailable}
	}
	if i := slices.Index(bins, preferred); i > 0 {
		copy(bins[1:i+1], bins[:i])
		bins[0] = preferred
	}
	var failures []string
	var last error
	for i, bin := range bins {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.Canceled) || last == nil {
				return nil, err
			}
			break
		}
		attempt := ctx
		cancel := func() {}
		// Reserve time for subsequent candidates under the same deadline.
		if deadline, ok := ctx.Deadline(); ok && i < len(bins)-1 {
			remaining := time.Until(deadline)
			left := time.Duration(len(bins) - i)
			attempt, cancel = context.WithTimeout(ctx, max(remaining/left, remaining-5*time.Second*(left-1)))
		}
		p, err := run(attempt, bin)
		cancel()
		if err == nil {
			if ctx.Err() != nil {
				p.close()
				return nil, ctx.Err()
			}
			p.startedWith = launchInfo{bin: bin, previous: strings.Join(failures, "；")}
			return p, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil, context.Canceled
		}
		last = err
		reason := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			reason = "初始化超时"
			var stage *stageError
			if errors.As(err, &stage) {
				reason = stage.stage + "超时"
			}
		}
		failures = append(failures, browserName(bin)+" "+reason)
	}
	return nil, &StartError{detail: strings.Join(failures, "；"), cause: last}
}

func launchSystemError(stage string, err error) error {
	var number syscall.Errno
	if errors.As(err, &number) {
		return fmt.Errorf("%s（系统错误 %d）", stage, number)
	}
	return errors.New(stage)
}

func (l *startupLog) exited(state *os.ProcessState, stage string) error {
	code := "未知"
	if state != nil {
		status := state.ExitCode()
		switch {
		case runtime.GOOS == "windows" && uint32(status) > 65535:
			code = fmt.Sprintf("0x%08X", uint32(status))
		case status < 0:
			code = state.String()
		default:
			code = fmt.Sprint(status)
		}
	}
	return fmt.Errorf("%s（%s时退出，退出码 %s）", l.failure(), stage, code)
}

// InstallHint gives a distribution-specific suggestion for native Linux deployments.
func InstallHint() string {
	b, _ := os.ReadFile("/etc/os-release")
	for _, line := range strings.Split(string(b), "\n") {
		id, ok := strings.CutPrefix(line, "ID=")
		if !ok {
			continue
		}
		switch strings.Trim(id, "\"") {
		case "ubuntu":
			if runtime.GOARCH == "amd64" {
				return "建议安装 Google Chrome 官方 .deb 包或使用 Docker。Snap 版 Chromium 不适用于默认服务配置"
			}
			return "请安装非 Snap 版 Chromium 或使用 Docker"
		case "debian":
			return "可执行 sudo apt install chromium-headless-shell"
		case "fedora":
			return "可执行 sudo dnf install chromium"
		case "arch":
			return "可执行 sudo pacman -S chromium"
		}
	}
	return "请安装 Chromium、Chrome 或 Chromium Headless Shell，也可通过 GG_BROWSER 指定路径"
}
