package gateway

import (
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// Helpers for the array-based MakerSuite transport. Keep user-owned JSON
// (tool arguments, property names and results) opaque during alias handling.
func keys(m M) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func some(s string) any {
	if s == "" {
		return nil
	}
	return s
}
func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func nonempty(a A) any {
	if len(a) == 0 {
		return nil
	}
	return a
}

// A nil result signals overflow. A genuine JSON null has its own wire value [0].
func structured(m M, depth int) A {
	pairs := A{}
	for _, k := range keys(m) {
		value := scalar(m[k], depth+1)
		if value == nil {
			return nil
		}
		pairs = append(pairs, A{k, value})
	}
	return A{pairs}
}
func scalar(v any, depth int) A {
	if depth >= 64 {
		return nil
	}
	switch val := v.(type) {
	case nil:
		return A{0}
	case string:
		return array(2, val)
	case bool:
		return array(3, val)
	case M:
		nested := structured(val, depth)
		if nested == nil {
			return nil
		}
		return array(4, nested)
	case A:
		items := A{}
		for _, x := range val {
			item := scalar(x, depth+1)
			if item == nil {
				return nil
			}
			items = append(items, item)
		}
		return array(5, A{items})
	default:
		return array(1, v)
	}
}

const unsupportedFileURIMessage = "不支持通过 file_data 传入外部链接或文件 URI，请改用 inline_data（Base64）传入"

func isSupportedFileURI(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "youtube.com", "www.youtube.com", "m.youtube.com", "youtu.be":
		return u.Path != "" && u.Path != "/"
	default:
		return false
	}
}

func media(m M) A { return A{str(field(m, "mimeType", "mime_type")), m["data"]} }

// AI Studio can't reuse Vertex signatures. Treat them as missing before tool-call fallback.
func studioThoughtSignature(s string) string {
	if trimmed := strings.TrimSpace(s); trimmed == "" || strings.HasPrefix(trimmed, "AY89") {
		return ""
	}
	return s
}

func openAIThoughtSignature(call M) string {
	google := obj(obj(call["extra_content"])["google"])
	if google == nil {
		google = obj(obj(call["extraContent"])["google"])
	}
	for _, source := range []M{google, call} {
		for _, key := range []string{"thought_signature", "thoughtSignature"} {
			if sig, ok := source[key].(string); ok {
				return strings.TrimSpace(sig)
			}
		}
	}
	return ""
}

func encodePart(m M, model Model) (A, error) {
	a := A{}
	switch {
	case field(m, "inlineData", "inline_data") != nil:
		a = put(a, 2, media(obj(field(m, "inlineData", "inline_data"))))
	case field(m, "fileData", "file_data") != nil:
		x := obj(field(m, "fileData", "file_data"))
		uri := strings.TrimSpace(str(field(x, "fileUri", "file_uri")))
		if !isSupportedFileURI(uri) {
			return nil, fail(400, unsupportedFileURIMessage)
		}
		a = put(a, 6, A{"video/*", uri})
	case field(m, "toolCall", "tool_call", "toolResponse", "tool_response") != nil:
		x := obj(field(m, "toolCall", "tool_call"))
		index, payload := 25, "args"
		if x == nil {
			x = obj(field(m, "toolResponse", "tool_response"))
			index, payload = 26, "response"
		}
		name := str(field(x, "toolName", "tool_name"))
		if name == "" {
			name = strings.ToLower(str(field(x, "toolType", "tool_type")))
		}
		if name != "" {
			data := structured(obj(x[payload]), 0)
			if data == nil {
				return nil, fail(400, "Tool data is nested too deeply")
			}
			a = put(a, index, array(1, name, 2, data, 3, some(str(x["id"]))))
		}
	case field(m, "functionCall", "function_call") != nil:
		x := obj(field(m, "functionCall", "function_call"))
		args := structured(obj(x["args"]), 0)
		if args == nil {
			return nil, fail(400, "Tool data is nested too deeply")
		}
		a = put(a, 10, array(0, x["name"], 1, args, 2, some(str(x["id"]))))
	case field(m, "functionResponse", "function_response") != nil:
		x := obj(field(m, "functionResponse", "function_response"))
		var items A
		for _, p := range arr(x["parts"]) {
			pm := obj(p)
			if field(pm, "fileData", "file_data") != nil {
				return nil, fail(400, unsupportedFileURIMessage)
			}
			if inline := obj(field(pm, "inlineData", "inline_data")); inline != nil {
				items = append(items, A{media(inline)})
			}
		}
		var continuing any
		if v, ok := field(x, "willContinue", "will_continue").(bool); ok {
			continuing = 0
			if v {
				continuing = 1
			}
		}
		response := structured(obj(x["response"]), 0)
		if response == nil {
			return nil, fail(400, "Tool data is nested too deeply")
		}
		a = put(a, 11, array(0, x["name"], 1, response, 2, some(str(x["id"])), 3, continuing, 7, nonempty(items)))
	case field(m, "executableCode", "executable_code") != nil:
		x := obj(field(m, "executableCode", "executable_code"))
		lang := 0
		if strings.EqualFold(strings.TrimSpace(str(x["language"])), "PYTHON") {
			lang = 1
		}
		a = put(a, 7, A{lang, str(x["code"])})
	case field(m, "codeExecutionResult", "code_execution_result") != nil:
		x := obj(field(m, "codeExecutionResult", "code_execution_result"))
		outcome := strings.ToUpper(strings.TrimSpace(str(x["outcome"])))
		code := slices.Index([]string{"", "OUTCOME_OK", "OUTCOME_FAILED", "OUTCOME_DEADLINE_EXCEEDED"}, outcome)
		a = put(a, 8, A{max(1, code), str(x["output"])})
	default:
		a = put(a, 1, m["text"])
	}
	if at(a, 2) != nil || at(a, 6) != nil {
		a = encodeMediaOptions(a, m, model)
	}
	if truth(m["thought"]) {
		a = put(a, 12, 1)
	}
	sig := studioThoughtSignature(str(field(m, "thoughtSignature", "thought_signature")))
	return put(a, 14, some(sig)), nil
}
func mediaResolution(v any, perPart bool) any {
	if x := obj(v); x != nil {
		v = x["level"]
	}
	if n, ok := integer(v); ok && (n >= 0 && n <= 3 || perPart && n == 4) {
		return n
	}
	switch strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(str(v))), "MEDIA_RESOLUTION_") {
	case "UNSPECIFIED":
		return 0
	case "LOW":
		return 1
	case "MEDIUM":
		return 2
	case "HIGH":
		return 3
	case "ULTRA_HIGH":
		if perPart {
			return 4
		}
	}
	return nil
}

func mediaNumber(v any) (float64, bool) {
	n, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(fmt.Sprint(v)), "s"), 64)
	return n, err == nil && n >= 0 && n < 1e12
}

func mediaOffsets(m M, video bool) any {
	var a A
	for i, k := range []string{"startOffset", "endOffset"} {
		v, ok := mediaNumber(field(m, k, []string{"start_offset", "end_offset"}[i]))
		if !ok || (i == 1 && v == 0) {
			continue
		}
		if video {
			a = put(a, i, A{int64(math.Round(v))})
		} else {
			sec := int64(v)
			ns := int64(math.Round((v - float64(sec)) * 1e9))
			if ns >= 1e9 {
				sec++
				ns = 0
			}
			d := A{sec}
			if ns > 0 {
				d = append(d, ns)
			}
			a = put(a, i, d)
		}
	}
	if fps, ok := mediaNumber(m["fps"]); video && ok && fps > 0 {
		a = put(a, 2, fps)
	}
	return nonempty(a)
}

func encodeMediaOptions(a A, p M, m Model) A {
	if m.supportsCapability(108) {
		if v := mediaResolution(field(p, "mediaResolution", "media_resolution"), true); number(v) > 0 {
			a = put(a, 19, A{v})
		}
	}
	v := field(p, "videoMetadata", "video_metadata")
	if v == nil {
		v = field(obj(field(p, "inlineData", "inline_data", "fileData", "file_data")), "videoMetadata", "video_metadata")
	}
	if v != nil {
		return put(a, 15, mediaOffsets(obj(v), true))
	}
	if !m.supportsCapability(110) {
		return a
	}
	for i, k := range []string{"documentMetadata", "spreadsheetMetadata", "audioMetadata"} {
		d := obj(field(p, k, []string{"document_metadata", "spreadsheet_metadata", "audio_metadata"}[i]))
		if d == nil {
			continue
		}
		if i == 2 {
			return put(a, 46, mediaOffsets(d, false))
		}
		var fields, layers A
		names := []string{"", "PAGE_IMAGE", "PAGE_TEXT"}
		if i == 0 {
			if n := number(field(d, "startPage", "start_page")); n > 0 {
				fields = put(fields, 0, n)
			}
			if n := number(field(d, "endPage", "end_page")); n > 0 {
				fields = put(fields, 1, n)
			}
		} else {
			names = []string{"", "DATA", "FORMULAS", "VISUAL"}
			fields = put(fields, 0, some(strings.TrimSpace(str(field(d, "visibleCells", "visible_cells")))))
			if n := number(field(d, "sheetIndex", "sheet_index")); n > 0 {
				fields = put(fields, 1, n)
			}
		}
		for _, x := range arr(field(d, "contentLayers", "content_layers")) {
			code := slices.Index(names, strings.ToUpper(str(x)))
			if code > 0 {
				layers = append(layers, code)
			}
		}
		return put(a, 44+i, nonempty(put(fields, 2, nonempty(layers))))
	}
	return a
}

func encodeContent(m M, model Model) (any, error) {
	parts := A{}
	for _, p := range arr(m["parts"]) {
		x, err := encodePart(obj(p), model)
		if err != nil {
			return nil, err
		}
		if len(x) > 0 {
			parts = append(parts, x)
		}
	}
	if len(parts) == 0 {
		return nil, nil
	}
	return A{parts, or(strings.TrimSpace(str(m["role"])), "user")}, nil
}

const (
	codeExecutionSlot        = 0
	functionDeclarationsSlot = 1
	googleSearchSlot         = 3
	urlContextSlot           = 7
	googleMapsSlot           = 10
)

var builtinTools = [...]struct {
	name, alias string
	slot        int
}{
	{"codeExecution", "code_execution", codeExecutionSlot},
	{"googleSearch", "google_search", googleSearchSlot},
	{"googleMaps", "google_maps", googleMapsSlot},
	{"urlContext", "url_context", urlContextSlot},
}

func tools(list A, config M) (any, error) {
	hasSearch := false
	funcs := A{}
	out := A{}
	cfg := obj(field(config, "functionCallingConfig", "function_calling_config"))
	disabled := strings.EqualFold(strings.TrimSpace(str(cfg["mode"])), "NONE")
	allowed := map[string]bool{}
	for _, v := range arr(field(cfg, "allowedFunctionNames", "allowed_function_names")) {
		allowed[strings.TrimSpace(str(v))] = true
	}
	for _, raw := range list {
		t := obj(raw)
		for _, tool := range builtinTools {
			if field(t, tool.name, tool.alias) == nil {
				continue
			}
			data := A{}
			if tool.slot == googleSearchSlot {
				if hasSearch {
					continue
				}
				hasSearch = true
				data = array(1, A{A{}})
			}
			out = append(out, array(tool.slot, data))
		}
		for _, fn := range arr(field(t, "functionDeclarations", "function_declarations")) {
			m := obj(fn)
			name := strings.TrimSpace(str(m["name"]))
			if name == "" || disabled || len(allowed) > 0 && !allowed[name] {
				continue
			}
			params, err := encodeSchema(obj(toolParameters(m)), true)
			if err != nil {
				return nil, err
			}
			funcs = append(funcs, array(0, name, 1, some(str(m["description"])), 2, params))
		}
	}
	if len(funcs) > 0 {
		out = append(out, array(functionDeclarationsSlot, funcs))
	}
	return nonempty(out), nil
}

var localSearchZone = sync.OnceValue(systemSearchZone)

// Normalize protobuf numeric strings before encoding. Non-numeric JSON must
// never occupy a number slot in the outgoing request.
func configNumber(value any) (float64, bool) {
	switch n := value.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case string, json.Number:
	default:
		return 0, false
	}
	raw := strings.TrimSpace(fmt.Sprint(value))
	if !json.Valid([]byte(raw)) {
		return 0, false
	}
	n, err := strconv.ParseFloat(raw, 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}

func configInteger(value any) (int, bool) {
	n, ok := configNumber(value)
	return int(n), ok && n == math.Trunc(n) && n >= math.MinInt32 && n <= math.MaxInt32
}

func generationConfig(cfg M, m Model, thought A) (A, error) {
	// Match the Playground's initial settings without overriding explicit zeros.
	sampling := func(request any, live *float64, fallback float64) any {
		if n, ok := configNumber(request); ok {
			// Preserve typed numbers supplied by native clients.
			if _, isText := request.(string); isText {
				return n
			}
			return request
		}
		if live != nil {
			return *live
		}
		return fallback
	}
	var limit any
	if n, ok := configInteger(field(cfg, "maxOutputTokens", "max_output_tokens")); ok {
		limit = n
	} else if n := m.defaultOutputLimit(); n > 0 {
		limit = n
	}
	topK, ok := configInteger(field(cfg, "topK", "top_k"))
	if !ok {
		topK = 64
		if m.DefaultTopK != nil {
			topK = int(*m.DefaultTopK)
		}
	}
	var topKSlot any
	if topK != 0 {
		topKSlot = topK
	}
	mime := field(cfg, "responseMimeType", "response_mime_type")
	var outputSchema any
	if str(mime) == "application/json" {
		var err error
		outputSchema, err = schema(obj(field(cfg, "responseSchema", "response_schema", "responseJsonSchema", "response_json_schema")))
		if err != nil {
			return nil, err
		}
	}
	var stops A
	for _, v := range arr(field(cfg, "stopSequences", "stop_sequences")) {
		if stop := str(v); stop != "" {
			stops = append(stops, stop)
		}
	}
	return array(
		1, nonempty(stops),
		3, limit,
		4, sampling(cfg["temperature"], m.DefaultTemperature, 1),
		5, sampling(field(cfg, "topP", "top_p"), m.DefaultTopP, 0.95),
		6, topKSlot, 7, mime, 8, outputSchema, 16, thought,
	), nil
}

// Inspect the filtered tools. A disabled or excluded declaration must not
// turn a search-only request into a mixed invocation.
func encodeToolConfig(encoded A, cfg M) any {
	var grouped, builtin, search bool
	for _, tool := range encoded {
		grouped = grouped || at(tool, functionDeclarationsSlot) != nil || at(tool, googleMapsSlot) != nil
		search = search || at(tool, googleSearchSlot) != nil
		builtin = builtin || at(tool, codeExecutionSlot) != nil || search || at(tool, urlContextSlot) != nil
	}
	var result A
	if search {
		zone := str(field(obj(field(cfg, "retrievalConfig", "retrieval_config")), "timeZone", "time_zone"))
		if zone == "" {
			zone = localSearchZone()
		}
		if zone != "" && zone != "Local" {
			result = put(result, 0, array(2, zone))
		}
	}
	if grouped && builtin || truth(field(cfg, "includeServerSideToolInvocations", "include_server_side_tool_invocations")) {
		result = put(result, 2, 1)
	}
	return nonempty(result)
}

func thinking(config M, model Model, suffix string, gemini bool) (A, error) {
	level := strings.ToLower(strings.TrimSpace(str(field(config, "thinkingLevel", "thinking_level"))))
	budget := field(config, "thinkingBudget", "thinking_budget")
	includeValue := field(config, "includeThoughts", "include_thoughts")
	include := includeValue != false && includeValue != "false"
	effort := strings.ToLower(strings.TrimSpace(str(config["reasoning_effort"])))
	if explicit := obj(config["thinking"]); !gemini && explicit != nil {
		switch strings.ToLower(strings.TrimSpace(str(explicit["type"]))) {
		case "disabled":
			level, budget = "none", nil
		case "enabled":
			level, budget = "", field(explicit, "budget_tokens", "budgetTokens")
			if budget == nil {
				if len(model.Levels) > 0 {
					level = "high"
				} else {
					budget = 1024
				}
			}
		case "adaptive":
			level, budget = or(effort, "high"), nil
		default:
			// A future explicit control must not unexpectedly enable a second,
			// legacy control supplied as a fallback by the client.
			level, budget, effort = "", nil, ""
		}
	}
	// Preserve the model suffix override. A native zero budget means disabled;
	// on OpenAI the explicit level takes precedence, then budget, then effort.
	if suffix != "" {
		level, budget = suffix, nil
	} else if budget != nil {
		n, ok := configInteger(budget)
		if !ok || n < -1 {
			return nil, fail(400, "thinkingBudget 必须是大于或等于 -1 的整数")
		}
		if !gemini && level != "" {
			budget = nil
		} else {
			budget = int64(n)
			if n == 0 {
				level = "none"
			}
		}
	} else if level == "" {
		level = effort
	}
	if !slices.Contains(levels, level) && level != "none" && level != "max" {
		level = ""
	}
	if n, ok := integer(budget); ok && level == "" && len(model.Levels) > 0 && model.supportsCapability(52) && !model.supportsCapability(35) {
		level = model.thinkingLevelForBudget(n)
		budget = nil
	}
	if level == "" && budget == nil {
		level = model.defaultThinkingLevel()
	}
	if level == "max" {
		if len(model.Levels) > 0 {
			level = model.Levels[len(model.Levels)-1]
		} else {
			level = "xhigh"
		}
	}
	if level == "none" && len(model.Levels) > 0 {
		level = model.Levels[0]
	}
	var encoded any
	if i := slices.Index(levels, level); i >= 0 && len(model.Levels) > 0 {
		closest, dist := 0, 10
		for _, s := range model.Levels {
			j := slices.Index(levels, s)
			if j < 0 {
				continue
			}
			if delta := max(i-j, j-i); delta < dist {
				closest, dist = j, delta
			}
		}
		encoded = generateLevelCodes[closest]
		budget = nil
	} else if level == "none" {
		budget = 0
		include = false
	} else if budget == nil && i >= 0 {
		budget = []int{1, 1024, 16000, 32000, 32000}[i]
	}
	mode := 0
	if include {
		mode = 1
	}
	return array(0, mode, 1, budget, 3, encoded), nil
}

func requiresFunctionCallSignature(m Model) bool {
	lower := strings.ToLower(strings.TrimSpace(m.Name))
	if !strings.HasPrefix(lower, "gemini-") {
		return false
	}
	if strings.HasPrefix(lower, "gemini-3") || strings.HasPrefix(lower, "gemini-4") || lower == "gemini-helium" || strings.HasPrefix(lower, "gemini-helium-") {
		return true
	}
	if strings.HasPrefix(lower, "gemini-1") || strings.HasPrefix(lower, "gemini-2") || strings.HasPrefix(lower, "gemini-omni") {
		return false
	}
	if m.Levels != nil {
		return len(m.Levels) > 0
	}
	return true
}

type signatures struct {
	mu            sync.Mutex
	items         map[string]*list.Element
	recent        list.List
	retainedBytes int
	byteLimit     int
}

type signatureEntry struct {
	key, value string
	until      time.Time
}

// Caller holds c.mu.
func (c *signatures) remove(e *list.Element) {
	v := c.recent.Remove(e).(signatureEntry)
	delete(c.items, v.key)
	c.retainedBytes -= len(v.value)
}

func (c *signatures) store(model, id, signature string) {
	if signature != "" && id != "" {
		c.storeKey(model+"\n"+id, signature)
	}
}

func (c *signatures) storeKey(key, signature string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[string]*list.Element)
		if c.byteLimit == 0 {
			c.byteLimit = 32 << 20
		}
	}
	if old := c.items[key]; old != nil {
		c.remove(old)
	}
	c.items[key] = c.recent.PushFront(signatureEntry{key: key, value: signature, until: time.Now().Add(2 * time.Hour)})
	c.retainedBytes += len(signature)
	// Keep the newest signature intact even if it alone exceeds the soft limit.
	for len(c.items) > 1 && (len(c.items) > 512 || c.retainedBytes > c.byteLimit) {
		c.remove(c.recent.Back())
	}
}

func (c *signatures) get(model, id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.items[model+"\n"+id]
	if e == nil {
		return ""
	}
	v := e.Value.(signatureEntry)
	if !time.Now().Before(v.until) {
		c.remove(e)
		return ""
	}
	c.recent.MoveToFront(e)
	return v.value
}

func encode(req M, m Model, suffix string, gemini bool, cache *signatures) (A, string, string, error) {
	intermediate, err := prepareIntermediateGemini(req, gemini, nil)
	if err != nil {
		return nil, "", "", err
	}
	encoded, err := encodeIntermediate(intermediate, m, suffix, gemini, cache)
	return encoded.wire, encoded.digest, encoded.sample, err
}

type encodedRequest struct {
	wire           A
	digest, sample string
	imageInput     bool
	inlineBytes    int
}

func encodeIntermediate(req M, m Model, suffix string, gemini bool, cache *signatures) (encodedRequest, error) {
	turns := arr(req["contents"])
	contents := make(A, 0, len(turns))
	var imageInput bool
	var inlineBytes int
	var scratch []byte
	lastUser := -1
	var sample string
	hash := sha256.New()
	first := true
	for _, raw := range turns {
		c, err := encodeContent(obj(raw), m)
		if err != nil {
			return encodedRequest{}, err
		}
		if c == nil {
			continue
		}
		contents = append(contents, c)
		user := at(c, 1) == "user"
		tool := false
		for _, p := range arr(at(c, 0)) {
			if at(p, 11) != nil {
				tool = true
			}
			text := str(at(p, 1))
			if user {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					sample = trimmed
				}
			}
			if inline := at(p, 2); inline != nil {
				imageInput = imageInput || strings.HasPrefix(str(at(inline, 0)), "image/")
				text = str(at(inline, 1))
				inlineBytes += len(text)
			} else if code := at(p, 5); code != nil {
				text = str(at(code, 0))
			} else if file := at(p, 6); file != nil {
				imageInput = imageInput || strings.HasPrefix(str(at(file, 0)), "image/")
			}
			// Preserve one space between parts (including empty ones). Reuse a
			// bounded buffer instead of copying a whole base64 string to []byte.
			if !first {
				hash.Write([]byte(" "))
			}
			first = false
			// Small, non-escaping string conversions fit on the Go stack.
			if len(text) <= 32 {
				hash.Write([]byte(text))
				continue
			}
			for len(text) > 0 {
				n := min(len(text), 16<<10)
				scratch = append(scratch[:0], text[:n]...)
				hash.Write(scratch)
				text = text[n:]
			}
		}
		if user && !tool {
			lastUser = len(contents) - 1
		}
	}
	if len(contents) == 0 {
		return encodedRequest{}, fail(400, "没有有效的对话内容")
	}
	for i, c := range contents {
		parts := arr(at(c, 0))
		firstCall := true
		for k, p := range parts {
			if at(p, 10) == nil {
				continue
			}
			if str(at(p, 14)) == "" {
				sig := studioThoughtSignature(cache.get(m.Name, str(at(p, 10, 2))))
				if sig == "" && firstCall && i > lastUser && requiresFunctionCallSignature(m) {
					sig = "context_engineering_is_the_way_to_go"
				}
				if sig != "" {
					parts[k] = put(arr(p), 14, sig)
				}
			}
			firstCall = false
		}
	}
	var safety A
	for _, v := range arr(field(req, "safetySettings", "safety_settings")) {
		f := obj(v)
		category := strings.ToUpper(strings.TrimSpace(str(f["category"])))
		threshold := strings.ToUpper(strings.TrimSpace(str(f["threshold"])))
		cat := slices.Index([]string{"HARASSMENT", "HATE_SPEECH", "SEXUALLY_EXPLICIT", "DANGEROUS_CONTENT"}, strings.TrimPrefix(category, "HARM_CATEGORY_"))
		thr := slices.Index([]string{"BLOCK_LOW_AND_ABOVE", "BLOCK_MEDIUM_AND_ABOVE", "BLOCK_ONLY_HIGH", "BLOCK_NONE", "OFF"}, threshold)
		if cat >= 0 && thr >= 0 {
			safety = append(safety, array(2, cat+7, 3, thr+1))
		}
	}
	cfg := obj(field(req, "generationConfig", "generation_config"))
	thought, err := thinking(obj(field(cfg, "thinkingConfig", "thinking_config")), m, suffix, gemini)
	if err != nil {
		return encodedRequest{}, err
	}
	conf, err := generationConfig(cfg, m, thought)
	if err != nil {
		return encodedRequest{}, err
	}
	var image, text, audio bool
	for _, raw := range arr(field(cfg, "responseModalities", "response_modalities")) {
		switch strings.ToUpper(strings.TrimSpace(str(raw))) {
		case "AUDIO":
			audio = true
		case "IMAGE":
			image = true
		case "TEXT":
			text = true
		}
	}
	if image {
		modality := A{2}
		if text {
			modality = append(modality, 1)
		}
		conf = put(conf, 14, modality)
	}
	// The web client sets config field 14 for capability 18 on non-audio requests.
	if m.supportsCapability(18) && !audio {
		conf = put(conf, 13, 1)
	}
	conf = put(conf, 17, mediaResolution(field(cfg, "mediaResolution", "media_resolution"), false))
	systemContent, err := encodeContent(obj(field(req, "systemInstruction", "system_instruction")), m)
	if err != nil {
		return encodedRequest{}, err
	}
	toolConfig := obj(field(req, "toolConfig", "tool_config"))
	encodedTools, err := tools(arr(req["tools"]), toolConfig)
	if err != nil {
		return encodedRequest{}, err
	}
	// A gateway has no browser tab to own a chain. Never carry IDs between unrelated requests.
	previous := strings.TrimSpace(str(field(req, "previousResponseId", "previous_response_id")))
	wire := array(0, "models/"+m.Name, 1, contents, 2, nonempty(safety), 3, conf, 5, systemContent,
		6, encodedTools, 11, some(previous), 13, encodeToolConfig(arr(encodedTools), toolConfig))
	// Reserve the proof slot, without opting this single-output API into side-by-side responses.
	if len(wire) < 5 {
		wire = append(wire, nil)
	}
	size := 0
	for i, r := range sample {
		size += utf16.RuneLen(r)
		if size > 256 {
			sample = sample[:i]
			break
		}
	}
	return encodedRequest{wire: wire, digest: fmt.Sprintf("%x", hash.Sum(nil)), sample: sample, imageInput: imageInput, inlineBytes: inlineBytes}, nil
}
