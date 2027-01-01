package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
)

func (g *Gateway) invoke(ctx context.Context, s *run, m Model, encoded encodedRequest, event *Event, capture *upstreamCapture, emit func(chunk) error) error {
	watch := receiver(ctx)
	if watch.lost() {
		return context.Canceled
	}
	list, err := g.choose(s, m)
	if err != nil {
		return err
	}
	o := g.Snapshot().Options
	policy := o.RetryPolicy
	accountsUsed := 0
	var switchReason string
	var last error
	// A 421 applies to the connection even if the policy picks a new account.
	freshConnection := false
	seenTools := make(map[string]bool)
	for candidate, ss := range list {
		if accountsUsed > 0 && (!policy.canSwitch(accountsUsed) || !policy.canAttempt(event.Attempts)) {
			break
		}
		if !g.valid(s, ss, m) {
			if a, ok := g.account(s, ss); ok {
				event.mark("跳过账号", a.Label)
			}
			continue
		}
		var series roundSeries
		var carriedSignatures []M
		var carriedSignatureBytes int
		reload, refreshed := false, false
		retries := 0
		retryPending := false
		var previousProof string
		for g.valid(s, ss, m) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if watch.lost() {
				return context.Canceled
			}
			a, valid := g.account(s, ss)
			if !valid {
				break
			}
			if event.AccountID != ss.id {
				accountsUsed++
				action, level := "选中账号", "INFO"
				if event.AccountID != "" {
					action, level = "切换账号", "WARN"
				}
				g.logFrom("Pool", level, fmt.Sprintf("[%s] %s[%s]，候选 %d/%d · %s", event.ID, action, a.Label, candidate+1, len(list), knownTier(a.Tier)))
			}
			if event.AccountID != "" && event.AccountID != ss.id {
				event.Switches++
				event.mark("切换账号", switchReason+event.Account+" → "+a.Label)
			} else if event.AccountID == "" {
				strategy := "轮询调度"
				if o.Sticky {
					strategy = "粘性调度"
				}
				event.mark("选择账号", strategy+" · "+a.Label)
			}
			event.Tier = a.Tier
			event.AccountID = ss.id
			event.Account = a.Label
			event.noteAccount()
			event.Attempts++
			if retryPending {
				event.Retries++
				retryPending = false
			}
			if reload {
				event.Refreshes++
			}
			g.publish(*event)
			diag := &attemptDiagnostics{number: event.Attempts, candidate: candidate + 1, refresh: reload, tier: a.Tier, originalIndex: a.AuthUser}
			attempt, cancelAttempt := ss.requestContext(context.WithValue(ctx, diagnosticRequestID{}, event.ID))
			attempt = context.WithValue(attempt, attemptKey{}, diag)
			ss.report(attempt, "Session", "DEBUG", fmt.Sprintf("为第 %d 次尝试签名 · model=%s", event.Attempts, safeModel(m.Name)))
			signStart := time.Now()
			cred, e := ss.sign(attempt, &g.cache, encoded.digest, encoded.sample, reload)
			diag.signMs = time.Since(signStart).Milliseconds()
			diag.browser = s.pool.BrowserName()
			output := false
			signingFailed := e != nil
			var retryAfterHint int64
			if e == nil {
				if reload && previousProof != "" {
					diag.proofChange = "已变化"
					if previousProof == cred.proof {
						diag.proofChange = "与上次相同"
					}
				}
				if cred.email != "" && cred.email != a.Email || cred.index != a.AuthUser {
					g.update(s, ss, func(cur *Account) {
						if cred.email != "" {
							cur.Email = cred.email
						}
						cur.AuthUser = cred.index
					})
				}
				if !g.valid(s, ss, m) {
					cancelAttempt()
					break
				}
				ms := diag.signMs
				event.SigningMS += ms
				label := fmt.Sprintf("%d ms", ms)
				if ms >= 1000 {
					label = fmt.Sprintf("%.2f s", float64(ms)/1000)
				}
				event.mark("签名完成", label)
				ss.report(attempt, "Session", "DEBUG", "签名完成 · "+diag.signingSummary())
				g.publish(*event)
				var received *captureBuffer
				if capture != nil {
					received = &capture.response
				}
				chunks := 0
				pending := chunk{parts: slices.Clone(carriedSignatures), responseID: series.responseID}
				var prelude groundingFrames
				pendingSignatureBytes := carriedSignatureBytes
				var lastProgressMS int64
				e = series.run(attempt, m, encoded.wire, cred, func(body A) (*http.Response, error) {
					// Start a distinct replay boundary for each continuation.
					if series.round > 0 {
						output = false
						// Only signatures from a completed round survive a retry.
						carriedSignatures = slices.Clone(pending.parts)
						carriedSignatureBytes = pendingSignatureBytes
					}
					current, ok := g.sendingAccount(s, ss, m)
					if !ok {
						return nil, fail(503, "账号状态已更改")
					}
					capture.begin()
					if event.Rounds > 0 {
						ss.report(attempt, "Upstream", "INFO", fmt.Sprintf("开始第 %d 轮续写", event.Rounds))
					}
					event.UpstreamRequests++
					retryAfterHint = 0
					resp, sendErr := ss.generate(attempt, cred, body, encoded.inlineBytes, current.Tier, capture, freshConnection)
					freshConnection = false
					if sendErr == nil {
						// A successful HTTP exchange may contain an RPC error trailer.
						retryAfterHint = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
						g.publish(*event)
					} else if capture != nil {
						p := classify(sendErr)
						if len(p.Raw) > 0 {
							if capture.response.Len() > 0 {
								fmt.Fprint(&capture.response, "\n\n")
							}
							capture.response.Write(p.Raw)
						}
					}
					return resp, sendErr
				}, func(part chunk) error {
					chunks++
					if _, ok := g.responseAccount(s, ss); !ok {
						return fail(503, "账号状态已更改")
					}
					// Publish milestones immediately, but avoid copying the timeline
					// on every token just to update the live usage breakdown.
					changed := event.GenerationEndMS-lastProgressMS >= 1000
					if !output && part.hasContent() {
						output = true
						if event.First == 0 {
							event.First = max(1, event.elapsedMS())
							note := "收到上游首段响应"
							if event.Stream {
								note = "收到上游首段内容"
							}
							event.mark("首段响应", note)
							ss.report(attempt, "Upstream", "DEBUG", fmt.Sprintf("%s · %d ms", note, event.First))
							changed = true
						}
					}
					for _, item := range part.parts {
						if call := obj(item["functionCall"]); strings.TrimSpace(str(call["name"])) != "" {
							name := sanitize(str(call["name"]))
							if id := str(call["id"]); id != "" {
								if seenTools[id] {
									continue
								}
								if len(seenTools) < 256 {
									seenTools[id] = true
								}
							}
							event.Tools++
							if !slices.Contains(event.ToolNames, name) && len(event.ToolNames) < 128 {
								event.ToolNames = append(event.ToolNames, sanitize(name))
							}
							event.mark("工具调用", name)
							changed = true
						}
					}
					if part.blocked() {
						event.Message = "内容拦截"
					}
					if part.usage.Total > 0 {
						event.Usage = event.Usage.merge(part.usage)
						event.chargedTokens(part.usage)
					}
					if changed {
						lastProgressMS = event.GenerationEndMS
						g.publish(*event)
					}
					// Keep search-only frames local to this attempt. Discard them if this attempt fails.
					if !output && part.reason == "" && !part.blocked() {
						for _, item := range part.parts {
							pendingSignatureBytes += len(str(item["thoughtSignature"]))
						}
						if len(pending.parts)+len(part.parts) > 256 || pendingSignatureBytes > 4<<20 {
							return &problem{Code: 502, Kind: "localLimit", Message: "上游返回的前置签名过多"}
						}
						prelude.add(part.grounding)
						pending.grounding = prelude.fields
						pending.responseID = part.responseID
						pending.parts = append(pending.parts, part.parts...)
						return nil
					}
					if len(pending.parts) != 0 || len(pending.grounding) != 0 {
						if err := emit(pending); err != nil {
							return err
						}
						pending = chunk{}
						prelude = groundingFrames{}
						pendingSignatureBytes = 0
					}
					return emit(part)
				}, event, received)
				if e == nil {
					ss.report(attempt, "Upstream", "DEBUG", fmt.Sprintf("生成完成 · chunks=%d 输入=%d 输出=%d 思考=%d", chunks, event.Usage.Input, event.Usage.Output, event.Usage.Thoughts))
				}
			}
			cancelAttempt()
			if e == nil {
				event.noteQuotaRecovery()
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if watch != nil {
				watch.sent.Store(nil)
				if watch.lost() && errors.Is(e, context.Canceled) {
					return e
				}
			}
			// Retiring credentials cancels this account's attempt only. The
			// downstream request can still use the next eligible account.
			if errors.Is(e, context.Canceled) && ss.lifetime.Err() != nil {
				if output || series.blocked || series.round > 0 {
					return fail(503, "账号状态已更改")
				}
				event.mark("跳过账号", a.Label+" · 状态已变更")
				switchReason = "账号状态已变更 · "
				break
			}
			p := classify(e)
			if retryAfterHint > 0 {
				p.RetryAfter = retryAfterHint
			}
			if p.Code == http.StatusMisdirectedRequest {
				freshConnection = true
			}
			p.matchLimit(m.Name)
			diag.noteFailure(p)
			diag.detail = browser.FailureDiagnostic(e)
			endpoint := or(diag.endpoint, "本地签名")
			event.mark("上游尝试失败", fmt.Sprintf("%s · %s · %d %s", a.Label, endpoint, p.Code, p.Message))
			if p.Code == 403 || p.Code == 401 || !diag.signed {
				report := diag.failure(p.Code)
				event.addDiagnosis(report, m.Name)
				ss.report(attempt, "Upstream", "WARN", report)
			} else {
				ss.report(attempt, "Upstream", "WARN", fmt.Sprintf("第 %d 次尝试失败 · %s · %d", event.Attempts, endpoint, p.Code))
			}
			if p.Limit != "" {
				event.charge(p.Limit)
			}
			if p.Kind == "region" {
				g.pause(s, p.RawReason)
				return p
			}
			rule := policy.failure(e, p, signingFailed)
			if rule.action == rejectRequest {
				return p
			}
			// A detached generation still contributes diagnostics, quota
			// denials and cooldowns, but never starts another request.
			// Once the current round has emitted content, never replay it.
			// A daily denial on a continuation is final even with custom rules.
			if watch.lost() || output || series.blocked || (series.round > 0 && (p.Limit != "" || signingFailed)) {
				// Don't replay a started generation, but keep the same account
				// state transitions as a failure before the first byte.
				if _, ok := g.responseAccount(s, ss); ok {
					g.recordFailure(s, ss, a, m.Name, event, p, rule.cooldown)
				}
				return p
			}
			if _, ok := g.responseAccount(s, ss); !ok {
				event.mark("跳过账号", a.Label+" · 状态已变更")
				switchReason = "账号状态已变更 · "
				break
			}
			last = p
			switchReason = rule.name + " · "
			reload = false
			canAttempt := policy.canAttempt(event.Attempts)
			refresh := p.Kind == "auth" && policy.Refresh && !refreshed
			if canAttempt && (refresh || o.Retry && rule.retry() && retries < o.Retries) && g.valid(s, ss, m) {
				if wait, allowed := o.retryWait(retries+1, p.RetryAfter); allowed {
					if refresh {
						// Refresh has its own budget but still resends to this account.
						wait = time.Duration(p.RetryAfter) * time.Second
						previousProof = cred.proof
						ss.report(attempt, "Session", "WARN", "上游认证失败，将刷新会话并重新签名")
						event.mark("刷新会话", a.Label+" · 认证失败，重新签名后重发")
					} else {
						retries++
						note := fmt.Sprintf("%s · 第 %d/%d 次 · 等待 %d 毫秒", rule.name, retries, o.Retries, wait.Milliseconds())
						ss.report(attempt, "Upstream", "INFO", "自动重试 · "+note)
						event.mark("自动重试", note)
					}
					g.publish(*event)
					if wait > 0 {
						started := time.Now()
						select {
						case <-ss.lifetime.Done():
						case <-ctx.Done():
						case <-time.After(wait):
						}
						event.RetryWaitMS += time.Since(started).Milliseconds()
					}
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if !g.valid(s, ss, m) {
						event.mark("跳过账号", a.Label+" · 状态已变更")
						if !rule.switchAccount() {
							return p
						}
						break
					}
					if refresh {
						reload, refreshed = true, true
					} else {
						retryPending = true
					}
					continue
				}
				event.mark("跳过重试", rule.name+" · 上游要求等待超过 60 秒")
			}
			g.recordFailure(s, ss, a, m.Name, event, p, rule.cooldown)
			if series.round > 0 {
				return p
			}
			if !canAttempt {
				event.mark("停止尝试", fmt.Sprintf("已达到总尝试次数上限 · %d 次", policy.MaxAttempts))
				return p
			}
			if !rule.switchAccount() || !policy.Switch {
				return p
			}
			if !policy.canSwitch(accountsUsed) {
				event.mark("停止尝试", fmt.Sprintf("已达到尝试账号数上限 · %d 个", accountsUsed))
				return p
			}
			break
		}
		// Account removal/disable during backoff cannot restart a continuation
		// using another account's session.
		if series.round > 0 {
			if last != nil {
				return last
			}
			return fail(503, "账号状态已更改")
		}
	}
	if last != nil {
		return last
	}
	return fail(503, "没有可用账号")
}
