package gateway

import "strings"

// Canonicalize protocol field aliases while preserving the original keys
// inside tool arguments, results and client-supplied JSON schemas.
type geminiKeyScope int

const (
	scopeRoot geminiKeyScope = iota
	scopeContent
	scopePart
	scopeMedia
	scopeGeneration
	scopeThinking
	scopeTool
	scopeDeclaration
	scopeToolConfig
	scopeFunctionCalling
	scopeFunctionResponse
	scopeSafety
)

func canonicalGeminiKey(scope geminiKeyScope, key string) (string, geminiKeyScope, bool) {
	switch scope {
	case scopeRoot:
		switch key {
		case "system_instruction", "systemInstruction":
			return "systemInstruction", scopeContent, false
		case "contents":
			return "contents", scopeContent, false
		case "safety_settings", "safetySettings":
			return "safetySettings", scopeSafety, false
		case "generation_config", "generationConfig":
			return "generationConfig", scopeGeneration, false
		case "tools":
			return "tools", scopeTool, false
		case "tool_config", "toolConfig":
			return "toolConfig", scopeToolConfig, false
		}
	case scopeContent:
		switch key {
		case "parts":
			return "parts", scopePart, false
		}
	case scopePart:
		switch key {
		case "inline_data", "inlineData":
			return "inlineData", scopeMedia, false
		case "file_data", "fileData":
			return "fileData", scopeMedia, false
		case "function_call", "functionCall":
			return "functionCall", scopePart, true // functionCall.args is opaque inside normalizeFunctionCall
		case "function_response", "functionResponse":
			return "functionResponse", scopeFunctionResponse, false
		case "executable_code", "executableCode":
			return "executableCode", scopeMedia, false
		case "code_execution_result", "codeExecutionResult":
			return "codeExecutionResult", scopeMedia, false
		case "thought_signature", "thoughtSignature":
			return "thoughtSignature", scopePart, true
		}
	case scopeMedia:
		switch key {
		case "mime_type", "mimeType":
			return "mimeType", scopeMedia, true
		case "file_uri", "fileUri":
			return "fileUri", scopeMedia, true
		}
	case scopeFunctionResponse:
		switch key {
		case "response":
			return "response", scopeFunctionResponse, true // opaque user tool output
		case "parts":
			return "parts", scopePart, false
		}
	case scopeGeneration:
		switch key {
		case "stop_sequences", "stopSequences":
			return "stopSequences", scopeGeneration, true
		case "max_output_tokens", "maxOutputTokens":
			return "maxOutputTokens", scopeGeneration, true
		case "top_p", "topP":
			return "topP", scopeGeneration, true
		case "top_k", "topK":
			return "topK", scopeGeneration, true
		case "candidate_count", "candidateCount":
			return "candidateCount", scopeGeneration, true
		case "response_mime_type", "responseMimeType":
			return "responseMimeType", scopeGeneration, true
		case "response_schema", "responseSchema":
			return "responseSchema", scopeGeneration, true // opaque user JSON schema
		case "response_json_schema", "responseJsonSchema":
			return "responseJsonSchema", scopeGeneration, true // opaque user JSON schema
		case "response_modalities", "responseModalities":
			return "responseModalities", scopeGeneration, true
		case "media_resolution", "mediaResolution":
			return "mediaResolution", scopeGeneration, true
		case "thinking_config", "thinkingConfig":
			return "thinkingConfig", scopeThinking, false
		}
	case scopeThinking:
		switch key {
		case "include_thoughts", "includeThoughts":
			return "includeThoughts", scopeThinking, true
		case "thinking_level", "thinkingLevel":
			return "thinkingLevel", scopeThinking, true
		case "thinking_budget", "thinkingBudget":
			return "thinkingBudget", scopeThinking, true
		}
	case scopeTool:
		switch key {
		case "function_declarations", "functionDeclarations":
			return "functionDeclarations", scopeDeclaration, false
		case "google_search", "googleSearch":
			return "googleSearch", scopeTool, true
		case "code_execution", "codeExecution":
			return "codeExecution", scopeTool, true
		case "google_maps", "googleMaps":
			return "googleMaps", scopeTool, true
		case "url_context", "urlContext":
			return "urlContext", scopeTool, true
		}
	case scopeDeclaration:
		switch key {
		case "parameters":
			return "parameters", scopeDeclaration, true // opaque JSON schema
		case "parameters_json_schema", "parametersJsonSchema":
			return "parametersJsonSchema", scopeDeclaration, true // opaque JSON schema
		}
	case scopeToolConfig:
		switch key {
		case "function_calling_config", "functionCallingConfig":
			return "functionCallingConfig", scopeFunctionCalling, false
		}
	case scopeFunctionCalling:
		switch key {
		case "allowed_function_names", "allowedFunctionNames":
			return "allowedFunctionNames", scopeFunctionCalling, true
		}
	}
	return key, scope, true
}

func normalizeGeminiValue(v any, scope geminiKeyScope, depth int) any {
	if depth > 32 || v == nil {
		return v
	}
	switch val := v.(type) {
	case M:
		out := make(M, len(val))
		// Prefer a non-null canonical spelling without sorting every message
		// twice. A null camelCase value still falls back to a supplied alias.
		for k, rawChild := range val {
			canonKey, childScope, opaque := canonicalGeminiKey(scope, k)
			if canonKey != k && val[canonKey] != nil || rawChild == nil && out[canonKey] != nil {
				continue
			}
			if opaque {
				out[canonKey] = rawChild
			} else {
				out[canonKey] = normalizeGeminiValue(rawChild, childScope, depth+1)
			}
		}
		return out
	case A:
		out := make(A, len(val))
		for i, item := range val {
			out[i] = normalizeGeminiValue(item, scope, depth+1)
		}
		return out
	default:
		return v
	}
}

func normalizeGeminiEnvelope(req M) M {
	norm, _ := normalizeGeminiValue(req, scopeRoot, 0).(M)
	if norm == nil {
		return M{}
	}
	if contents := arr(norm["contents"]); contents != nil {
		cleanedContents := make(A, 0, len(contents))
		for _, item := range contents {
			cm := obj(item)
			if cm == nil {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(str(cm["role"])))
			if role == "model" || role == "assistant" {
				cm["role"] = "model"
			} else {
				cm["role"] = "user"
			}
			cleanedContents = append(cleanedContents, cm)
		}
		norm["contents"] = cleanedContents
	}
	return norm
}

func prepareIntermediateGemini(req M, gemini bool, recovery *argumentRecovery) (M, error) {
	if !gemini {
		converted, err := convertOpenAI(req, recovery)
		if err != nil {
			return nil, err
		}
		if cfg := obj(converted["generationConfig"]); cfg != nil {
			if th := obj(cfg["thinkingConfig"]); th != nil {
				clean(th)
				if len(th) == 0 {
					delete(cfg, "thinkingConfig")
				}
			}
			clean(cfg)
			if len(cfg) == 0 {
				delete(converted, "generationConfig")
			}
		}
		if toolsList := arr(converted["tools"]); len(toolsList) == 0 {
			delete(converted, "tools")
		}
		return normalizeGeminiEnvelope(converted), nil
	}
	return normalizeGeminiEnvelope(req), nil
}

func (m requestedModel) prepare(req M, gem bool, recovery *argumentRecovery) (M, error) {
	body, err := prepareIntermediateGemini(req, gem, recovery)
	if err != nil || !m.search {
		return body, err
	}
	// Do not duplicate a search tool already requested by the client.
	tools := arr(body["tools"])
	for _, raw := range tools {
		if field(obj(raw), "googleSearch", "google_search") != nil {
			return body, nil
		}
	}
	body["tools"] = append(tools, M{"googleSearch": M{}})
	return body, nil
}
