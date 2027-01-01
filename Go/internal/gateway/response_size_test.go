package gateway

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEscapedTextBytes(t *testing.T) {
	for _, text := range []string{"normal", "中文🐈", "\n\r\f\t\x00\x18<>&\\\"\u2028\u2029", "\xef\xbf\xbd\x80\xff"} {
		b, err := json.Marshal(text)
		must(t, err)
		if escapedTextBytes(text) != len(b)-2 {
			t.Fatalf("escaped size mismatch for %q, got %d want %d (%q)", text, escapedTextBytes(text), len(b)-2, b)
		}
	}
}

func TestNestedBufferAccounting(t *testing.T) {
	for _, v := range []any{
		M{"inlineData": M{"mimeType": "image/png", "data": strings.Repeat("ABcd", 1<<16)}},
		M{"functionCall": M{"name": "中文", "args": M{"value": A{true, false, 23, nil, "\n<&>🐈", 1.25}}}},
		A{nil, A{nil, A{}}, M{}, M(nil), A(nil), "\\"},
	} {
		raw, err := json.Marshal(v)
		must(t, err)
		if size := bufferedValueBytes(v); size != len(raw) {
			t.Fatalf("size=%d, encoded=%d", size, len(raw))
		}
	}
}
