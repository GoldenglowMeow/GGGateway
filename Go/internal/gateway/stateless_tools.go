package gateway

import "strings"

// Keep user functions and built-ins in separate namespaces, even if a
// function is literally named "google_search".
func statelessToolKey(v any, selector bool) (string, error) {
	t := obj(v)
	kind := str(t["type"])
	if selector {
		kind = strings.ToLower(strings.TrimSpace(kind))
	}
	switch kind {
	case "web_search", "web_search_preview", "google_search":
		return "googleSearch", nil
	case "code_execution":
		return "codeExecution", nil
	case "google_maps":
		return "googleMaps", nil
	case "url_context":
		return "urlContext", nil
	case "image_generation":
		return "image_generation", nil
	case "function", "":
		if kind == "" && !selector {
			break
		}
		name := strings.TrimSpace(or(str(v), or(str(obj(t["function"])["name"]), str(t["name"]))))
		if name == "" {
			return "", fail(400, "缺少工具名称")
		}
		return "fn:" + name, nil
	}
	return "", fail(400, "不支持的工具类型 "+kind)
}

func parseToolChoice(choice any) (string, map[string]bool, error) {
	if choice == nil {
		return "", nil, nil
	}
	spec := obj(choice)
	kind := strings.ToLower(strings.TrimSpace(str(spec["type"])))
	mode := str(choice)
	var list A
	switch {
	case kind == "auto" || kind == "none" || kind == "required":
		mode = kind
	case kind == "" && spec["function"] != nil, kind != "" && kind != "allowed_tools":
		mode, list = "any", A{spec}
	case spec != nil:
		if nested, ok := spec["allowed_tools"]; ok {
			spec = obj(nested)
			kind = "allowed_tools"
		}
		mode = str(spec["mode"])
		if kind == "allowed_tools" || spec["tools"] != nil {
			list = arr(spec["tools"])
			if list == nil {
				return "", nil, fail(400, "allowed_tools.tools 必须是数组")
			}
			mode = or(mode, "auto")
		}
	}
	mode = strings.ToUpper(strings.TrimSpace(mode))
	switch mode {
	case "REQUIRED":
		mode = "ANY"
	case "AUTO", "ANY", "NONE", "VALIDATED":
	default:
		return "", nil, fail(400, "不支持的 tool_choice")
	}
	var allowed map[string]bool
	if list != nil {
		allowed = make(map[string]bool, len(list))
		for _, v := range list {
			key, err := statelessToolKey(v, true)
			if err != nil {
				return "", nil, err
			}
			allowed[key] = true
		}
	}
	return mode, allowed, nil
}

func statelessTools(protocol clientProtocol, raw, body, cfg M, choice any, search bool) error {
	mode, allowed, err := parseToolChoice(choice)
	if err != nil {
		return err
	}
	// Replay declarations in order. Removing a tool must not remove earlier
	// calls or results from the conversation.
	type entry struct {
		position int
		tool     M
	}
	active := map[string]entry{}
	var keys []string
	update := func(items any, remove bool) error {
		if items != nil && arr(items) == nil {
			return fail(400, "tools 必须是数组")
		}
		for _, v := range arr(items) {
			key, err := statelessToolKey(v, remove)
			if err != nil {
				return err
			}
			if remove {
				delete(active, key)
				continue
			}
			current, ok := active[key]
			if !ok {
				current.position = len(keys)
				keys = append(keys, key)
			}
			current.tool = obj(v)
			active[key] = current
		}
		return nil
	}
	if search || obj(raw["web_search_options"]) != nil {
		if err := update(A{M{"type": "google_search"}}, false); err != nil {
			return err
		}
	}
	if err := update(raw["tools"], false); err != nil {
		return err
	}
	if protocol == protocolInteractions {
		for _, v := range statelessList(raw["input"]) {
			item := obj(v)
			if item["type"] != "system_input" {
				continue
			}
			if err := update(item["removed_tools"], true); err != nil {
				return err
			}
			if err := update(item["added_tools"], false); err != nil {
				return err
			}
		}
	}
	var tools, functions, names A
	for i, key := range keys {
		current, ok := active[key]
		if !ok || i != current.position || mode == "NONE" || allowed != nil && !allowed[key] {
			continue
		}
		switch {
		case strings.HasPrefix(key, "fn:"):
			t := current.tool
			if nested := obj(t["function"]); nested != nil {
				t = nested
			}
			name := key[3:]
			functions = append(functions, clean(M{"name": name, "description": t["description"], "parameters": toolParameters(t)}))
			if allowed != nil {
				names = append(names, name)
			}
		case key == "image_generation":
			cfg["responseModalities"] = A{"TEXT", "IMAGE"}
		default:
			tools = append(tools, M{key: M{}})
		}
	}
	if len(functions) > 0 {
		tools = append(tools, M{"functionDeclarations": functions})
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if mode != "" {
		body["toolConfig"] = M{"functionCallingConfig": clean(M{"mode": mode, "allowedFunctionNames": nonempty(names)})}
	}
	return nil
}
