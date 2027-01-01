package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/tunnel"
	"github.com/google/uuid"
)

func (g *Gateway) publish(v Event) {
	snapshot := v.snapshot()
	g.mu.Lock()
	prior, exists := g.active[v.ID]
	g.active[v.ID] = snapshot
	g.mu.Unlock()
	changes := progressChanged
	if !exists || prior.AccountID != v.AccountID || prior.Usage != v.Usage || prior.Status != v.Status || !slices.Equal(prior.Charges, snapshot.Charges) {
		changes |= callsChanged
	}
	g.store.updates.mark(changes)
}
func (g *Gateway) finish(v Event, raw []byte, res *captureBuffer, up *upstreamCapture, c Config, r *http.Request, w http.ResponseWriter) {
	v.Duration = v.elapsedMS()
	v.Message = sanitize(v.Message)
	v.mark("请求结束", fmt.Sprint(v.Status))
	if v.Diagnosis != "" {
		v.Diagnosis += fmt.Sprintf("\n最终状态 %d · 共 %d 次尝试 · 耗时 %d ms", v.Status, v.Attempts, v.Duration)
	}
	completed := &callArchive{call: v, calls: c.Options.Calls, captures: c.Options.Captures}
	captureBytes := 0
	if c.Options.Captures.Enabled && v.ReplayOf == "" {
		id := up.archive.id
		capt := v
		capt.ID = id
		capt.Capture = v.ID
		capt.Tools = up.clientTools
		capt.archive = up.archive
		data := M{"response": res.text(), "requestHeaders": safeHeaders(r.Header), "responseHeaders": safeHeaders(w.Header())}
		up.populate(data)
		capt.Data = data
		capt.Charges = nil
		capt.Timeline = nil
		capt.Diagnosis = ""
		completed.capture, completed.raw = &capt, raw
		// The encrypted request bodies are already on disk. They count
		// against storage in persist(), not against the writer's RAM budget.
		captureBytes = cap(raw) + len(up.archive.clientPreview) + up.archive.indexBytes() + up.request.Len() + up.response.Len() + res.Len()
		up.archive = nil // The completion owns this file, including on rejected submissions.
	}

	g.archiveCall(completed, captureBytes)
	g.mu.Lock()
	delete(g.active, v.ID)
	g.mu.Unlock()
	g.store.updates.mark(callsChanged)
	if c.SetupPending && v.ReplayOf == "" && v.Status == http.StatusOK && !v.Blocked {
		_ = g.finishSetup()
	}
	if v.Status >= 400 {
		g.logFrom("Request", "WARN", "["+v.ID[:6]+"] "+strconv.Itoa(v.Status)+" "+v.Message)
	}
}

type captureWriter struct {
	http.ResponseWriter
	buf *captureBuffer
}

func (c captureWriter) Write(p []byte) (int, error) { c.buf.Write(p); return c.ResponseWriter.Write(p) }
func (c captureWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

const defaultChatModel = "pg-gemini-3.8-flash"

func authenticate(r *http.Request, keys []Key) Key {
	candidates := []string{r.Header.Get("X-Api-Key"), r.Header.Get("X-Goog-Api-Key"), r.URL.Query().Get("key")}
	auth := strings.Fields(r.Header.Get("Authorization"))
	if len(auth) == 2 && strings.EqualFold(auth[0], "Bearer") {
		candidates = append(candidates, auth[1])
	}
	for _, k := range keys {
		if k.Enabled {
			for _, attempt := range candidates {
				if equal(attempt, k.Value) {
					return k
				}
			}
		}
	}
	return Key{}
}
func listModels(permitted []listedModelEntry, gem bool, q url.Values) (M, error) {
	out := A{}
	if !gem {
		for _, entry := range permitted {
			out = append(out, M{"id": entry.id, "created": 1700000000, "object": "model", "owned_by": "google-aistudio-playground"})
		}
		return M{"object": "list", "data": out}, nil
	}
	size := 50
	var err error
	if raw := q.Get("pageSize"); q.Has("pageSize") {
		size, err = strconv.Atoi(raw)
		if err != nil || size < 1 {
			return nil, fail(400, "Invalid model list pagination parameters")
		}
		size = min(size, 1000)
	}
	if token := q.Get("pageToken"); q.Has("pageToken") {
		found := false
		for i, entry := range permitted {
			if token == entry.id {
				permitted = permitted[i+1:]
				found = true
				break
			}
		}
		if !found {
			return nil, fail(400, "Invalid model list pagination parameters")
		}
	}
	result := M{}
	if len(permitted) > size {
		result["nextPageToken"] = permitted[size-1].id
		permitted = permitted[:size]
	}
	for _, entry := range permitted {
		m := entry.model
		v := M{"name": "models/" + entry.id, "baseModelId": m.Name, "displayName": entry.display, "supportedGenerationMethods": []string{"generateContent", "streamGenerateContent"}}
		if m.Version != "" {
			v["version"] = m.Version
		}
		if m.Input > 0 {
			v["inputTokenLimit"] = m.Input
		}
		if limit := max(m.Total, m.defaultOutputLimit()); limit > 0 {
			v["outputTokenLimit"] = limit
		}
		if m.Description != "" {
			v["description"] = m.Description
		}
		out = append(out, v)
	}
	result["models"] = out
	return result, nil
}

var gemPath = regexp.MustCompile(`^/(?:v1beta/|v1/)?models/([a-zA-Z0-9._-]{1,160}):(generateContent|streamGenerateContent)$`)
var modelName = regexp.MustCompile(`^(?:models/)?[a-zA-Z0-9_.-]{1,160}$`)

// Normalize paths only for recognized API suffixes. Reserved management paths are routed before this step.
func canonicalRoute(path string, compatible bool) string {
	if !compatible {
		return path
	}
	segments := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	n := len(segments)
	if n == 0 {
		return "/"
	}
	switch segments[n-1] {
	case "responses":
		return "/v1/responses"
	case "models", "interactions":
		for i := n - 2; i >= 0; i-- {
			if segments[i] == "v1beta" {
				return "/v1beta/" + segments[n-1]
			}
			if segments[i] == "v1" {
				break
			}
		}
		return "/v1/" + segments[n-1]
	}
	if n >= 2 && segments[n-2] == "chat" && segments[n-1] == "completions" {
		return "/v1/chat/completions"
	}
	if n >= 2 && segments[n-2] == "models" && gemPath.MatchString("/models/"+segments[n-1]) {
		version := "v1beta"
		if n >= 3 && segments[n-3] == "v1" {
			version = "v1"
		}
		return "/" + version + "/models/" + segments[n-1]
	}
	return "/" + strings.Join(segments, "/")
}

func readGenerationBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	size := r.ContentLength
	if size > limit {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	body := http.MaxBytesReader(w, r.Body, limit)
	// The returned bytes are also the client's archived request. Never hand
	// an incomplete upload or a size-limited prefix to the archive writer.
	if size <= 0 {
		data, err := io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		return data, nil
	}
	// Allocate once for large inline media. Still check EOF, including when
	// the declared length exactly matches the limit.
	data := make([]byte, size)
	if _, err := io.ReadFull(body, data); err != nil {
		return nil, err
	}
	var extra [1]byte
	_, err := io.ReadFull(body, extra[:])
	if err == io.EOF {
		return data, nil
	}
	if err == nil {
		err = errors.New("request body longer than Content-Length")
	}
	return nil, err
}

func (g *Gateway) api(s *run, w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	if r.Method == http.MethodGet && r.URL.Path == healthPath {
		// Liveness only. Never load account data or contact the upstream.
		ok := s != nil && s == g.current && g.ctx.Err() == nil
		g.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		if !ok {
			respond(w, http.StatusServiceUnavailable, M{"ok": false})
			return
		}
		respond(w, http.StatusOK, M{"ok": true})
		return
	}
	if s != g.current || g.ctx.Err() != nil {
		g.mu.Unlock()
		respond(w, 503, M{"error": "服务已停止"})
		return
	}
	g.wg.Add(1)
	c := g.config.clone()
	ready := s != nil && s.ready
	hasReplay := g.replay != nil
	g.mu.Unlock()
	defer g.wg.Done()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	path := canonicalRoute(r.URL.Path, c.Options.CompatibleRoutes)
	var target []string
	if strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "/v1beta/") {
		target = gemPath.FindStringSubmatch(path)
	}
	protocol := protocolForRoute(path, target != nil)
	gem := protocol.google()
	if origins := r.Header.Values("Origin"); len(origins) == 1 && strings.TrimSpace(origins[0]) != "" {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Headers", "*, Authorization")
		w.Header().Set("Access-Control-Expose-Headers", "Retry-After")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if r.Method == "OPTIONS" && strings.EqualFold(strings.TrimSpace(r.Header.Get("Access-Control-Request-Private-Network")), "true") {
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
		}
	}
	if r.Method == "OPTIONS" {
		w.WriteHeader(204)
		return
	}
	output := &output{w: w, protocol: protocol, gemini: gem, cache: &g.signatures}
	credential := authenticate(r, c.Keys)
	key := credential.Name
	if key == "" {
		output.reject(fail(401, "Invalid API key"))
		return
	}
	if s == nil {
		output.reject(fail(503, "本地服务已停止"))
		return
	}
	if !ready {
		output.reject(fail(503, "本地服务正在启动，正在加载模型目录。"))
		return
	}
	models, fallback := catalog(c.Accounts)
	if r.Method == "GET" && (strings.TrimSuffix(path, "/") == "/v1/models" || strings.TrimSuffix(path, "/") == "/v1beta/models") {
		if fallback && !slices.ContainsFunc(c.Accounts, eligible) {
			for i := range models {
				models[i].Tier = ""
			}
		}
		entries := buildListedModelEntries(models, c.Options.ModelListing)
		data, e := listModels(entries, gem, r.URL.Query())
		if e != nil {
			p := classify(e)
			respond(w, p.Code, errorBody(gem, p))
			return
		}
		respond(w, 200, data)
		return
	}
	create := target != nil || path == "/v1/chat/completions" || path == "/v1/responses" ||
		path == "/v1/interactions" || path == "/v1beta/interactions"
	if r.Method != "POST" || !create {
		p := fail(404, "Unsupported route: "+r.Method+" "+sanitize(r.URL.EscapedPath()))
		p.Kind = "routing"
		g.control(r, w, c, key, protocol, p.Code, output.clientError(p))
		return
	}
	started := time.Now()
	evt := Event{ID: uuid.NewString(), started: started, Time: started.UnixMilli(), Protocol: protocol.label(), Key: key, KeyID: credential.ID, Launch: g.launch}
	if target != nil {
		evt.Model = target[1]
		evt.Stream = target[2] == "streamGenerateContent"
	}
	evt.Path = sanitize(r.URL.EscapedPath())
	evt.Method = r.Method
	evt.Category = "chat"
	evt.KeyVersion = c.replayGeneration(credential.ID)
	evt.LaunchTime = g.launchTime
	evt.mark("收到请求", r.Method+" "+evt.Path)
	var raw []byte
	var result *captureBuffer
	var up *upstreamCapture
	if c.Options.Captures.Enabled {
		result = &captureBuffer{}
		up = &upstreamCapture{archive: &captureArchive{store: g.store, id: uuid.NewString(), budget: c.Options.Captures.MB << 20}}
		defer func() {
			if up.archive != nil {
				up.archive.close()
			}
		}()
		output.w = captureWriter{w, result}
	}
	defer func() {
		if evt.ReplayOf == "" {
			evt.recordOutput(output)
		}
		if result != nil {
			evt.ResponseCut = result.truncated
		}
		if output.watch != nil && output.watch.detached.Load() {
			evt.mark("客户端断开", "已停止向客户端发送")
			evt.ResponseSaved = evt.Status == 200 && !evt.ResponseCut && evt.ReplayUnavailable == ""
			evt.Status = 499
			if evt.ResponseSaved {
				evt.mark("响应已收全", "")
				evt.Message = "客户端断开后已收全响应"
			} else {
				evt.Message = "客户端已断开，未收全响应"
			}
		}
		if evt.Stream {
			evt.Delivery = "sse"
			if protocol == protocolGemini && !strings.EqualFold(r.URL.Query().Get("alt"), "sse") {
				evt.Delivery = "jsonStream"
			}
		} else {
			evt.Delivery = "sync"
		}
		g.finish(evt, raw, result, up, c, r, w)
		if output.skippedAudio {
			g.logFrom("HTTP", "WARN", "["+evt.ID+"] "+evt.Protocol+" 接口暂不支持音频输出，已略过内联音频。")
		}
		if output.annotationsTruncated {
			g.logFrom("HTTP", "WARN", "["+evt.ID+"] "+evt.Protocol+" 搜索引用超出限制，已省略部分标注。")
		}
	}()
	reject := func(err error) {
		p := classify(err)
		if r.Context().Err() != nil {
			p = fail(499, "客户端已取消请求")
		}
		if c.Paused && evt.ReplayOf == "" {
			p = fail(403, regionMessage)
		} else if s.ctx.Err() != nil && evt.ReplayOf == "" {
			if g.Snapshot().Paused {
				p = fail(403, regionMessage)
			} else {
				p = fail(503, "本地服务已停止")
			}
		}
		evt.Status = p.Code
		evt.ErrorType = or(p.Kind, http.StatusText(p.Code))
		if st := obj(output.clientError(p)["error"]); st != nil {
			evt.ErrorType = or(str(field(st, "status", "code", "type")), evt.ErrorType)
		}
		evt.Message = p.Message
		output.reject(p)
	}
	if c.Paused && !hasReplay {
		reject(fail(403, regionMessage))
		return
	}
	if protocol == protocolInteractions && strings.TrimSpace(r.Header.Get("Api-Revision")) == "2026-05-07" {
		reject(fail(400, "旧版 Interactions 已停用，请升级 SDK 并使用 steps 格式。"))
		return
	}
	var e error
	// Only the API request belongs to this run. Cancelling the listener's
	// base context would also cancel console requests on the shared port.
	parent := r.Context()
	keep := c.Options.KeepReceiving && result != nil
	if keep {
		parent = context.WithoutCancel(parent)
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Minute)
	defer cancel()
	stopped := make(chan struct{})
	runCtx := s.ctx
	if c.Paused {
		// Pausing cancels the upstream context. A pending local response still
		// needs the authenticated request body for model and protocol validation.
		runCtx = s.local
	}
	detach := context.AfterFunc(runCtx, func() {
		defer close(stopped)
		cancel()
		// Unblock a partial upload or a stalled client without touching other connections.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now())
		g.mu.Lock()
		stopping := s != g.current
		g.mu.Unlock()
		if stopping {
			output.setWriteDeadline(rc, time.Now().Add(2*time.Second), true)
		}
	})
	defer func() {
		if !detach() {
			<-stopped
		}
	}()
	raw, e = readGenerationBody(w, r, 32<<20)
	if e != nil {
		var large *http.MaxBytesError
		if errors.As(e, &large) {
			reject(fail(413, "请求体超过 32 MiB"))
		} else if errors.Is(e, tunnel.ErrBusy) {
			reject(fail(503, tunnel.ErrBusy.Error()))
		} else {
			reject(fail(400, "请求体不完整"))
		}
		return
	}
	var req M
	if decodeProtocolJSON(raw, &req) != nil || req == nil {
		reject(fail(400, "Invalid JSON body"))
		return
	}
	if target == nil {
		evt.Model = strings.TrimSpace(str(req["model"]))
		if evt.Model == "" && protocol == protocolChat {
			evt.Model = defaultChatModel
		}
		evt.Stream = truth(req["stream"])
	}
	if protocol.stateless() {
		if e = validateStatelessRequest(protocol, req); e != nil {
			reject(e)
			return
		}
	}
	if !modelName.MatchString(evt.Model) {
		evt.Model = ""
		reject(fail(400, "请指定有效的模型名称"))
		return
	}
	selected := resolveRequest(models, evt.Model)
	m, level := selected.model, selected.level
	if m.Name == "" {
		reject(&problem{Code: 404, Kind: "model_not_found", Message: "Unknown model: " + evt.Model})
		return
	}
	evt.Model = selected.display
	evt.Upstream = m.Name
	// Generate an ID once per client request, including across upstream retries.
	switch protocol {
	case protocolChat:
		output.id = "chatcmpl-" + secret(12)
	case protocolResponses:
		output.id = "resp_" + secret(12)
	case protocolInteractions:
		output.id = "interaction_" + secret(12)
	}
	output.model = evt.Model
	output.upstream = m.Name
	output.created = evt.Time / 1000
	output.stream = evt.Stream
	output.sse = protocol.sse(evt.Stream, r.URL.Query().Get("alt"))
	output.includeUsage = obj(req["stream_options"])["include_usage"] != false
	if protocol.stateless() {
		output.responseOptions(req)
	}
	var recovery argumentRecovery
	intermediate, e := protocol.prepare(selected, req, &recovery)
	if recovery.repaired+recovery.discarded > 0 {
		g.logFrom("Request", "DEBUG", fmt.Sprintf("[%s] 历史工具参数已修复 %d 组，回退为空对象 %d 组", evt.ID, recovery.repaired, recovery.discarded))
	}
	if e != nil {
		reject(e)
		return
	}
	encoded, e := encodeIntermediate(intermediate, m, level, protocol != protocolChat, &g.signatures)
	if !c.Options.Captures.Enabled {
		raw = nil
	}
	_ = r.Body.Close()
	if e != nil {
		reject(e)
		return
	}
	evt.resolveWire(encoded, m)
	output.configureCitations(encoded.wire)
	evt.Delivery = "sync"
	if evt.Stream {
		evt.Delivery = "sse"
		if !output.sse {
			evt.Delivery = "jsonStream"
		}
	}
	if err := r.Context().Err(); err != nil {
		reject(err)
		return
	}
	if handled, err := g.claimReplay(r.Context(), s, &evt, output); handled {
		if err != nil {
			reject(err)
		} else {
			evt.Status = 200
		}
		return
	}
	if c.Paused {
		reject(fail(403, regionMessage))
		return
	}
	// Reserve extra encoder capacity only when staging frees the original
	// body and its size is a good predictor of the media-heavy wire request.
	if up == nil || encoded.inlineBytes > len(raw) || len(raw)-encoded.inlineBytes > 32<<10 {
		encoded.inlineBytes = 0
	}
	// A replay never creates another capture. Once ruled out, stage the
	// original bytes before waiting on upstream and keep only the preview.
	if up != nil && len(raw) > requestPreviewBytes {
		up.archive.clientPreview = up.archive.record(0, raw)
		raw = nil
	}
	if keep {
		// traceSend already counts the staged chunks in archive.size.
		budget := up.archive.budget - len(raw) - len(up.archive.clientPreview)
		watch := &responseReceiver{g: g, run: s, id: evt.ID, cancel: cancel, downstream: r.Context(), budget: budget}
		output.watch = watch
		ctx = context.WithValue(ctx, receiverKey{}, watch)
		watch.stopWatch = context.AfterFunc(r.Context(), func() { watch.disconnect() })
		defer func() { watch.stopWatch(); watch.close() }()
		if r.Context().Err() != nil {
			reject(r.Context().Err())
			return
		}
	}
	chunks := make(chan chunk)
	end := make(chan error, 1)
	go func() {
		end <- g.invoke(ctx, s, m, encoded, &evt, up, func(ch chunk) error {
			select {
			case chunks <- ch:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	beats := newHeartbeat(output.stream, fromTunnel(r), c.Options)
	defer beats.stop()
	// Count every tool call for replay confirmation, including completed calls.
	accept := func(part chunk) error {
		if up != nil {
			for _, p := range part.parts {
				if obj(p["functionCall"]) != nil {
					up.clientTools++
				}
			}
		}
		if output.watch != nil && !output.stream && len(part.parts) > 0 {
			if err := output.watch.buffered(part.parts, protocol); err != nil {
				return err
			}
		}
		return output.accept(part)
	}
	// A committed SSE stream can still fail while validating or merging
	// content. Keep that typed error for the terminal event and call history.
	rejectOutput := func(err error) {
		var failure *problem
		if !errors.As(err, &failure) && output.started {
			err = fail(499, "客户端已断开")
		}
		reject(err)
	}
	for {
		select {
		case ch := <-chunks:
			before := output.frames
			e = accept(ch)
			if output.frames != before {
				beats.afterFrame()
			}
		case <-beats.next:
			e = beats.send(output)
		case e = <-end:
			if e == nil {
				e = ctx.Err()
			}
			if e != nil {
				reject(e)
				return
			}
			if e = output.complete(); e != nil {
				rejectOutput(e)
				return
			}
			output.rememberSignatures()
			evt.Status = 200
			return
		case <-ctx.Done():
			// A gateway deadline is not a downstream write failure. Even if
			// heartbeats committed 200, the client can still receive an error.
			<-end
			reject(ctx.Err())
			return
		}
		if e != nil {
			cancel()
			<-end
			rejectOutput(e)
			return
		}
	}
}
