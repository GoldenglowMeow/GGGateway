package gateway

import (
	"encoding/json"
	"unicode/utf8"
)

const maxMergedResponseBytes = 64 << 20

// Match encoding/json's escaped length for the dominant text case without
// allocating an encoded copy of every fragment.
func escapedTextBytes(text string) int {
	n := len(text)
	for i, c := range text {
		switch c {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			n++
		case '<', '>', '&':
			n += 5
		case '\u2028', '\u2029':
			n += 3
		case utf8.RuneError:
			if _, size := utf8.DecodeRuneInString(text[i:]); size == 1 {
				// JSON encoders differ in how they escape invalid UTF-8.
				raw, _ := json.Marshal(text)
				return len(raw) - 2
			}
		default:
			if c < 0x20 {
				n += 5
			}
		}
	}
	return n
}

// Count nested tool results, inline images and grounding data without
// creating another full JSON representation of those fields.
func bufferedValueBytes(v any) int {
	switch value := v.(type) {
	case string:
		return 2 + escapedTextBytes(value)
	case M:
		if value == nil {
			return 4
		}
		n := 2 + max(0, len(value)-1)
		for key, child := range value {
			n += escapedTextBytes(key) + 3 + bufferedValueBytes(child)
			if n > maxMergedResponseBytes {
				break
			}
		}
		return n
	case A:
		if value == nil {
			return 4
		}
		n := 2 + max(0, len(value)-1)
		for _, child := range value {
			n += bufferedValueBytes(child)
			if n > maxMergedResponseBytes {
				break
			}
		}
		return n
	case nil:
		return 4
	case bool:
		if value {
			return 4
		}
		return 5
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return maxMergedResponseBytes + 1
		}
		return len(raw)
	}
}
