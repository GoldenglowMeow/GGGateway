package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// Kept on one attempt's synchronous path only. In particular no httptrace
// callback writes to it. Do not retain request bodies, proofs or raw headers.
type attemptKey struct{}
type attemptDiagnostics struct {
	number, candidate                           int
	refresh                                     bool
	browser                                     string
	tier                                        string
	originalIndex                               int
	endpoint                                    string
	steps                                       []string
	httpStatus                                  int
	proto, proxy, reused                        string
	wireTier, responseTier                      string
	user, proofLen, sampleLen, programLen       int
	signMs                                      int64
	interpreter                                 string
	layout                                      string
	initialized, signed, sent, extension, visit bool
	proofCheck                                  string
	proofChange, reason, detail                 string
	login                                       string
}

func diagnosticsFor(ctx context.Context) *attemptDiagnostics {
	d, _ := ctx.Value(attemptKey{}).(*attemptDiagnostics)
	return d
}

func tierCode(value string) string {
	switch strings.ToUpper(value) {
	case "TIER0", "TIER1", "TIER2":
		return strings.ToUpper(value)
	case "":
		return "无"
	default:
		return "未知"
	}
}

func knownTier(value string) string {
	switch value {
	case "Free", "ProTrial", "Pro", "UltraTrial", "Ultra":
		return value
	default:
		return "未知"
	}
}

func safeModel(name string) string {
	if modelName.MatchString(name) {
		return name
	}
	return "未知"
}

func interpreterID(hash string) string {
	if len(hash) < 8 {
		return "未知"
	}
	for _, ch := range hash[:8] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return "未知"
		}
	}
	return hash[:8]
}

func (d *attemptDiagnostics) response(r *http.Request, resp *http.Response, t *upstreamTrace) {
	d.httpStatus = resp.StatusCode
	d.endpoint = endpointForLog(r.URL.String())
	t.mu.Lock()
	d.proto, d.proxy, d.reused = protocolLabel(t.protocol), or(t.proxy, "unknown"), or(t.reused, "unknown")
	t.mu.Unlock()
	line := fmt.Sprintf("%s=%d(%dms)", d.endpoint, d.httpStatus, time.Since(t.started).Milliseconds())
	if len(d.steps) < 12 {
		d.steps = append(d.steps, line)
	} else {
		d.steps[len(d.steps)-1] = line
	}
	if d.endpoint == "GenerateContent" {
		d.sent = true
		d.wireTier = tierCode(r.Header.Get("X-Aistudio-G1-Tier"))
		d.responseTier = tierCode(resp.Header.Get("X-Google-Ai-Studio-User-Tier"))
		d.extension = r.Header.Get("X-Goog-Ext-519733851-Bin") != ""
		d.visit = r.Header.Get("X-Aistudio-Visit-Id") != ""
		d.user, _ = strconv.Atoi(r.Header.Get("X-Goog-AuthUser"))
	}
}

// Do not attribute a local interpreter error to an earlier successful RPC.
func (d *attemptDiagnostics) localStage(stage string) {
	d.endpoint, d.httpStatus, d.sent = stage, 0, false
}

func (d *attemptDiagnostics) noteFailure(p *problem) {
	switch p.Kind {
	case "region":
		d.reason = "地区限制"
	case "verify":
		d.reason = "需要验证账号"
	case "auth":
		if p.Code == http.StatusForbidden {
			d.reason = "The caller does not have permission"
		} else {
			d.reason = "认证失败"
		}
	}
}

// Only decode the proof field, on an authorization failure. Unmarshalling
// into a fixed array skips later slots and never duplicates large message data.
type checkedField struct {
	expected string
	matches  bool
}

func (c *checkedField) UnmarshalJSON(raw []byte) error {
	if c.expected == "" {
		return nil
	}
	var actual string
	if err := json.Unmarshal(raw, &actual); err != nil {
		return err
	}
	c.matches = actual == c.expected
	return nil
}

func serializedProofMatches(body []byte, proof string) bool {
	var fields [5]checkedField
	fields[4].expected = proof
	return proof != "" && json.Unmarshal(body, &fields) == nil && fields[4].matches
}

func (d *attemptDiagnostics) didSign(hash string, programLen int, initialized bool, proof, sample string, auth int) {
	d.signed = true
	d.initialized = initialized
	d.interpreter = interpreterID(hash)
	d.programLen = programLen
	d.proofLen = len(proof)
	// Match the JavaScript string length and Android's promptSample.length.
	for _, r := range sample {
		d.sampleLen += utf16.RuneLen(r)
	}
	d.user = auth
}

func (d *attemptDiagnostics) signingSummary() string {
	if !d.signed {
		return "签名未完成"
	}
	kind := "复用"
	if d.initialized {
		kind = "新建"
	}
	summary := fmt.Sprintf("WAA=%s interpreter=%s progLen=%d proofLen=%d sampleLen=%d signMs=%d", kind, d.interpreter, d.programLen, d.proofLen, d.sampleLen, d.signMs)
	if d.proofChange != "" {
		summary += " · 重签=" + d.proofChange
	}
	if d.layout != "" {
		summary += " · " + d.layout
	}
	return summary
}

func (d *attemptDiagnostics) failure(code int) string {
	var text strings.Builder
	fmt.Fprintf(&text, "第 %d 次 · 候选 %d · %s · %s · 刷新会话=%t · %s · %d", d.number, d.candidate, or(d.browser, "未知浏览器"), knownTier(d.tier), d.refresh, or(d.endpoint, "本地签名"), code)
	if d.reason != "" {
		text.WriteString(" · " + d.reason)
	}
	if len(d.steps) > 0 {
		fmt.Fprintf(&text, "\n  %s", strings.Join(d.steps, " → "))
	}
	fmt.Fprintf(&text, "\n  %s", d.signingSummary())
	if d.detail != "" {
		text.WriteString(" · " + d.detail)
	}
	if d.sent {
		fmt.Fprintf(&text, " · 签名写入=%s\n  authUser=%d→%d tierHeader=%s responseTier=%s visit=%t context=%t", or(d.proofCheck, "未核验"), d.originalIndex, d.user, d.wireTier, d.responseTier, d.visit, d.extension)
	}
	if d.httpStatus > 0 {
		fmt.Fprintf(&text, "\n  HTTP=%d proto=%s proxy=%s reused=%s", d.httpStatus, d.proto, d.proxy, d.reused)
	}
	if d.login != "" {
		fmt.Fprintf(&text, "\n  %s", d.login)
	}
	return text.String()
}

func (v *Event) addDiagnosis(report, model string) {
	const maxReport = 8192
	if v.Diagnosis == "" {
		v.Diagnosis = fmt.Sprintf("GG Gateway v%s · %s/%s · [%s] %s · %s · 流式=%t", Version, runtime.GOOS, runtime.GOARCH, v.ID, safeModel(model), v.Thinking, v.Stream)
	}
	// Preserve the final attempt even for a long sequence of account switches.
	if len(v.Diagnosis)+len(report)+1 > maxReport {
		prefix, _, _ := strings.Cut(v.Diagnosis, "\n…")
		if len(prefix) > maxReport/2 {
			if i := strings.LastIndex(prefix[:maxReport/2], "\n第 "); i >= 0 {
				prefix = prefix[:i]
			} else {
				prefix, _, _ = strings.Cut(prefix, "\n")
			}
		}
		v.Diagnosis = prefix + "\n… 部分尝试已省略"
	}
	v.Diagnosis += "\n" + report
}
