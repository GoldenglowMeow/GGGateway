package gateway

import (
	"maps"
	"math"
	"slices"
	"strings"
)

// Intersect the input nodes before resolving references, discarding unsupported
// keywords or turning enum values into wire strings. A failed fold leaves the
// entire group intact. Do not distribute unions or expand references here.
func (b *schemaBuilder) foldToolAllOf(node M, depth int) M {
	branches := arr(node["allOf"])
	if len(branches) == 0 || len(branches) > b.remaining || depth+1 >= 24 {
		return node
	}
	parent := maps.Clone(node)
	delete(parent, "allOf")
	// A single schema wrapped only to attach annotations (commonly a
	// reference) is already its own intersection. Resolve it as usual.
	if len(branches) == 1 && obj(branches[0]) != nil {
		onlyAnnotations := true
		for k := range parent {
			switch k {
			case "description", "title", "$schema", "$defs", "definitions":
			default:
				onlyAnnotations = false
			}
		}
		if onlyAnnotations {
			b.remaining--
			child := maps.Clone(obj(branches[0]))
			maps.Copy(child, parent)
			return child
		}
	}
	parts := []M{parent}
	for _, branch := range branches {
		if obj(branch) == nil {
			return node
		}
		parts = append(parts, obj(branch))
	}
	// Bound work spent on overlapping properties independently of the
	// resolver. The removed branches still count towards its expansion limit.
	work := b.remaining
	if merged := intersectToolNodes(parts, depth+1, &work); merged != nil {
		b.remaining -= len(branches)
		return merged
	}
	return node
}

var toolBounds = [][2]string{{"minimum", "maximum"}, {"minItems", "maxItems"}, {"minLength", "maxLength"}, {"minProperties", "maxProperties"}}

func intersectToolNodes(parts []M, depth int, work *int) M {
	if len(parts) == 1 {
		return parts[0]
	}
	if depth >= 24 || len(parts) > *work {
		return nil
	}
	*work -= len(parts)
	out := M{}
	props := map[string][]M{}
	var items []M
	for _, part := range parts {
		for key, v := range part {
			switch key {
			case "type":
				kind := strings.ToUpper(strings.TrimSpace(str(v)))
				if kind == "" || kind == "NULL" || out[key] != nil && out[key] != kind {
					return nil
				}
				out[key] = kind
			case "properties":
				if obj(v) == nil || len(obj(v)) > *work {
					return nil
				}
				*work -= len(obj(v))
				for name, child := range obj(v) {
					if obj(child) == nil {
						return nil
					}
					props[name] = append(props[name], obj(child))
				}
				out[key] = M{}
			case "items":
				if obj(v) == nil {
					return nil
				}
				items = append(items, obj(v))
			case "required", "propertyOrdering":
				out[key] = append(arr(out[key]), arr(v)...)
			case "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties":
				n, ok := configNumber(v)
				if !ok || math.Abs(n) >= 1<<53 || str(v) != "" {
					return nil
				}
				old, exists := configNumber(out[key])
				if !exists || strings.HasPrefix(key, "min") && n > old || strings.HasPrefix(key, "max") && n < old {
					out[key] = v
				}
			case "enum", "const":
				values := arr(v)
				if key == "const" {
					values = A{v}
				}
				if len(values) == 0 || len(values) > *work {
					return nil
				}
				*work -= len(values)
				for _, x := range values {
					if x == nil || arr(x) != nil || obj(x) != nil {
						return nil
					}
				}
				if previous := arr(out["enum"]); previous != nil {
					literal := func(x any) string { return toolLiteralType(x) + ":" + toolEnumValue(x) }
					allowed := make(map[string]bool, len(values))
					for _, x := range values {
						allowed[literal(x)] = true
					}
					values = slices.DeleteFunc(slices.Clone(previous), func(x any) bool { return !allowed[literal(x)] })
					if len(values) == 0 {
						return nil
					}
				}
				out["enum"] = values
			case "description", "format", "pattern", "title", "$schema":
				if _, ok := v.(string); !ok || out[key] != nil && out[key] != v {
					return nil
				}
				out[key] = v
			case "$defs", "definitions", "example":
				if _, exists := out[key]; exists {
					return nil
				}
				out[key] = v
			default:
				return nil
			}
		}
	}
	for _, pair := range toolBounds {
		lo, a := configNumber(out[pair[0]])
		hi, b := configNumber(out[pair[1]])
		if a && b && lo > hi {
			return nil
		}
	}
	if kind := str(out["type"]); kind != "" {
		for _, x := range arr(out["enum"]) {
			if k := toolLiteralType(x); k != kind && !(kind == "NUMBER" && k == "INTEGER") {
				return nil
			}
		}
	}
	for name, children := range props {
		child := intersectToolNodes(children, depth+1, work)
		if child == nil {
			return nil
		}
		obj(out["properties"])[name] = child
	}
	if len(items) != 0 {
		child := intersectToolNodes(items, depth+1, work)
		if child == nil {
			return nil
		}
		out["items"] = child
	}
	if out["type"] == nil && out["enum"] == nil {
		switch {
		case out["minimum"] != nil || out["maximum"] != nil:
			out["type"] = "NUMBER"
		case out["minItems"] != nil || out["maxItems"] != nil:
			out["type"] = "ARRAY"
		case out["minProperties"] != nil || out["maxProperties"] != nil:
			out["type"] = "OBJECT"
		}
	}
	return out
}
