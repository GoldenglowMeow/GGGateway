package gateway

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestSharedToolSchemas(t *testing.T) {
	var rows []M
	must(t, decodeProtocolJSON([]byte(wireFixture(t, "tool-schemas")), &rows))
	model := resolveRequest(defaultCatalog, "pg-gemini-3.8-flash")
	for _, row := range rows {
		t.Run(str(row["name"]), func(t *testing.T) {
			params := clean(M{"type": "object", "properties": M{"arg": row["schema"]}, "$defs": row["defs"]})
			for _, proto := range []clientProtocol{protocolChat, protocolGemini, protocolResponses, protocolInteractions} {
				for _, key := range []string{"parameters", "parametersJsonSchema", "parameters_json_schema"} {
					fn := M{"name": "f", "parameters": M{}, key: params}
					body := M{"model": "pg-gemini-3.8-flash"}
					switch proto {
					case protocolChat:
						body["messages"] = A{M{"role": "user", "content": "hi"}}
						body["tools"] = A{M{"type": "function", "function": fn}}
					case protocolGemini:
						body["contents"] = A{M{"parts": A{M{"text": "hi"}}}}
						body["tools"] = A{M{"functionDeclarations": A{fn}}}
					default:
						fn["type"] = "function"
						body["input"] = "hi"
						body["tools"] = A{fn}
					}
					converted, err := proto.prepare(model, body, nil)
					must(t, err)
					enc, err := encodeIntermediate(converted, model.model, "", proto != protocolChat, &signatures{})
					if row["error"] != nil {
						if err == nil || int64(classify(err).Code) != number(row["error"]) {
							t.Fatalf("%s %s: %v", proto.label(), key, err)
						}
						continue
					}
					must(t, err)
					actual, _ := json.Marshal(at(enc.wire, 6, 0, 1, 0, 2, 6, 0, 1))
					want, _ := json.Marshal(row["wire"])
					if string(actual) != string(want) {
						t.Fatalf("%s %s schema %s, expected %s", proto.label(), key, actual, want)
					}
				}
			}
		})
	}
}

func TestToolFallbackDoesNotAffectResponseSchema(t *testing.T) {
	raw := M{"type": "array", "items": M{}}
	resp, err := schema(raw)
	must(t, err)
	tool, err := encodeSchema(raw, true)
	must(t, err)
	if at(resp, 5, 0) != 0 || at(tool, 5, 0) != 1 || len(obj(raw["items"])) != 0 {
		t.Fatal(resp, tool, raw)
	}
}

func TestSchemaBudgetKeepsOnlyEmittedNames(t *testing.T) {
	for _, count := range []int{2500, 5000} {
		props := M{}
		var names A
		for i := range count {
			name := fmt.Sprintf("item%d", i)
			props[name] = M{"type": "integer"}
			names = append(names, name)
		}
		input := M{"properties": props, "propertyOrdering": names, "required": names}
		for _, tool := range []bool{false, true} {
			wire, err := encodeSchema(input, tool)
			must(t, err)
			fields := arr(at(wire, 6))
			if len(fields) != min(count, 4095) {
				t.Fatalf("tool=%v: encoded %d fields out of %d", tool, len(fields), count)
			}
			for _, slot := range []int{7, 22} {
				got := arr(at(wire, slot))
				if len(got) != len(fields) {
					t.Fatalf("slot %d: %d names for %d fields", slot, len(got), len(fields))
				}
				for i, field := range fields {
					if got[i] != at(field, 0) || got[i] != names[i] {
						t.Fatalf("slot %d: unexpected field %v at index %d", slot, got[i], i)
					}
				}
			}
		}
	}
}

func TestSchemaDepthFallbackCountsAgainstNodeBudget(t *testing.T) {
	props := M{"a": M{}, "b": M{}, "c": M{}}
	schema := M{"properties": props, "required": A{"a", "b", "c"}}
	b := schemaBuilder{remaining: 3}
	wire := b.encode(schema, 23, false)
	if len(arr(at(wire, 6))) != 2 || len(arr(at(wire, 7))) != 2 || b.remaining != 0 {
		t.Fatal(wire, b.remaining)
	}
}
