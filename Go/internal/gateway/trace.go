package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Step struct {
	ResumeAt    int64  `json:"resumeAt,omitempty"`
	OutputLimit int64  `json:"outputLimit,omitempty"`
	Name        string `json:"name"`
	Offset      int64  `json:"offset"`
	Note        string `json:"note,omitempty"`
}
type Charge struct {
	AccountID string `json:"accountId"`
	Label     string `json:"label"`
	Tier      string `json:"tier,omitempty"`
	Time      int64  `json:"time"`
	Limit     string `json:"limit,omitempty"`
	Accepted  bool   `json:"accepted,omitempty"`
	Recovered bool   `json:"recovered,omitempty"`
	Tokens    int64  `json:"tokens,omitempty"`
}
type Details struct {
	ReplayUnavailable     string   `json:"replayUnavailable,omitempty"`
	KeyVersion            string   `json:"keyVersion,omitempty"`
	ReplayOf              string   `json:"replayOf,omitempty"`
	ReplayCapture         string   `json:"replayCapture,omitempty"`
	ResponseSaved         bool     `json:"responseSaved,omitempty"`
	ResponseCut           bool     `json:"responseCut,omitempty"`
	GenerationStartMS     int64    `json:"generationStartMs,omitempty"`
	GenerationEndMS       int64    `json:"generationEndMs,omitempty"`
	GenerationStartTokens int64    `json:"generationStartTokens,omitempty"`
	SigningMS             int64    `json:"signingMs,omitempty"`
	Path                  string   `json:"path,omitempty"`
	Method                string   `json:"method,omitempty"`
	Category              string   `json:"category,omitempty"`
	Upstream              string   `json:"upstream,omitempty"`
	Tier                  string   `json:"tier,omitempty"`
	Thinking              string   `json:"thinking,omitempty"`
	Delivery              string   `json:"delivery,omitempty"`
	FinishReason          string   `json:"finishReason,omitempty"`
	ClientFinish          string   `json:"clientFinish,omitempty"`
	ErrorType             string   `json:"errorType,omitempty"`
	Diagnosis             string   `json:"diagnosis,omitempty"`
	Timeline              []Step   `json:"timeline,omitempty"`
	Retries               int      `json:"retries,omitempty"`
	Refreshes             int      `json:"refreshes,omitempty"`
	RetryWaitMS           int64    `json:"retryWaitMs,omitempty"`
	UpstreamRequests      int      `json:"upstreamRequests,omitempty"`
	Switches              int      `json:"switches,omitempty"`
	ToolNames             []string `json:"toolNames,omitempty"`
	Tools                 int      `json:"tools,omitempty"`
	Sources               int      `json:"sources,omitempty"`
	Image                 bool     `json:"image,omitempty"`
	Blocked               bool     `json:"blocked,omitempty"`
	Charges               []Charge `json:"charges,omitempty"`
	LaunchTime            int64    `json:"launchTime,omitempty"`
}

func (v Event) snapshot() Event {
	v.Timeline = slices.Clone(v.Timeline)
	v.ToolNames = slices.Clone(v.ToolNames)
	v.Charges = slices.Clone(v.Charges)
	return v
}
func (v *Event) mark(name, note string) {
	v.markWithResume(name, note, 0)
}

func (v *Event) markWithResume(name, note string, resumeAt int64) {
	v.addStep(Step{Name: name, Note: note, ResumeAt: resumeAt})
}

func (v *Event) elapsedMS() int64 {
	if !v.started.IsZero() {
		return time.Since(v.started).Milliseconds()
	}
	return max(0, time.Now().UnixMilli()-v.Time)
}

func (v *Event) addStep(step Step) {
	// Keep the initial decisions and the most recent steps on long calls.
	if len(v.Timeline) >= 192 {
		v.Timeline[16] = Step{Name: "部分事件已省略", Offset: v.Timeline[16].Offset}
		v.Timeline = slices.Delete(v.Timeline, 17, 49)
	}
	step.Offset = v.elapsedMS()
	step.Note = sanitize(step.Note)
	v.Timeline = append(v.Timeline, step)
}

// Keep a non-billable attempt for account and date filtering even if
// signing or HTTP fails before the upstream accepts the request.
func (v *Event) noteAccount() {
	if n := len(v.Charges); n == 0 || v.Charges[n-1].AccountID != v.AccountID {
		v.Charges = append(v.Charges, Charge{AccountID: v.AccountID, Label: v.Account, Tier: v.Tier, Time: time.Now().UnixMilli()})
	}
}
func (v *Event) charge(limit string) {
	if n := len(v.Charges); n != 0 {
		c := &v.Charges[n-1]
		if c.AccountID == v.AccountID && c.Limit == "" && !c.Accepted {
			c.Accepted, c.Limit = limit == "", limit
			c.Time = time.Now().UnixMilli()
			return
		}
	}
	if limit == "" {
		for _, prior := range v.Charges {
			if prior.Accepted && prior.AccountID == v.AccountID {
				return
			}
		}
	}
	v.Charges = append(v.Charges, Charge{AccountID: v.AccountID, Label: v.Account, Tier: v.Tier, Time: time.Now().UnixMilli(), Limit: limit, Accepted: limit == ""})
}

// A prelude can establish the only billable attempt before a later retry
// hits a daily limit. A successful retry after that limit belongs to its
// own day, without moving or duplicating the first attempt's usage.
func (v *Event) noteQuotaRecovery() {
	if len(v.Charges) < 2 {
		return
	}
	last := v.Charges[len(v.Charges)-1]
	if last.AccountID != v.AccountID || last.Limit == "" {
		return
	}
	for _, c := range v.Charges {
		if c.AccountID == v.AccountID && c.Accepted {
			v.Charges = append(v.Charges, Charge{AccountID: v.AccountID, Label: v.Account, Tier: v.Tier,
				Time: time.Now().UnixMilli(), Recovered: true})
			return
		}
	}
}

// Timestamp increments in reported usage. The first sample may already
// contain a large block of tokens, and a final frame may carry no new tokens.
func (v *Event) observeUsage(u Usage, elapsed int64) {
	old := tokenSum(v.Usage.Output, v.Usage.Thoughts)
	v.Usage = v.Usage.merge(u)
	generated := tokenSum(v.Usage.Output, v.Usage.Thoughts)
	if generated <= old {
		return
	}
	if v.GenerationStartTokens == 0 {
		v.GenerationStartTokens = generated
		v.GenerationStartMS = elapsed
	}
	v.GenerationEndMS = elapsed
}

func (v *Event) chargedTokens(u Usage) {
	for i := len(v.Charges) - 1; i >= 0; i-- {
		c := &v.Charges[i]
		if c.Accepted && c.AccountID == v.AccountID {
			c.Tokens = max(c.Tokens, u.effectiveTotal())
			return
		}
	}
}
func thinkingDescription(config any) string {
	if val := at(config, 3); val != nil {
		if idx := slices.Index(generateLevelCodes, int(number(val))); idx >= 0 {
			return levelLabels[idx]
		}
	} else if budget, ok := integer(at(config, 1)); ok {
		switch {
		case budget == 0:
			return "关闭"
		case budget > 0:
			return fmt.Sprintf("预算 %d tokens", budget)
		}
	}
	return "模型默认"
}

func (v *Event) resolveWire(encoded encodedRequest, m Model) {
	v.Upstream = m.Name
	v.Thinking = thinkingDescription(at(encoded.wire, 3, 16))
	v.Image = encoded.imageInput
	v.mark("解析模型", m.Name+" · "+v.Thinking)
}

// Older records used the request suffix as their display label. Normalize
// only generated fields, leaving client IDs, messages and captured data intact.
func (v *Event) normalizeThinkingLabel() {
	old := v.Thinking
	if old == "" {
		return
	}
	idx := slices.Index(levels, old)
	if idx < 0 {
		return
	}
	v.Thinking = levelLabels[idx]
	for i := range v.Timeline {
		step := &v.Timeline[i]
		if step.Name == "解析模型" && strings.HasSuffix(step.Note, " · "+old) {
			step.Note = strings.TrimSuffix(step.Note, old) + v.Thinking
		}
	}
	if strings.HasPrefix(v.Diagnosis, "GG Gateway v") {
		header, _, _ := strings.Cut(v.Diagnosis, "\n")
		if i := strings.LastIndex(header, " · "+old+" · 流式="); i >= 0 {
			i += len(" · ")
			v.Diagnosis = header[:i] + v.Thinking + v.Diagnosis[i+len(old):]
		}
	}
}

func (v *Event) recordOutput(o *output) {
	v.Sources = len(o.sources)
	if v.Sources > 0 {
		v.mark("搜索来源", fmt.Sprintf("%d 个", v.Sources))
	}
	v.FinishReason = o.finish
	v.Blocked = v.Blocked || o.blocked
	if o.protocol.stateless() {
		if v.Status == 200 {
			v.ClientFinish = o.statelessStatus()
			if v.ClientFinish == "failed" {
				v.ReplayUnavailable = "生成失败，无法回放"
			}
		}
	} else if !o.gemini && v.Status == 200 {
		v.ClientFinish = o.clientReason()
	} else if o.gemini {
		v.ClientFinish = o.finish
		if v.Status == 200 && o.finish == "" && str(o.feedback["blockReason"]) == "" {
			v.ReplayUnavailable = "响应缺少结束标记，无法回放"
		}
	}
}
func (o *output) clientReason() string {
	switch {
	case o.blocked:
		return "content_filter"
	case o.finish == "MAX_TOKENS":
		return "length"
	case o.toolCount > 0:
		return "tool_calls"
	}
	return "stop"
}
func safeHeaders(h http.Header) M {
	out := M{}
	for _, name := range []string{"Content-Type", "Accept", "Content-Length", "Content-Encoding", "User-Agent", "Cache-Control", "X-Accel-Buffering", "Retry-After"} {
		if v := h.Get(name); v != "" {
			out[name] = sanitize(v)
		}
	}
	return out
}

type cutPoint struct{ req, resp int }

func (u *upstreamCapture) begin() {
	if u != nil && len(u.offsets) < 128 {
		u.offsets = append(u.offsets, cutPoint{u.request.Len(), u.response.Len()})
	}
}
func (u *upstreamCapture) populate(data M) {
	if len(u.offsets) < 2 {
		data["sent"] = u.request.text()
		data["upstream"] = u.response.text()
		return
	}
	req, res := u.request.text(), u.response.text()
	rounds := []M{}
	for i, cut := range u.offsets {
		end := cutPoint{len(req), len(res)}
		if i+1 < len(u.offsets) {
			end = u.offsets[i+1]
		}
		a, b := min(len(req), cut.req), min(len(res), cut.resp)
		rounds = append(rounds, M{"sent": strings.TrimSpace(req[a:min(len(req), end.req)]), "upstream": strings.TrimSpace(res[b:min(len(res), end.resp)])})
	}
	data["upstreamRounds"] = rounds
}

// Metadata exchanges are separate from client-facing list requests. Do not retain
// the signed request headers, cookies, or any intermediate login responses.
func (g *Gateway) captureProbe(a Account, method string, started time.Time, raw []byte, err error, limits Limits) {
	if errors.Is(err, context.Canceled) {
		return
	}
	v := Event{ID: uuid.NewString(), Time: started.UnixMilli(), Duration: time.Since(started).Milliseconds(), Protocol: "Debug", Source: "Upstream", AccountID: a.ID, Account: a.Label, Model: method, Status: 200}
	v.Path = "/$rpc/MakerSuiteService/" + method
	v.Method = "POST"
	v.Category = "control"
	if err != nil {
		p := classify(err)
		v.Status = p.Code
		v.Message = sanitize(p.Message)
		raw = p.Raw
	}
	var buf captureBuffer
	buf.Write(raw)
	v.Data = M{"request": "[]", "response": buf.text()}
	g.archiveControl(v, limits, buf.Len())
}

func (g *Gateway) control(r *http.Request, w http.ResponseWriter, c Config, key string, protocol clientProtocol, code int, v M) {
	if !c.Options.Captures.Enabled {
		respond(w, code, v)
		return
	}
	var buf captureBuffer
	start := time.Now()
	respond(captureWriter{w, &buf}, code, v)
	evt := Event{ID: uuid.NewString(), Time: start.UnixMilli(), Duration: time.Since(start).Milliseconds(), Protocol: protocol.label(), Key: key, Status: code}
	evt.Path = sanitize(r.URL.EscapedPath())
	evt.Method = r.Method
	evt.Category = "control"
	evt.Data = M{"requestHeaders": safeHeaders(r.Header), "responseHeaders": safeHeaders(w.Header()), "response": buf.text()}
	g.archiveControl(evt, c.Options.Captures, buf.Len())
}

// The viewer starts on the client exchange. Keep small single-round replies
// ready for instant tab switches, and defer long or multi-round upstream data.
// Each read owns its decoded event. The stored capture and export stay intact.
func captureDetail(ctx context.Context, v Event, req M) (any, error) {
	data := obj(v.Data)
	rounds := arr(data["upstreamRounds"])
	if len(rounds) == 0 {
		rounds = A{data}
	}
	switch str(req["view"]) {
	case "client":
		if v.Category != "control" && (len(rounds) > 1 || len(str(obj(rounds[0])["upstream"])) > 32<<10) {
			for _, entry := range rounds {
				row := obj(entry)
				if str(row["upstream"]) != "" {
					delete(row, "upstream")
					row["deferredUpstream"] = true
				}
			}
			return v, nil
		}
	case "upstream":
		n, ok := req["round"].(float64)
		if !ok || n < 0 || n >= float64(len(rounds)) || float64(int(n)) != n {
			return nil, errors.New("上游轮次无效")
		}
		row := obj(rounds[int(n)])
		out := M{"upstream": str(row["upstream"])}
		mergeUpstream(ctx, v, out)
		return out, ctx.Err()
	}
	expandCapture(ctx, v)
	return v, ctx.Err()
}

func expandCapture(ctx context.Context, v Event) {
	data := obj(v.Data)
	if data == nil || v.Category == "control" {
		return
	}
	mergeUpstream(ctx, v, data)
	for _, x := range arr(data["upstreamRounds"]) {
		mergeUpstream(ctx, v, obj(x))
	}
}

func mergeUpstream(ctx context.Context, v Event, row M) {
	raw := str(row["upstream"])
	if raw == "" || strings.HasSuffix(raw, "…（已截断）") || ctx.Err() != nil {
		return
	}
	view := output{gemini: true, upstream: v.upstream()}
	if err := consume(ctx, strings.NewReader(raw), view.accept); err != nil {
		return
	}
	result := view.geminiFrame(view.parts, true)
	if bytes, err := json.Marshal(result); err == nil && len(bytes) <= 2<<20 {
		row["merged"] = string(bytes)
	}
}
