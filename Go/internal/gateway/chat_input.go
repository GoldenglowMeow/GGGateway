package gateway

import (
	"maps"
	"slices"
	"strings"
)

// Split once without decoding or copying large Base64 attachments. A colon in
// the payload means an external URL or malformed data URL was supplied.
func splitInlinePayload(raw string) (mime string, data string, ok bool) {
	data = raw
	if strings.HasPrefix(raw, "data:") {
		header, body, found := strings.Cut(raw[5:], ",")
		kind, valid := strings.CutSuffix(header, ";base64")
		if !found || !valid {
			return "", "", false
		}
		mime, data = or(kind, "application/octet-stream"), body
	}
	return mime, data, strings.TrimSpace(data) != "" && !strings.Contains(data, ":")
}

func openAIParts(value any) (A, error) {
	if text := str(obj(value)["text"]); text != "" {
		return A{M{"text": text}}, nil
	}
	if s := str(value); s != "" {
		return A{M{"text": s}}, nil
	}
	var results A
	for _, raw := range arr(value) {
		b := obj(raw)
		switch str(b["type"]) {
		case "text", "input_text":
			if text := str(b["text"]); text != "" {
				results = append(results, M{"text": text})
			}
		case "image_url", "input_image":
			image := obj(b["image_url"])
			url := or(str(image["url"]), str(b["image_url"]))
			mime, data, ok := splitInlinePayload(url)
			if !ok || mime == "" {
				return nil, fail(400, "请使用 Base64 data URL 传入图片")
			}
			part := M{"inlineData": M{"mimeType": mime, "data": data}}
			detail := strings.ToLower(strings.TrimSpace(or(str(image["detail"]), str(b["detail"]))))
			if detail == "high" || detail == "low" {
				part["mediaResolution"] = detail
			}
			results = append(results, part)
		case "file", "input_file":
			file := obj(b["file"])
			if file == nil {
				file = b
			}
			part, err := statelessMedia(file, "input_file")
			if err != nil {
				return nil, err
			}
			results = append(results, part)
		case "input_audio":
			audio := obj(b["input_audio"])
			raw := strings.TrimSpace(str(audio["data"]))
			if raw == "" {
				continue
			}
			mime, data, ok := splitInlinePayload(raw)
			if !ok {
				return nil, fail(400, "请使用 Base64 数据或 data URL 传入音频")
			}
			if mime == "" {
				mime = strings.TrimSpace(str(field(audio, "mime_type", "mimeType")))
			}
			if mime == "" {
				mime = "audio/" + or(strings.ToLower(strings.TrimSpace(str(audio["format"]))), "wav")
			}
			results = append(results, M{"inlineData": M{"mimeType": mime, "data": data}})
		}
	}
	return results, nil
}
func convertOpenAI(req M, recovery *argumentRecovery) (M, error) {
	var contents, decls, builtins A
	var systemParts A
	var systemText []string
	flushSystemText := func() {
		if len(systemText) > 0 {
			systemParts = append(systemParts, M{"text": strings.Join(systemText, "\n\n")})
			systemText = nil
		}
	}
	names := map[string]string{}
	messages := arr(req["messages"])
	messageRole := func(raw any) string { return strings.ToLower(strings.TrimSpace(str(obj(raw)["role"]))) }
	collectSystem := slices.ContainsFunc(messages, func(raw any) bool {
		role := messageRole(raw)
		return role != "system" && role != "developer"
	})
	for _, raw := range messages {
		m := obj(raw)
		role := messageRole(raw)
		parts, err := openAIParts(m["content"])
		if err != nil {
			return nil, err
		}
		if collectSystem && (role == "system" || role == "developer") {
			for _, p := range parts {
				if text := str(obj(p)["text"]); strings.TrimSpace(text) != "" {
					systemText = append(systemText, text)
				} else if obj(p)["inlineData"] != nil {
					flushSystemText()
					systemParts = append(systemParts, p)
				}
			}
			continue
		}
		collectSystem = false
		if role == "tool" {
			id := str(m["tool_call_id"])
			name := or(strings.TrimSpace(str(m["name"])), or(names[id], "tool"))
			var result any = m["content"]
			if result == nil {
				result = ""
			}
			var media A
			if arr(result) != nil {
				var texts []string
				for _, p := range parts {
					if obj(p)["inlineData"] != nil {
						media = append(media, p)
					} else {
						texts = append(texts, str(obj(p)["text"]))
					}
				}
				result = strings.Join(texts, "\n")
			}
			if s, ok := result.(string); ok {
				var v any
				if decodeProtocolJSON([]byte(s), &v) == nil {
					result = v
				}
			}
			if obj(result) == nil {
				result = M{"result": result}
			}
			parts = append(A{M{"functionResponse": M{"id": id, "name": name, "response": result}}}, media...)
			if len(contents) > 0 {
				last := obj(contents[len(contents)-1])
				if obj(at(last["parts"], 0))["functionResponse"] != nil {
					last["parts"] = append(arr(last["parts"]), parts...)
					continue
				}
			}
		}
		for _, c := range arr(m["tool_calls"]) {
			t := obj(c)
			id := str(t["id"])
			fn := obj(t["function"])
			name := strings.TrimSpace(str(fn["name"]))
			if name == "" {
				continue
			}
			if id != "" {
				names[id] = name
			}
			args := recovery.parse(fn["arguments"])
			part := M{"functionCall": M{"id": id, "name": name, "args": args}}
			part["thoughtSignature"] = some(studioThoughtSignature(openAIThoughtSignature(t)))
			parts = append(parts, part)
		}
		if len(parts) == 0 {
			continue
		}
		if role == "assistant" || role == "model" {
			role = "model"
		} else {
			role = "user"
		}
		contents = append(contents, M{"role": role, "parts": parts})
	}
	// Chat's tool_choice applies to explicitly requested tools. The model
	// suffix is applied separately by requestedModel.prepare.
	mode, allowed, err := parseToolChoice(req["tool_choice"])
	if err != nil {
		return nil, err
	}
	permits := func(key string) bool { return mode != "NONE" && (allowed == nil || allowed[key]) }
	var allowedNames A
	search := obj(req["web_search_options"]) != nil
	for _, v := range arr(req["tools"]) {
		t := obj(v)
		switch strings.ToLower(strings.TrimSpace(str(t["type"]))) {
		case "function":
			fn := obj(t["function"])
			name := strings.TrimSpace(str(fn["name"]))
			if name != "" && permits("fn:"+name) {
				if fn["name"] != name {
					fn = maps.Clone(fn)
					fn["name"] = name
				}
				decls = append(decls, fn)
				if allowed != nil {
					allowedNames = append(allowedNames, name)
				}
			}
		case "web_search", "google_search", "web_search_preview":
			search = true
		}
		if field(t, "googleSearch", "google_search") != nil {
			search = true
		}
	}
	if search && permits("googleSearch") {
		builtins = append(builtins, M{"googleSearch": M{}})
	}
	if len(decls) > 0 {
		builtins = append(builtins, M{"functionDeclarations": decls})
	}
	extra := obj(req["extra_body"])
	google := obj(extra["google"])
	th := M{}
	for _, m := range []M{req, extra, obj(field(google, "thinking_config", "thinkingConfig"))} {
		for _, pair := range [][2]string{{"thinking_budget", "thinkingBudget"}, {"thinking_level", "thinkingLevel"}, {"include_thoughts", "includeThoughts"}} {
			if th[pair[1]] == nil {
				th[pair[1]] = field(m, pair[0], pair[1])
			}
		}
		if th["reasoning_effort"] == nil {
			th["reasoning_effort"] = some(or(str(m["reasoning_effort"]), str(obj(m["reasoning"])["effort"])))
		}
	}
	if explicit := obj(req["thinking"]); explicit != nil {
		th["thinking"] = explicit
	} else if explicit := obj(extra["thinking"]); explicit != nil {
		th["thinking"] = explicit
	}
	cfg := M{"temperature": req["temperature"], "maxOutputTokens": field(req, "max_completion_tokens", "max_tokens"), "topK": req["top_k"], "topP": req["top_p"], "thinkingConfig": th, "stopSequences": req["stop"]}
	if s := str(req["stop"]); s != "" {
		cfg["stopSequences"] = A{s}
	}
	format := obj(req["response_format"])
	if format["type"] == "json_schema" || format["type"] == "json_object" {
		cfg["responseMimeType"] = "application/json"
		cfg["responseSchema"] = obj(format["json_schema"])["schema"]
	}
	body := M{"contents": contents, "generationConfig": cfg, "tools": builtins}
	flushSystemText()
	if len(systemParts) > 0 {
		body["systemInstruction"] = M{"parts": systemParts}
	}
	if mode == "NONE" {
		body["toolConfig"] = M{"functionCallingConfig": M{"mode": "NONE"}}
	} else if len(allowedNames) > 0 {
		body["toolConfig"] = M{"functionCallingConfig": M{"allowedFunctionNames": allowedNames}}
	}
	return body, nil
}
