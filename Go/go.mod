module github.com/GoldenglowMeow/GGGateway/Go

go 1.27.4

toolchain go1.27.5

require (
	github.com/GoldenglowMeow/GGGateway/shared v0.0.0
	github.com/Microsoft/go-winio v0.6.2
	github.com/cloudflare/cloudflared v0.0.0-20261211172042-ecafefe385e7
	github.com/google/uuid v1.6.0
	github.com/gorilla/websocket v1.5.4-0.20250319132907-e064f32e3674
	github.com/quic-go/quic-go v0.66.0
	github.com/wailsapp/go-webview2 v1.0.23
	golang.org/x/net v0.65.0
	golang.org/x/sys v0.51.0
	modernc.org/sqlite v1.64.0
	zombiezen.com/go/capnproto2 v2.18.0+incompatible
)

require (
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/jchv/go-winloader v0.0.0-20210711035445-715c2860da7e // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/philhofer/fwd v1.2.1 // indirect
	github.com/pkg/errors v0.9.1 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/rs/zerolog v1.20.0 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

replace github.com/GoldenglowMeow/GGGateway/shared => ../shared
