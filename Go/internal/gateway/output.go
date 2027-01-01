package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type output struct {
	watch                                                            *responseReceiver
	protocol                                                         clientProtocol
	stateless                                                        *statelessOutput
	refs                                                             groundingReferences
	metadata                                                         *wireMetadata
	w                                                                http.ResponseWriter
	gemini, stream, sse, includeUsage, started, final, role, blocked bool
	id, model, upstream, finish, message, response                   string
	cache                                                            *signatures
	created                                                          int64
	usage                                                            Usage
	text, thought, mergedText                                        strings.Builder
	citations                                                        citationIndex
	search                                                           bool
	entryPoint                                                       M
	querySeen                                                        map[string]bool
	parts                                                            []M
	calls                                                            A // Non-streaming only. Stream deltas do not need to retain arguments.
	toolCount                                                        int
	visible                                                          bool
	proofs                                                           signatures
	feedback                                                         M
	sources, queries, supports                                       A
	slots                                                            []int
	sourceIndex                                                      map[string]int
	size, groundingSize                                              int
	frames                                                           int
	annotationsTruncated                                             bool
	skippedAudio                                                     bool
	deadlineMu                                                       sync.Mutex
	stopping                                                         bool
}

// A cancelled tool stream must not leave a partial conversation in the cache.
func (o *output) rememberSignatures() {
	for it := o.proofs.recent.Back(); it != nil; it = it.Prev() {
		entry := it.Value.(signatureEntry)
		o.cache.storeKey(entry.key, entry.value)
	}
}

// A stop can race a flush or the terminal error frames. Leave the stop
// deadline in place, without holding the lock during any write or flush.
func (o *output) setWriteDeadline(rc *http.ResponseController, deadline time.Time, stopping bool) {
	o.deadlineMu.Lock()
	defer o.deadlineMu.Unlock()
	if !o.stopping {
		o.stopping = stopping
		_ = rc.SetWriteDeadline(deadline)
	}
}

func (o *output) write(data []byte) (err error) {
	w := o.w
	if r := o.watch; r != nil {
		// Record even a failed write once, before a stalled flush or a
		// concurrent disconnect can decide whether to keep receiving.
		cw := w.(captureWriter)
		cw.buf.Write(data)
		w = cw.ResponseWriter
		if err := r.checkClient(int64(cw.buf.Len()), cw.buf.truncated); err != nil {
			return err
		}
		if !o.stream || o.final {
			if err := r.beginFinalWrite(); err != nil {
				return err
			}
		}
		if r.detached.Load() {
			return nil
		}
		defer func() {
			if err != nil && r.disconnect() {
				err = nil
			}
		}()
	}
	rc := http.NewResponseController(w)
	o.setWriteDeadline(rc, time.Now().Add(60*time.Second), false)
	if _, e := w.Write(data); e != nil {
		return e
	}
	if o.stream {
		if err := rc.Flush(); err != nil {
			return err
		}
		// HTTP/2 actively resets a stream at its deadline, even when no
		// write is outstanding. Only bound the write and its flush.
		o.setWriteDeadline(rc, time.Time{}, false)
	}
	return nil
}

// Heartbeats and data share array framing. A heartbeat may have opened
// the array before the first actual model frame.
func (o *output) writePayload(data []byte) error {
	if o.stream && !o.sse {
		separator := byte('[')
		if o.started {
			separator = ','
		}
		data = append([]byte{separator}, data...)
	}
	if !o.started {
		o.started = true
		if o.stream {
			o.w.Header().Set("X-Accel-Buffering", "no")
			o.w.Header().Set("Cache-Control", "no-store")
		}
		if o.sse {
			o.w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		} else {
			o.w.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
	}
	return o.write(data)
}
func (o *output) frame(v M) error {
	return o.namedFrame("", v)
}
func (o *output) namedFrame(event string, v M) error {
	data, e := json.Marshal(v)
	if e != nil {
		if o.protocol.stateless() {
			return fail(502, "无法编码上游响应")
		}
		return e
	}
	o.frames++
	if o.sse {
		prefix := "data: "
		if event != "" {
			prefix = "event: " + event + "\n" + prefix
		}
		data = append(append([]byte(prefix), data...), '\n', '\n')
	}
	return o.writePayload(data)
}
func (o *output) delta(d M, finish any) error {
	frame := M{"id": o.id, "model": o.model, "object": "chat.completion.chunk", "created": o.created, "choices": A{M{"index": 0, "delta": d, "finish_reason": finish}}}
	if o.includeUsage {
		frame["usage"] = nil
	}
	return o.frame(frame)
}
func (o *output) startRole() error {
	if o.role {
		return nil
	}
	o.role = true
	return o.delta(M{"role": "assistant", "content": ""}, nil)
}
func (o *output) geminiFrame(parts []M, terminal bool) M {
	result := M{}
	candidate := M{}
	if len(parts) > 0 {
		candidate["content"] = M{"role": "model", "parts": parts}
	}
	if terminal {
		if o.finish != "" {
			candidate["finishReason"] = o.finish
		}
		if o.message != "" {
			candidate["finishMessage"] = o.message
		}
		if o.feedback != nil {
			result["promptFeedback"] = o.feedback
		}
		if g, _ := o.grounding(); len(g) > 0 {
			candidate["groundingMetadata"] = g
		}
		if o.metadata != nil {
			o.metadata.addTo(candidate)
		}
		if o.usage.Total > 0 {
			result["usageMetadata"] = o.usage
			if o.metadata != nil {
				result["usageMetadata"] = o.metadata.details.render(o.usage)
			}
		}
	}
	if len(candidate) > 0 {
		candidate["index"] = 0
		result["candidates"] = A{candidate}
	}
	if o.response != "" {
		result["responseId"] = o.response
	}
	result["modelVersion"] = o.upstream
	return result
}
func (o *output) accept(c chunk) error {
	if c.metadata != nil {
		o.metadata = c.metadata
	}
	if c.responseID != "" {
		o.response = c.responseID
	}
	if c.reason != "" {
		o.finish = c.reason
	}
	if c.message != "" || c.reason != "" {
		o.message = c.message
	}
	if c.feedback != nil {
		o.feedback = c.feedback
	}
	if c.blocked() {
		o.blocked = true
	}
	if c.usage.Total > 0 {
		o.usage = c.usage
	}
	// Responses repeats all items in the terminal event, even when streaming.
	if !o.stream || o.protocol == protocolResponses {
		for _, p := range c.parts {
			o.size += bufferedValueBytes(p)
		}
		if c.feedback != nil {
			o.size += bufferedValueBytes(c.feedback)
		}
		if len(c.grounding) > 0 {
			o.size += bufferedValueBytes(c.grounding)
		}
		if c.metadata != nil {
			o.size += bufferedValueBytes(c.metadata.ratings) + bufferedValueBytes(c.metadata.citations)
		}
		o.size += len(c.message)
		if o.size > maxMergedResponseBytes {
			if o.stream {
				return fail(502, "Responses 终结事件超过 64 MiB")
			}
			return fail(502, "合并响应超过 64 MiB，请改用流式请求")
		}
	}
	if len(c.grounding) > 0 {
		// Metadata can precede or accompany the first text even when the
		// request didn't advertise a source. Never rebase a partial step.
		if o.stream && o.protocol == protocolInteractions && !o.search &&
			(o.stateless == nil || o.stateless.current["type"] != "model_output") {
			o.search = true
		}
		bounded := o.stream && (!o.gemini || o.protocol == protocolInteractions)
		if bounded {
			if !o.citations.full {
				o.groundingSize += bufferedValueBytes(c.grounding)
				if o.groundingSize > streamCitationBytes {
					o.citations.full = true
				}
			}
			if o.citations.full {
				o.annotationsTruncated = true
			}
		}
		if !bounded || !o.citations.full {
			o.ground(c.grounding)
		}
	}
	if o.protocol.stateless() {
		return o.acceptStateless(c.parts)
	}
	if o.gemini {
		if o.stream && len(c.parts) > 0 {
			return o.frame(o.geminiFrame(c.parts, false))
		}
		if !o.stream {
			for _, p := range c.parts {
				if !o.mergePart(p) {
					return mergedPartsOverflow()
				}
			}
		}
		return nil
	}
	for _, p := range c.parts {
		track := !o.stream || o.search
		if track {
			o.citations.part(p, o.text.Len())
			if !o.stream && o.citations.full {
				return mergedPartsOverflow()
			}
		}
		var delta M
		if fn := obj(p["functionCall"]); fn != nil {
			id := or(str(fn["id"]), "call_"+secret(12))
			sig := str(p["thoughtSignature"])
			args, _ := json.Marshal(fn["args"])
			tool := M{"id": id, "type": "function", "function": M{"name": fn["name"], "arguments": string(args)}}
			if sig != "" {
				tool["extra_content"] = M{"google": M{"thought_signature": sig}}
			}
			if o.stream {
				tool["index"] = o.toolCount
			} else {
				o.calls = append(o.calls, tool)
			}
			o.toolCount++
			o.proofs.store(o.upstream, id, sig)
			delta = M{"tool_calls": A{tool}}
		} else {
			value := str(p["text"])
			if v := obj(p["inlineData"]); v != nil {
				mime := strings.TrimSpace(str(v["mimeType"]))
				if strings.HasPrefix(strings.ToLower(mime), "audio/") {
					o.skippedAudio = true
					continue
				}
				if !strings.HasPrefix(strings.ToLower(mime), "image/") || truth(p["thought"]) {
					continue
				}
				value = "![image](data:" + mime + ";base64," + str(v["data"]) + ")"
			}
			if v := obj(p["fileData"]); v != nil && !truth(p["thought"]) {
				value = str(v["fileUri"])
			}
			if v := obj(p["executableCode"]); v != nil && !truth(p["thought"]) {
				value = "\n\x60\x60\x60python\n" + str(v["code"]) + "\n\x60\x60\x60\n"
			}
			if v := obj(p["codeExecutionResult"]); v != nil && !truth(p["thought"]) {
				value = "\n\x60\x60\x60\n" + str(v["output"]) + "\n\x60\x60\x60\n"
			}
			if value == "" {
				continue
			}
			k := "content"
			if truth(p["thought"]) {
				k = "reasoning_content"
			}
			if k == "content" && strings.TrimSpace(value) != "" {
				o.visible = true
			}
			if k == "content" && track {
				// A stream needs only the visible text of search responses for
				// citation validation. Never retain arbitrary media payloads.
				o.citations.appendVisible(&o.text, value, o.stream)
			} else if k == "reasoning_content" && !o.stream {
				o.thought.WriteString(value)
			}
			delta = M{k: value}
		}
		if o.stream {
			if e := o.startRole(); e != nil {
				return e
			}
			if e := o.delta(delta, nil); e != nil {
				return e
			}
		}
	}
	return nil
}
func (o *output) complete() error {
	if o.protocol.stateless() {
		return o.completeStateless()
	}
	if o.gemini {
		v := o.geminiFrame(o.parts, true)
		o.final = o.sse
		if e := o.frame(v); e != nil {
			return e
		}
		if o.stream && !o.sse {
			o.final = true
			return o.write([]byte("]\n"))
		}
		return nil
	}
	finish := o.clientReason()
	fallback := ""
	if !o.visible && o.toolCount == 0 {
		fallback = strings.TrimSpace(o.message)
		if fallback == "" && o.skippedAudio && !o.blocked && finish != "content_filter" {
			fallback = "模型返回了音频内容，当前 OpenAI 接口暂不支持音频输出。"
		}
		if o.blocked {
			fallback = or(strings.TrimSpace(str(o.feedback["blockReasonMessage"])), fallback)
			if fallback == "" {
				reason := str(o.feedback["blockReason"])
				if reason == "" || reason == "BLOCK_REASON_UNSPECIFIED" {
					reason = o.finish
				}
				if reason != "" {
					fallback = "内容被拦截（" + reason + "）。"
				}
			}
		}
	}
	_, annotations := o.grounding()
	if o.stream {
		if e := o.startRole(); e != nil {
			return e
		}
		if fallback != "" {
			if e := o.delta(M{"content": fallback}, nil); e != nil {
				return e
			}
		}
		if len(annotations) > 0 {
			if e := o.delta(M{"annotations": annotations}, nil); e != nil {
				return e
			}
		}
		if e := o.delta(M{}, finish); e != nil {
			return e
		}
		if o.includeUsage {
			if e := o.frame(M{"id": o.id, "object": "chat.completion.chunk", "created": o.created, "model": o.model, "choices": A{}, "usage": o.usage.openai()}); e != nil {
				return e
			}
		}
		o.final = true
		return o.write([]byte("data: [DONE]\n\n"))
	}
	message := M{"role": "assistant", "content": o.text.String()}
	if !o.visible && o.toolCount == 0 {
		message["content"] = fallback
	}
	if o.thought.Len() > 0 {
		message["reasoning_content"] = o.thought.String()
	}
	if len(o.calls) > 0 {
		message["tool_calls"] = o.calls
	}
	if len(annotations) > 0 {
		message["annotations"] = annotations
	}
	return o.frame(M{"id": o.id, "object": "chat.completion", "model": o.model, "created": o.created, "choices": A{M{"index": 0, "message": message, "finish_reason": finish}}, "usage": o.usage.openai()})
}
func errorBody(gemini bool, p *problem) M {
	if gemini {
		name := map[int]string{400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 404: "NOT_FOUND", 413: "RESOURCE_EXHAUSTED", 429: "RESOURCE_EXHAUSTED", 500: "INTERNAL", 502: "UNAVAILABLE", 503: "UNAVAILABLE", 504: "DEADLINE_EXCEEDED"}[p.Code]
		return M{"error": M{"code": p.Code, "message": p.Message, "status": or(p.RPCStatus, or(name, "UNKNOWN"))}}
	}
	typ := "invalid_request_error"
	var code any
	switch p.Code {
	case 401, 403:
		typ = "authentication_error"
	case 404:
		if p.Kind != "routing" {
			code = "model_not_found"
		}
	case 429:
		typ = "rate_limit_error"
	default:
		if p.Code != 400 {
			typ = "api_error"
		}
	}
	return M{"error": M{"message": p.Message, "type": typ, "param": nil, "code": code}}
}
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func retryAfterSeconds(untilMillis int64) int64 {
	return max(1, (untilMillis-time.Now().UnixMilli()+999)/1000)
}

func cooldownDuration(seconds int64) string {
	if seconds < 60 {
		return fmt.Sprintf("%d 秒", max(1, seconds))
	}
	if seconds < 3600 {
		if seconds%60 == 0 {
			return fmt.Sprintf("%d 分钟", seconds/60)
		}
		return fmt.Sprintf("%d 分钟 %d 秒", seconds/60, seconds%60)
	}
	// Round up the displayed minutes only. Retry-After stays in seconds.
	minutes := (seconds-1)/60 + 1
	if minutes%60 == 0 {
		return fmt.Sprintf("%d 小时", minutes/60)
	}
	return fmt.Sprintf("%d 小时 %d 分钟", minutes/60, minutes%60)
}

func (o *output) reject(p *problem) {
	if p.Code == 499 {
		return
	}
	body := o.clientError(p)
	if !o.started {
		if p.RetryAfter > 0 {
			o.w.Header().Set("Retry-After", fmt.Sprint(p.RetryAfter))
		}
		respond(o.w, p.Code, body)
		return
	}
	if o.stream {
		if o.protocol.stateless() {
			o.rejectStateless(p)
			return
		}
		_ = o.frame(body)
		if !o.sse {
			_ = o.write([]byte("]\n"))
		} else if !o.gemini {
			_ = o.write([]byte("data: [DONE]\n\n"))
		}
	}
}
