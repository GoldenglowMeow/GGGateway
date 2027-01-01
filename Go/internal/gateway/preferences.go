package gateway

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/tunnel"
)

// StartupSetting is supplied only by the Windows desktop launcher. The OS
// owns this setting. A change returns an undo function for a failed save.
type StartupSetting interface {
	Enabled() (bool, error)
	SetEnabled(bool) (undo func() error, err error)
}

// Both stored settings and partial console edits can contain the old tunnel-only
// switch. An explicit scope takes precedence, and absent fields stay unchanged.
func (o *Options) UnmarshalJSON(data []byte) error {
	type fields Options
	v := struct {
		fields
		Scope  *HeartbeatScope `json:"preHeaderHeartbeat"`
		Legacy *bool           `json:"tunnelHeartbeat"`
	}{fields: fields(*o)}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*o = Options(v.fields)
	switch {
	case v.Scope != nil:
		o.PreHeaderHeartbeat = *v.Scope
	case v.Legacy != nil && *v.Legacy:
		o.PreHeaderHeartbeat = HeartbeatTunnel
	case v.Legacy != nil:
		o.PreHeaderHeartbeat = HeartbeatOff
	}
	return nil
}

type restartRequired string

func (restartRequired) Error() string {
	return "服务已在其他窗口启动或重启，请重新确认是否重启"
}

// Preferences can change the listener, keys and quotas in one save. Missing
// proxy credentials and unrevealed key values stay on the server.
func (g *Gateway) savePreferences(data json.RawMessage) error {
	var edit struct {
		Version     string
		RestartRun  string
		Options     json.RawMessage
		Keys        *[]Key
		Quota       LimitsByTier
		TunnelToken *string
		AutoStart   *bool
	}
	if err := json.Unmarshal(data, &edit); err != nil {
		return errors.New("请检查设置值")
	}
	return g.configure(edit.AutoStart, &edit.RestartRun, func(c *Config) error {
		if edit.Version == "" || edit.Version != g.settingsVersion {
			return errors.New("设置已在其他窗口更改，请撤销草稿后重新编辑")
		}
		if edit.Options != nil {
			before := c.Options
			if err := json.Unmarshal(edit.Options, &c.Options); err != nil {
				return errors.New("请检查设置值")
			}
			if g.Docker {
				c.Options.Port, c.Options.IPv6, c.Options.LAN = before.Port, before.IPv6, before.LAN
				c.Options.AdminPort, c.Options.DualPort = before.AdminPort, before.DualPort
				c.Options.MDNS, c.Options.MDNSName = before.MDNS, before.MDNSName
			}
		}
		if edit.TunnelToken != nil {
			raw := strings.TrimSpace(*edit.TunnelToken)
			if raw != "" {
				token, _, err := tunnel.ParseToken(raw)
				if err != nil {
					return err
				}
				raw = token
			}
			c.TunnelToken = raw
		}
		if edit.Keys != nil {
			next, err := updatedKeys(c.Keys, *edit.Keys)
			if err != nil {
				return err
			}
			c.Keys = next
		}
		if edit.Quota != nil {
			if err := normalizeQuota(edit.Quota); err != nil {
				return err
			}
			c.Quota = edit.Quota
		}
		return nil
	})
}

func updatedKeys(before, edited []Key) ([]Key, error) {
	existing := make(map[string]string, len(before))
	for _, k := range before {
		existing[k.ID] = k.Value
	}
	names, values := map[string]bool{}, map[string]bool{}
	enabled := false
	for i := range edited {
		k := &edited[i]
		if k.ID != "" {
			old, ok := existing[k.ID]
			if !ok {
				return nil, errors.New("API Key 已变更，请刷新后重试")
			}
			delete(existing, k.ID)
			if k.Value == "" {
				k.Value = old
			}
		} else {
			k.ID = secret(9)
		}
		k.Name = strings.TrimSpace(k.Name)
		if len(k.Name) == 0 || len(k.Name) > 120 || strings.ContainsAny(k.Name, "\r\n") {
			return nil, errors.New("请检查 API Key 名称")
		}
		if len(k.Value) == 0 || len(k.Value) > 512 || strings.IndexFunc(k.Value, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
			return nil, errors.New("API Key 只能使用英文字母、数字和英文符号")
		}
		if names[k.Name] || values[k.Value] {
			return nil, errors.New("API Key 或名称已存在")
		}
		names[k.Name], values[k.Value] = true, true
		enabled = enabled || k.Enabled
	}
	if !enabled {
		return nil, errors.New("至少保留一个已启用的 API Key")
	}
	return edited, nil
}
