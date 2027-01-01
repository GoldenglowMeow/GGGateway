package gateway

import (
	"encoding/json"
	"maps"
	"mime"
	"slices"
	"strconv"
	"strings"
)

// Interactions reports policy blocks and malformed generations using the
// same error envelope (or SSE error event) as request failures.
func (o *output) interactionGenerationError() *problem {
	reason := o.finish
	if block := str(o.feedback["blockReason"]); block != "" && block != "BLOCK_REASON_UNSPECIFIED" {
		reason = block
	}
	code, status := strings.ToLower(reason), 502
	switch reason {
	case "SAFETY", "RECITATION", "LANGUAGE", "PROHIBITED_CONTENT", "SPII", "BLOCKLIST", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION", "IMAGE_OTHER":
		status = 400
	case "MALFORMED_FUNCTION_CALL", "MALFORMED_TOOL_CALL", "UNEXPECTED_TOOL_CALL", "NO_IMAGE", "TOO_MANY_TOOL_CALLS", "MISSING_THOUGHT_SIGNATURE":
	default:
		code = "api_error"
		if o.blocked {
			status, code = 400, "content_blocked"
		}
	}
	message := or(str(o.feedback["blockReasonMessage"]), or(o.message, "模型未能完成生成（"+or(reason, code)+"）。"))
	return &problem{Code: status, Kind: "interactionGeneration", RPCStatus: code, Message: message}
}

// Each streamed step is assembled by the client. Keep only the current
// step and bounded citation text here. The terminal SSE object has no steps.
func (o *output) beginStep(step M) {
	o.startStateless()
	o.closeStep()
	s := o.stateless
	s.current = step
	o.emitEvent("step.start", M{"index": s.index, "step": step})
}

func (o *output) stepDelta(delta M) {
	o.emitEvent("step.delta", M{"index": o.stateless.index, "delta": delta})
}

func (o *output) closeStep() {
	s := o.stateless
	if s.current == nil {
		return
	}
	if s.current["type"] == "model_output" {
		o.attachAnnotations(false)
	}
	if !o.stream {
		s.items = append(s.items, s.current)
	}
	o.emitEvent("step.stop", M{"index": s.index})
	s.current, s.part = nil, nil
	s.text.Reset()
	s.index++
	if sig := s.textSignature; sig != "" {
		s.textSignature = ""
		o.interactionThought(nil, sig)
	}
}

// A default function call is complete at step.start. Only the opt-in
// argument stream uses a serialized JSON delta.
func (o *output) interactionTool(step, delta M) {
	o.beginStep(step)
	if o.stream && delta != nil {
		o.stepDelta(delta)
	} else if !o.stream {
		maps.Copy(step, delta)
	}
	o.closeStep()
}

// Some upstream tools omit IDs on one or both halves of a call. Match
// those by name, in order, while preserving explicit IDs for parallel calls.
func (s *statelessOutput) recordCallID(name, id string) {
	if s.toolIDs == nil {
		s.toolIDs = make(map[string][]string)
	}
	s.toolIDs[name] = append(s.toolIDs[name], id)
}

func (s *statelessOutput) resultCallID(name, id string) string {
	ids := s.toolIDs[name]
	if len(ids) == 0 {
		if id == "" {
			return "call_" + secret(12)
		}
		return id
	}
	if id == "" {
		id = ids[0]
	}
	if i := slices.Index(ids, id); i >= 0 {
		if i == 0 {
			ids = ids[1:]
		} else {
			ids = slices.Delete(ids, i, i+1)
		}
		if len(ids) == 0 {
			delete(s.toolIDs, name)
		} else {
			s.toolIDs[name] = ids
		}
	}
	return id
}

func (o *output) interactionThought(content M, sig string) {
	s := o.stateless
	if s.current["type"] != "thought" {
		o.beginStep(M{"type": "thought"})
	}
	if content != nil {
		o.stepDelta(M{"type": "thought_summary", "content": content})
		if !o.stream {
			o.appendInteractionContent("summary", content)
		}
	}
	if sig != "" {
		s.current["signature"] = sig
		o.stepDelta(M{"type": "thought_signature", "signature": sig})
		o.closeStep()
	}
}

func (o *output) appendInteractionContent(key string, content M) {
	s := o.stateless
	if content["type"] != "text" {
		s.part = nil
		s.text.Reset()
		if !o.stream {
			s.current[key] = append(arr(s.current[key]), content)
		}
		return
	}
	if s.part == nil {
		s.part = M{"type": "text"}
		if !o.stream {
			s.current[key] = append(arr(s.current[key]), s.part)
		}
	}
	value := str(content["text"])
	if key == "content" {
		if o.stream {
			s.citationBytes += len(value)
			if s.citationBytes > streamCitationBytes {
				o.citations.full = true
				return
			}
		}
		s.bindText(value)
	}
	s.text.WriteString(value)
	s.part["text"] = s.text.String()
}

func interactionMedia(p M) M {
	media := obj(field(p, "inlineData", "fileData"))
	if media == nil {
		return nil
	}
	mimeType := str(media["mimeType"])
	kind, _, _ := strings.Cut(strings.ToLower(mimeType), "/")
	switch kind {
	case "image", "video", "audio":
	default:
		kind = "document"
	}
	out := clean(M{"type": kind, "mime_type": some(mimeType), "data": media["data"], "uri": media["fileUri"]})
	if kind == "audio" {
		if base, params, err := mime.ParseMediaType(mimeType); err == nil {
			out["mime_type"] = base
			for from, to := range map[string]string{"rate": "sample_rate", "channels": "channels"} {
				if n, err := strconv.Atoi(params[from]); err == nil && n > 0 {
					out[to] = n
				}
			}
		}
	}
	return out
}

func (o *output) interactionPart(p M, sig string) {
	s := o.stateless
	var content M
	if text := str(p["text"]); text != "" {
		content = M{"type": "text", "text": text}
	} else {
		content = interactionMedia(p)
	}
	if truth(p["thought"]) && p["toolCall"] == nil && p["toolResponse"] == nil {
		if content != nil || sig != "" {
			o.interactionThought(content, sig)
		}
		return
	}
	switch {
	case p["executableCode"] != nil:
		code := obj(p["executableCode"])
		id := "code_" + secret(12)
		s.recordCallID("code_execution", id)
		args := M{"code": code["code"], "language": strings.ToLower(or(str(code["language"]), "python"))}
		o.interactionTool(M{"type": "code_execution_call", "id": id}, clean(M{"type": "code_execution_call", "arguments": args, "signature": some(sig)}))
	case p["codeExecutionResult"] != nil:
		result := obj(p["codeExecutionResult"])
		id := s.resultCallID("code_execution", "")
		delta := clean(M{"type": "code_execution_result", "result": str(result["output"]), "signature": some(sig)})
		if outcome := str(result["outcome"]); outcome != "" && outcome != "OUTCOME_OK" {
			delta["is_error"] = true
		}
		o.interactionTool(M{"type": "code_execution_result", "call_id": id}, delta)
	case p["functionResponse"] != nil:
		result := obj(p["functionResponse"])
		id := s.resultCallID("function:"+str(result["name"]), str(result["id"]))
		if sig != "" {
			o.interactionThought(nil, sig)
		}
		value := result["response"]
		if parts := arr(result["parts"]); len(parts) > 0 {
			raw, err := json.Marshal(value)
			if err != nil {
				s.err = fail(502, "无法编码工具结果")
				return
			}
			list := A{M{"type": "text", "text": string(raw)}}
			for _, part := range parts {
				if media := interactionMedia(obj(part)); media != nil {
					list = append(list, media)
				}
			}
			value = list
		}
		o.interactionTool(M{"type": "function_result", "call_id": id}, M{"type": "function_result", "name": result["name"], "result": value})
		if o.toolCount > 0 {
			o.toolCount--
		}
	case p["toolCall"] != nil || p["toolResponse"] != nil:
		o.interactionBuiltin(p, sig)
	default:
		// Keep the text step open for grounding that follows a signed tail.
		if content == nil {
			if sig != "" {
				if p["text"] == "" && s.current["type"] == "model_output" {
					s.textSignature = sig
				} else {
					o.interactionThought(nil, sig)
				}
			}
			return
		}
		if sig != "" && content["type"] != "text" {
			o.interactionThought(nil, sig)
		}
		if s.current["type"] != "model_output" {
			o.beginStep(M{"type": "model_output"})
		}
		if content["type"] == "text" {
			s.textSignature = sig
		}
		o.stepDelta(content)
		// The client already has the delta. Without a grounding source
		// there is no later step or terminal payload that needs this text.
		if !o.stream || o.search {
			o.appendInteractionContent("content", content)
		}
	}
}

func (o *output) interactionBuiltin(p M, sig string) {
	tool := obj(field(p, "toolCall", "toolResponse"))
	name := strings.ToLower(str(field(tool, "toolType", "toolName")))
	switch name {
	case "search", "google_search_web":
		name = "google_search"
	case "google_search", "google_maps", "url_context":
	default:
		return
	}
	o.search = true
	s := o.stateless
	id := str(tool["id"])
	if p["toolCall"] != nil {
		if id == "" {
			id = name + "_" + secret(12)
		}
		s.recordCallID(name, id)
		step := M{"type": name + "_call", "id": id}
		args := obj(tool["args"])
		if query := str(args["query"]); name == "google_search" && query != "" && args["queries"] == nil {
			args = M{"queries": A{query}}
		}
		o.interactionTool(step, clean(M{"type": step["type"], "arguments": args, "signature": some(sig)}))
		return
	}
	id = s.resultCallID(name, id)
	result := obj(tool["response"])
	list := arr(field(result, "result", "results"))
	if list == nil {
		list = A{}
	}
	step := M{"type": name + "_result", "call_id": id}
	delta := clean(M{"type": step["type"], "result": list, "signature": some(sig), "is_error": field(result, "is_error", "isError"),
		"search_suggestions": field(result, "search_suggestions", "searchSuggestions")})
	o.interactionTool(step, delta)
}
