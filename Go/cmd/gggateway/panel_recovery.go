package main

type recoveryAction int32

const (
	recoveryCancel   recoveryAction = 2 // IDCANCEL
	recoveryDownload recoveryAction = 101 + iota
	recoveryRetry
	recoveryBrowser
)

const webViewDownload = "https://developer.microsoft.com/microsoft-edge/webview2/#download"

type recoveryButton struct {
	action recoveryAction
	text   string
}

type recoveryPrompt struct {
	heading, message, detail string
	buttons                  []recoveryButton
}

func panelRecovery(missing, downloading bool, detail string) recoveryPrompt {
	p := recoveryPrompt{heading: "无法打开内置面板", message: "可以重试，或在本机浏览器中临时打开控制台。", detail: detail}
	if missing {
		p.heading = "未检测到 Microsoft Edge WebView2 运行时"
		p.message = "内置面板和网页登录需要 WebView2。请安装微软的常青版运行时。"
		if !downloading {
			p.buttons = append(p.buttons, recoveryButton{recoveryDownload, "前往微软下载 WebView2"})
		} else {
			p.message = "请在微软官网下载并运行常青版安装程序。安装完成后，点击「重试」即可打开内置面板。"
		}
	}
	p.buttons = append(p.buttons,
		recoveryButton{recoveryRetry, "重试"},
		recoveryButton{recoveryBrowser, "临时使用浏览器\n仅本机可访问，退出 GG Gateway 后关闭。不支持网页登录。"})
	return p
}
