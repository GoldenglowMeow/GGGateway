package gateway

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Choose a populated declaration if a client emits an empty parameters stub
// alongside its JSON Schema. Do not normalize the user's property names.
func toolParameters(decl M) any {
	for _, name := range []string{"parameters", "parametersJsonSchema", "parameters_json_schema"} {
		if m := obj(decl[name]); len(m) > 0 {
			return m
		}
	}
	return nil
}

func toolLiteralType(v any) string {
	switch x := v.(type) {
	case string:
		return "STRING"
	case bool:
		return "BOOLEAN"
	case M:
		return "OBJECT"
	case A:
		return "ARRAY"
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return "INTEGER"
		}
		if f, err := x.Float64(); err == nil && math.Trunc(f) == f && f >= math.MinInt64 && f < math.MaxInt64 {
			return "INTEGER"
		}
		return "NUMBER"
	case float64:
		if math.Trunc(x) != x || x < math.MinInt64 || x >= math.MaxInt64 {
			return "NUMBER"
		}
	case float32:
		if float32(math.Trunc(float64(x))) != x {
			return "NUMBER"
		}
	}
	return "INTEGER"
}

// Keep integral literals in their exact decimal spelling. An exponent or
// decimal point on a small integral value should not become an INTEGER label
// like "1.0". Never round a large integer through float64.
func toolEnumValue(v any) string {
	if n, ok := v.(json.Number); ok {
		if !strings.ContainsAny(string(n), ".eE") {
			return string(n)
		}
		if f, err := n.Float64(); err == nil && math.Abs(f) < 1<<53 && math.Trunc(f) == f {
			return strconv.FormatInt(int64(f), 10)
		}
	}
	return fmt.Sprint(v)
}

// A nested example may never reach the model. Include the literal in the
// parameter description, leaving any example supplied by the caller intact.
func describeToolLiteral(node M, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	prefix := str(node["description"])
	if prefix != "" {
		prefix += " "
	}
	node["description"] = prefix + "The value must be exactly " + string(raw) + "."
	if xs := arr(v); len(xs) > 0 && len(obj(node["items"])) == 0 && xs[0] != nil {
		kind := toolLiteralType(xs[0])
		if !slices.ContainsFunc(xs, func(x any) bool { return x == nil || toolLiteralType(x) != kind }) {
			node["items"] = M{"type": kind}
		}
	}
}

// Called on the resolver's private node, never on a response schema or input
// data. Enum values have a string wire slot, so a mixed list needs typed
// branches to distinguish e.g. 1 from "1".
func normalizeToolLiterals(m M) {
	if strings.EqualFold(strings.TrimSpace(str(m["type"])), "json") {
		m["type"] = "OBJECT"
	}
	values := arr(m["enum"])
	if v, ok := m["const"]; ok {
		values = A{v}
	}
	if len(values) == 0 {
		return
	}
	if slices.ContainsFunc(values, func(v any) bool { return v == nil }) {
		m["nullable"] = true
		values = slices.DeleteFunc(slices.Clone(values), func(v any) bool { return v == nil })
	}
	delete(m, "enum")
	if len(values) == 0 {
		m["type"] = "NULL"
		return
	}
	// Fractional and integral values share one NUMBER branch.
	numbers := slices.ContainsFunc(values, func(v any) bool { return toolLiteralType(v) == "NUMBER" })
	kind := func(v any) string {
		k := toolLiteralType(v)
		if k == "INTEGER" && numbers {
			return "NUMBER"
		}
		return k
	}
	first := kind(values[0])
	if (len(values) == 1 || first != "ARRAY" && first != "OBJECT") && !slices.ContainsFunc(values, func(v any) bool { return kind(v) != first }) {
		if m["type"] == nil {
			m["type"] = first
		}
		if first == "ARRAY" || first == "OBJECT" {
			describeToolLiteral(m, values[0])
		} else {
			m["enum"] = values
		}
		return
	}
	var choices A
	groups := map[string]M{}
	for _, v := range values {
		k := kind(v)
		if k == "OBJECT" || k == "ARRAY" {
			choice := M{"type": k}
			describeToolLiteral(choice, v)
			choices = append(choices, choice)
			continue
		}
		choice := groups[k]
		if choice == nil {
			choice = M{"type": k}
			groups[k] = choice
			choices = append(choices, choice)
		}
		choice["enum"] = append(arr(choice["enum"]), v)
	}
	if m["anyOf"] == nil {
		m["anyOf"] = choices
	} else {
		m["allOf"] = append(arr(m["allOf"]), M{"type": first, "anyOf": choices})
	}
}
