package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
)

// Run in a transient systemd service with the same account and private /tmp.
// Neither the database nor any listener is needed for this check.
func checkLocalBrowser() error {
	var pool browser.Pool
	defer pool.Close()
	if err := pool.Check(context.Background()); err != nil {
		return err
	}
	fmt.Println(pool.BrowserName(), "· 可启动")
	return nil
}

func containerStoreError(dir string, cause error) error {
	if !errors.Is(cause, os.ErrPermission) && !errors.Is(cause, syscall.EROFS) {
		return cause
	}
	return fmt.Errorf("容器无法读写数据目录 %s，请检查挂载方式并授予 UID %d 读写权限（%w）", dir, os.Geteuid(), cause)
}

func shellArg(s string) string {
	if regexp.MustCompile(`^[a-zA-Z0-9._:/-]+$`).MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func localCommand() string {
	exe := os.Args[0]
	if !strings.ContainsRune(exe, '/') && strings.HasPrefix(exe, "-") {
		exe = "./" + exe
	}
	return shellArg(exe)
}

func portAdvice(o gateway.Options, fixedPort int) string {
	other := 18082
	for other == o.Port || other == o.ConsolePort() || other == fixedPort {
		other++
	}
	if fixedPort != 0 {
		return fmt.Sprintf("请修改 --admin 或 GG_ADMIN_ADDR 指定的管理地址，例如 127.0.0.1:%d", other)
	}
	if os.Getenv("GG_MANAGED") == "1" {
		if o.DualPort {
			return fmt.Sprintf("可用 ggg config --admin-port %d 修改管理端口", other)
		}
		return fmt.Sprintf("可用 ggg config --port %d 修改服务端口", other)
	}
	return fmt.Sprintf("可在原启动命令后指定其他管理端口，例如 %s serve --admin 127.0.0.1:%d", localCommand(), other)
}

func startupAdminCommand(dir, addr string) string {
	if os.Getenv("GG_MANAGED") == "1" {
		return "ggg admin"
	}
	cmd := localCommand() + " admin"
	cfg, _ := os.UserConfigDir()
	if dir != filepath.Join(cfg, "GGGateway") {
		cmd += " --data " + shellArg(dir)
	}
	if addr != "" {
		cmd += " --admin " + shellArg(addr)
	}
	return cmd
}

// Show a tunnel example only for a loopback listener. Neither the client's
// address nor the server's private SSH endpoint identifies its public host.
func sshExample(base string) string {
	u, err := url.Parse(base)
	if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		return ""
	}
	dest := "user@server"
	if name := os.Getenv("USER"); os.Getenv("SSH_CONNECTION") != "" && regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`).MatchString(name) {
		dest = name + "@server"
	}
	return "ssh -N -L " + u.Port() + ":" + u.Host + " " + dest
}

func printStartup(g *gateway.Gateway, base string, c gateway.Config, desktop, start bool, dir, addr string) {
	docker := g.Docker
	if docker {
		fmt.Printf("GG Gateway v%s · Docker · 控制台已启动，访问地址以宿主机端口映射为准\n", gateway.Version)
	} else {
		fmt.Printf("GG Gateway v%s · 管理地址 %s\n", gateway.Version, base)
	}
	if !c.ShowStartup {
		return
	}
	if err := g.AcknowledgeStartup(); err != nil {
		fmt.Println("未能保存启动状态", err)
	}
	if docker {
		if browser.Find() != "" {
			fmt.Println("签名浏览器服务已就绪")
		} else {
			fmt.Println("正在等待签名浏览器，可用 docker compose logs renderer 检查")
		}
		fmt.Println("数据目录", dir)
	} else if os.Geteuid() == 0 {
		fmt.Println("请用普通用户运行，浏览器无法以 root 身份启动")
	} else if path := browser.Find(); path != "" {
		fmt.Println("已检测到浏览器", filepath.Base(path))
	} else {
		fmt.Println("未检测到浏览器，" + browser.InstallHint())
	}
	if start {
		fmt.Println("即将启动 API 服务")
	} else {
		fmt.Println("API 尚未启动，请在控制台添加账号后点击「启动服务」")
	}
	switch {
	case os.Getenv("GG_ADMIN_KEY_FILE") != "":
		fmt.Println("管理密码由外部文件指定")
	case os.Getenv("GG_ADMIN_KEY") != "":
		fmt.Println("管理密码由环境变量指定")
	case docker && os.Getenv("GG_MANAGED") != "1":
		fmt.Println("运行 docker compose exec gggateway gggateway admin 查看管理密码")
	default:
		fmt.Println("运行", startupAdminCommand(dir, addr), "查看管理密码")
	}
	if docker {
		return
	}
	u, _ := url.Parse(base)
	if addr == "" && c.Options.LAN && !c.Options.DualPort {
		if lan := g.DesktopStatus().LANURL; lan != "" {
			fmt.Println("局域网管理地址", lan)
		}
	} else if !desktop && (addr == "" || strings.HasPrefix(addr, u.Hostname()+":") || strings.HasPrefix(addr, "[::1]:")) {
		if cmd := sshExample(base); cmd != "" {
			fmt.Println("远程访问时，在个人电脑上将下方登录地址替换为实际 SSH 地址，保持连接并打开", base)
			fmt.Println(cmd)
		}
	}
}

// Test the actual mount before prompting on a new install or interrupted
// upgrade. This check must never create a database or generate a password.
func deploymentConfigured(dir string) (bool, error) {
	if os.Getenv("GG_ADMIN_KEY") != "" || os.Getenv("GG_ADMIN_KEY_FILE") != "" {
		return true, nil
	}
	_, err := os.Stat(filepath.Join(dir, "admin.key"))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func initializeDeployment(store *gateway.Store, config gateway.Config, dir string, docker bool, initPort, initAdminPort int, passwordInput bool) error {
	old := config.Options
	if docker && (initPort != 0 || initAdminPort != 0) {
		return fmt.Errorf("Docker 请修改宿主机端口映射")
	}
	if initAdminPort != 0 && !old.DualPort {
		return fmt.Errorf("当前为单端口模式，请使用 --port 修改共用端口")
	}
	if initPort != 0 {
		config.Options.Port = initPort
	}
	if initAdminPort != 0 {
		config.Options.AdminPort = initAdminPort
	}
	next := config.Options
	if next.DualPort && next.AdminPort == next.Port {
		return fmt.Errorf("管理端口和服务端口不能相同")
	}
	for _, target := range []struct {
		port, previous int
		lan            bool
	}{{initPort, old.Port, old.LAN}, {initAdminPort, old.AdminPort, false}} {
		if target.port == 0 || target.port == target.previous {
			continue
		}
		if target.port < 1025 || target.port > 65535 {
			return fmt.Errorf("请选择 1025 到 65535 之间的可用端口")
		}
		host := "127.0.0.1"
		if target.lan {
			host = "0.0.0.0"
		}
		ln, err := net.Listen("tcp4", net.JoinHostPort(host, strconv.Itoa(target.port)))
		if err != nil {
			return fmt.Errorf("端口 %d 不可用，请选择其他端口", target.port)
		}
		defer ln.Close()
	}
	if passwordInput {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1027))
		if err != nil || len(raw) >= 1027 {
			return fmt.Errorf("无法读取管理密码或长度超过限制")
		}
		if err = gateway.SetInitialPassword(dir, strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")); err != nil {
			return err
		}
	}
	if old.Port != next.Port || old.AdminPort != next.AdminPort {
		return store.Save(config)
	}
	return nil
}
