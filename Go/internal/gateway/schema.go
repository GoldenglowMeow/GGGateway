package gateway

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type schemaBuilder struct {
	tool        bool
	root        M
	remaining   int
	seen        map[string]bool
	invalidNull bool
	tooDeep     bool
}

func schema(m M) (any, error) {
	return encodeSchema(m, false)
}

func encodeSchema(m M, tool bool) (any, error) {
	if len(m) == 0 {
		return nil, nil
	}
	builder := schemaBuilder{tool: tool, root: m, remaining: 4096, seen: map[string]bool{}}
	encoded := builder.encode(m, 0, false)
	if builder.tooDeep {
		return nil, fail(400, "Tool data is nested too deeply")
	}
	if builder.invalidNull {
		return nil, fail(400, "Schema 不支持单独的 NULL 类型，请指定具体类型并设置 nullable。")
	}
	return encoded, nil
}

// Resolve a local JSON Pointer against this schema. A property and a nested
// definition can have the same name, and paths through unions index arrays.
func (b *schemaBuilder) resolve(ref string) M {
	var node any = b.root
	for token := range strings.SplitSeq(ref[2:], "/") {
		key := strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		switch v := node.(type) {
		case M:
			node = v[key]
		case A:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != key {
				return nil
			}
			node = v[i]
		default:
			return nil
		}
	}
	return obj(node)
}

func responseEnumType(values A) string {
	kind := ""
	for _, v := range values {
		if v == nil {
			continue
		}
		next := toolLiteralType(v)
		switch {
		case next == "ARRAY" || next == "OBJECT":
			return "STRING"
		case kind == "" || kind == next:
			kind = next
		case kind == "INTEGER" && next == "NUMBER", kind == "NUMBER" && next == "INTEGER":
			kind = "NUMBER"
		default:
			return "STRING"
		}
	}
	return kind
}

// Compare integral bounds without converting neighboring identifiers to the
// same float. Keep the original value so no precision is lost on the wire.
func tighterSchemaBound(left, right any, minimum bool) any {
	if text, ok := right.(string); ok {
		if _, valid := configNumber(text); !valid {
			return left
		}
		right = json.Number(strings.TrimSpace(text))
	}
	if left == nil {
		return right
	}
	if a, ok := integer(left); ok {
		if b, ok := integer(right); ok {
			if minimum && b > a || !minimum && b < a {
				return right
			}
			return left
		}
	}
	a, aOK := configNumber(left)
	b, bOK := configNumber(right)
	if a == b && a >= 1<<63 {
		x, first := strconv.ParseUint(fmt.Sprint(left), 10, 64)
		y, second := strconv.ParseUint(fmt.Sprint(right), 10, 64)
		if first == nil && second == nil && (minimum && y > x || !minimum && y < x) {
			return right
		}
	}
	if bOK && (!aOK || minimum && b > a || !minimum && b < a) {
		return right
	}
	return left
}

// Merge complementary constraints without mutating clients' schemas or
// expanding references outside the resolver's normal depth and node limits.
func (b *schemaBuilder) combineProperty(left, right M, depth int) M {
	if left == nil {
		return right
	}
	if right == nil || depth >= 24 || b.remaining <= 0 {
		return left
	}
	b.remaining--
	merged := maps.Clone(left)
	for key, val := range right {
		if merged[key] == nil {
			merged[key] = val
			continue
		}
		switch key {
		case "required", "allOf", "propertyOrdering":
			merged[key] = append(slices.Clone(arr(merged[key])), arr(val)...)
		case "properties":
			properties := maps.Clone(obj(merged[key]))
			if properties == nil {
				properties = M{}
			}
			for name, child := range obj(val) {
				properties[name] = b.combineProperty(obj(properties[name]), obj(child), depth+1)
			}
			merged[key] = properties
		case "items":
			merged[key] = b.combineProperty(obj(merged[key]), obj(val), depth+1)
		case "minimum", "minLength", "minItems", "minProperties", "maximum", "maxLength", "maxItems", "maxProperties":
			merged[key] = tighterSchemaBound(merged[key], val, strings.HasPrefix(key, "min"))
		}
	}
	return merged
}

func (b *schemaBuilder) encode(m M, depth int, unionBranch bool) A {
	// A depth-limit placeholder is still one emitted node.
	b.remaining--
	if depth >= 24 || b.remaining < 0 {
		if b.tool {
			return A{1}
		}
		return A{0}
	}
	props := M{}
	var req A
	var nullable any
	flat := M{}
	// A resolved reference stays active through the encoding of its children,
	// but must be available again to a sibling using the same definition.
	var refs []string
	defer func() {
		for _, ref := range refs {
			delete(b.seen, ref)
		}
	}()
	var collect func(M, int)
	collect = func(part M, d int) {
		if d > 24 || b.remaining < 0 {
			return
		}
		if b.tool && part["allOf"] != nil {
			part = b.foldToolAllOf(part, d)
		}
		if ref := str(part["$ref"]); strings.HasPrefix(ref, "#/") && !b.seen[ref] && b.remaining > 0 {
			b.seen[ref] = true
			refs = append(refs, ref)
			b.remaining--
			collect(b.resolve(ref), d+1)
		}
		// Merge a nullable object's or array's single concrete branch before
		// inferring types for sibling properties or items. Otherwise a local
		// maximum can turn an inherited integer into a string placeholder.
		if obj(part["properties"]) != nil || obj(part["items"]) != nil {
			for _, key := range []string{"anyOf", "oneOf"} {
				options := arr(part[key])
				if len(options) != 2 || b.remaining <= 0 {
					continue
				}
				left, right := obj(options[0]), obj(options[1])
				isNull := func(m M) bool { return strings.EqualFold(str(m["type"]), "null") }
				if left == nil || right == nil || isNull(left) == isNull(right) {
					continue
				}
				if isNull(left) {
					left = right
				}
				part = maps.Clone(part)
				delete(part, key)
				part["nullable"] = true
				b.remaining--
				collect(left, d+1)
			}
		}
		// Keep the full conjunction when a tool group could not be folded.
		// Response schemas retain their existing handling of untyped fragments.
		for _, sub := range arr(part["allOf"]) {
			if b.remaining <= 0 {
				break
			}
			if b.tool || obj(sub)["type"] != nil {
				flat["allOf"] = append(arr(flat["allOf"]), sub)
			} else {
				b.remaining--
				collect(obj(sub), d+1)
			}
		}
		for k, v := range part {
			switch k {
			case "properties", "required", "allOf", "property_ordering", "propertyOrdering":
				// Collected separately.
			case "items":
				if items := obj(v); items != nil {
					flat[k] = b.combineProperty(obj(flat[k]), items, d+1)
				}
			case "minimum", "minLength", "minItems", "minProperties", "maximum", "maxLength", "maxItems", "maxProperties":
				flat[k] = tighterSchemaBound(flat[k], v, strings.HasPrefix(k, "min"))
			default:
				flat[k] = v
			}
		}
		if obj(part["properties"]) != nil {
			flat["properties"] = props
		}
		for k, v := range obj(part["properties"]) {
			if obj(v) != nil {
				props[k] = b.combineProperty(obj(props[k]), obj(v), d+1)
			}
		}
		if order := arr(field(part, "propertyOrdering", "property_ordering")); order != nil {
			flat["propertyOrdering"] = order
		}
		req = append(req, arr(part["required"])...)
	}
	collect(m, depth)
	if b.tool {
		normalizeToolLiterals(flat)
	}
	nullable = flat["nullable"]
	kind := strings.ToUpper(strings.TrimSpace(str(flat["type"])))
	nullOnly := kind == "NULL"
	types := []string{"", "STRING", "NUMBER", "INTEGER", "BOOLEAN", "ARRAY", "OBJECT"}
	var typeNames []string
	for _, v := range arr(flat["type"]) {
		name := strings.ToUpper(strings.TrimSpace(str(v)))
		if b.tool && name == "JSON" {
			name = "OBJECT"
		}
		if name == "NULL" {
			nullable = true
			nullOnly = true
		} else if name != "" && slices.Contains(types, name) && !slices.Contains(typeNames, name) {
			typeNames = append(typeNames, name)
		}
	}
	if len(typeNames) == 1 {
		kind = typeNames[0]
	} else if len(typeNames) > 1 {
		options := make(A, 0, len(typeNames))
		for _, name := range typeNames {
			options = append(options, M{"type": name})
		}
		if flat["anyOf"] == nil {
			flat["anyOf"] = options
		}
	}
	nullOnly = nullOnly && len(typeNames) == 0 && (kind == "" || kind == "NULL")
	var groups [3]A
	for index, key := range []string{"oneOf", "anyOf", "allOf"} {
		hasNull := false
		for _, alt := range arr(flat[key]) {
			if b.remaining <= 0 {
				break
			}
			if obj(alt) == nil {
				continue
			}
			s := b.encode(obj(alt), depth+1, index != 2)
			if s == nil {
				hasNull = true
				nullable = true
				continue
			}
			groups[index] = append(groups[index], s)
		}
		if hasNull && len(groups[index]) == 0 {
			nullOnly = true
		}
	}
	// A null union branch becomes nullable on its parent. There is no
	// standalone null type in the web client's schema enum.
	if nullOnly {
		if !unionBranch {
			b.invalidNull = true
		}
		return nil
	}
	var negated, example any
	if nested := obj(flat["not"]); nested != nil && b.remaining > 0 {
		negated = b.encode(nested, depth+1, false)
	}
	if ex, ok := flat["example"]; ok {
		example = scalar(ex, 0)
		if example == nil {
			b.tooDeep = true
		}
	}
	var single A
	if kind == "" && len(props) == 0 && len(groups[2]) == 0 && negated == nil && len(groups[0])+len(groups[1]) == 1 {
		single = arr(append(groups[0], groups[1]...)[0])
		groups[0], groups[1] = nil, nil
	}
	typ := max(0, slices.Index(types, kind))
	if typ == 0 {
		if single != nil {
			typ = int(number(at(single, 0)))
		} else if flat["properties"] != nil || len(props) > 0 {
			typ = 6
		} else if flat["items"] != nil {
			typ = 5
		} else if len(arr(flat["enum"])) > 0 {
			typ = slices.Index(types, responseEnumType(arr(flat["enum"])))
		} else {
			for _, group := range groups {
				if code := number(at(group, 0, 0)); code > 0 && code <= 6 {
					typ = int(code)
					break
				}
			}
		}
	}
	if b.tool && typ == 0 {
		// The web transport rejects unspecified types even in array items.
		typ = 1
		if depth == 0 || flat["additionalProperties"] != nil {
			typ = 6
		}
	}
	var enums, properties, required, order A
	for _, v := range arr(flat["enum"]) {
		if v == nil {
			nullable = true
			continue
		}
		if b.tool {
			enums = append(enums, toolEnumValue(v))
		} else {
			enums = append(enums, fmt.Sprint(v))
		}
	}
	seen := map[string]bool{}
	names := []string{}
	for _, v := range arr(flat["propertyOrdering"]) {
		k := str(v)
		if props[k] != nil && !seen[k] {
			order = append(order, k)
			names = append(names, k)
			seen[k] = true
		}
	}
	for _, k := range keys(props) {
		if !seen[k] {
			names = append(names, k)
		}
	}
	clear(seen)
	for _, k := range names {
		if b.remaining <= 0 {
			break
		}
		properties = append(properties, A{k, b.encode(obj(props[k]), depth+1, false)})
		seen[k] = true
	}
	// Ordered names are encoded first. Keep only the emitted prefix if the
	// expansion budget ran out partway through this object.
	order = order[:min(len(order), len(properties))]
	// A single concrete union branch inherits constraints from its parent,
	// including required names declared against the branch's properties.
	if single != nil {
		for _, pair := range arr(at(single, 6)) {
			seen[str(at(pair, 0))] = true
		}
		req = append(req, arr(at(single, 7))...)
	}
	for _, v := range req {
		if k := str(v); k != "" && seen[k] {
			required = append(required, k)
			delete(seen, k)
		}
	}
	var items any
	if flat["items"] != nil || kind == "ARRAY" && at(single, 5) == nil {
		items = b.encode(obj(flat["items"]), depth+1, false)
	}
	encoded := array(0, typ, 1, flat["format"], 2, flat["description"], 3, nullable, 4, nonempty(enums), 5, items, 6, nonempty(properties), 7, nonempty(required), 8, flat["minProperties"], 9, flat["maxProperties"], 10, flat["minimum"], 11, flat["maximum"], 12, flat["minLength"], 13, flat["maxLength"], 14, flat["pattern"], 15, example, 16, nonempty(groups[0]), 17, nonempty(groups[1]), 18, nonempty(groups[2]), 19, negated, 20, flat["maxItems"], 21, flat["minItems"], 22, nonempty(order))
	for slot, value := range single {
		if at(encoded, slot) == nil {
			encoded = put(encoded, slot, value)
		} else if value != nil {
			switch slot {
			case 8, 10, 12, 21: // minProperties, minimum, minLength, minItems
				encoded[slot] = tighterSchemaBound(encoded[slot], value, true)
			case 9, 11, 13, 20: // maxProperties, maximum, maxLength, maxItems
				encoded[slot] = tighterSchemaBound(encoded[slot], value, false)
			}
		}
	}
	return encoded
}
