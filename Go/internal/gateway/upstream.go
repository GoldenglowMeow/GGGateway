package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
	"github.com/GoldenglowMeow/GGGateway/shared"
)

const studio = browser.StudioOrigin
const rpcBase = "https://alkalimakersuite-pa.clients6.google.com/$rpc/google.internal.alkali.applications.makersuite.v1.MakerSuiteService"
const challengeURL = "https://waa-pa.clients6.google.com/$rpc/google.internal.waa.v1.Waa/Create"
const regionMessage = "Google AI Studio 不支持当前出口 IP 所在地区。上游调用已暂停，请检查出口网络后在「概览」恢复调用。"

type quotaViolation struct {
	model, metric string
	until         int64
}

// Never transfer a daily limit from a different model in the same response.
func dailyViolations(details A) []quotaViolation {
	var limits []quotaViolation
	for _, detail := range details {
		if !strings.HasSuffix(str(at(detail, 0)), "GeminiApiErrorDetails") {
			continue
		}
		slots := arr(at(detail, 1))
		groups := 0
		for _, slot := range slots {
			if len(arr(at(slot, 0))) > 0 {
				groups++
			}
		}
		for i, slot := range slots {
			for _, v := range arr(at(slot, 0)) {
				id := strings.ToLower(str(at(v, 4)))
				desc := strings.ToLower(str(at(v, 1)))
				if id == "" && strings.Contains(desc, "per day") && !strings.Contains(desc, "per minute") {
					id = strings.ToLower(str(at(v, 3)))
				} else if !strings.Contains(id, "perday") {
					continue
				}
				metric := ""
				if strings.Contains(id, "token") {
					metric = "tokens"
				} else if strings.Contains(id, "request") {
					metric = "requests"
				}
				if metric == "" {
					continue
				}
				model := ""
				for _, pair := range arr(at(v, 5)) {
					if at(pair, 0) == "model" {
						model = canonical(str(at(pair, 1)))
						break
					}
				}
				reset := number(at(slots, i+4, 0))
				if reset <= 0 && groups == 1 {
					for _, item := range slots[i+1:] {
						if n := number(at(item, 0)); n > 1700000000 {
							reset = n
							break
						}
					}
				}
				if reset <= time.Now().Unix() || reset > time.Now().Add(48*time.Hour).Unix() {
					reset = 0
				}
				limits = append(limits, quotaViolation{model, metric, reset * 1000})
			}
		}
	}
	return limits
}
func (p *problem) matchLimit(model string) {
	var until int64
	for _, v := range p.Daily {
		if v.model == "" || v.model != canonical(model) {
			continue
		}
		until = max(until, v.until)
		if p.Limit != "" && p.Limit != v.metric {
			p.Limit = "both"
		} else {
			p.Limit = v.metric
		}
	}
	if until > 0 {
		p.Until = until
	}
}

type problem struct {
	Daily      []quotaViolation
	RawReason  string
	RPCStatus  string
	RetryAfter int64
	Code       int
	Message    string
	Kind       string
	Until      int64
	Limit      string
	Raw        []byte
}

func (p *problem) Error() string    { return p.Message }
func fail(c int, s string) *problem { return &problem{Code: c, Message: s} }
func classify(err error) *problem {
	var p *problem
	if errors.As(err, &p) {
		return p
	}
	if errors.Is(err, context.Canceled) {
		return fail(499, "客户端已取消请求")
	}
	var startup *browser.StartError
	if errors.As(err, &startup) {
		if errors.Is(startup, context.DeadlineExceeded) {
			return fail(504, startup.Error())
		}
		return &problem{Code: 502, Kind: "environment", Message: startup.Error()}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fail(504, "等待上游响应超时")
	}
	var u *url.Error
	if errors.As(err, &u) {
		if u.Timeout() {
			return fail(504, "连接上游超时")
		}
		return fail(502, "上游连接失败，请检查网络和代理")
	}
	return fail(502, err.Error())
}
func temporaryRateLimit(message string, details A) bool {
	for _, keyword := range []string{"per minute", "resets in ", "reached your usage limit for this model"} {
		if strings.Contains(message, keyword) {
			return true
		}
	}
	for _, detail := range details {
		if str(at(detail, 1, 0)) == "RATE_LIMIT_EXCEEDED" || str(obj(detail)["reason"]) == "RATE_LIMIT_EXCEEDED" {
			return true
		}
		if !strings.HasSuffix(str(at(detail, 0)), "GeminiApiErrorDetails") {
			continue
		}
		for _, i := range []int{28, 29} {
			for _, v := range arr(at(detail, 1, i, 0)) {
				if strings.Contains(strings.ToLower(str(at(v, 4))), "perminute") || strings.Contains(strings.ToLower(str(at(v, 1))), "per minute") {
					return true
				}
			}
		}
	}
	return false
}

func rpcError(status int, raw string) *problem {
	var v any
	parseErr := parse(raw, &v)
	info := obj(obj(v)["error"])
	msg := str(info["message"])
	rpc := v
	if arr(rpc) != nil {
		if str(at(rpc, 1)) == "" {
			rpc = at(rpc, 1)
		}
		if msg == "" {
			msg = str(at(rpc, 1))
		}
	}
	if status == 0 {
		codes := []int{200, 503, 500, 400, 504, 404, 409, 403, 429, 400, 409, 400, 501, 500, 503, 500, 401}
		i := number(at(rpc, 0))
		if i <= 0 || i >= int64(len(codes)) {
			return &problem{Code: 502, Kind: "other", Message: or(msg, "上游返回了无法识别的 RPC 响应")}
		}
		status = codes[i]
	}
	// Some proxies preserve the status but return only the upstream message.
	// Use a short plain-text reason for classification without exposing arbitrary
	// error pages or response bodies in client errors, logs and account state.
	reason := msg
	if reason == "" && parseErr != nil && len(raw) <= 1024 && !strings.ContainsAny(raw, "<>{}[]") {
		reason = strings.TrimSpace(raw)
	}
	if msg == "" {
		msg = "上游 HTTP " + strconv.Itoa(status)
	} else if status == 499 {
		msg = "上游 HTTP 499 · " + msg
	}
	p := fail(status, msg)
	p.RPCStatus = str(info["status"])
	if code := number(at(rpc, 0)); p.RPCStatus == "" && code > 0 && code <= 16 {
		p.RPCStatus = [...]string{"", "CANCELLED", "UNKNOWN", "INVALID_ARGUMENT", "DEADLINE_EXCEEDED", "NOT_FOUND", "ALREADY_EXISTS", "PERMISSION_DENIED", "RESOURCE_EXHAUSTED", "FAILED_PRECONDITION", "ABORTED", "OUT_OF_RANGE", "UNIMPLEMENTED", "INTERNAL", "UNAVAILABLE", "DATA_LOSS", "UNAUTHENTICATED"}[code]
	}
	details := arr(at(rpc, 2))
	if details == nil {
		details = arr(info["details"])
	}
	lower := strings.Trim(strings.ToLower(strings.Join(strings.Fields(reason), " ")), ".")
	switch {
	case (status == 400 || status == 403) && (lower == "region not supported" || lower == "user location is not supported for the api use"):
		p.Code = 403
		p.RawReason = msg
		p.Message = regionMessage
		p.Kind = "region"
	case status == 403 && strings.HasPrefix(lower, "your account must be verified before it can continue using the gemini api"):
		p.Kind = "verify"
		if parseErr != nil {
			p.Message = "Your account must be verified before it can continue using the Gemini API."
		}
	case status == 401 && strings.Contains(lower, "unauthorized_client"):
		p.Code = 400
		p.RPCStatus = "INVALID_ARGUMENT"
		p.Kind = "invalid"
		if parseErr != nil {
			p.Message = "OAuth error: unauthorized_client."
		}
	case status == 401 || status == 403 && lower == "the caller does not have permission":
		p.Kind = "auth"
	case status == 429:
		p.Daily = dailyViolations(details)
		if len(p.Daily) > 0 {
			p.Kind = "daily"
			// Use a short fallback only when a matching daily limit has no usable reset.
			p.Until = time.Now().Add(time.Minute).UnixMilli()
		} else if temporaryRateLimit(lower, details) {
			p.Kind = "busy"
		}
	case status == 503 && strings.HasPrefix(lower, "this model is currently experiencing high demand"):
		p.Kind = "busy"
	case status == 404 && strings.HasPrefix(lower, "ambiguous request for service"):
		p.Kind = "routing"
	case status == 499:
		// Local 499 suppresses response writes and is reserved for client disconnects.
		p.Code, p.Kind = 502, "other"
	}
	return p
}

type signer interface {
	UserAgent(context.Context) (string, error)
	Sign(context.Context, *browser.Slot, string, string, func() (M, error)) (string, error)
}

type session struct {
	login                         loginHistory
	lifetime                      context.Context
	retire                        context.CancelFunc
	id                            string
	jar                           *cookieJar
	http                          *http.Client
	pool                          signer
	gate                          chan struct{}
	auth                          int
	site, visit, extension, email string
	slot                          browser.Slot
	expires                       time.Time
	scriptHash                    string
	retryMetadataAt               time.Time
	programLen                    int
	updates                       *consoleUpdates
	logDiagnostic                 func(string, string, string)
}

func newSession(a Account, client *http.Client, pool signer, onCookies func([]Cookie) bool) *session {
	jar := &cookieJar{items: append([]Cookie(nil), a.Cookies...), update: onCookies}
	c := *client
	c.Jar = jar
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if via[0].Method == "GET" && via[0].URL.Hostname() == "aistudio.google.com" && isRegionPage(r.URL) {
			return regionFailure()
		}
		if len(via) > 4 || r.URL.Scheme != "https" || r.URL.User != nil || !strings.EqualFold(r.URL.Host, via[0].URL.Host) || via[0].Method != "GET" {
			return http.ErrUseLastResponse
		}
		return nil
	}
	life, retire := context.WithCancel(context.Background())
	return &session{lifetime: life, retire: retire, id: a.ID, jar: jar, http: &c, pool: pool, auth: a.AuthUser, gate: make(chan struct{}, 1), site: strings.TrimSpace(shared.SiteKey)}
}

// Invalidate outstanding calls on reimport, disable and deletion, even
// while they are waiting for page startup or the first upstream byte.
func (s *session) requestContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(s.lifetime, cancel)
	if s.lifetime.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}
func (s *session) lock(ctx context.Context) error {
	select {
	case s.gate <- struct{}{}:
		if s.updates != nil {
			s.updates.mark(runtimeChanged)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *session) unlock() {
	<-s.gate
	if s.updates != nil {
		s.updates.mark(runtimeChanged)
	}
}
func (s *session) close() { s.gate <- struct{}{}; defer s.unlock(); s.slot.Release() }

func (s *session) request(ctx context.Context, addr string, body []byte, site string, headers http.Header, fresh bool) (*http.Response, error) {
	if d := diagnosticsFor(ctx); d != nil {
		d.endpoint = endpointForLog(addr)
		d.httpStatus = 0
		d.sent = false
	}
	method := "GET"
	if body != nil {
		method = "POST"
	}
	r, e := http.NewRequestWithContext(ctx, method, addr, bytes.NewReader(body))
	if e != nil {
		return nil, e
	}
	if r.URL.Scheme != "https" || !domainOK(r.URL.Hostname()) || r.URL.User != nil {
		return nil, errors.New("上游地址无效")
	}
	r.Header.Set("Referer", studio+"/")
	r.Header.Set("Accept", "*/*")
	r.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	if body != nil {
		values := authValues(s.jar.Cookies(r.URL))
		if values[0] == "" {
			return nil, &problem{Code: 401, Kind: "auth", Message: "认证失败，请重新导入 Cookie"}
		}
		ts := time.Now().Unix()
		var fields []string
		for i, name := range []string{"SAPISIDHASH", "SAPISID1PHASH", "SAPISID3PHASH"} {
			h := sha1.Sum([]byte(fmt.Sprintf("%d %s %s", ts, values[i], studio)))
			fields = append(fields, fmt.Sprintf("%s %d_%x", name, ts, h))
		}
		r.Header.Set("Authorization", strings.Join(fields, " "))
		r.Header.Set("Origin", studio)
		r.Header.Set("Content-Type", "application/json+protobuf")
		r.Header.Set("X-Goog-Api-Key", site)
		if headers.Get("X-Goog-AuthUser") == "" {
			r.Header.Set("X-Goog-AuthUser", strconv.Itoa(s.auth))
		}
		r.Header.Set("X-User-Agent", "grpc-web-javascript/0.1")
		r.Header.Set("Sec-Fetch-Site", "same-site")
		r.Header.Set("Sec-Fetch-Dest", "empty")
		r.Header.Set("Sec-Fetch-Mode", "cors")
	}
	for k, v := range headers {
		r.Header[k] = v
	}
	ua, e := s.pool.UserAgent(ctx)
	if e != nil {
		return nil, e
	}
	if ua == "" {
		return nil, errors.New("无法读取浏览器 User-Agent")
	}
	r.Header.Set("User-Agent", ua)
	resp, e := s.doUpstream(r, fresh)
	if e != nil {
		var p *problem
		if errors.As(e, &p) {
			return nil, p
		}
		return nil, e
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			if loc, err := resp.Location(); err == nil {
				if r.URL.Hostname() == "aistudio.google.com" && isRegionPage(loc) {
					return nil, regionFailure()
				}
				if strings.EqualFold(loc.Hostname(), "accounts.google.com") {
					return nil, &problem{Code: 401, Kind: "auth", Message: "认证失败，请重新导入 Cookie"}
				}
			}
			return nil, &problem{Code: 502, Kind: "other", Message: "上游返回了不支持的重定向",
				RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		failure := rpcError(resp.StatusCode, string(raw))
		if body, ok := resp.Body.(*monitoredUpstreamBody); ok && body.loginResult != nil {
			body.loginResult(resp.StatusCode, failure.Message)
		}
		failure.Raw = raw
		failure.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return nil, failure
	}
	return resp, nil
}
func (s *session) fetch(ctx context.Context, addr string, body []byte, key string, h http.Header) ([]byte, error) {
	data, _, e := s.fetchResponse(ctx, addr, body, key, h)
	return data, e
}
func (s *session) fetchResponse(ctx context.Context, addr string, body []byte, key string, h http.Header) ([]byte, *url.URL, error) {
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := s.request(c, addr, body, key, h, false)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, (12<<20)+1))
	if len(data) > 12<<20 {
		return nil, nil, errors.New("上游元数据超过大小限制")
	}
	var final *url.URL
	if resp.Request != nil {
		final = resp.Request.URL
	}
	return data, final, err
}
func (s *session) probe(ctx context.Context) (string, []Model, error) {
	return s.probeWithCapture(ctx, nil)
}

func parseBenefitTier(raw []byte) string {
	var row A
	if parse(string(raw), &row) != nil || row == nil {
		return ""
	}
	if len(row) == 0 || row[0] == nil {
		return "Free"
	}
	code, ok := integer(row[0])
	if !ok {
		return ""
	}
	isPaid := true
	if len(row) > 2 && row[2] != nil {
		if b, ok := row[2].(bool); ok {
			isPaid = b
		} else if n, ok := integer(row[2]); ok {
			isPaid = n != 0
		}
	}
	switch code {
	case 0, 3:
		return "Free"
	case 1:
		if isPaid {
			return "Pro"
		}
		return "ProTrial"
	case 2:
		if isPaid {
			return "Ultra"
		}
		return "UltraTrial"
	default:
		return ""
	}
}

type probeObserver func(string, time.Time, []byte, error)

func (s *session) probeWithCapture(ctx context.Context, observe probeObserver) (string, []Model, error) {
	if e := s.lock(ctx); e != nil {
		return "", nil, e
	}
	defer s.unlock()
	if _, e := s.pool.UserAgent(ctx); e != nil {
		return "", nil, e
	}
	fetch := func(method string) ([]byte, error) {
		started := time.Now()
		raw, err := s.fetch(ctx, rpcBase+"/"+method, []byte("[]"), s.site, nil)
		if observe != nil {
			observe(method, started, raw, err)
		}
		return raw, err
	}
	var tier string
	raw, e := fetch("GetAiStudioBenefitTier")
	if e == nil {
		tier = parseBenefitTier(raw)
		if tier == "" {
			s.warn(ctx, "GetAiStudioBenefitTier 返回了无法识别的账号等级，沿用已有等级")
		}
	} else if p := classify(e); p.Kind == "verify" || p.Kind == "region" || ctx.Err() != nil {
		return "", nil, p
	} else if errors.As(e, &p) {
		s.warn(ctx, fmt.Sprintf("GetAiStudioBenefitTier 返回 HTTP %d，沿用已有等级", p.Code))
	}
	raw, e = fetch("ListModels")
	if e != nil {
		return tier, nil, e
	}
	models, e := readCatalog(string(raw))
	return tier, models, e
}
func logExtension(fields A) string {
	var b []byte
	for i, v := range fields {
		switch x := v.(type) {
		case string:
			b = binary.AppendUvarint(b, uint64((i+1)*8+2))
			b = binary.AppendUvarint(b, uint64(len(x)))
			b = append(b, x...)
		case bool, float64:
			n := number(x)
			if x == true {
				n = 1
			}
			b = binary.AppendUvarint(b, uint64((i+1)*8))
			b = binary.AppendUvarint(b, uint64(n))
		}
	}
	return base64.StdEncoding.EncodeToString(b)
}

var siteRE = regexp.MustCompile(`"WIu0Nc":"([^"]{10,256})"`)
var mailRE = regexp.MustCompile(`"oPEP7c":"([^"@\s]+@[^"\s]+)"`)
var authRE = regexp.MustCompile(`"QrtxK":"?([0-9]+)`)

func visitID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	id := fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
	return "v1_" + base64.StdEncoding.EncodeToString([]byte(id))
}
func firstText(v any) string {
	if text, ok := v.(string); ok {
		return text
	}
	for _, s := range arr(v) {
		if str(s) != "" {
			return str(s)
		}
	}
	return ""
}
func challengeFields(raw []byte) (A, error) {
	var root A
	if parse(string(raw), &root) != nil {
		return nil, errors.New("无法解析 WAA 响应")
	}
	fields := arr(at(root, 0))
	if token := str(at(root, 1)); token != "" {
		buf, e := base64.StdEncoding.DecodeString(token)
		if e != nil {
			return nil, errors.New("WAA 数据编码无效")
		}
		for i := range buf {
			buf[i] += 97
		}
		if json.Unmarshal(buf, &fields) != nil {
			return nil, errors.New("WAA 数据格式无效")
		}
	}
	if str(at(fields, 4)) == "" || str(at(fields, 5)) == "" || str(at(fields, 3)) == "" {
		return nil, errors.New("WAA 响应缺少必要字段")
	}
	return fields, nil
}

const interpreterMemoryLimit = 4

type cachedInterpreter struct{ hash, source string }

type scriptCache struct {
	store  *Store
	mu     chan struct{}
	memory [interpreterMemoryLimit]cachedInterpreter // Most recently used first, protected by mu.
}

func (c *scriptCache) lookup(hash string) (string, bool) {
	for i, entry := range c.memory {
		if entry.hash == "" {
			break
		}
		if entry.hash == hash {
			copy(c.memory[1:i+1], c.memory[:i])
			c.memory[0] = entry
			return entry.source, true
		}
	}
	return "", false
}

func (c *scriptCache) params(ctx context.Context, s *session, fields A) (M, error) {
	hash := str(at(fields, 3))
	select {
	case c.mu <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.mu }()
	source, found := c.lookup(hash)
	if !found {
		source = firstText(at(fields, 1))
		inline := source != ""
		if !inline && c.store != nil {
			source = c.store.interpreter(ctx, hash)
		}
		downloaded := source == ""
		if downloaded {
			addr := firstText(at(fields, 2))
			if strings.HasPrefix(addr, "//") {
				addr = "https:" + addr
			}
			u, err := url.Parse(addr)
			if err != nil || u.Host != "www.google.com" || u.Scheme != "https" || !strings.HasPrefix(u.Path, "/js/bg/") {
				return nil, errors.New("解释器地址无效")
			}
			script, err := s.fetch(ctx, addr, nil, "", nil)
			if err != nil {
				return nil, err
			}
			source = string(script)
		}
		d := sha256.Sum256([]byte(source))
		if base64.RawURLEncoding.EncodeToString(d[:]) != hash {
			return nil, errors.New("解释器完整性校验失败")
		}
		copy(c.memory[1:], c.memory[:])
		c.memory[0] = cachedInterpreter{hash, source}
		if c.store != nil && (downloaded || inline) && len(source) <= 1<<20 {
			if err := c.store.saveInterpreter(ctx, hash, source); err != nil && ctx.Err() == nil {
				s.warn(ctx, "解释器磁盘缓存写入失败，已保留内存副本")
			}
		}
	}
	var f A
	_ = json.Unmarshal([]byte(str(at(fields, 7))), &f)
	ids, buckets := A{}, A{}
	for b := 1; b <= 2; b++ {
		for _, p := range arr(at(f, 5)) {
			if len(arr(p)) >= 2 && (number(at(p, 1)) <= 53) == (b == 1) {
				ids = append(ids, at(p, 0))
				buckets = append(buckets, b)
			}
		}
	}
	return M{"scriptDigest": hash, "interpreterSource": source, "entryGlobal": at(fields, 5), "bytecode": at(fields, 4), "flagIDs": ids, "flagBuckets": buckets, "persistedToken": str(at(f, 4))}, nil
}

type signed struct {
	proof, site, visit, ext, email string
	index                          int
}

func (s *session) generate(ctx context.Context, cred signed, wire A, inlineBytes int, tier string, capture *upstreamCapture, fresh bool) (*http.Response, error) {
	h := http.Header{}
	h.Set("X-Aistudio-Visit-Id", cred.visit)
	h.Set("X-Goog-AuthUser", strconv.Itoa(cred.index))
	if cred.ext != "" {
		h.Set("X-Goog-Ext-519733851-Bin", cred.ext)
	}
	if t := map[string]string{"Pro": "TIER1", "ProTrial": "TIER1", "Ultra": "TIER2", "UltraTrial": "TIER2"}[tier]; t != "" {
		h.Set("X-Aistudio-G1-Tier", t)
	}
	data, e := marshalGeneration(wire, inlineBytes)
	if e != nil {
		return nil, e
	}
	if capture != nil {
		capture.captureWire(data, cred.proof, str(at(wire, 16)))
	}
	d := diagnosticsFor(ctx)
	if d != nil {
		d.proofCheck = "编码前不一致"
		if cred.proof != "" && str(at(wire, 4)) == cred.proof {
			d.proofCheck = "编码前一致"
		}
		s.report(ctx, "Upstream", "DEBUG", fmt.Sprintf("发起第 %d 次上游请求 model=%s authUser=%d tierHeader=%s proofLen=%d sampleLen=%d", d.number, safeModel(strings.TrimPrefix(str(at(wire, 0)), "models/")), cred.index, tierCode(h.Get("X-Aistudio-G1-Tier")), len(cred.proof), d.sampleLen))
	}
	if watch := receiver(ctx); watch != nil {
		if watch.lost() {
			return nil, context.Canceled
		}
		ctx = watch.traceSend(ctx, capture)
	}
	resp, err := s.request(ctx, rpcBase+"/GenerateContent", data, cred.site, h, fresh)
	if d != nil && (d.httpStatus == http.StatusForbidden || d.httpStatus == http.StatusUnauthorized) {
		d.proofCheck = "不一致"
		if serializedProofMatches(data, cred.proof) {
			d.proofCheck = "一致"
		}
	}
	return resp, err
}

// Return views of the original encoded body. Only the redacted spans reach storage.
func redactedWire(data []byte, proof, checkpoint string) [][]byte {
	token, _ := json.Marshal(proof)
	before, after, ok := bytes.Cut(data, token)
	if proof == "" || !ok || bytes.Contains(after, token) {
		return [][]byte{[]byte("[无法安全隐藏签名，已省略本轮请求]")}
	}
	parts := [][]byte{before, []byte(`"[已隐藏签名]"`)}
	if checkpoint != "" {
		quoted, _ := json.Marshal(checkpoint)
		left, right, found := bytes.Cut(after, quoted)
		if !found || bytes.Contains(right, quoted) || bytes.Contains(before, quoted) {
			return [][]byte{[]byte("[已省略续写数据]")}
		}
		return append(parts, left, []byte(`"[已隐藏续写标记]"`), right)
	}
	return append(parts, after)
}

func (u *upstreamCapture) captureWire(data []byte, proof, checkpoint string) {
	parts := redactedWire(data, proof, checkpoint)
	if u.request.Len() > 0 {
		u.request.Write([]byte("\n\n"))
	}
	if u.archive != nil {
		u.request.Write([]byte(u.archive.record(len(u.offsets), parts...)))
	} else {
		for _, p := range parts {
			u.request.Write(p)
		}
	}
}
