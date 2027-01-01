package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// The pending operation is a reference. Only read the body for the preview
// and the single winning request, never during list updates.
type replayTicket struct {
	ID                string `json:"id"`
	Source            string `json:"source"`
	Token             string `json:"token"`
	Key               string `json:"key"`
	Model             string `json:"model"`
	Protocol          string `json:"protocol"`
	Delivery          string `json:"delivery"`
	Time              int64  `json:"time"`
	ExpiresAt         int64  `json:"expiresAt,omitempty"`
	Until             int64  `json:"until"`
	Tool              bool   `json:"tool"`
	keyID, generation string
	timer             *time.Timer
}

func (c Config) replayGeneration(id string) string { return or(c.KeyVersions[id], id) }
func (c Config) replayOwner(id, version string) string {
	if id == "" || c.replayGeneration(id) != version {
		return ""
	}
	for _, k := range c.Keys {
		if k.ID == id && k.Enabled {
			return k.Name
		}
	}
	return ""
}

func (g *Gateway) resetReplayLocked() {
	if t := g.replay; t != nil {
		t.timer.Stop()
		g.replay = nil
		g.store.updates.mark(runtimeChanged)
	}
}

func (l Limits) captureExpiry(stamp int64) int64 {
	start := time.UnixMilli(stamp)
	if l.Hours > 0 {
		return start.Add(time.Duration(l.Hours) * time.Hour).UnixMilli()
	}
	if l.Days > 0 {
		return start.AddDate(0, 0, l.Days).UnixMilli()
	}
	return 0
}

func (g *Gateway) replayReadyLocked() bool {
	s := g.current
	return s != nil && s.ready && s.local.Err() == nil && (g.config.Paused || s.ctx.Err() == nil)
}

func (g *Gateway) validateReplayLocked() {
	t := g.replay
	if t == nil {
		return
	}
	owner := g.config.replayOwner(t.keyID, t.generation)
	expires := g.config.Options.Captures.captureExpiry(t.Time)
	now := time.Now().UnixMilli()
	if owner == "" || !g.replayReadyLocked() || now >= t.Until || expires != 0 && now >= expires {
		g.resetReplayLocked()
		return
	}
	if t.Key != owner || expires != t.ExpiresAt {
		t.Key, t.ExpiresAt = owner, expires
		if expires != 0 && expires < t.Until {
			t.Until = expires
			t.timer.Reset(time.Until(time.UnixMilli(t.Until)))
		}
		g.store.updates.mark(runtimeChanged)
	}
}

func (g *Gateway) checkReplayRetention() {
	g.mu.Lock()
	t := g.replay
	g.mu.Unlock()
	if t == nil {
		return
	}
	var count int
	if g.store.reader.QueryRow("SELECT count(*) FROM events WHERE id=?", "captures:"+t.ID).Scan(&count) == nil && count == 0 {
		g.mu.Lock()
		if g.replay == t {
			g.resetReplayLocked()
		}
		g.mu.Unlock()
	}
}

// Read only the protocol's own terminal fields. Tool arguments and quoted
// content can legitimately contain fields named "status" or "finishReason".
func replayStatusOK(protocol, status string) bool {
	return status == "completed" || status == "incomplete" || protocol == "Interactions" && status == "requires_action"
}

func replayTerminal(data []byte, protocol string) bool {
	var v struct {
		Error   any
		Status  string
		Choices []struct {
			Reason string `json:"finish_reason"`
		}
		Candidates     []struct{ FinishReason string }
		PromptFeedback struct{ BlockReason string }
	}
	if json.Unmarshal(data, &v) != nil || v.Error != nil {
		return false
	}
	switch protocol {
	case "OpenAI":
		return len(v.Choices) > 0 && v.Choices[0].Reason != ""
	case "Gemini":
		block := strings.TrimSpace(v.PromptFeedback.BlockReason)
		return len(v.Candidates) > 0 && v.Candidates[0].FinishReason != "" || block != "" && block != "BLOCK_REASON_UNSPECIFIED"
	case "Responses", "Interactions":
		return replayStatusOK(protocol, v.Status)
	}
	return false
}

// Named events written by the gateway have one data line. Decode only the
// terminal envelope, without materializing its repeated output or tool data.
func replayStatelessSSE(body, protocol string) bool {
	if protocol == "Interactions" && !strings.HasSuffix(body, "data: [DONE]\n\n") {
		return false
	}
	type result struct {
		Status string
		Error  *struct{}
	}
	found := false
	for frame := range strings.SplitSeq(body, "\n\n") {
		header, data, ok := strings.Cut(frame, "\ndata: ")
		switch header {
		case "event: error", "event: response.failed":
			return false
		case "event: response.completed", "event: response.incomplete", "event: interaction.completed":
		default:
			continue
		}
		var event struct {
			Response, Interaction *result
			Error                 *struct{}
		}
		if !ok || found || json.Unmarshal([]byte(data), &event) != nil || event.Error != nil {
			return false
		}
		outcome := event.Response
		if protocol == "Interactions" {
			if header != "event: interaction.completed" {
				return false
			}
			outcome = event.Interaction
		} else if outcome == nil || header != "event: response."+outcome.Status {
			return false
		}
		if outcome == nil || outcome.Error != nil || !replayStatusOK(protocol, outcome.Status) {
			return false
		}
		found = true
	}
	return found
}

func geminiTerminal(frame []byte) bool {
	return (bytes.Contains(frame, []byte(`"finishReason"`)) || bytes.Contains(frame, []byte(`"blockReason"`))) && replayTerminal(frame, "Gemini")
}

// Reuse a single frame while validating the JSON array. Only rebuild the
// response if the gateway actually inserted heartbeat frames.
func replayGeminiStream(body string) (string, bool) {
	trimmed := strings.TrimSpace(body)
	dec := json.NewDecoder(strings.NewReader(trimmed))
	if tok, e := dec.Token(); e != nil || tok != json.Delim('[') {
		return "", false
	}
	rewrite := strings.Contains(body, geminiHeartbeat)
	var b strings.Builder
	var frame json.RawMessage
	var terminal bool
	for dec.More() {
		if dec.Decode(&frame) != nil {
			return "", false
		}
		if rewrite && bytes.Equal(frame, []byte(geminiHeartbeat)) {
			continue
		}
		terminal = terminal || geminiTerminal(frame)
		if rewrite {
			if b.Len() == 0 {
				b.WriteByte('[')
			} else {
				b.WriteByte(',')
			}
			b.Write(frame)
		}
	}
	if tok, e := dec.Token(); e != nil || tok != json.Delim(']') || dec.InputOffset() != int64(len(trimmed)) || !terminal {
		return "", false
	}
	if rewrite {
		b.WriteString("]\n")
		return b.String(), true
	}
	return body, true
}

func replayBody(v Event) (string, error) {
	body := str(obj(v.Data)["response"])
	if v.ReplayUnavailable != "" {
		return "", errors.New(v.ReplayUnavailable)
	}
	if v.Category != "chat" || v.Capture == "" || v.KeyVersion == "" || v.KeyID == "" || v.Model == "" ||
		v.ReplayOf != "" || v.ResponseCut || v.ClientFinish == "failed" || body == "" ||
		!(v.Status == 200 || v.Status == 499 && v.ResponseSaved) {
		return "", errors.New("没有可回放的完整响应")
	}
	switch v.Delivery {
	case "sync":
		if replayTerminal([]byte(body), v.Protocol) {
			return body, nil
		}
	case "sse":
		clean := strings.ReplaceAll(body, ": keepalive\n\n", "")
		if !strings.HasSuffix(clean, "\n\n") {
			break
		}
		switch v.Protocol {
		case "Responses", "Interactions":
			if replayStatelessSSE(clean, v.Protocol) {
				return clean, nil
			}
		case "OpenAI", "Gemini":
			if v.Protocol == "OpenAI" && !strings.HasSuffix(clean, "data: [DONE]\n\n") {
				break
			}
			for line := range strings.Lines(clean) {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				if v.Protocol == "Gemini" && geminiTerminal([]byte(data)) ||
					v.Protocol == "OpenAI" && strings.Contains(data, `"finish_reason"`) && !strings.Contains(data, `"finish_reason":null`) && replayTerminal([]byte(data), v.Protocol) {
					return clean, nil
				}
			}
		}
	case "jsonStream":
		if v.Protocol == "Gemini" {
			if clean, ok := replayGeminiStream(body); ok {
				return clean, nil
			}
		}
	}
	return "", errors.New("响应已截断或格式不完整，无法回放")
}

func (g *Gateway) replayCommand(ctx context.Context, req M) (any, error) {
	id, op, expected := str(req["id"]), str(req["op"]), str(req["token"])
	if op == "stop" || op == "cancel" {
		g.mu.Lock()
		defer g.mu.Unlock()
		if op == "stop" {
			if stop := g.receiving[id]; stop != nil {
				stop()
			}
		} else if g.replay != nil && g.replay.Token == expected {
			g.resetReplayLocked()
		}
		return M{"ok": true}, nil
	}
	if op == "locate" {
		var exists int
		if e := g.store.reader.QueryRowContext(ctx, "SELECT 1 FROM events WHERE id=?", "captures:"+id).Scan(&exists); e != nil {
			return nil, errors.New("原记录已过期或不存在")
		}
		return M{"ok": true}, nil
	}
	if op != "arm" && op != "preview" {
		return nil, errors.New("回放操作无效")
	}
	v, e := g.store.detailContext(ctx, "captures", id)
	if e != nil {
		return nil, errors.New("请求与响应已过期或不存在")
	}
	body, e := replayBody(v)
	if e != nil {
		return nil, e
	}
	var excerpt string
	if op == "preview" {
		excerpt = replayExcerpt(body, v.Delivery)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.validateReplayLocked()
	if !g.replayReadyLocked() {
		return nil, errors.New("请先启动服务")
	}
	owner := g.config.replayOwner(v.KeyID, v.KeyVersion)
	if owner == "" {
		return nil, errors.New("原 API Key 已停用、删除或更换")
	}
	expires := g.config.Options.Captures.captureExpiry(v.Time)
	if expires != 0 && time.Now().UnixMilli() >= expires {
		return nil, errors.New("原记录已过期或不存在")
	}
	t := &replayTicket{ID: id, ExpiresAt: expires, Source: v.Capture, Time: v.Time, Tool: v.Tools > 0, Key: owner, Model: v.Model, Protocol: v.Protocol, Delivery: v.Delivery, keyID: v.KeyID, generation: v.KeyVersion}
	if op == "preview" {
		return M{"record": t, "pending": g.replayCopyLocked(), "excerpt": excerpt}, nil
	}
	if (g.replay == nil && expected != "") || (g.replay != nil && g.replay.Token != expected) {
		return nil, errors.New("待回放响应已变更，请重新确认")
	}
	if t.Tool && req["confirmTool"] != true {
		return nil, errors.New("请确认客户端可能再次执行工具调用")
	}
	// A clear or prune may have completed while the capture was being decoded.
	var present int
	if err := g.store.reader.QueryRowContext(ctx, "SELECT 1 FROM events WHERE id=?", "captures:"+id).Scan(&present); err != nil {
		return nil, errors.New("原记录已过期或不存在")
	}
	now := time.Now()
	t.Until = now.Add(5 * time.Minute).UnixMilli()
	if expires != 0 {
		if now.UnixMilli() >= expires {
			return nil, errors.New("原记录已过期或不存在")
		}
		t.Until = min(t.Until, expires)
	}
	g.resetReplayLocked()
	t.Token = secret(12)
	g.replay = t
	t.timer = time.AfterFunc(time.Until(time.UnixMilli(t.Until)), func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.replay == t {
			g.resetReplayLocked()
		}
	})
	g.store.updates.mark(runtimeChanged)
	return M{"pending": g.replayCopyLocked()}, nil
}
func (g *Gateway) replayCopyLocked() *replayTicket {
	if g.replay == nil {
		return nil
	}
	v := *g.replay
	return &v
}
func replayExcerpt(body, delivery string) string {
	const limit = 360
	var b strings.Builder
	var extract func(any)
	extract = func(x any) {
		if b.Len() >= limit {
			return
		}
		switch v := x.(type) {
		case map[string]any:
			if v["thought"] == true {
				return
			}
			switch v["type"] {
			case "reasoning", "thought", "function_call", "function_result", "function_response", "code_execution_result":
				return
			}
			for _, k := range []string{"text", "content", "choices", "message", "delta", "candidates", "parts", "output", "steps"} {
				if child, ok := v[k]; ok {
					extract(child)
				}
			}
		case []any:
			for _, elem := range v {
				extract(elem)
				if b.Len() >= limit {
					break
				}
			}
		case string:
			b.WriteString(v[:min(limit-b.Len(), len(v))])
		}
	}
	switch delivery {
	case "sse":
		// Responses repeats the entire answer in item.done and the final
		// snapshot. Only text deltas belong in the short preview.
		var event string
		for line := range strings.Lines(body) {
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event = strings.TrimSpace(name)
				continue
			}
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok || event != "" && event != "response.output_text.delta" && event != "step.delta" {
				continue
			}
			var v M
			if json.Unmarshal([]byte(data), &v) != nil {
				continue
			}
			switch event {
			case "response.output_text.delta":
				extract(v["delta"])
			case "step.delta":
				if d := obj(v["delta"]); d["type"] == "text" {
					extract(d["text"])
				}
			default:
				extract(map[string]any(v))
			}
			if b.Len() >= limit {
				break
			}
		}
	case "jsonStream":
		dec := json.NewDecoder(strings.NewReader(body))
		if tok, e := dec.Token(); e == nil && tok == json.Delim('[') {
			for b.Len() < limit && dec.More() {
				var frame any
				if dec.Decode(&frame) != nil {
					break
				}
				extract(frame)
			}
		}
	default:
		var v any
		if json.Unmarshal([]byte(body), &v) == nil {
			extract(v)
		}
	}
	return strings.TrimSpace(strings.ToValidUTF8(b.String(), ""))
}

func (g *Gateway) claimReplay(ctx context.Context, s *run, v *Event, o *output) (bool, error) {
	g.mu.Lock()
	g.validateReplayLocked()
	t := g.replay
	if t == nil || g.current != s || ctx.Err() != nil || t.keyID != v.KeyID || t.generation != v.KeyVersion || t.Model != v.Model || t.Protocol != v.Protocol || t.Delivery != v.Delivery {
		g.mu.Unlock()
		return false, nil
	}
	g.resetReplayLocked()
	g.mu.Unlock()
	v.ReplayOf = t.Source
	v.ReplayCapture = t.ID
	if cw, ok := o.w.(captureWriter); ok {
		o.w = cw.ResponseWriter
	}
	v.Upstream = ""
	v.mark("匹配待回放响应", "原请求 ID "+t.Source)
	// A replay may wait for a reader while other history queries are running.
	// Stop that wait with the local service, but allow replay during an upstream pause.
	readCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.local, cancel)
	record, e := g.store.detailContext(readCtx, "captures", t.ID)
	stop()
	cancel()
	if e != nil {
		return true, fail(http.StatusGone, "待回放响应已过期或无法读取")
	}
	body, e := replayBody(record)
	if e != nil {
		return true, fail(http.StatusGone, e.Error())
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	g.mu.Lock()
	valid := g.current == s && g.replayReadyLocked() && g.config.replayOwner(t.keyID, t.generation) != ""
	expires := g.config.Options.Captures.captureExpiry(record.Time)
	g.mu.Unlock()
	if expires != 0 && time.Now().UnixMilli() >= expires {
		return true, fail(http.StatusGone, "待回放响应已过期")
	}
	if !valid {
		return true, fail(http.StatusGone, "服务或 API Key 已变更")
	}
	if o.sse {
		o.w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	} else {
		o.w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	o.w.Header().Set("Cache-Control", "no-store")
	if o.stream {
		o.w.Header().Set("X-Accel-Buffering", "no")
		v.First = max(1, v.elapsedMS())
	}
	o.started = true
	if e = o.write([]byte(body)); e != nil {
		return true, fail(499, "客户端已断开")
	}
	v.mark("回放完成", "已返回保存的响应")
	return true, nil
}
