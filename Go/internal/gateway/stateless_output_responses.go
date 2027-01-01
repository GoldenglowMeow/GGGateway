package gateway

import "strings"

// Responses emits each item's initial shape, deltas, and final shape. The
// exact same item object is also placed into the completed response.
func (o *output) beginResponseItem(item M) {
	o.startStateless()
	o.closeResponseItem("completed")
	s := o.stateless
	s.current = item
	item["status"] = "in_progress"
	o.emitEvent("response.output_item.added", M{"output_index": s.index, "item": item})
}

func (o *output) itemEvent(name string, data M) {
	s := o.stateless
	data["output_index"], data["item_id"] = s.index, s.current["id"]
	o.emitEvent("response."+name, data)
}

func (o *output) closeResponseItem(status string) {
	s := o.stateless
	item := s.current
	if item == nil {
		return
	}
	if status != "completed" {
		status = "incomplete"
	}
	item["status"] = status
	switch item["type"] {
	case "message":
		o.attachAnnotations(false)
		o.itemEvent("output_text.done", M{"content_index": 0, "text": s.part["text"], "logprobs": A{}})
		o.itemEvent("content_part.done", M{"content_index": 0, "part": s.part})
	case "reasoning":
		o.itemEvent("reasoning_summary_text.done", M{"summary_index": 0, "text": s.part["text"]})
		done := M{"summary_index": 0, "part": s.part}
		if status == "incomplete" {
			done["status"] = status
		}
		o.itemEvent("reasoning_summary_part.done", done)
	}
	s.items = append(s.items, item)
	o.emitEvent("response.output_item.done", M{"output_index": s.index, "item": item})
	s.current, s.part = nil, nil
	s.text.Reset()
	s.index++
}

func (o *output) responseText(value string, thought, cite bool) {
	if value == "" {
		return
	}
	s := o.stateless
	if thought {
		if s.current["type"] != "reasoning" {
			o.beginResponseItem(M{"type": "reasoning", "id": "rs_" + secret(12), "summary": A{}})
			s.part = M{"type": "summary_text", "text": ""}
			s.current["summary"] = A{s.part}
			o.itemEvent("reasoning_summary_part.added", M{"summary_index": 0, "part": s.part})
		}
		s.text.WriteString(value)
		s.part["text"] = s.text.String()
		o.itemEvent("reasoning_summary_text.delta", M{"summary_index": 0, "delta": value})
		return
	}
	if s.current["type"] != "message" {
		o.beginResponseItem(M{"type": "message", "id": "msg_" + secret(12), "role": "assistant", "content": A{}})
		s.part = M{"type": "output_text", "text": "", "annotations": A{}, "logprobs": A{}}
		s.current["content"] = A{s.part}
		o.itemEvent("content_part.added", M{"content_index": 0, "part": s.part})
	}
	if cite {
		s.bindText(value)
	}
	s.text.WriteString(value)
	s.part["text"] = s.text.String()
	o.visible = o.visible || strings.TrimSpace(value) != ""
	o.itemEvent("output_text.delta", M{"content_index": 0, "delta": value, "logprobs": A{}})
}

func (o *output) responseFunction(id, name, args, sig string) {
	item := M{"type": "function_call", "id": "fc_" + secret(12), "call_id": id, "name": name, "arguments": ""}
	if sig != "" {
		item["extra_content"] = M{"google": M{"thought_signature": sig}}
	}
	o.beginResponseItem(item)
	o.itemEvent("function_call_arguments.delta", M{"delta": args})
	item["arguments"] = args
	o.itemEvent("function_call_arguments.done", M{"arguments": args, "name": name})
	o.closeResponseItem("completed")
}

func (o *output) responsePart(p M, sig string) {
	if text, ok := p["text"].(string); ok {
		o.responseText(text, truth(p["thought"]), true)
		return
	}
	if truth(p["thought"]) && p["toolCall"] == nil {
		return
	}
	switch {
	case p["toolCall"] != nil:
		tool := obj(p["toolCall"])
		switch strings.ToUpper(str(field(tool, "toolType", "toolName"))) {
		case "GOOGLE_SEARCH", "GOOGLE_SEARCH_WEB", "SEARCH":
			args := obj(tool["args"])
			queries := arr(args["queries"])
			action := M{"type": "search", "query": or(str(args["query"]), str(at(queries, 0)))}
			if len(queries) > 0 {
				action["queries"] = queries
			}
			item := M{"type": "web_search_call", "id": or(str(tool["id"]), "ws_"+secret(12)), "action": action}
			if sig != "" {
				item["extra_content"] = M{"google": M{"thought_signature": sig}}
			}
			o.beginResponseItem(item)
			for _, state := range []string{"in_progress", "searching", "completed"} {
				o.itemEvent("web_search_call."+state, M{})
			}
			o.closeResponseItem("completed")
		}
	case p["inlineData"] != nil:
		media := obj(p["inlineData"])
		mime := strings.ToLower(strings.TrimSpace(str(media["mimeType"])))
		if strings.HasPrefix(mime, "audio/") {
			o.skippedAudio = true
			return
		}
		if !strings.HasPrefix(mime, "image/") {
			return
		}
		format, _, _ := strings.Cut(strings.TrimPrefix(mime, "image/"), ";")
		if format == "jpg" {
			format = "jpeg"
		}
		item := M{"type": "image_generation_call", "id": "ig_" + secret(12), "result": nil, "output_format": format}
		if sig != "" {
			item["extra_content"] = M{"google": M{"thought_signature": sig}}
		}
		o.beginResponseItem(item)
		o.itemEvent("image_generation_call.in_progress", M{})
		o.itemEvent("image_generation_call.generating", M{})
		item["result"] = media["data"]
		o.visible = true
		o.itemEvent("image_generation_call.completed", M{})
		o.closeResponseItem("completed")
	case p["fileData"] != nil:
		o.responseText(str(obj(p["fileData"])["fileUri"]), false, false)
	case p["executableCode"] != nil:
		o.responseText("\n```python\n"+str(obj(p["executableCode"])["code"])+"\n```\n", false, false)
	case p["codeExecutionResult"] != nil:
		o.responseText("\n```\n"+str(obj(p["codeExecutionResult"])["output"])+"\n```\n", false, false)
	}
}
