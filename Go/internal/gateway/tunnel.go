package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/tunnel"
)

// Trust the in-process transport, never an HTTP header supplied by a caller.
type tunnelOrigin struct{}

func fromTunnel(r *http.Request) bool { return r.Context().Value(tunnelOrigin{}) == true }

func (g *Gateway) stopTunnelLocked() {
	if g.connector != nil {
		g.connector.Stop()
		g.connector = nil
	}
}

func (g *Gateway) restartTunnelLocked() {
	g.store.updates.mark(tunnelChanged)
	g.stopTunnelLocked()
	o := g.config.Options
	if !o.TunnelEnabled || g.current == nil || g.ctx.Err() != nil {
		return
	}
	var client *tunnel.Client
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.routeTunnel(client, w, r)
	})
	var err error
	client, err = tunnel.New(g.ctx, g.config.TunnelToken, o.Port, o.TunnelConnections, o.TunnelProtocol, handler, func(level, msg string) { g.store.updates.mark(tunnelChanged); g.logFrom("Tunnel", level, msg) })
	if err != nil {
		return
	}
	g.connector = client
	g.wg.Go(client.Run)
}

func (g *Gateway) retryTunnel() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.current == nil || !g.config.Options.TunnelEnabled {
		return errors.New("请先启动服务并启用隧道")
	}
	g.restartTunnelLocked()
	if g.connector == nil {
		return errors.New("无法启动隧道，请重新配置 Tunnel Token")
	}
	return nil
}

func (g *Gateway) routeTunnel(source *tunnel.Client, w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	s, server, o := g.current, g.httpServer, g.config.Options
	live := g.connector == source && g.ctx.Err() == nil
	g.mu.Unlock()
	if !live || s == nil || !o.TunnelEnabled {
		http.Error(w, "tunnel stopped", 503)
		return
	}
	path := r.URL.Path
	if strings.HasPrefix(path, "/_desktop") || strings.HasPrefix(path, "/admin/browser-login") {
		http.NotFound(w, r)
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), tunnelOrigin{}, true))
	if !consoleRoute(path) && apiRoute(path) {
		g.api(s, w, r)
		return
	}
	if !o.TunnelConsole || server == nil || !server.webEnabled(o) {
		http.NotFound(w, r)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(90 * time.Second))
	server.console.ServeHTTP(w, r)
}

type tunnelView struct {
	tunnel.Status
	ID string `json:"id,omitempty"`
}

func (g *Gateway) tunnelStatus() tunnelView {
	g.mu.Lock()
	c, raw, options, running := g.connector, g.config.TunnelToken, g.config.Options, g.current != nil
	g.mu.Unlock()
	v := tunnelView{Status: tunnel.Status{Phase: "idle", Version: -1, Target: options.TunnelConnections}}
	if raw != "" {
		if _, token, e := tunnel.ParseToken(raw); e == nil {
			v.ID = token.ID.String()
		}
	}
	if c != nil {
		v.Status = c.Status()
	} else if options.TunnelEnabled && running {
		v.Phase = "failed"
		v.Error = "请重新配置 Tunnel Token"
	}
	return v
}
func (g *Gateway) diagnoseTunnel(ctx context.Context) M {
	result := M{}
	ctx, cancel := context.WithTimeout(ctx, 21*time.Second)
	defer cancel()
	for k, s := range tunnel.Probe(ctx) {
		result[k] = s
	}
	// Registration or automatic fallback can complete while the probes run.
	v := g.tunnelStatus()
	if v.Active > 0 {
		nodes := make([]string, 0, v.Active)
		for i, location := range v.Locations {
			nodes = append(nodes, location+" · "+v.Protocols[i].Label())
		}
		result["边缘节点"] = strings.Join(nodes, "、")
	}
	if v.ID == "" {
		result["隧道注册"] = "未配置 Tunnel Token"
	} else if v.Phase == "idle" {
		result["隧道注册"] = "未启动"
	} else {
		result["隧道注册"] = fmt.Sprintf("%d / %d 条连接", v.Active, v.Target)
	}
	if v.Version >= 0 {
		result["路由版本"] = fmt.Sprintf("v%d", v.Version)
	}
	if v.Error != "" {
		result["隧道提示"] = v.Error
	}
	if v.Active > 0 {
		if len(v.Hosts) > 0 {
			result["公网域名"] = strings.Join(v.Hosts, "、")
		} else if v.Version < 0 {
			result["公网域名"] = "等待 Cloudflare 下发路由"
		} else {
			result["公网域名"] = "未配置指向本服务的公网域名"
		}
	}
	return result
}
