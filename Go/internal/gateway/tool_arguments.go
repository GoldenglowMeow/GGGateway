package gateway

import (
	"encoding/json"
	"strings"
)

type argumentRecovery struct{ repaired, discarded int }

// Only historical OpenAI tool calls use this tolerance. The arguments sent
// upstream always come from a decoded object, never from unvalidated JSON.
func (r *argumentRecovery) parse(value any) M {
	if m := obj(value); m != nil {
		return m
	}
	raw, isString := value.(string)
	raw = strings.TrimSpace(raw)
	if value == nil || isString && raw == "" {
		return M{}
	}
	if raw != "" {
		var m M
		if raw[0] == '{' && decodeProtocolJSON([]byte(raw), &m) == nil && m != nil {
			return m
		}
		if len(raw) <= 1<<20 {
			if raw[0] == '"' {
				var inner string
				if json.Unmarshal([]byte(raw), &inner) == nil {
					raw = strings.TrimSpace(inner)
				}
			}
			m = nil
			if fixed := closeToolObject(raw); fixed != nil && decodeProtocolJSON(fixed, &m) == nil && m != nil {
				if r != nil {
					r.repaired++
				}
				return m
			}
		}
	}
	if r != nil {
		r.discarded++
	}
	return M{}
}

// Do not invent a missing string, key or value. Only remove trailing
// commas and supply missing closing brackets in reverse nesting order.
func closeToolObject(raw string) []byte {
	if !strings.HasPrefix(raw, "{") {
		return nil
	}
	out := make([]byte, 0, len(raw)+8)
	var stack []byte
	quoted, escaped := false, false
	last := -1
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if quoted {
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				quoted = false
			}
		} else {
			switch b {
			case '"':
				quoted = true
			case ',':
				if last < 0 || strings.IndexByte("[{:,", out[last]) >= 0 {
					return nil
				}
			case '[', '{':
				if len(stack) >= 128 {
					return nil
				}
				if b == '[' {
					stack = append(stack, ']')
				} else {
					stack = append(stack, '}')
				}
			case ']', '}':
				if len(stack) == 0 || stack[len(stack)-1] != b {
					return nil
				}
				stack = stack[:len(stack)-1]
				if last >= 0 && out[last] == ',' {
					out = out[:last]
				}
			case ' ', '\r', '\n', '\t':
				out = append(out, b)
				continue
			}
		}
		last = len(out)
		out = append(out, b)
	}
	if quoted {
		return nil
	}
	if len(stack) > 0 && last >= 0 && out[last] == ',' {
		out = out[:last]
	}
	for i := len(stack) - 1; i >= 0; i-- {
		out = append(out, stack[i])
	}
	return out
}
