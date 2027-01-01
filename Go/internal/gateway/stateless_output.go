package gateway

import (
	"encoding/json"
	"maps"
	"strings"
	"time"
)

// The two stateless APIs expose ordered items. A single item may be split
// across any number of upstream frames. Only Responses needs to replay those
// items in its terminal SSE event.
type statelessOutput struct {
	options         M
	items           A
	current, part   M
	text            strings.Builder
	index           int
	err             error
	spans           []outputSpan
	refs            outputReferences
	citationBytes   int
	signature       string
	textSignature   string
	toolIDs         map[string][]string
	streamArguments bool
}

func (o *output) outputState() *statelessOutput {
	if o.stateless == nil {
		o.stateless = &statelessOutput{items: A{}}
	}
	return o.stateless
}

// Echo supported request settings only. Do not copy the client's input or
// report a previous response, background execution or server-side storage.
func (o *output) responseOptions(req M) {
	if o.protocol == protocolInteractions {
		cfg := obj(field(req, "generation_config", "generationConfig"))
		o.outputState().streamArguments = truth(field(cfg, "stream_function_call_arguments", "streamFunctionCallArguments"))
		return
	}
	if o.protocol != protocolResponses {
		return
	}
	s := o.outputState()
	s.options = M{}
	for _, key := range []string{"instructions", "max_output_tokens", "metadata", "parallel_tool_calls", "reasoning", "temperature", "text", "tool_choice", "tools", "top_p", "user"} {
		if req[key] != nil {
			s.options[key] = req[key]
		}
	}
}

func (o *output) statelessStatus() string {
	if o.blocked || o.finish == "MAX_TOKENS" {
		return "incomplete"
	}
	switch o.finish {
	case "", "STOP", "FINISH_REASON_UNSPECIFIED":
		if o.protocol == protocolInteractions && o.toolCount > 0 {
			return "requires_action"
		}
		return "completed"
	default:
		return "failed"
	}
}

func (o *output) responseObject(status string, failure M) M {
	s := o.outputState()
	r := M{
		"id": o.id, "object": "response", "model": o.model, "created_at": o.created,
		"status": status, "completed_at": nil, "error": nil, "incomplete_details": nil,
		"output": s.items, "usage": nil, "store": false, "background": false,
		"previous_response_id": nil, "instructions": nil, "max_output_tokens": nil,
		"metadata": M{}, "parallel_tool_calls": true, "temperature": 1, "top_p": 1,
		"tools": A{}, "tool_choice": "auto", "truncation": "disabled", "user": nil,
		"text": M{"format": M{"type": "text"}}, "reasoning": M{"effort": nil, "summary": nil},
	}
	maps.Copy(r, s.options)
	switch status {
	case "in_progress":
		return r
	case "completed":
		r["completed_at"] = time.Now().Unix()
	case "incomplete":
		reason := "max_output_tokens"
		if o.blocked {
			reason = "content_filter"
		}
		r["incomplete_details"] = M{"reason": reason}
	case "failed":
		if failure == nil {
			failure = M{"code": "server_error", "message": or(o.message, o.finish)}
		}
		r["error"] = failure
	}
	u := o.usage
	r["usage"] = M{
		"input_tokens": tokenSum(u.Input, u.Tools), "input_tokens_details": M{"cached_tokens": u.Cached},
		"output_tokens": tokenSum(u.Output, u.Thoughts), "output_tokens_details": M{"reasoning_tokens": u.Thoughts},
		"total_tokens": u.Total,
	}
	return r
}

func (o *output) interactionObject(status string) M {
	r := M{"object": "interaction", "id": o.id, "model": o.model, "status": status,
		"created": time.Unix(o.created, 0).UTC().Format(time.RFC3339), "updated": time.Now().UTC().Format(time.RFC3339)}
	if status == "in_progress" {
		return r
	}
	u := o.usage
	usage := M{"total_input_tokens": u.Input, "total_output_tokens": u.Output, "total_thought_tokens": u.Thoughts,
		"total_tool_use_tokens": u.Tools, "total_cached_tokens": u.Cached, "total_tokens": u.Total}
	if o.metadata != nil {
		for i, key := range []string{"input_tokens_by_modality", "cached_tokens_by_modality", "output_tokens_by_modality", "tool_use_tokens_by_modality"} {
			var entries A
			for code, n := range o.metadata.details[i] {
				if n > 0 {
					entries = append(entries, M{"modality": strings.ToLower(modalityNames[code]), "tokens": n})
				}
			}
			if len(entries) > 0 {
				usage[key] = entries
			}
		}
	}
	r["usage"] = usage
	if !o.stream {
		r["steps"] = o.outputState().items
	}
	return r
}

// Record the first write error in the current batch. No subsequent event
// should be sent after a failed write, including the terminal success event.
func (o *output) emitEvent(name string, data M) {
	s := o.outputState()
	if !o.stream || s.err != nil {
		return
	}
	if o.protocol == protocolResponses {
		data["type"], data["sequence_number"] = name, o.frames
	} else {
		data["event_type"] = name
	}
	s.err = o.namedFrame(name, data)
}

func (o *output) startStateless() {
	if !o.stream || o.frames > 0 {
		return
	}
	if o.protocol == protocolResponses {
		r := o.responseObject("in_progress", nil)
		o.emitEvent("response.created", M{"response": r})
		o.emitEvent("response.in_progress", M{"response": r})
	} else {
		o.emitEvent("interaction.created", M{"interaction": o.interactionObject("in_progress")})
		o.emitEvent("interaction.status_update", M{"interaction_id": o.id, "status": "in_progress"})
	}
}

func (o *output) acceptStateless(parts []M) error {
	s := o.outputState()
	for _, p := range parts {
		if s.err != nil {
			break
		}
		if s.textSignature != "" {
			o.closeStep()
		}
		if err := s.indexPart(p, o.protocol == protocolInteractions); err != nil {
			return err
		}
		sig := studioThoughtSignature(str(p["thoughtSignature"]))
		fn := obj(p["functionCall"])
		if fn != nil {
			id := str(fn["id"])
			if id == "" {
				id = "call_" + secret(12)
			}
			args := obj(fn["args"])
			if args == nil {
				args = M{}
			}
			var serialized string
			if o.protocol == protocolResponses || o.stream && s.streamArguments {
				raw, err := json.Marshal(args)
				if err != nil {
					return fail(502, "无法编码工具调用参数")
				}
				serialized = string(raw)
			}
			sig = or(sig, s.signature)
			o.proofs.store(o.upstream, id, sig)
			o.toolCount++
			if o.protocol == protocolResponses {
				o.responseFunction(id, str(fn["name"]), serialized, sig)
			} else {
				if sig != "" && sig != s.signature {
					o.interactionThought(nil, sig)
				}
				s.recordCallID("function:"+str(fn["name"]), id)
				step := M{"type": "function_call", "id": id, "name": fn["name"], "arguments": args}
				var delta M
				if o.stream && s.streamArguments {
					step["arguments"] = M{}
					delta = M{"type": "arguments_delta", "arguments": serialized}
				}
				o.interactionTool(step, delta)
			}
			s.signature = ""
			continue
		}
		if o.protocol == protocolResponses {
			o.responsePart(p, sig)
		} else {
			o.interactionPart(p, sig)
		}
		// A signature-only frame may precede the function call it signs.
		if truth(p["thought"]) || sig != "" && (len(p) == 1 || p["text"] == "") {
			if sig != "" {
				s.signature = sig
			}
		} else {
			s.signature = ""
		}
	}
	return s.err
}

func (o *output) completeStateless() error {
	s := o.outputState()
	status := o.statelessStatus()
	if o.protocol == protocolInteractions && (o.blocked || status == "failed") {
		return o.interactionGenerationError()
	}
	o.startStateless()
	if s.err != nil {
		return s.err
	}
	if o.protocol == protocolResponses && o.skippedAudio && !o.visible && o.toolCount == 0 && status == "completed" {
		o.responseText("模型返回了音频内容，当前 OpenAI 接口暂不支持音频输出。", false, false)
	}
	o.attachAnnotations(true)
	if o.protocol == protocolResponses {
		o.closeResponseItem(status)
		r := o.responseObject(status, nil)
		if o.stream {
			o.final = true
			o.emitEvent("response."+status, M{"response": r})
		} else if s.err == nil {
			return o.frame(r)
		}
	} else {
		o.closeStep()
		r := o.interactionObject(status)
		if o.stream {
			o.emitEvent("interaction.completed", M{"interaction": r})
			if s.err == nil {
				o.final = true
				return o.write([]byte("event: done\ndata: [DONE]\n\n"))
			}
		} else if s.err == nil {
			return o.frame(r)
		}
	}
	return s.err
}

func (o *output) rejectStateless(p *problem) {
	s := o.outputState()
	s.err = nil
	if o.protocol == protocolInteractions {
		o.emitEvent("error", o.clientError(p))
		if s.err == nil {
			_ = o.write([]byte("event: done\ndata: [DONE]\n\n"))
		}
		return
	}
	// A keepalive may already have committed HTTP 200 without a JSON event.
	o.startStateless()
	code := "server_error"
	if p.Code == 429 {
		code = "rate_limit_exceeded"
	}
	o.closeResponseItem("failed")
	o.emitEvent("response.failed", M{"response": o.responseObject("failed", M{"code": code, "message": p.Message})})
}
