package gateway

import (
	"fmt"
	"strings"
)

// Check stateful options before model lookup. Only inspect the protocol
// envelope and input items. Keys inside arguments and results are user data.
func validateStatelessRequest(protocol clientProtocol, raw M) error {
	if !protocol.stateless() {
		return nil
	}
	for _, k := range []string{"store", "background"} {
		if v := raw[k]; v != nil && v != false {
			return fail(400, "仅支持无状态请求，请省略 "+k+" 或设为 false")
		}
	}
	for _, k := range []string{
		"previous_response_id", "previous_interaction_id", "previousResponseId", "previousInteractionId",
		"conversation", "continuation_token", "continuationToken", "agent", "agent_config", "agentConfig", "environment", "prompt",
	} {
		if raw[k] != nil {
			return fail(400, "无状态请求不支持 "+k+"，请在 input 中传入完整历史")
		}
	}
	if _, ok := raw["stream"].(bool); !ok && raw["stream"] != nil {
		return fail(400, "stream 必须为布尔值")
	}
	for _, v := range statelessList(raw["input"]) {
		item := obj(v)
		if item["type"] == "item_reference" || item["id"] != nil && len(item) == 1 {
			return fail(400, "无状态请求不支持 item_reference，请在 input 中传入完整条目")
		}
	}
	return nil
}

func statelessList(value any) A {
	if a, ok := value.(A); ok || value == nil {
		return a
	}
	return A{value}
}

func emptyTextBlocks(blocks A) bool {
	for _, block := range blocks {
		if block != "" && obj(block)["text"] != "" {
			return false
		}
	}
	return true
}

// Both protocols replay a sequence of typed model events. Keep calls,
// signatures and media together in their native Gemini turn, without building
// a second chat history or serializing large inline files.
type statelessHistory struct {
	contents A
	system   []string
	names    map[string]string
	pending  string
	recovery *argumentRecovery
}

// Validate stateful options before model lookup.
func statelessInputWithSearch(protocol clientProtocol, raw M, recovery *argumentRecovery, search bool) (M, error) {
	h := statelessHistory{names: make(map[string]string), recovery: recovery}
	instructions := raw["instructions"]
	if protocol == protocolInteractions {
		instructions = field(raw, "system_instruction", "systemInstruction")
	}
	for _, v := range statelessList(instructions) {
		if err := h.instruction(v); err != nil {
			return nil, err
		}
	}
	for i, value := range statelessList(raw["input"]) {
		if err := h.item(value); err != nil {
			return nil, fail(400, fmt.Sprintf("input[%d] %s", i, err))
		}
	}
	h.flushSignature()
	if len(h.contents) == 0 {
		return nil, fail(400, "input 中没有有效的对话内容")
	}
	body := M{"contents": h.contents}
	if len(h.system) != 0 {
		body["systemInstruction"] = M{"parts": A{M{"text": strings.Join(h.system, "\n\n")}}}
	}
	if err := statelessConfig(protocol, raw, body, search); err != nil {
		return nil, err
	}
	return body, nil
}

func (h *statelessHistory) instruction(v any) error {
	text, ok := v.(string)
	if !ok {
		text, ok = obj(v)["text"].(string)
	}
	if !ok {
		return fail(400, "系统指令需要文本内容")
	}
	if strings.TrimSpace(text) != "" {
		h.system = append(h.system, text)
	}
	return nil
}

func (h *statelessHistory) item(value any) error {
	item := obj(value)
	kind, role := str(item["type"]), str(item["role"])
	switch {
	case kind == "model_output":
		role = "model"
	case kind == "user_input":
		role = "user"
	case kind == "system_input":
		if len(statelessList(item["content"])) == 0 && (item["added_tools"] != nil || item["removed_tools"] != nil) {
			return nil
		}
		role = "system"
	case kind == "message" || kind == "" && item["content"] != nil:
		switch role {
		case "assistant", "model":
			role = "model"
		case "system", "developer", "user":
		case "tool":
			return h.result(item, item["content"])
		default:
			return fail(400, "消息缺少有效的 role")
		}
	default:
		return h.step(value, "user")
	}
	content := statelessList(item["content"])
	if len(content) == 0 || item["id"] != nil && emptyTextBlocks(content) {
		return fail(400, "消息缺少 content")
	}
	for _, v := range content {
		if role == "system" || role == "developer" {
			if err := h.instruction(v); err != nil {
				return err
			}
		} else if err := h.step(v, role); err != nil {
			return err
		}
	}
	return nil
}

func (h *statelessHistory) step(value any, role string) error {
	item := obj(value)
	kind := str(item["type"])
	switch kind {
	case "reasoning", "thought":
		h.flushSignature()
		var summary A
		for _, key := range []string{"summary", "content", "text"} {
			if blocks := statelessList(item[key]); !emptyTextBlocks(blocks) {
				summary = blocks
				break
			}
		}
		if len(summary) == 0 && item["encrypted_content"] != nil {
			return fail(400, "无状态请求无法使用 encrypted_content，请提供可读取的推理摘要")
		}
		if len(summary) == 0 && item["id"] != nil && arr(item["summary"]) == nil && statelessSignature(item) == "" {
			return fail(400, "请传入完整的 thought 或 reasoning 条目")
		}
		for _, v := range summary {
			part, err := statelessPart(v)
			if err != nil {
				return err
			}
			if part != nil {
				part["thought"] = true
				h.append("model", part)
			}
		}
		h.pending = statelessSignature(item)
		return nil
	case "function_call":
		id := str(field(item, "call_id", "id"))
		name := strings.TrimSpace(str(item["name"]))
		if strings.TrimSpace(id) == "" || name == "" {
			return fail(400, "function_call 缺少调用 ID 或 name")
		}
		if h.names[id] != "" {
			return fail(400, "function_call 调用 ID 重复")
		}
		h.names[id] = name
		args := h.recovery.parse(field(item, "arguments", "args"))
		h.add("model", M{"functionCall": M{"id": id, "name": name, "args": args}}, item)
		return nil
	case "function_call_output", "function_result":
		return h.result(item, field(item, "output", "result"))
	case "google_search_call", "google_maps_call", "url_context_call", "web_search_call":
		args := obj(field(item, "arguments", "action"))
		if args == nil {
			return fail(400, "请传入完整的 "+kind+" 调用参数")
		}
		name := strings.TrimSuffix(kind, "_call")
		if name == "web_search" {
			name = "google_search"
		}
		h.add("model", M{"toolCall": M{"toolName": name, "id": item["id"], "args": args}}, item)
		return nil
	case "google_search_result", "google_maps_result", "url_context_result":
		if item["result"] == nil {
			return fail(400, "请传入完整的 "+kind+" 结果")
		}
		result := M{"result": item["result"]}
		for _, k := range []string{"is_error", "search_suggestions"} {
			if v := item[k]; v != nil {
				result[k] = v
			}
		}
		h.add("model", M{"toolResponse": M{"toolName": strings.TrimSuffix(kind, "_result"), "id": item["call_id"], "response": result}}, item)
		return nil
	case "code_execution_call":
		args := obj(item["arguments"])
		if args == nil {
			return fail(400, "请传入完整的 code_execution_call 调用参数")
		}
		h.add("model", M{"executableCode": M{"language": or(str(args["language"]), "python"), "code": args["code"]}}, item)
		return nil
	case "code_execution_result":
		if item["result"] == nil {
			return fail(400, "请传入完整的 code_execution_result 结果")
		}
		text, media, err := statelessResultParts(item["result"])
		if err != nil {
			return err
		}
		outcome := "OUTCOME_OK"
		if truth(item["is_error"]) {
			outcome = "OUTCOME_FAILED"
		}
		h.add("model", M{"codeExecutionResult": M{"outcome": outcome, "output": text}}, item)
		for _, part := range media {
			h.append("model", obj(part))
		}
		return nil
	case "output_text", "image_generation_call", "refusal":
		role = "model"
	}
	part, err := statelessPart(value)
	if err != nil {
		return err
	}
	if part != nil {
		h.add(role, part, item)
	}
	return nil
}

func statelessSignature(item M) string {
	raw := str(field(item, "signature", "thought_signature", "thoughtSignature"))
	return studioThoughtSignature(strings.TrimSpace(or(raw, openAIThoughtSignature(item))))
}

// Interactions thought steps and Responses reasoning items carry the signature
// separately from the next model part. Never move a signature across a user turn.
func (h *statelessHistory) add(role string, part, item M) {
	if role == "model" {
		sig := statelessSignature(item)
		if sig == "" || sig == h.pending {
			sig = or(sig, h.pending)
			h.pending = ""
		}
		if sig != "" {
			part["thoughtSignature"] = sig
		}
	}
	h.flushSignature()
	h.append(role, part)
}

func (h *statelessHistory) flushSignature() {
	if h.pending != "" {
		// A signature at a turn boundary can close the preceding answer.
		// An immediately following function call consumes it in add() instead.
		if n := len(h.contents); n > 0 {
			last := obj(h.contents[n-1])
			parts := arr(last["parts"])
			if last["role"] == "model" && len(parts) != 0 {
				part := obj(parts[len(parts)-1])
				if part["text"] != nil && !truth(part["thought"]) && part["thoughtSignature"] == nil {
					part["thoughtSignature"], h.pending = h.pending, ""
					return
				}
			}
		}
		h.append("model", M{"thoughtSignature": h.pending})
		h.pending = ""
	}
}

func (h *statelessHistory) append(role string, part M) {
	// Parallel calls share one model turn and their results one user turn.
	// Keep any following user prompt separate from tool responses, so the
	// native encoder can still identify the most recent user question.
	if n := len(h.contents); n > 0 {
		last := obj(h.contents[n-1])
		first := obj(at(last["parts"], 0))
		if last["role"] == role && (first["functionResponse"] != nil) == (part["functionResponse"] != nil) {
			last["parts"] = append(arr(last["parts"]), part)
			return
		}
	}
	h.contents = append(h.contents, M{"role": role, "parts": A{part}})
}

func (h *statelessHistory) result(item M, result any) error {
	id := str(field(item, "call_id", "tool_call_id"))
	name := h.names[id]
	if given := strings.TrimSpace(str(item["name"])); name == "" || given != "" && given != name {
		return fail(400, "工具结果的 call_id 或 name 与历史不匹配，请传入对应的完整 function_call")
	}
	if result == nil {
		return fail(400, "工具结果缺少 output 或 result")
	}
	delete(h.names, id)
	var media A
	if arr(result) != nil {
		var err error
		result, media, err = statelessResultParts(result)
		if err != nil {
			return err
		}
	}
	if text, ok := result.(string); ok {
		var parsed any
		if decodeProtocolJSON([]byte(text), &parsed) == nil {
			result = parsed
		}
	}
	if truth(item["is_error"]) {
		result = M{"error": result}
	} else if obj(result) == nil {
		result = M{"result": result}
	}
	response := clean(M{"id": id, "name": name, "response": result, "parts": nonempty(media)})
	h.add("user", M{"functionResponse": response}, item)
	return nil
}

func statelessResultParts(value any) (string, A, error) {
	var texts []string
	var media A
	for _, v := range statelessList(value) {
		part, err := statelessPart(v)
		if err != nil {
			return "", nil, err
		}
		if part["fileData"] != nil {
			return "", nil, fail(400, unsupportedFileURIMessage)
		}
		if part["inlineData"] != nil {
			media = append(media, part)
		} else if part != nil {
			texts = append(texts, str(part["text"]))
		}
	}
	return strings.Join(texts, "\n"), media, nil
}
