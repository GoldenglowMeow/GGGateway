package gateway

import (
	"encoding/json"
	"strings"
	"testing"
)

func statelessInput(protocol clientProtocol, raw M, recovery *argumentRecovery) (M, error) {
	return statelessInputWithSearch(protocol, raw, recovery, false)
}

func statelessInputWire(t *testing.T, protocol clientProtocol, raw M, cache *signatures) A {
	t.Helper()
	model := protocolFidelityModel(t)
	model.Capabilities = append(model.Capabilities, 108, 110)
	converted, err := statelessInput(protocol, raw, nil)
	must(t, err)
	body, err := (requestedModel{model: model}).prepare(converted, true, nil)
	must(t, err)
	encoded, err := encodeIntermediate(body, model, "", true, cache)
	must(t, err)
	return encoded.wire
}

func TestStatelessInputConfig(t *testing.T) {
	schema := M{"type": "object", "properties": M{"top_p": M{"type": "integer"}}}
	tools := A{M{"type": "function", "name": "a", "parameters": schema}, M{"type": "function", "name": "b"}}
	for _, protocol := range []clientProtocol{protocolResponses, protocolInteractions} {
		t.Run(protocol.label(), func(t *testing.T) {
			raw := M{"tools": tools, "store": false, "background": false}
			cfg := M{"temperature": 0, "top_p": 0, "top_k": 8, "max_output_tokens": 45}
			if protocol == protocolResponses {
				raw["instructions"] = "One."
				raw["input"] = A{M{"role": "developer", "content": A{M{"type": "input_text", "text": "Two."}}}, M{"role": "user", "content": "Hi"}}
				for k, v := range cfg {
					raw[k] = v
				}
				raw["reasoning"] = M{"effort": "high", "summary": "none"}
				raw["text"] = M{"format": M{"type": "json_schema", "schema": schema}}
				raw["tool_choice"] = M{"type": "function", "name": "a"}
				raw["stop"] = "END"
			} else {
				raw["system_instruction"] = "One.\n\nTwo."
				raw["input"] = A{M{"role": "user", "content": "Hi"}}
				cfg["thinking_level"], cfg["thinking_summaries"] = "high", "none"
				cfg["tool_choice"] = M{"allowed_tools": M{"tools": A{"a"}, "mode": "any"}}
				cfg["stop_sequences"] = A{"END"}
				raw["generation_config"] = cfg
				raw["response_format"] = M{"type": "text", "mime_type": "application/json", "schema": schema}
			}
			wire := statelessInputWire(t, protocol, raw, &signatures{})
			if at(wire, 5, 0, 0, 1) != "One.\n\nTwo." || at(wire, 3, 1, 0) != "END" || at(wire, 3, 3) != 45 || at(wire, 3, 4) != 0 || at(wire, 3, 5) != 0 || at(wire, 3, 6) != 8 {
				t.Fatalf("configuration: %v", wire)
			}
			if at(wire, 3, 16, 0) != 0 || at(wire, 3, 16, 3) != 3 || at(wire, 3, 7) != "application/json" || at(wire, 3, 8, 6, 0, 0) != "top_p" {
				t.Fatalf("thinking or schema: %v", wire)
			}
			if len(arr(at(wire, 6, 0, 1))) != 1 || at(wire, 6, 0, 1, 0, 0) != "a" || at(wire, 6, 0, 1, 0, 2, 6, 0, 0) != "top_p" {
				t.Fatalf("declaration and choice: %v", wire)
			}
		})
	}
}

func TestStatelessInputSignaturesAndResults(t *testing.T) {
	const n = json.Number("9007199254740993")
	cache := &signatures{}
	cache.store(protocolFidelityModel(t).Name, "a", "cache")
	cache.store(protocolFidelityModel(t).Name, "b", "cache-b")
	for _, protocol := range []clientProtocol{protocolResponses, protocolInteractions} {
		t.Run(protocol.label(), func(t *testing.T) {
			first := M{"type": "function_call", "name": "read", "arguments": M{"top_p": n}, "id": "a"}
			thought := M{"type": "thought", "signature": "from-client", "summary": A{M{"type": "text", "text": "checking"}}}
			result := M{"type": "function_result", "call_id": "a", "result": A{M{"type": "text", "text": "{\"top_p\":9007199254740993}"}, M{"type": "image", "mime_type": "image/jpeg", "data": "AQID"}}}
			if protocol == protocolResponses {
				first["id"], first["call_id"] = "fc_a", "a"
				first["arguments"] = "{\"top_p\":9007199254740993}"
				first["extra_content"] = M{"google": M{"thought_signature": "from-client"}}
				thought = M{"type": "reasoning", "summary": A{M{"type": "summary_text", "text": "checking"}}}
				result = M{"type": "function_call_output", "call_id": "a", "output": A{M{"type": "input_text", "text": "{\"top_p\":9007199254740993}"}, M{"type": "input_image", "image_url": "data:image/jpeg;base64,AQID"}}}
			}
			raw := M{"input": A{
				M{"role": "user", "content": "go"}, thought, first,
				M{"type": "function_call", "name": "write", "id": "b", "arguments": M{}, "signature": "AY89-foreign"},
				M{"type": "function_result", "call_id": "b", "result": M{"store": true, "type": "item_reference"}},
				result, M{"role": "user", "content": "again"},
			}}
			wire := statelessInputWire(t, protocol, raw, cache)
			if len(arr(at(wire, 1))) != 4 || at(wire, 1, 1, 0, 0, 12) != 1 || at(wire, 1, 1, 0, 1, 14) != "from-client" || at(wire, 1, 1, 0, 2, 14) != "cache-b" {
				t.Fatalf("model turn or signatures: %v", wire)
			}
			if at(wire, 1, 2, 0, 0, 11, 0) != "write" || at(wire, 1, 2, 0, 1, 11, 0) != "read" || at(wire, 1, 2, 0, 1, 11, 7, 0, 0, 1) != "AQID" {
				t.Fatalf("parallel results: %v", wire)
			}
			if unpack(at(wire, 1, 1, 0, 1, 10, 1))["top_p"] != n || unpack(at(wire, 1, 2, 0, 1, 11, 1))["top_p"] != n || unpack(at(wire, 1, 2, 0, 0, 11, 1))["type"] != "item_reference" {
				t.Fatalf("opaque user values: %v", wire)
			}
		})
	}
}

func TestStatelessInputMediaAndBuiltins(t *testing.T) {
	raw := M{"input": A{
		M{"type": "user_input", "content": A{
			M{"type": "audio", "mime_type": "audio/ogg", "data": "AQID", "processing": M{"start_offset": "1.5s"}},
			M{"type": "video", "uri": "https://youtu.be/abcd", "processing": M{"fps": 2}},
			M{"type": "document", "data": "AQID", "processing": M{"page_options": M{"start_page": 2, "content_layers": A{"page_text"}}}},
		}},
		M{"type": "google_search_call", "id": "s", "arguments": M{"queries": A{"Paris"}}, "signature": "sig"},
		M{"type": "google_search_result", "call_id": "s", "result": A{M{"title": "Paris"}}},
		M{"type": "code_execution_call", "id": "c", "arguments": M{"language": "python", "code": "print(2)"}},
		M{"type": "code_execution_result", "call_id": "c", "result": "2"},
		M{"type": "thought", "signature": "next"},
		M{"type": "model_output", "content": A{M{"type": "image", "mime_type": "image/png", "data": "AQID"}}},
		M{"role": "user", "content": "more"},
	}}
	wire := statelessInputWire(t, protocolInteractions, raw, &signatures{})
	if number(at(wire, 1, 0, 0, 0, 46, 0, 1)) != 500000000 || at(wire, 1, 0, 0, 1, 6, 1) != "https://youtu.be/abcd" || number(at(wire, 1, 0, 0, 2, 44, 2, 0)) != 2 {
		t.Fatalf("media: %v", wire)
	}
	if at(wire, 1, 1, 0, 0, 25, 1) != "google_search" || at(wire, 1, 1, 0, 0, 14) != "sig" || at(wire, 1, 1, 0, 1, 26, 3) != "s" || at(wire, 1, 1, 0, 2, 7, 1) != "print(2)" || at(wire, 1, 1, 0, 3, 8, 1) != "2" || at(wire, 1, 1, 0, 4, 14) != "next" {
		t.Fatalf("built-in steps: %v", wire)
	}
}

func TestStatelessInputValidation(t *testing.T) {
	for _, key := range []string{"agent", "agent_config", "environment", "continuation_token", "previousResponseId", "previousInteractionId", "prompt", "stream"} {
		err := validateStatelessRequest(protocolInteractions, M{key: "x", "input": "hello"})
		if err == nil || classify(err).Code != 400 || !strings.Contains(err.Error(), key) {
			t.Fatalf("%s: %v", key, err)
		}
	}
	call := M{"type": "function_call", "call_id": "a", "name": "f", "arguments": "{}"}
	result := M{"type": "function_call_output", "call_id": "a", "output": "ok"}
	for _, input := range []any{
		nil, A{}, M{"id": "msg"}, M{"type": "unknown"}, M{"type": "input_image", "file_id": "img"},
		M{"type": "image", "uri": "https://example.com/image.jpg"}, M{"type": "input_file", "file_url": "https://example.com/file"},
		A{call, call}, A{call, result, result}, A{call, M{"type": "function_result", "call_id": "a", "name": "g", "result": "ok"}},
		A{M{"type": "reasoning", "encrypted_content": "opaque"}, "next"},
	} {
		_, err := statelessInput(protocolResponses, M{"input": input}, nil)
		if err == nil || classify(err).Code != 400 {
			t.Fatalf("input %v: %v", input, err)
		}
	}
	recovery := &argumentRecovery{}
	converted, err := statelessInput(protocolResponses, M{"input": A{
		M{"type": "function_call", "call_id": "a", "name": "f", "arguments": "{\"v\":1,"},
		M{"type": "function_call", "call_id": "b", "name": "g", "arguments": "invalid"},
	}}, recovery)
	must(t, err)
	parts := obj(at(converted["contents"], 0))["parts"]
	args := obj(obj(obj(at(parts, 1))["functionCall"])["args"])
	if recovery.repaired != 1 || recovery.discarded != 1 || args == nil || len(args) != 0 {
		t.Fatal("historical argument recovery was bypassed", recovery, parts)
	}
}

func TestStatelessInputImageReplay(t *testing.T) {
	raw := M{"input": A{
		M{"role": "user", "content": A{
			M{"type": "input_file", "file_data": "data:application/pdf;base64,AQID"},
			M{"type": "input_audio", "input_audio": M{"format": "mp3", "data": "AQID"}},
		}},
		M{"type": "image_generation_call", "id": "ig_image", "result": "AQID", "output_format": "jpeg",
			"extra_content": M{"google": M{"thought_signature": "image-signature"}}},
		M{"role": "user", "content": "describe"},
	}}
	wire := statelessInputWire(t, protocolResponses, raw, &signatures{})
	if at(wire, 1, 0, 0, 0, 2, 0) != "application/pdf" || at(wire, 1, 0, 0, 1, 2, 0) != "audio/mp3" ||
		at(wire, 1, 1, 1) != "model" || at(wire, 1, 1, 0, 0, 2, 0) != "image/jpeg" || at(wire, 1, 1, 0, 0, 14) != "image-signature" {
		t.Fatalf("replayed media: %v", wire)
	}
}

func TestStatelessInputReplaysCompleteOutputWithoutCache(t *testing.T) {
	for _, protocol := range []clientProtocol{protocolResponses, protocolInteractions} {
		t.Run(protocol.label(), func(t *testing.T) {
			out, recorder := newStatelessRecorder(protocol, false)
			must(t, out.accept(chunk{reason: "STOP", parts: []M{
				{"text": "checking", "thought": true},
				{"functionCall": M{"name": "lookup", "args": M{"id": json.Number("9007199254740993")}}, "thoughtSignature": "proof"},
				{"functionCall": M{"name": "other", "args": M{}}},
			}}))
			must(t, out.complete())
			var response M
			must(t, decodeProtocolJSON(recorder.Body.Bytes(), &response))
			items := arr(field(response, "output", "steps"))
			input := append(A{M{"role": "user", "content": "question"}}, items...)
			for _, v := range items {
				call := obj(v)
				if call["type"] != "function_call" {
					continue
				}
				if protocol == protocolResponses {
					input = append(input, M{"type": "function_call_output", "call_id": call["call_id"], "output": "ok"})
				} else {
					input = append(input, M{"type": "function_result", "call_id": call["id"], "result": "ok"})
				}
			}
			raw := M{"input": input, "store": false}
			must(t, validateStatelessRequest(protocol, raw))
			wire := statelessInputWire(t, protocol, raw, &signatures{})
			if at(wire, 1, 1, 0, 1, 14) != "proof" || unpack(at(wire, 1, 1, 0, 1, 10, 1))["id"] != json.Number("9007199254740993") ||
				at(wire, 1, 2, 0, 0, 11, 0) != "lookup" || at(wire, 1, 2, 0, 1, 11, 0) != "other" || at(wire, 11) != nil {
				t.Fatalf("replayed tool round: %v", wire)
			}
		})
	}
}
