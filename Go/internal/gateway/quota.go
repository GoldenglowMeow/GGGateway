package gateway

import (
	"errors"
	"strings"
)

// Quota values are local estimates. Upstream errors alone drive cooldowns.
type Cap struct {
	Requests int64 `json:"maxRequests"`
	Tokens   int64 `json:"maxTokens"`
}
type LimitsByTier map[string]map[string]Cap

func builtInCaps() LimitsByTier {
	tiers := LimitsByTier{"Free": {}, "Pro": {}, "Ultra": {}}
	add := func(model string, free, pro, ultra Cap) {
		id := "pg-" + model
		tiers["Free"][id] = free
		tiers["Pro"][id] = pro
		tiers["Ultra"][id] = ultra
	}
	add("gemini-4-neon", Cap{}, Cap{50, 15000000}, Cap{100, 15000000})
	add("gemini-4-carbon", Cap{}, Cap{}, Cap{150, 20000000})
	add("gemini-4-hydrogen", Cap{50, 10000000}, Cap{100, 25000000}, Cap{150, 35000000})
	add("gemini-helium", Cap{50, 10000000}, Cap{100, 25000000}, Cap{150, 35000000})
	add("gemini-3.1-pro-preview", Cap{}, Cap{50, 13000000}, Cap{100, 16000000})
	for _, m := range []string{"gemini-3.8-flash", "gemini-3.6-flash"} {
		add(m, Cap{50, 5000000}, Cap{100, 25000000}, Cap{150, 30000000})
	}
	add("gemini-3-flash-preview", Cap{50, 5000000}, Cap{100, 11000000}, Cap{150, 15000000})
	add("gemini-3.5-flash-lite", Cap{100, 11000000}, Cap{100, 25000000}, Cap{150, 30000000})
	add("gemini-3.1-flash-lite", Cap{100, 5000000}, Cap{100, 11000000}, Cap{150, 15000000})
	return tiers
}
func normalizeQuota(q LimitsByTier) error {
	defaults := builtInCaps()
	for tier, models := range q {
		if _, ok := defaults[tier]; !ok {
			return errors.New("配额等级无效")
		}
		clean := map[string]Cap{}
		for raw, v := range models {
			name := canonical(raw)
			if strings.HasSuffix(strings.ToLower(name), "-latest") {
				continue
			}
			k := "pg-" + name
			if !modelName.MatchString(raw) || name == "" || !modelName.MatchString(k) || v.Requests < -1 || v.Tokens < -1 || v.Requests > 9007199254740991 || v.Tokens > 9007199254740991 {
				return errors.New("请检查配额上限和模型 ID")
			}
			if old, exists := clean[k]; exists && old != v {
				return errors.New("同一模型的配额上限不一致")
			}
			clean[k] = v
		}
		for k, v := range clean {
			if def, ok := defaults[tier][k]; ok && def == v {
				delete(clean, k)
			}
		}
		q[tier] = clean
		if len(clean) == 0 {
			delete(q, tier)
		}
	}
	return nil
}
func (g *Gateway) setQuota(q LimitsByTier) error {
	if err := normalizeQuota(q); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.config.clone()
	c.Quota = q
	return g.commitLocked(c)
}
