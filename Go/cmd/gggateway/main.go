// Command gggateway runs the desktop and headless editions of GG Gateway.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
	"github.com/GoldenglowMeow/GGGateway/Go/web"
)

func main() {
	if err := run(); err != nil {
		log.Print(err)
		showError(err.Error())
		os.Exit(1)
	}
}
func run() error {
	sub := ""
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		args = args[1:]
	}
	switch sub {
	case "version":
		fmt.Println("GG Gateway v" + gateway.Version)
		return nil
	case "", "serve", "admin", "doctor", "status", "start", "stop":
	case "init":
		if runtime.GOOS != "linux" {
			return fmt.Errorf("init 仅用于 Linux 安装")
		}
	default:
		return fmt.Errorf("未知命令 %s", sub)
	}
	flags := flag.NewFlagSet("gggateway", flag.ContinueOnError)
	dir := flags.String("data", os.Getenv("GG_DATA_DIR"), "数据目录")
	addr := flags.String("admin", os.Getenv("GG_ADMIN_ADDR"), "开启 Web 管理并指定监听地址，如 127.0.0.1:18081")
	start := flags.Bool("start", false, "启动时同时运行 API 服务")
	quiet := flags.Bool("no-open", false, "仅后台运行，不打开管理面板或浏览器")
	var passwordInput, checkInit, checkBrowser bool
	var initPort, initAdminPort int
	if sub == "init" {
		flags.BoolVar(&passwordInput, "password-stdin", false, "从标准输入设置首次安装的管理密码")
		flags.IntVar(&initPort, "port", 0, "配置服务端口（仅停机时使用）")
		flags.IntVar(&initAdminPort, "admin-port", 0, "配置双端口模式的管理端口（仅停机时使用）")
		flags.BoolVar(&checkInit, "check", false, "检查是否已有管理密码")
		flags.BoolVar(&checkBrowser, "check-browser", false, "仅检查当前用户能否启动浏览器")
	}
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "GG Gateway [serve|admin|status|start|stop|doctor|version] [选项]")
		if runtime.GOOS == "linux" {
			fmt.Fprintln(flags.Output(), "首次安装或停机设置端口：gggateway init [--port 端口] [--admin-port 管理端口] [--password-stdin]")
		}
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("不支持额外参数，请使用 --help 查看用法")
	}
	if checkBrowser {
		if checkInit || passwordInput || initPort != 0 || initAdminPort != 0 {
			return fmt.Errorf("--check-browser 不能与其他初始化选项同时使用")
		}
		return checkLocalBrowser()
	}
	if *dir == "" {
		cfg, e := os.UserConfigDir()
		if e != nil {
			return e
		}
		*dir = filepath.Join(cfg, "GGGateway")
	}
	if checkInit {
		if passwordInput || initPort != 0 || initAdminPort != 0 {
			return fmt.Errorf("--check 不能与初始化选项同时使用")
		}
		configured, err := deploymentConfigured(*dir)
		if err != nil {
			return err
		}
		if configured {
			fmt.Println("configured")
		} else {
			fmt.Println("empty")
		}
		return nil
	}
	docker := os.Getenv("GG_CONTAINER") == "1"
	host, fixedPort, err := consoleBinding(*addr, docker)
	if err != nil {
		return err
	}
	desktop := sub == "" && desktopEnvironment()
	native := desktop && runtime.GOOS == "windows"
	if runtime.GOOS == "windows" && sub != "" && sub != "serve" && sub != "admin" {
		// Never send the password to a process that happens to own the HTTP
		// port. A local command also does not need to open the live database.
		res, e := instanceCommand(*dir, adminAction(sub))
		return printCommand(sub, "", res, e)
	}
	instance, handled, err := localInstance(*dir, sub, desktop, *quiet)
	if err != nil || handled {
		return err
	}
	if instance != nil {
		defer instance.Close()
	}
	store, err := gateway.OpenStore(*dir)
	if err != nil {
		if docker {
			return containerStoreError(*dir, err)
		}
		return err
	}
	defer store.Close()
	config, err := store.Load()
	if err != nil {
		return err
	}
	if sub == "init" {
		return initializeDeployment(store, config, *dir, docker, initPort, initAdminPort, passwordInput)
	}
	consolePort := func(o gateway.Options) int {
		if fixedPort != 0 {
			return fixedPort
		}
		return o.ConsolePort()
	}
	consoleURL := func(o gateway.Options) string {
		clientHost := host
		if host == "0.0.0.0" {
			clientHost = "127.0.0.1"
		}
		if host == "::" {
			clientHost = "::1"
		}
		return "http://" + net.JoinHostPort(clientHost, strconv.Itoa(consolePort(o)))
	}
	base := consoleURL(config.Options)
	password, err := gateway.OpenAdminPassword(*dir)
	if err != nil {
		return err
	}
	if sub == "admin" {
		if runtime.GOOS == "windows" && fixedPort == 0 && !config.Options.WebEnabled && desktopEnvironment() {
			fmt.Println("Windows 桌面版未启用 Web 管理")
		} else {
			fmt.Println("管理地址", base)
		}
		fmt.Println("管理密码", password.Current())
		return nil
	}
	if sub != "" && sub != "serve" {
		r, _ := http.NewRequest("POST", base+"/admin/"+adminAction(sub), strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer "+password.Current())
		r.Header.Set("Content-Type", "application/json")
		client := http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if sub == "doctor" && !docker && os.Getenv("GG_MANAGED") == "1" {
			client.Timeout = 45 * time.Second
		}
		res, e := client.Do(r)
		return printCommand(sub, base, res, e)
	}
	g, err := gateway.New(store)
	if err != nil {
		return err
	}
	// A shutdown may be interrupted while HTTP connections, account state or
	// pending archives are draining. Mark it complete only after that work.
	var recordClosed func()
	defer func() {
		g.Close()
		if recordClosed != nil {
			recordClosed()
		}
	}()
	g.Docker = docker
	if desktop {
		g.Startup = desktopStartup(*dir)
	}
	open := func() { openURL(consoleURL(g.Snapshot().Options) + "/#access=" + url.QueryEscape(password.Current())) }
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	admin := &net.TCPAddr{IP: net.ParseIP(host), Port: consolePort(config.Options)}
	if !native && desktop && admin.IP.IsLoopback() && loginAvailable(ctx) {
		closeLogin, err := g.EnableDesktopLogin(ctx, admin, nativeLogin)
		if err != nil {
			log.Print("本机网页登录不可用，仍可导入 Cookie")
		} else {
			defer closeLogin()
		}
	}
	handler := g.AdminWithPassword(password, web.Handler())
	var panel *panelUI
	listen := g.ListenHTTP
	if native {
		panel = newPanel(ctx, *dir, handler, password.Current)
		defer g.EnablePanelLogin(ctx, panel.login, panel.canLogin)()
		open = panel.open
		listen = g.ListenDesktopHTTP
	} else if desktop {
		handler = desktopHandler(handler, password.Current, open)
	}
	srv, err := listen(host, fixedPort, handler)
	if err != nil {
		if desktop && !native && !*quiet && activateDesktop(base, password.Current()) {
			return nil
		}
		if runtime.GOOS == "linux" && !docker && strings.Contains(err.Error(), "无法监听端口") {
			return fmt.Errorf("%w。%s", err, portAdvice(config.Options, fixedPort))
		}
		return err
	}
	if runtime.GOOS == "linux" {
		printStartup(g, base, config, desktop, *start || sub == "serve" && config.Running, *dir, *addr)
	} else if !native || fixedPort != 0 || config.Options.WebEnabled {
		fmt.Printf("GG Gateway v%s · 管理地址 %s\n运行 gggateway admin 查看管理密码。\n", gateway.Version, base)
	}
	if instance != nil {
		var activate func()
		if native {
			activate = open
		}
		defer serveInstance(instance, gateway.PanelHandler(handler), activate)()
	}
	var trayDone chan struct{}
	var exit *desktopExit
	if desktop {
		if native {
			trayDone = make(chan struct{})
			exit = beginDesktopRun(*dir, g.PanelLog)
			stopTray := func(reason string) { exit.stopping(reason); stop() }
			go func() { defer close(trayDone); tray(ctx, g, open, stopTray, password.Current, panel) }()
		}
		if !*quiet {
			open()
		}
	}
	if *start || sub == "serve" && g.Snapshot().Running {
		if err = g.Start(); err != nil {
			log.Print(err)
		}
	}
	var serveErr error
	select {
	case <-ctx.Done():
		exit.stopping("收到系统停止信号")
	case serveErr = <-srv.Errors():
		exit.stopping("主监听器意外停止")
		stop()
	}
	wait, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if trayDone != nil {
		select {
		case <-trayDone:
		case <-wait.Done():
		}
	}
	shutdownErr := srv.Shutdown(wait)
	if serveErr != nil {
		shutdownErr = serveErr
	}
	recordClosed = exit.finishing(shutdownErr, g.PanelLog)
	return shutdownErr
}

// An explicit bind address is also useful to pin a separately published
// management port in Docker. Without it native apps use the saved mode.
func consoleBinding(value string, docker bool) (string, int, error) {
	if value == "" {
		if docker {
			return "0.0.0.0", 18080, nil
		}
		return "127.0.0.1", 0, nil
	}
	addr, err := net.ResolveTCPAddr("tcp", value)
	if err != nil || addr.Port == 0 {
		return "", 0, fmt.Errorf("控制台地址无效，请填写 IP:端口")
	}
	if addr.IP == nil {
		return "0.0.0.0", addr.Port, nil
	}
	return addr.IP.String(), addr.Port, nil
}

func adminAction(sub string) string {
	switch sub {
	case "doctor":
		return "diagnose"
	default:
		return sub
	}
}
func statusLine(base string, result gateway.M) string {
	api := "未运行"
	if result["started"] != nil {
		api = "运行中"
		if result["starting"] == true {
			api = "启动中"
		} else if result["paused"] == true {
			api = "已暂停"
		}
	}
	console := "控制台 " + base
	if base == "" {
		host, _ := result["webHost"].(string)
		port, _ := result["consolePort"].(float64)
		failure, _ := result["webFailure"].(string)
		switch {
		case failure != "":
			console = "Web 管理启动失败，" + failure
		case result["webRunning"] == true && host != "" && port > 0:
			console = "控制台 http://" + host + ":" + strconv.Itoa(int(port))
		case result["desktopPanel"] == true:
			console = "Web 管理未开启，请使用内置面板"
		default:
			console = "Web 管理不可用"
		}
	}
	return console + " · API " + api
}

func printCommand(sub, base string, res *http.Response, e error) error {
	if e != nil {
		return fmt.Errorf("无法连接本地控制台，请先启动 GG Gateway")
	}
	defer res.Body.Close()
	var result gateway.M
	if e = json.NewDecoder(res.Body).Decode(&result); e != nil {
		return e
	}
	if res.StatusCode != 200 {
		return fmt.Errorf("%v", result["error"])
	}
	if sub == "status" {
		fmt.Println(statusLine(base, result))
	} else {
		for k, v := range result {
			fmt.Printf("%s  %v\n", k, v)
		}
	}
	return nil
}
