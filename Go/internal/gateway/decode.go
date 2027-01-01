package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
)

type Usage struct {
	Input    int64 `json:"promptTokenCount"`
	Output   int64 `json:"candidatesTokenCount"`
	Total    int64 `json:"totalTokenCount"`
	Cached   int64 `json:"cachedContentTokenCount,omitempty"`
	Tools    int64 `json:"toolUsePromptTokenCount,omitempty"`
	Thoughts int64 `json:"thoughtsTokenCount,omitempty"`
}

func (u Usage) openai() M {
	return M{"prompt_tokens": tokenSum(u.Input, u.Tools), "completion_tokens": tokenSum(u.Output, u.Thoughts), "total_tokens": u.Total, "completion_tokens_details": M{"reasoning_tokens": u.Thoughts}, "prompt_tokens_details": M{"cached_tokens": u.Cached}}
}
func (u Usage) merge(v Usage) Usage {
	merged := Usage{max(u.Input, v.Input), max(u.Output, v.Output), max(u.Total, v.Total), max(u.Cached, v.Cached), max(u.Tools, v.Tools), max(u.Thoughts, v.Thoughts)}
	// Sparse frames can advance different counters without reporting a new total.
	merged.Total = merged.effectiveTotal()
	return merged
}
func (u Usage) next(v Usage) Usage {
	previous := u.effectiveTotal()
	if previous == 0 {
		return v
	}
	// A total can include modalities not represented in the component fields.
	// Continuations add only fresh output and tool input to that running total.
	u.Total = tokenSum(previous, v.Output, v.Thoughts, v.Tools)
	u.Output = tokenSum(u.Output, v.Output)
	u.Thoughts = tokenSum(u.Thoughts, v.Thoughts)
	u.Tools = tokenSum(u.Tools, v.Tools)
	return u
}
func tokenSum(values ...int64) int64 {
	var sum int64
	for _, v := range values {
		if v > math.MaxInt64-sum {
			return math.MaxInt64
		}
		sum += max(v, 0)
	}
	return sum
}
func (u Usage) effectiveTotal() int64 {
	return max(u.Total, tokenSum(u.Input, u.Output, u.Thoughts, u.Tools))
}

func unpack(m any) M {
	if obj(m) != nil {
		return obj(m)
	}
	fields := M{}
	for _, p := range arr(at(m, 0)) {
		if k, ok := at(p, 0).(string); ok {
			fields[k] = unpackScalar(at(p, 1))
		}
	}
	return fields
}
func unpackScalar(v any) any {
	if arr(v) == nil {
		return v
	}
	if x := at(v, 3); x != nil {
		return truth(x)
	}
	if x := at(v, 1); x != nil {
		return x
	}
	if x := at(v, 2); x != nil {
		return x
	}
	if x := at(v, 4); x != nil {
		return unpack(x)
	}
	if x := at(v, 5); x != nil {
		list := A{}
		for _, i := range arr(at(x, 0)) {
			list = append(list, unpackScalar(i))
		}
		return list
	}
	return nil
}
func decodePart(p any) M {
	m := M{}
	if truth(at(p, 12)) || (at(p, 12) == nil && at(p, 0) == true) {
		m["thought"] = true
	}
	if s := str(at(p, 14)); s != "" {
		m["thoughtSignature"] = s
	}
	switch {
	case at(p, 25, 1) != nil || at(p, 26, 1) != nil:
		index, kind, key := 25, "toolCall", "args"
		if at(p, 25, 1) == nil {
			index, kind, key = 26, "toolResponse", "response"
		}
		x := at(p, index)
		name := str(at(x, 1))
		m[kind] = clean(M{"id": some(str(at(x, 3))), "toolType": strings.ToUpper(name), key: unpack(at(x, 2))})
	case at(p, 2, 1) != nil:
		m["inlineData"] = M{"mimeType": at(p, 2, 0), "data": at(p, 2, 1)}
	case at(p, 6, 1) != nil:
		m["fileData"] = M{"mimeType": at(p, 6, 0), "fileUri": at(p, 6, 1)}
	case at(p, 7, 1) != nil:
		language := "LANGUAGE_UNSPECIFIED"
		if number(at(p, 7, 0)) == 1 {
			language = "PYTHON"
		}
		m["executableCode"] = M{"language": language, "code": at(p, 7, 1)}
	case at(p, 8, 1) != nil:
		m["codeExecutionResult"] = M{"output": at(p, 8, 1), "outcome": map[int64]string{1: "OUTCOME_OK", 2: "OUTCOME_FAILED", 3: "OUTCOME_DEADLINE_EXCEEDED"}[number(at(p, 8, 0))]}
	default:
		for _, i := range []int{10, 3, 11, 4} {
			if name := str(at(p, i, 0)); name != "" {
				k, v := "functionCall", "args"
				if i == 11 || i == 4 {
					k, v = "functionResponse", "response"
				}
				item := clean(M{"name": name, v: unpack(at(p, i, 1)), "id": some(str(at(p, i, 2)))})
				if k == "functionResponse" {
					if x := at(p, i, 3); x != nil {
						item["willContinue"] = truth(x)
					}
					var media A
					for _, part := range arr(at(p, i, 7)) {
						if data, ok := at(part, 0, 1).(string); ok {
							media = append(media, M{"inlineData": M{"mimeType": at(part, 0, 0), "data": data}})
						}
					}
					if len(media) > 0 {
						item["parts"] = media
					}
				}
				m[k] = item
				return m
			}
		}
		if len(arr(p)) == 2 && arr(at(p, 0)) != nil {
			return nil
		}
		if s := str(at(p, 1)); s != "" || len(m) > 0 {
			m["text"] = s
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

type chunk struct {
	metadata                                *wireMetadata
	parts                                   []M
	reason, message, responseID, checkpoint string
	feedback                                M
	usage                                   Usage
	grounding                               A
}

// A signature can arrive alone. Buffer it until the attempt commits content
// or finishes cleanly, so it can never leak into a later retry.
func (c chunk) hasContent() bool {
	return slices.ContainsFunc(c.parts, func(item M) bool {
		return str(item["text"]) != "" || item["toolCall"] != nil || item["toolResponse"] != nil ||
			item["fileData"] != nil || item["inlineData"] != nil || item["executableCode"] != nil || item["codeExecutionResult"] != nil ||
			str(obj(item["functionCall"])["name"]) != "" || str(obj(item["functionResponse"])["name"]) != ""
	})
}

func (c chunk) blocked() bool {
	if c.feedback != nil && c.feedback["blockReason"] != "BLOCK_REASON_UNSPECIFIED" {
		return true
	}
	switch c.reason {
	case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION", "ESCALATION", "MODEL_ARMOR":
		return true
	}
	return false
}

var finishes = []string{"", "STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "OTHER", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "MALFORMED_FUNCTION_CALL", "IMAGE_SAFETY", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS", "IMAGE_PROHIBITED_CONTENT", "IMAGE_OTHER", "NO_IMAGE", "IMAGE_RECITATION", "MISSING_THOUGHT_SIGNATURE", "", "", "", "CONTINUATION"}

func decodeFrame(f A) chunk {
	c := at(f, 0, 0)
	d := chunk{message: str(at(c, 3)), checkpoint: str(at(c, 8)), responseID: str(at(f, 7)), grounding: arr(at(c, 7))}
	for _, p := range arr(at(c, 0, 0)) {
		if m := decodePart(p); m != nil {
			d.parts = append(d.parts, m)
		}
	}
	if i := number(at(c, 1)); i > 0 {
		d.reason = fmt.Sprintf("UNKNOWN_FINISH_REASON_%d", i)
		if i < int64(len(finishes)) && finishes[i] != "" {
			d.reason = finishes[i]
		}
	}
	if code, ok := integer(at(f, 1, 0)); ok && code >= 0 {
		b := []string{"BLOCK_REASON_UNSPECIFIED", "SAFETY", "OTHER", "BLOCKLIST", "PROHIBITED_CONTENT", "IMAGE_SAFETY"}
		var v string
		if code < int64(len(b)) {
			v = b[code]
		} else {
			v = fmt.Sprintf("UNKNOWN_BLOCK_REASON_%d", code)
		}
		d.feedback = clean(M{"blockReason": v, "blockReasonMessage": some(str(at(f, 1, 2)))})
	}
	if ratings := decodeRatings(at(f, 1, 1)); len(ratings) > 0 {
		if d.feedback == nil {
			d.feedback = M{"blockReason": "BLOCK_REASON_UNSPECIFIED"}
		}
		d.feedback["safetyRatings"] = ratings
	}
	u := at(f, 2)
	if at(c, 4) != nil || at(c, 6) != nil || at(u, 4) != nil || at(u, 5) != nil || at(u, 6) != nil || at(u, 8) != nil {
		d.metadata = &wireMetadata{}
		d.metadata.observe(c, u)
	}
	n := func(i int) int64 { return max(0, number(at(u, i))) }
	d.usage = Usage{n(0), n(1), n(2), n(3), n(7), n(9)}
	d.usage.Total = d.usage.effectiveTotal()
	return d
}

var (
	broken          = errors.New("上游在完整返回生成结果前关闭了连接")
	emptyResponse   = errors.New("上游未返回有效的生成结果")
	invalidResponse = errors.New("上游返回了无法解析的响应")
)

// EOF inside an open envelope can be a transport interruption. A complete
// but unexpected reply must not silently use the disconnect policy.
func wireReadError(err error) error {
	var syntax *json.SyntaxError
	if err == nil || errors.As(err, &syntax) {
		return invalidResponse
	}
	return broken
}

func consume(ctx context.Context, r io.Reader, emit func(chunk) error) error {
	// Distinguish a local per-round transfer limit from a peer disconnect.
	limited := &io.LimitedReader{R: r, N: (128 << 20) + 1}
	err := decodeStream(ctx, limited, emit)
	if limited.N == 0 && ctx.Err() == nil {
		return &problem{Code: 502, Kind: "localLimit", Message: "单轮上游响应超过 128 MiB"}
	}
	return err
}

func decodeStream(ctx context.Context, r io.Reader, emit func(chunk) error) error {
	in := bufio.NewReaderSize(r, 32768)
	skipSpace := func() error {
		for {
			b, err := in.ReadByte()
			if err == io.EOF {
				return emptyResponse
			}
			if err != nil {
				return broken
			}
			if b > ' ' {
				return in.UnreadByte()
			}
		}
	}
	if err := skipSpace(); err != nil {
		return err
	}
	if head, _ := in.Peek(4); string(head) == ")]}'" {
		in.Discard(4)
		if err := skipSpace(); err != nil {
			return err
		}
	}
	if head, _ := in.Peek(2); string(head) == "[," {
		raw, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil {
			return broken
		}
		return rpcError(0, string(raw))
	}
	dec := json.NewDecoder(in)
	dec.UseNumber()
	if t, e := dec.Token(); e != nil || t != json.Delim('[') {
		return wireReadError(e)
	}
	sawEnd := false
	var gen *int64
	for dec.More() {
		tok, e := dec.Token()
		if e != nil {
			return wireReadError(e)
		}
		if tok == nil {
			continue
		}
		if _, ok := tok.(json.Number); ok {
			status := A{tok}
			for dec.More() {
				var item any
				if e := dec.Decode(&item); e != nil {
					return wireReadError(e)
				}
				status = append(status, item)
			}
			if t, e := dec.Token(); e != nil || t != json.Delim(']') {
				return wireReadError(e)
			}
			b, _ := json.Marshal(status)
			return rpcError(0, string(b))
		}
		if tok != json.Delim('[') {
			return invalidResponse
		}
		for dec.More() {
			if e = ctx.Err(); e != nil {
				return e
			}
			var frame any
			if e := dec.Decode(&frame); e != nil {
				return wireReadError(e)
			}
			if _, ok := frame.(json.Number); ok {
				rest := A{frame}
				for dec.More() {
					var item any
					if e := dec.Decode(&item); e != nil {
						return wireReadError(e)
					}
					rest = append(rest, item)
				}
				if number(frame) != 0 {
					if t, e := dec.Token(); e != nil || t != json.Delim(']') {
						return wireReadError(e)
					}
					b, _ := json.Marshal(rest)
					return rpcError(0, string(b))
				}
				break
			}
			if arr(frame) == nil {
				return invalidResponse
			}
			part := decodeFrame(arr(frame))
			if arr(at(frame, 4)) != nil {
				id := number(at(frame, 4, 1))
				if gen != nil && id != *gen {
					continue
				}
				if gen == nil {
					if len(part.parts) == 0 && !part.blocked() && part.reason == "" {
						continue
					}
					gen = &id
				}
			}
			if part.reason != "" || part.blocked() {
				sawEnd = true
			}
			if err := emit(part); err != nil {
				return err
			}
		}
		if t, e := dec.Token(); e != nil || t != json.Delim(']') {
			return wireReadError(e)
		}
	}
	if t, e := dec.Token(); e != nil || t != json.Delim(']') {
		return wireReadError(e)
	}
	if _, e := dec.Token(); e != io.EOF {
		return wireReadError(e)
	}
	if !sawEnd {
		return emptyResponse
	}
	return ctx.Err()
}

// Keep only a bounded, optional copy of the raw upstream data. Signing
// material and HTTP authentication headers are not part of this copy.
type upstreamCapture struct {
	clientTools       int // For replay confirmation.
	archive           *captureArchive
	offsets           []cutPoint
	request, response captureBuffer
}

const captureBufferLimit = 2 << 20

type captureBuffer struct {
	bytes.Buffer
	truncated bool
}

func (b *captureBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if remain := captureBufferLimit - b.Len(); n > remain {
		p = p[:remain]
		b.truncated = true
	}
	b.Buffer.Write(p)
	return n, nil
}
func (b *captureBuffer) text() string {
	s := strings.ToValidUTF8(b.String(), "")
	if b.truncated {
		s += "\n…（已截断）"
	}
	return s
}

// Only a fully completed round advances this state. On a recoverable
// failure the same account can resume from that point, never from round 1.
type roundSeries struct {
	blocked            bool
	round              int
	step               int64
	cursor, responseID string
	previous           Usage
	combined           wireMetadata
	seen               map[string]int64
}

func (series *roundSeries) run(ctx context.Context, m Model, wire A, cred signed, send func(A) (*http.Response, error), emit func(chunk) error, event *Event, capture *captureBuffer) error {
	total := m.Total
	requested := number(at(wire, 3, 3))
	if at(wire, 3, 3) == nil {
		requested = m.defaultOutputLimit()
		if requested == 0 {
			requested = 32768
		}
	}
	limit := max(0, min(total, requested))
	step := series.step
	if series.round == 0 {
		step = min(int64(32768), limit)
	}
	cursor := series.cursor
	watch := receiver(ctx)
	for round := series.round + 1; round <= 64; round++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if watch != nil {
			watch.sent.Store(nil)
			if watch.lost() {
				return context.Canceled
			}
		}
		body := append(A(nil), wire...)
		body[4] = cred.proof
		if limit > 0 {
			cfg := append(A(nil), arr(at(body, 3))...)
			cfg = put(put(cfg, 3, step), 45, 1)
			body[3] = cfg
			if len(body) > 10 {
				body[10] = nil
			}
			if cursor != "" {
				body = put(body, 16, cursor)
			}
		}
		if round > 1 && event.Rounds != round-1 {
			event.Rounds = round - 1
			event.addStep(Step{Name: "自动续写", Note: fmt.Sprintf("第 %d 轮", round), OutputLimit: step})
		}
		series.blocked = false
		resp, err := send(body)
		if err != nil {
			return err
		}
		event.Rounds = round - 1
		var input io.Reader = resp.Body
		if capture != nil {
			if capture.Len() > 0 {
				fmt.Fprint(capture, "\n\n")
			}
			if watch != nil {
				input = receiveCapture{src: input, buf: capture, watch: watch}
			} else {
				input = io.TeeReader(input, capture)
			}
		}
		terminal, ck, err := series.readRound(ctx, input, emit, event)
		resp.Body.Close()
		if body, ok := resp.Body.(*monitoredUpstreamBody); ok && body.loginResult != nil {
			var rpc *problem
			if err == nil {
				body.loginResult(http.StatusOK, "")
			} else if errors.As(err, &rpc) && rpc.Code == http.StatusUnauthorized {
				body.loginResult(http.StatusUnauthorized, rpc.Message)
			}
		}
		if err != nil {
			// A stalled response body and an early EOF share the same JSON
			// decoder error, but can have different retry policies.
			if body, ok := resp.Body.(*monitoredUpstreamBody); ok && body.timedOut && errors.Is(err, broken) {
				return context.DeadlineExceeded
			}
			return err
		}
		if !series.blocked && (terminal.reason == "CONTINUATION" || (terminal.reason == "MAX_TOKENS" && step < limit && ck != "")) {
			if limit == 0 || ck == "" {
				return &problem{Code: 502, Kind: "continuation", Message: "上游未返回可用的续写信息"}
			}
			next := min(limit, step+32768)
			if series.seen == nil {
				series.seen = make(map[string]int64)
			}
			if series.seen[ck] == next {
				return &problem{Code: 502, Kind: "continuation", Message: "上游重复返回同一续写标记"}
			}
			series.seen[ck] = next
			series.step, series.cursor, series.responseID = next, ck, terminal.responseID
			series.previous, series.combined, series.round = terminal.usage, *terminal.metadata, round
			cursor = ck
			step = next
			continue
		}
		return emit(terminal)
	}
	return &problem{Code: 502, Kind: "continuation", Message: "长输出已达到续写轮数上限"}
}

// Emit content as it arrives, then return one terminal chunk containing late
// metadata and usage. The caller decides whether a continuation hides it.
func (series *roundSeries) readRound(ctx context.Context, input io.Reader, emit func(chunk) error, event *Event) (terminal chunk, ck string, err error) {
	previous, combined := series.previous, series.combined
	respID := series.responseID
	var roundDetails tokenBreakdown
	var used Usage
	var lengthCheckpoint string
	accepted := series.round > 0
	produced := false
	err = consume(ctx, input, func(c chunk) error {
		// A 200 response may still carry an RPC denial. Wait for actual
		// generation data before counting this account's accepted call.
		if c.blocked() {
			series.blocked = true
			event.Blocked = true
		}
		produced = produced || c.hasContent() || series.blocked
		if !accepted && (len(c.parts) > 0 || c.reason != "" || series.blocked || c.usage.Total > 0 || c.usage.Output > 0) {
			event.charge("")
			accepted = true
		}
		if meta := c.metadata; meta != nil {
			if len(meta.ratings) > 0 {
				combined.ratings = meta.ratings
			}
			n := min(256-len(combined.citations), len(meta.citations))
			combined.citations = append(combined.citations, meta.citations[:n]...)
			roundDetails.merge(meta.details)
			c.metadata = nil
		}
		if respID == "" {
			respID = c.responseID
		}
		c.responseID = respID
		if c.checkpoint != "" {
			ck = c.checkpoint
		}
		used = used.merge(c.usage)
		if used.Total > 0 || used.Output > 0 || used.Thoughts > 0 {
			cumulative := previous.next(used)
			// Charge meaningful prelude usage to this account, but don't
			// mix failed prefixes into a later attempt's timing or usage.
			if produced {
				event.observeUsage(cumulative, event.elapsedMS())
			}
			event.chargedTokens(cumulative)
		}
		if c.feedback != nil && (c.blocked() || !terminal.blocked()) {
			terminal.feedback = c.feedback
		}
		if c.reason != "" || c.blocked() {
			if !terminal.blocked() || c.blocked() {
				// MAX_TOKENS requires a checkpoint on that same frame.
				// CONTINUATION may still use a separate checkpoint.
				lengthCheckpoint = c.checkpoint
				terminal.reason, terminal.message = c.reason, c.message
			}
			c.reason = ""
			c.message = ""
			c.feedback = nil
		}
		c.usage = Usage{}
		if len(c.parts) > 0 || len(c.grounding) > 0 {
			return emit(c)
		}
		return nil
	})
	if err != nil {
		return chunk{}, "", err
	}
	combined.details.appendRound(roundDetails, series.round == 0)
	previous = previous.next(used)
	if terminal.reason == "MAX_TOKENS" {
		ck = lengthCheckpoint
	}
	terminal.metadata = &combined
	terminal.usage = previous
	terminal.responseID = respID
	if terminal.reason == "" && !terminal.blocked() {
		return chunk{}, "", emptyResponse
	}
	return terminal, ck, nil
}
