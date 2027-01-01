package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommonToolArguments(t *testing.T) {
	var rows []M
	must(t, decodeProtocolJSON([]byte(wireFixture(t, "tool-arguments")), &rows))
	for i, r := range rows {
		var a argumentRecovery
		got := a.parse(r["input"])
		if !reflect.DeepEqual(got, r["expected"]) ||
			r["outcome"] == "discarded" && a.discarded != 1 ||
			r["outcome"] == "repaired" && a.repaired != 1 ||
			r["outcome"] == "unchanged" && a != (argumentRecovery{}) {
			t.Errorf("case %d: %v, recovery %+v", i, got, a)
		}
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineRecorder) SetWriteDeadline(d time.Time) error {
	w.deadlines = append(w.deadlines, d)
	return nil
}

func TestFlushRemovesWriteDeadlineBeforeIdle(t *testing.T) {
	for _, sse := range []bool{false, true} {
		w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		out := output{stream: true, gemini: true, sse: sse, w: w}
		must(t, out.accept(chunk{parts: []M{{"text": "first"}}}))
		if len(w.deadlines) != 2 || w.deadlines[0].IsZero() || !w.deadlines[1].IsZero() || !w.Flushed {
			t.Fatalf("write/flush sequence: %v", w.deadlines)
		}
	}
}

type stopOnFlushWriter struct {
	*deadlineRecorder
	stop func()
}

func (w *stopOnFlushWriter) Flush() {
	if !w.Flushed {
		w.stop()
		synctest.Wait() // Let the stop callback set its deadline before Flush returns.
	}
	w.ResponseRecorder.Flush()
}

func TestStopKeepsShortWriteDeadlineDuringFlush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
			return response(200, sampleStream("first", 1)), nil
		}, 1)
		w := &stopOnFlushWriter{&deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}, g.Stop}
		req, cancel := receiveRequest(t, g, strings.TrimSuffix(openAIRequest, "}")+`,"stream":true}`)
		defer cancel()
		g.api(s, w, req)
		if len(w.deadlines) < 2 || w.deadlines[1].IsZero() || w.deadlines[1].After(time.Now().Add(2*time.Second)) {
			t.Fatalf("stop did not shorten the write deadline: %v", w.deadlines)
		}
		for _, d := range w.deadlines[2:] {
			if d.IsZero() || d.After(w.deadlines[1]) {
				t.Fatalf("stream extended the stop deadline: %v", w.deadlines)
			}
		}
	})
}

func TestOpenAIMixedMediaAndAudioFallback(t *testing.T) {
	const msg = "模型返回了音频内容，当前 OpenAI 接口暂不支持音频输出。"
	audio := M{"inlineData": M{"mimeType": "audio/wav", "data": "QUJD"}}
	image := M{"inlineData": M{"mimeType": "image/png", "data": "RA=="}}
	tool := M{"functionCall": M{"id": "call", "name": "lookup", "args": M{}}}
	for _, tc := range []struct {
		parts []M
		want  string
		tools int
	}{
		{nil, msg, 0},
		{[]M{tool}, "", 1},
		{[]M{{"text": "ok"}, image}, "ok![image](data:image/png;base64,RA==)", 0},
		{[]M{{"fileData": M{"fileUri": "gs://sample"}}, {"thought": true, "executableCode": M{"code": "hidden"}}}, "gs://sample", 0},
		{[]M{{"executableCode": M{"code": "print(1)"}}, {"codeExecutionResult": M{"output": "1"}}}, "\n```python\nprint(1)\n```\n\n```\n1\n```\n", 0},
	} {
		for _, stream := range []bool{false, true} {
			w := httptest.NewRecorder()
			o := output{w: w, stream: stream, sse: stream}
			must(t, o.accept(chunk{parts: []M{audio}}))
			if w.Body.Len() != 0 {
				t.Fatal("premature audio hint")
			}
			must(t, o.accept(chunk{parts: tc.parts, reason: "STOP"}))
			must(t, o.complete())
			body := w.Body.String()
			if strings.Contains(body, "QUJD") || strings.Contains(body, "hidden") || !o.skippedAudio {
				t.Fatalf("unexpected media: %s", body)
			}
			var content string
			tools := 0
			for _, line := range strings.Split(body, "\n") {
				line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if line == "" || line == "[DONE]" {
					continue
				}
				var event M
				must(t, json.Unmarshal([]byte(line), &event))
				choice := obj(at(event["choices"], 0))
				message := obj(field(choice, "delta", "message"))
				content += str(message["content"])
				tools += len(arr(message["tool_calls"]))
			}
			if content != tc.want || tools != tc.tools {
				t.Fatalf("stream=%v content=%q, tools=%d", stream, content, tools)
			}
		}
	}
	w := httptest.NewRecorder()
	native := output{w: w, gemini: true}
	must(t, native.accept(chunk{parts: []M{audio}, reason: "STOP"}))
	must(t, native.complete())
	if !strings.Contains(w.Body.String(), "QUJD") || native.skippedAudio {
		t.Fatal("Gemini must keep audio")
	}
}

func TestAnnotationExpansionHasIndependentByteAndCountBudgets(t *testing.T) {
	for _, width := range []int{4, 4096} {
		const n = 2048
		var sources, refs, ids A
		for j := 0; j < 8; j++ {
			sources = append(sources, A{A{"https://example.invalid/" + strconv.Itoa(j) + "/" + strings.Repeat("a", width), "S"}})
			ids = append(ids, j)
		}
		for i := range n {
			refs = append(refs, A{A{0, i, i + 1, "x"}, ids})
		}
		for _, stream := range []bool{false, true} {
			o := output{stream: stream, sse: stream, search: true, w: httptest.NewRecorder()}
			must(t, o.accept(chunk{parts: []M{{"text": strings.Repeat("x", n)}}, grounding: A{nil, sources, refs}}))
			_, a := o.grounding()
			raw, err := json.Marshal(a)
			must(t, err)
			if !o.annotationsTruncated || len(a) == 0 || len(a) > maxAnnotations || len(raw) > maxAnnotationBytes ||
				width == 4 && len(a) != maxAnnotations {
				t.Fatalf("stream=%v: %d citations, %d bytes", stream, len(a), len(raw))
			}
		}
	}
}

func TestMergedPartBounds(t *testing.T) {
	for _, gem := range []bool{false, true} {
		o := output{gemini: gem}
		parts := make([]M, maxMergedResponseParts)
		for i := range parts {
			parts[i] = M{"text": "x", "thought": i%2 == 0}
		}
		full := chunk{parts: parts}
		must(t, o.accept(full))
		more := chunk{parts: []M{{"text": "more"}}}
		must(t, o.accept(more))
		extra := chunk{parts: []M{{"text": "overflow", "thought": true}}}
		if o.accept(extra) == nil {
			t.Fatal("part overflow not rejected")
		}
	}
}
