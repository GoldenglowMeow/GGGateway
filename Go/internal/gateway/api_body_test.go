package gateway

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/tunnel"
)

func TestReadGenerationBody(t *testing.T) {
	for _, tc := range []struct {
		name, input   string
		size          int64
		failed, large bool
	}{
		{"known at limit", "abcd", 4, false, false},
		{"chunked at limit", "abcd", -1, false, false},
		{"chunked too large", "abcde", -1, true, true},
		{"declared too large", "", 5, true, true},
		{"actual too large", "abcde", 4, true, true},
		{"partial", "abc", 4, true, false},
		{"empty", "", 4, true, false},
		{"longer than declared", "abc", 2, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &http.Request{Body: io.NopCloser(iotest.OneByteReader(strings.NewReader(tc.input))), ContentLength: tc.size}
			data, err := readGenerationBody(nil, r, 4)
			var large *http.MaxBytesError
			if (err != nil) != tc.failed || errors.As(err, &large) != tc.large {
				t.Fatalf("unexpected error %v", err)
			}
			if err != nil && data != nil {
				t.Fatal("incomplete body would be archived as a complete request")
			}
			if !tc.failed && string(data) != tc.input {
				t.Fatalf("got %q, want %q", data, tc.input)
			}
		})
	}
	for _, size := range []int64{-1, 2, 4} {
		stream := io.MultiReader(strings.NewReader("ab"), iotest.ErrReader(tunnel.ErrBusy))
		r := &http.Request{Body: io.NopCloser(stream), ContentLength: size}
		if got, err := readGenerationBody(nil, r, 4); !errors.Is(err, tunnel.ErrBusy) || got != nil {
			t.Fatalf("length %d: returned %d bytes on failed upload %v", size, len(got), err)
		}
	}
}

func BenchmarkReadGenerationBody(b *testing.B) {
	input := strings.Repeat("x", 16<<20)
	for _, name := range []string{"known", "chunked"} {
		b.Run(name, func(b *testing.B) {
			size := int64(len(input))
			if name == "chunked" {
				size = -1
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(input)))
			for b.Loop() {
				r := &http.Request{Body: io.NopCloser(strings.NewReader(input)), ContentLength: size}
				if got, err := readGenerationBody(nil, r, 32<<20); err != nil || len(got) != len(input) {
					b.Fatalf("read %d bytes: %v", len(got), err)
				}
			}
		})
	}
}
