package gateway

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Keep the requested actions independent of the two master switches. Both
// the stored settings and an in-flight call's snapshot are value types.
type RetryPolicy struct {
	Interval       string     `json:"interval"`
	Switch         bool       `json:"switch"`
	MaxAccounts    int        `json:"maxAccounts"`
	MaxAttempts    int        `json:"maxAttempts"`
	Refresh        bool       `json:"refresh"`
	DailyCooldown  bool       `json:"dailyCooldown"`
	RateSeconds    int        `json:"rateSeconds"`
	ServiceSeconds int        `json:"serviceSeconds"`
	Rules          RetryRules `json:"rules"`
}

type RetryRules struct {
	Demand     retryAction `json:"demand"`
	Temporary  retryAction `json:"temporary"`
	Daily      retryAction `json:"daily"`
	Rate       retryAction `json:"rate"`
	Service    retryAction `json:"service"`
	Timeout    retryAction `json:"timeout"`
	Disconnect retryAction `json:"disconnect"`
	Signing    retryAction `json:"signing"`
	Auth       retryAction `json:"auth"`
	Verify     retryAction `json:"verify"`
	Other      retryAction `json:"other"`
}

type retryAction string

const (
	retryAndSwitch retryAction = "retrySwitch"
	retryOnly      retryAction = "retry"
	switchOnly     retryAction = "switch"
	stopTrying     retryAction = "return"
	// Internal only. Reject before retry, failover or account state changes.
	rejectRequest retryAction = "reject"
)

func defaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		Interval: "fixed", Switch: true, Refresh: true, DailyCooldown: true,
		RateSeconds: 60, ServiceSeconds: 15,
		Rules: RetryRules{
			Demand: retryAndSwitch, Temporary: retryAndSwitch, Daily: switchOnly,
			Rate: switchOnly, Service: retryAndSwitch, Timeout: retryOnly,
			Disconnect: retryOnly, Signing: switchOnly, Auth: switchOnly, Verify: switchOnly,
			Other: stopTrying,
		},
	}
}

func (p RetryPolicy) check() error {
	switch p.Interval {
	case "fixed", "linear", "exponential":
	default:
		return errors.New("请选择有效的重试间隔策略")
	}
	if p.MaxAccounts != 0 && (p.MaxAccounts < 2 || p.MaxAccounts > 9999) {
		return errors.New("最多尝试账号数应为不限或 2 到 9999 个")
	}
	if p.MaxAttempts < 0 || p.MaxAttempts > 9999 {
		return errors.New("总尝试次数上限应为不限或 1 到 9999 次")
	}
	if p.RateSeconds < 0 || p.RateSeconds > 86400 || p.ServiceSeconds < 0 || p.ServiceSeconds > 86400 {
		return errors.New("冷却时间应为 0 到 86400 秒")
	}
	r := p.Rules
	for _, action := range []retryAction{r.Demand, r.Temporary, r.Daily, r.Rate, r.Service, r.Timeout, r.Disconnect, r.Signing, r.Other} {
		if action != stopTrying && action != switchOnly && action != retryOnly && action != retryAndSwitch {
			return errors.New("请选择有效的错误处理策略")
		}
	}
	for _, action := range []retryAction{r.Auth, r.Verify} {
		if action != stopTrying && action != switchOnly {
			return errors.New("认证失败或账号需要验证时不能直接重试")
		}
	}
	return nil
}

// A server can provide seconds or an HTTP date. Round up so that a retry
// scheduled on the same account never precedes its requested delay.
func parseRetryAfter(header string, now time.Time) int64 {
	header = strings.TrimSpace(header)
	if n, err := strconv.ParseInt(header, 10, 64); err == nil {
		return max(0, n)
	}
	if at, err := http.ParseTime(header); err == nil && at.After(now) {
		return int64((at.Sub(now)-1)/time.Second) + 1
	}
	return 0
}

func (o Options) retryWait(n int, after int64) (time.Duration, bool) {
	if after > 60 {
		return 0, false
	}
	ms := o.RetryMS
	switch o.RetryPolicy.Interval {
	case "linear":
		ms *= n
	case "exponential":
		ms <<= n - 1
	}
	return time.Duration(max(min(ms, 60000), int(after)*1000)) * time.Millisecond, true
}

type failurePolicy struct {
	name     string
	action   retryAction
	cooldown int64
}

func (r RetryPolicy) failure(err error, p *problem, signing bool) failurePolicy {
	rules := r.Rules
	switch p.Kind {
	case "invalid", "region", "localLimit", "continuation", "environment":
		return failurePolicy{action: rejectRequest}
	case "routing":
		// A temporary routing 404 is unrelated to the account's model capacity.
		return failurePolicy{"上游服务异常", rules.Service, 0}
	case "other":
		return failurePolicy{"其他上游错误", rules.Other, 0}
	case "verify":
		return failurePolicy{"账号需要验证", rules.Verify, 0}
	case "auth":
		return failurePolicy{"认证失败", rules.Auth, 0}
	case "busy":
		if p.Code == 429 {
			return failurePolicy{"临时限流", rules.Temporary, 0}
		}
		return failurePolicy{"模型高负载", rules.Demand, 0}
	case "daily":
		// An unrelated model's quota does not establish a daily limit here.
		if p.Limit != "" {
			var until int64
			if r.DailyCooldown {
				until = p.Until
			}
			return failurePolicy{"每日额度耗尽", rules.Daily, until}
		}
	}
	until := func(seconds int) int64 {
		if seconds == 0 {
			return 0
		}
		return time.Now().Add(time.Duration(seconds) * time.Second).UnixMilli()
	}
	switch p.Code {
	case 400, 404, 405, 406, 407, 410, 411, 412, 413, 414, 415, 416, 417, 422, 426, 428, 431, 499, 501, 505, 511:
		return failurePolicy{action: rejectRequest}
	case 408:
		return failurePolicy{"上游连接超时", rules.Timeout, 0}
	case 421:
		return failurePolicy{"上游连接中断", rules.Disconnect, 0}
	}
	var remote *problem
	var network net.Error
	switch {
	case p.Code == 429:
		return failurePolicy{"其他限流", rules.Rate, until(r.RateSeconds)}
	case errors.As(err, &remote) && p.Code >= 500 && p.Code < 600 && !signing:
		return failurePolicy{"上游服务异常", rules.Service, until(r.ServiceSeconds)}
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout():
		return failurePolicy{"上游连接超时", rules.Timeout, 0}
	case errors.As(err, &network) || errors.Is(err, broken):
		return failurePolicy{"上游连接中断", rules.Disconnect, 0}
	case signing:
		return failurePolicy{"签名失败", rules.Signing, 0}
	default:
		return failurePolicy{"其他上游错误", rules.Other, 0}
	}
}

func (f failurePolicy) retry() bool { return f.action == retryOnly || f.action == retryAndSwitch }
func (f failurePolicy) switchAccount() bool {
	return f.action == switchOnly || f.action == retryAndSwitch
}

func (p RetryPolicy) canAttempt(attempts int) bool {
	return p.MaxAttempts == 0 || attempts < p.MaxAttempts
}

func (p RetryPolicy) canSwitch(used int) bool {
	return p.Switch && (p.MaxAccounts == 0 || used < p.MaxAccounts)
}

func (a *Account) clearDailyCooldowns() {
	if len(a.CooldownKinds) == 0 {
		return
	}
	a.CooldownKinds = maps.Clone(a.CooldownKinds)
	a.Cooldowns = maps.Clone(a.Cooldowns)
	for model, kind := range a.CooldownKinds {
		if kind == "requests" || kind == "tokens" || kind == "both" {
			delete(a.CooldownKinds, model)
			delete(a.Cooldowns, model)
		}
	}
}

func (a *Account) cool(model string, until int64, kind string) {
	now := time.Now().UnixMilli()
	next := map[string]int64{model: until}
	kinds := map[string]string{}
	if kind != "" {
		kinds[model] = kind
	}
	for k, v := range a.Cooldowns {
		if k != model && v > now {
			next[k] = v
			if a.CooldownKinds[k] != "" {
				kinds[k] = a.CooldownKinds[k]
			}
		}
	}
	a.Cooldowns, a.CooldownKinds = next, kinds
}

// Recheck the live cooldown switch under the settings lock. Saving a change
// while an earlier request is running must not reinstate a cleared limit.
func (g *Gateway) recordFailure(s *run, ss *session, a Account, model string, event *Event, p *problem, until int64) {
	verify, login := p.Kind == "verify", p.Kind == "auth" && p.Code == 401
	if !verify && !login && until == 0 {
		return
	}
	var applied int64
	ok := g.update(s, ss, func(cur *Account) {
		if verify {
			cur.Verify = p.Message
		}
		if login {
			cur.LoginRequired = true
		}
		if until <= cur.Cooldowns[model] || (p.Limit != "" && !g.config.Options.RetryPolicy.DailyCooldown) {
			return
		}
		cur.cool(model, until, p.Limit)
		applied = until
	})
	if ok && applied > 0 {
		event.markWithResume("模型冷却", a.Label+" · "+model, applied)
		g.logFrom("Pool", "INFO", fmt.Sprintf("[%s] %s · 模型冷却 · %s · %s 恢复", event.ID, a.Label, safeModel(model), time.UnixMilli(applied).Local().Format("01-02 15:04:05")))
	}
}
