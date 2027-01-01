//go:build linux

package main

import (
	"context"
	"net"
	"net/http"
	"os/exec"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
)

func openURL(url string)                                                                    { go func() { _ = exec.Command("xdg-open", url).Run() }() }
func showError(string)                                                                      {}
func tray(context.Context, *gateway.Gateway, func(), func(string), func() string, *panelUI) {}
func desktopStartup(string) gateway.StartupSetting                                          { return nil }

type panelUI struct{ login gateway.LoginOpener }

func (*panelUI) canLogin() bool { return false }

func newPanel(context.Context, string, http.Handler, func() string) *panelUI { return nil }
func (*panelUI) open()                                                       {}
func localInstance(string, string, bool, bool) (net.Listener, bool, error)   { return nil, false, nil }
func instanceCommand(string, string) (*http.Response, error)                 { return nil, http.ErrNotSupported }
