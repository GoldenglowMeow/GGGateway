package gateway

import "strings"

func statelessConfig(protocol clientProtocol, raw, body M, search bool) error {
	source := raw
	if protocol == protocolInteractions {
		config := field(raw, "generation_config", "generationConfig")
		source = obj(config)
		if source == nil && config != nil {
			return fail(400, "generation_config 必须是对象")
		}
	}
	get := func(names ...string) any {
		if v := field(source, names...); v != nil {
			return v
		}
		return field(raw, names...)
	}
	cfg := clean(M{
		"temperature": get("temperature"), "topK": get("top_k", "topK"), "topP": get("top_p", "topP"),
		"maxOutputTokens":    get("max_output_tokens", "maxOutputTokens"),
		"stopSequences":      get("stop_sequences", "stopSequences", "stop"),
		"mediaResolution":    get("media_resolution", "mediaResolution"),
		"responseSchema":     get("response_schema", "responseSchema"),
		"responseMimeType":   get("response_mime_type", "responseMimeType"),
		"responseModalities": get("response_modalities", "responseModalities"),
	})
	if stop, ok := cfg["stopSequences"].(string); ok {
		cfg["stopSequences"] = A{stop}
	}
	if th := statelessThinking(get); len(th) != 0 {
		cfg["thinkingConfig"] = th
	}
	if protocol == protocolResponses {
		format := obj(obj(raw["text"])["format"])
		switch str(format["type"]) {
		case "json_schema", "json_object":
			cfg["responseMimeType"] = "application/json"
			if schema := obj(format["schema"]); schema != nil {
				cfg["responseSchema"] = schema
			} else if format["type"] == "json_schema" {
				return fail(400, "text.format.json_schema 缺少 schema")
			}
		}
	} else {
		interactionFormats(get("response_format", "responseFormat"), cfg)
	}
	if cfg["responseSchema"] != nil && cfg["responseMimeType"] == nil {
		cfg["responseMimeType"] = "application/json"
	}
	if err := statelessTools(protocol, raw, body, cfg, get("tool_choice", "toolChoice"), search); err != nil {
		return err
	}
	if len(cfg) != 0 {
		body["generationConfig"] = cfg
	}
	return nil
}

func statelessThinking(get func(...string) any) M {
	reasoning := obj(get("reasoning"))
	th := M{}
	nested := obj(get("thinking_config", "thinkingConfig"))
	google := obj(obj(get("extra_body"))["google"])
	extra := obj(field(google, "thinking_config", "thinkingConfig"))
	for _, k := range [][2]string{{"thinking_level", "thinkingLevel"}, {"thinking_budget", "thinkingBudget"}, {"include_thoughts", "includeThoughts"}} {
		value := get(k[0], k[1])
		if value == nil {
			value = field(nested, k[0], k[1])
		}
		if value == nil {
			value = field(extra, k[0], k[1])
		}
		th[k[1]] = value
	}
	if th["thinkingLevel"] == nil {
		th["thinkingLevel"] = some(or(str(reasoning["effort"]), str(get("reasoning_effort"))))
	}
	summary := strings.TrimSpace(or(str(get("thinking_summaries", "thinkingSummaries")), str(reasoning["summary"])))
	if summary != "" {
		th["includeThoughts"] = !strings.EqualFold(summary, "none")
	}
	return clean(th)
}

func interactionFormats(formats any, cfg M) {
	mime := str(cfg["responseMimeType"])
	jsonOutput := cfg["responseSchema"] != nil
	var requested A
	for _, v := range statelessList(formats) {
		format := obj(v)
		kind := strings.ToLower(or(str(format["type"]), str(v)))
		schema := obj(format["schema"])
		if schema == nil {
			schema = obj(obj(format["json_schema"])["schema"])
		}
		if kind == "" && schema != nil {
			kind = "text"
		}
		switch kind {
		case "text", "json", "json_schema", "json_object":
			mime = or(str(field(format, "mime_type", "mimeType")), mime)
			jsonOutput = jsonOutput || kind != "text" || schema != nil
			if schema != nil {
				cfg["responseSchema"] = schema
			}
			requested = append(requested, "TEXT")
		case "image", "audio", "video":
			requested = append(requested, strings.ToUpper(kind))
		default:
			// Earlier Interactions clients supplied the JSON Schema directly.
			if format != nil {
				cfg["responseSchema"] = format
				jsonOutput = true
			}
		}
	}
	if len(requested) != 0 {
		cfg["responseModalities"] = requested
	}
	if jsonOutput && strings.TrimSpace(mime) == "" {
		cfg["responseMimeType"] = "application/json"
	} else if mime != "" {
		cfg["responseMimeType"] = mime
	}
}
