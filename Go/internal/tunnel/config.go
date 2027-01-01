// Package tunnel implements the QUIC and HTTP/2 connector for remotely managed
// Cloudflare Tunnels. Ingress destinations identify the gateway, never a new dial target.
package tunnel

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/idna"
)

type Token struct {
	Account  string    `json:"a"`
	ID       uuid.UUID `json:"t"`
	Secret   string    `json:"s"`
	Endpoint string    `json:"e"`
}

func decode(value string) ([]byte, error) {
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.NewReplacer("-", "+", "_", "/").Replace(value), "="))
}

// Accept a single token, including one embedded in a pasted installation command.
// Never invoke a shell or keep any other part of the command.
func ParseToken(input string) (string, Token, error) {
	var token Token
	bad := errors.New("未识别到有效的 Tunnel Token，请粘贴 Token 或完整的 cloudflared 安装命令")
	if len(input) > 16384 {
		return "", token, bad
	}
	var result string
	for _, part := range strings.FieldsFunc(input, func(r rune) bool { return r == ' ' || r == '\n' || r == '\r' || r == '\t' || r == '\'' || r == '"' }) {
		if _, value, ok := strings.Cut(part, "=eyJ"); ok {
			part = "eyJ" + value
		}
		if !strings.HasPrefix(part, "eyJ") {
			continue
		}
		raw, err := decode(part)
		var t Token
		if err != nil || json.Unmarshal(raw, &t) != nil || t.ID == uuid.Nil || t.Account == "" || len(t.Account) > 128 {
			continue
		}
		secret, err := decode(t.Secret)
		if err != nil || len(secret) == 0 || len(secret) > 4096 {
			continue
		}
		if result != "" {
			return "", token, errors.New("一次只能配置一个 Tunnel Token")
		}
		if t.Endpoint != "" && t.Endpoint != "argotunnel.com" {
			return "", token, errors.New("暂不支持指定专用边缘网络的 Tunnel Token")
		}
		result, token = part, t
	}
	if result == "" {
		return "", token, bad
	}
	return result, token, nil
}

type rule struct {
	host   string
	path   *regexp.Regexp
	status int
	hello  bool
}

type routes struct {
	rules []rule
	hosts []string
}

type originOptions struct {
	IPRules                                               []json.RawMessage
	ProxyPort                                             int
	ConnectTimeout                                        json.RawMessage
	Access                                                struct{ Required bool }
	HTTPHostHeader, OriginServerName, CaPool, ProxyType   string
	NoTLSVerify, HTTP2Origin, BastionMode, MatchSNIToHost bool
}

func (o originOptions) validate() error {
	if len(o.IPRules) > 0 || o.ProxyPort != 0 {
		return errors.New("不支持源站 ipRules 或 proxyPort")
	}
	// In-process routing needs no dial timer, but invalid values must not
	// be silently acknowledged as a usable connector configuration.
	if raw := o.ConnectTimeout; len(raw) > 0 && string(raw) != "null" {
		var seconds float64
		if raw[0] == '"' {
			var text string
			if json.Unmarshal(raw, &text) != nil {
				return errors.New("源站连接超时格式无效")
			}
			if text = strings.TrimSpace(text); text != "" {
				d, err := time.ParseDuration(text)
				if err != nil {
					return errors.New("源站连接超时格式无效")
				}
				seconds = d.Seconds()
			}
		} else if json.Unmarshal(raw, &seconds) != nil {
			return errors.New("源站连接超时格式无效")
		}
		if seconds < 0 || seconds != 0 && (math.Round(seconds*1000) < 1 || math.Round(seconds*1000) > math.MaxInt32) {
			return errors.New("源站连接超时超出范围")
		}
	}
	if o.Access.Required {
		return errors.New("不支持在连接器上强制校验 Cloudflare Access")
	}
	if o.HTTPHostHeader != "" || o.OriginServerName != "" || o.CaPool != "" || o.ProxyType != "" || o.NoTLSVerify || o.HTTP2Origin || o.BastionMode || o.MatchSNIToHost {
		return errors.New("不支持该源站覆盖配置")
	}
	return nil
}

func parseRoutes(raw json.RawMessage, port int) (*routes, error) {
	var config struct {
		Ingress []struct {
			Hostname, Path, Service string
			OriginRequest           originOptions
		}
		OriginRequest originOptions
		Warp          struct{ Enabled bool } `json:"warp-routing"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &config) != nil {
		return nil, errors.New("路由配置格式无效")
	}
	if config.Warp.Enabled {
		return nil, errors.New("不支持 WARP 私有网络路由")
	}
	if err := config.OriginRequest.validate(); err != nil {
		return nil, err
	}
	if n := len(config.Ingress); n == 0 || n > 512 {
		return nil, errors.New("缺少路由或路由数量过多")
	}
	out := &routes{}
	for i, in := range config.Ingress {
		if err := in.OriginRequest.validate(); err != nil {
			return nil, err
		}
		var r rule
		host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(in.Hostname)), ".")
		if host == "" && in.Hostname != "" {
			return nil, fmt.Errorf("第 %d 条路由的域名无效", i+1)
		}
		if host != "" && host != "*" {
			prefix, name := "", host
			if strings.HasPrefix(name, "*.") {
				prefix, name = "*.", name[2:]
			}
			ascii, err := idna.Lookup.ToASCII(name)
			if err != nil || ascii == "" || strings.ContainsAny(ascii, "*:/@ \r\n") || strings.Contains(ascii, "..") || strings.HasPrefix(ascii, ".") {
				return nil, fmt.Errorf("第 %d 条路由的域名无效", i+1)
			}
			r.host = prefix + ascii
		}
		if in.Path != "" {
			if len(in.Path) > 4096 {
				return nil, errors.New("路由路径表达式过长")
			}
			p, err := regexp.Compile(in.Path)
			if err != nil {
				return nil, fmt.Errorf("第 %d 条路由的路径表达式无效", i+1)
			}
			r.path = p
		}
		if (r.host == "" && r.path == nil) != (i == len(config.Ingress)-1) {
			return nil, errors.New("最后一条路由应为默认规则")
		}
		service := strings.ToLower(strings.TrimSpace(in.Service))
		switch {
		case strings.HasPrefix(service, "http_status:"):
			code := strings.TrimPrefix(service, "http_status:")
			n, err := strconv.Atoi(code)
			if err != nil || len(code) != 3 || n < 200 || n > 599 {
				return nil, errors.New("默认响应状态码无效")
			}
			r.status = n
		case service == "hello_world" || service == "hello-world":
			r.hello = true
		default:
			u, err := url.Parse(service)
			if err != nil || u.Scheme != "http" || !slices.Contains([]string{"127.0.0.1", "localhost", "::1"}, u.Hostname()) || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
				return nil, fmt.Errorf("第 %d 条路由仅支持 http://127.0.0.1:%d", i+1, port)
			}
			p := u.Port()
			if p == "" {
				p = "80"
			}
			if p != strconv.Itoa(port) {
				return nil, fmt.Errorf("Cloudflare 路由端口 %s 与 API 服务端口 %d 不一致", p, port)
			}
			if r.host != "" && !slices.Contains(out.hosts, r.host) {
				out.hosts = append(out.hosts, r.host)
			}
		}
		out.rules = append(out.rules, r)
	}
	return out, nil
}

func (r *routes) match(authority, path string) rule {
	host := authority
	if h, _, e := net.SplitHostPort(host); e == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, entry := range r.rules {
		if entry.host != "" && entry.host != host && !(strings.HasPrefix(entry.host, "*.") && strings.HasSuffix(host, entry.host[1:])) {
			continue
		}
		if entry.path != nil && !entry.path.MatchString(path) {
			continue
		}
		return entry
	}
	return rule{status: 404}
}

type configReply struct {
	Version int64  `json:"lastAppliedVersion"`
	Error   string `json:"err,omitempty"`
}

// A rejected update never advances the acknowledged version. Suspend the old
// routes on rejection, so removing access cannot leave the old origin exposed.
func (c *Client) apply(raw []byte) configReply {
	var update struct {
		Version *int64
		Config  json.RawMessage
	}
	if json.Unmarshal(raw, &update) != nil || update.Version == nil {
		return c.applyVersion(-1, nil)
	}
	return c.applyVersion(*update.Version, update.Config)
}

func (c *Client) applyVersion(version int64, config []byte) configReply {
	if version < 0 || version > 1<<31-1 {
		c.mu.Lock()
		defer c.mu.Unlock()
		return configReply{c.version, "无效的路由版本"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if version <= c.version || version < c.rejected {
		return configReply{Version: c.version}
	}
	if c.ctx.Err() != nil {
		return configReply{c.version, "隧道已关闭"}
	}
	parsed, err := parseRoutes(config, c.port)
	if err != nil {
		c.configError = err.Error()
		c.rejected = version
		c.routes = nil
		return configReply{c.version, c.configError}
	}
	c.version, c.routes, c.configError = version, parsed, ""
	return configReply{Version: version}
}
