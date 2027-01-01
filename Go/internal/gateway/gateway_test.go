package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
	"github.com/google/uuid"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

type localSigner struct{}

func (localSigner) Idle(time.Duration) {}

func (localSigner) UserAgent(context.Context) (string, error) { return "GG-Test-Browser/1.0", nil }

func (localSigner) Sign(_ context.Context, _ *browser.Slot, _, _ string, _ func() (M, error)) (string, error) {
	return "!offline", nil
}
func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func testGateway(t *testing.T, rt roundTrip, n int) (*Gateway, *run) {
	if rt == nil {
		rt = func(*http.Request) (*http.Response, error) { return response(200, "[]"), nil }
	}
	t.Helper()
	t.Setenv("GG_MASTER_KEY", "")
	store, e := OpenStore(t.TempDir())
	must(t, e)
	t.Cleanup(func() { store.Close() })
	g, e := New(store)
	must(t, e)
	r := newRun(g.ctx, &browser.Pool{}, &http.Client{Transport: rt})
	r.ready = true
	g.mu.Lock()
	g.profiles.standby = localSigner{}
	g.transport = rt
	g.current = r
	g.config.Options.Captures.Enabled = true
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("acc%d", i)
		cookie, err := parseCookies("SAPISID=" + id + "; SID=test")
		must(t, err)
		a := Account{ID: id, Label: id, Tier: "Ultra", Enabled: true, Cookies: cookie}
		g.config.Accounts = append(g.config.Accounts, a)
		ss := g.sessionLocked(r, a)
		ss.visit = "test"
		ss.pool = localSigner{}
	}
	g.mu.Unlock()
	t.Cleanup(g.Close)
	return g, r
}
func apiCall(t *testing.T, g *Gateway, s *run, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	verb := "GET"
	if body != "" {
		verb = "POST"
	}
	r := httptest.NewRequest(verb, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer placeholder")
	r.Header.Set("x-api-key", g.DefaultKey())
	w := httptest.NewRecorder()
	g.api(s, w, r)
	return w
}
func sampleStream(text string, finish int) string {
	frames := A{A{A{A{A{A{A{nil, text}}, "model"}, finish}}}, array(2, A{12, 7, 19})}
	raw, _ := json.Marshal(A{frames, A{0}})
	return ")]}'\n" + string(raw)
}

const openAIRequest = `{"model":"pg-gemini-4-neon-xhigh","messages":[{"role":"user","content":"你好"}]}`

func checkRequestID(t *testing.T, id string) {
	t.Helper()
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id || u.Version() != 4 || u.Variant() != uuid.RFC4122 {
		t.Fatalf("expected a canonical lowercase UUID v4, got %q", id)
	}
}

func TestProtocols(t *testing.T) {
	for _, test := range []struct{ name, path, body, contains string }{
		{"openai", "/v1/chat/completions", openAIRequest, `"content":"世界"`},
		{"openai-stream", "/v1/chat/completions", strings.TrimSuffix(openAIRequest, "}") + `,"stream":true,"stream_options":{"include_usage":true}}`, "data: [DONE]"},
		{"gemini", "/v1beta/models/pg-gemini-4-neon:generateContent?alt=sse", `{"contents":[{"parts":[{"text":"你好"}]}]}`, `"text":"世界"`},
		{"gemini-json", "/v1beta/models/pg-gemini-4-neon:streamGenerateContent", `{"contents":[{"parts":[{"text":"你好"}]}]}`, `"text":"世界"`},
		{"gemini-stream", "/v1beta/models/pg-gemini-4-neon:streamGenerateContent?alt=sse", `{"contents":[{"parts":[{"text":"你好"}]}]}`, `data: {`},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, r := testGateway(t, func(q *http.Request) (*http.Response, error) {
				var wire A
				if e := json.NewDecoder(q.Body).Decode(&wire); e != nil {
					t.Error(e)
				}
				if q.Header.Get("X-Aistudio-G1-Tier") != "TIER2" || q.Header.Get("Authorization") == "" || at(wire, 4) != "!offline" || at(wire, 1, 0, 0, 0, 1) != "你好" {
					t.Error("wrong wire request or session")
				}
				if strings.HasPrefix(test.name, "openai") && number(at(wire, 3, 16, 3)) != 6 {
					t.Error("missing xhigh")
				}
				return response(200, sampleStream("世界", 1)), nil
			}, 1)
			w := apiCall(t, g, r, test.path, test.body)
			got := w.Body.String()
			if w.Code != 200 || !strings.Contains(got, test.contains) {
				t.Fatalf("%d %s", w.Code, got)
			}
			if test.name == "gemini-json" && (!json.Valid(w.Body.Bytes()) || got[0] != '[') {
				t.Errorf("bad array response %s", got)
			}
			if test.name == "gemini" && !json.Valid(w.Body.Bytes()) {
				t.Errorf("non streaming endpoint returned SSE")
			}
			if test.name == "openai-stream" && strings.Index(got, `"choices":[]`) < strings.Index(got, `"finish_reason":"stop"`) {
				t.Errorf("usage sent early: %s", got)
			}
			log, _, e := g.store.list("calls", 0, 10)
			must(t, e)
			if len(log) != 1 || log[0].Usage.Total != 19 || log[0].Status != 200 {
				t.Fatal(log)
			}
			v, e := g.store.detail("captures", log[0].Capture)
			must(t, e)
			checkRequestID(t, log[0].ID)
			checkRequestID(t, v.ID)
			if v.ID == log[0].ID || v.Capture != log[0].ID {
				t.Fatal("capture must link to the original request and have its own ID")
			}
			if strings.HasPrefix(test.name, "openai") {
				var completion string
				for line := range strings.SplitSeq(got, "\n") {
					line = strings.TrimSpace(strings.TrimPrefix(line, "data: "))
					if line == "" || line == "[DONE]" {
						continue
					}
					var frame struct{ ID string }
					must(t, json.Unmarshal([]byte(line), &frame))
					if !strings.HasPrefix(frame.ID, "chatcmpl-") || len(frame.ID) != len("chatcmpl-")+16 || (completion != "" && completion != frame.ID) {
						t.Fatalf("unexpected completion ID %q", frame.ID)
					}
					completion = frame.ID
				}
			}
			sent := str(obj(v.Data)["sent"])
			if strings.Contains(sent, "!offline") || !strings.Contains(sent, "已隐藏签名") || !json.Valid([]byte(sent)) {
				t.Fatal("unredacted or missing upstream request")
			}
			if obj(v.Data)["response"] != got {
				t.Error("incomplete response capture")
			}
		})
	}
}
func TestStorageSecurity(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	dir := t.TempDir()
	s, e := OpenStore(dir)
	must(t, e)
	cfg, e := s.Load()
	must(t, e)
	if k := cfg.Keys[0].Value; !strings.HasPrefix(k, "gemini-") || len(k) != 39 {
		t.Fatal("invalid default key")
	}
	cfg.Accounts = []Account{{ID: "test", Cookies: []Cookie{{Name: "SID", Value: "sentinel-cookie-1234", Domain: "google.com"}}}}
	must(t, s.Save(cfg))
	must(t, s.Close())
	raw, e := os.ReadFile(filepath.Join(dir, "gateway.db"))
	must(t, e)
	for _, secret := range []string{"sentinel-cookie-1234", cfg.Keys[0].Value} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Error("credentials found in plaintext")
		}
	}
	s, e = OpenStore(dir)
	must(t, e)
	recovered, e := s.Load()
	must(t, e)
	if recovered.Keys[0].Value != cfg.Keys[0].Value || len(recovered.Accounts) != 1 {
		t.Error("state lost")
	}
	s.Close()
	t.Setenv("GG_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	s, e = OpenStore(dir)
	must(t, e)
	defer s.Close()
	if _, err := s.Load(); err == nil {
		t.Error("wrong key accepted")
	}
}
func TestCookieFormatsAndDomains(t *testing.T) {
	for _, v := range []string{`{"SAPISID":"one"}`, `{"cookies":[{"name":"__Secure-3PAPISID","value":"one","domain":".google.com","expires":-1}]}`, "Cookie: SID=empty;\tSAPISID=one", ".google.com\ttrue\t/\ttrue\t0\tSAPISID\tone", `[{"name":"SAPISID","domain":".google.com","value":"one","expirationDate":0}]`} {
		if _, e := parseCookies(v); e != nil {
			t.Errorf("%v", e)
		}
	}
	for _, v := range []string{`[{"name":"SAPISID","value":"bad","domain":"evilgoogle.com"}]`, `[{"name":"SAPISID","value":"bad","domain":".google.com","expires":100}]`, "SID=only", "SAPISID="} {
		if _, e := parseCookies(v); e == nil {
			t.Error("invalid credentials accepted")
		}
	}
	u, _ := url.Parse(rpcBase + "/GenerateContent")
	jar := cookieJar{}
	jar.SetCookies(u, []*http.Cookie{{Name: "A", Value: "one", Domain: ".google.com", Path: "/"}})
	if len(jar.Cookies(u)) != 1 {
		t.Fatal("not stored")
	}
	jar.SetCookies(u, []*http.Cookie{{Name: "A", Domain: ".google.com", Path: "/", MaxAge: -1}})
	if len(jar.Cookies(u)) != 0 {
		t.Fatal("expired cookie resurrected")
	}
}
func TestCatalogAndErrors(t *testing.T) {
	row := array(0, "models/gemini-4-test", 3, "Sample", 5, 1024, 6, 32768, 7, A{"generateContent"}, 64, A{1, 52, 91}, 71, array(6, A{1, 5}), 78, A{nil, nil, 1, 2}, 82, A{4}, 85, 1048576)
	raw, _ := json.Marshal(A{A{
		row,
		array(0, "models/no", 7, A{"generateContent"}, 64, A{1, 21}),
		array(0, "models/agent-only", 7, A{"generateContent"}, 64, A{1}, 78, A{nil, nil, 1, 1}),
		array(0, "models/omni-video", 7, A{"generateContent"}, 64, A{1}, 70, A{1}, 78, A{nil, nil, nil, 2}),
		array(0, "models/a-latest", 7, A{"generateContent"}, 64, A{1}),
	}})
	got, e := readCatalog(string(raw))
	must(t, e)
	if len(got) != 1 || got[0].Tier != "Ultra" || got[0].Levels[1] != "xhigh" || got[0].Total != 1048576 {
		t.Fatal(got)
	}
	m, _ := catalog([]Account{{Enabled: true, Cookies: catalogTestCookies(), Tier: "Free", Models: got}})
	if len(m[0].Accounts) != 0 {
		t.Fatal("gated model accepted")
	}
	g, r := testGateway(t, nil, 1)
	for _, url := range []string{"/v1/models", "/v1beta/models?pageSize=2"} {
		w := apiCall(t, g, r, url, "")
		if w.Code != 200 || !json.Valid(w.Body.Bytes()) {
			t.Fatal(w.Code)
		}
	}
	w := httptest.NewRecorder()
	g.api(r, w, httptest.NewRequest("GET", "/v1beta/models", nil))
	if w.Code != 401 || !strings.Contains(w.Body.String(), "UNAUTHENTICATED") {
		t.Fatal(w.Body.String())
	}
	if w := apiCall(t, g, r, "/v1/chat/completions", `{"model":"unknown"}`); w.Code != 404 {
		t.Fatal(w.Code)
	}
}
func TestFailoverAndStopOnBadInput(t *testing.T) {
	for _, code := range []int{400, 404, 429, 503} {
		var n atomic.Int32
		g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
			if n.Add(1) == 1 {
				return response(code, `{"error":{"message":"temporary"}}`), nil
			}
			if c, _ := r.Cookie("SAPISID"); c.Value != "acc1" {
				t.Error("cross-account cookie")
			}
			return response(200, sampleStream("ok", 1)), nil
		}, 2)
		w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
		if code == 400 || code == 404 {
			if w.Code != code || n.Load() != 1 {
				t.Errorf("invalid request retried")
			}
		} else if w.Code != 200 || n.Load() != 2 {
			t.Errorf("failover %d %d", code, w.Code)
		}
	}
}
func TestClientCancelBeforeFirstByte(t *testing.T) {
	started := make(chan struct{})
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	}, 1)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(openAIRequest))
	req.Header.Set("x-api-key", g.DefaultKey())
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { g.api(s, httptest.NewRecorder(), req.WithContext(ctx)); close(done) }()
	select {
	case <-started:
		cancel()
	case <-time.After(2 * time.Second):
		t.Fatal("not started")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked on upstream")
	}
	events, _, e := g.store.list("calls", 0, 10)
	must(t, e)
	if len(events) != 1 || events[0].Status != 499 {
		t.Fatal(events)
	}
}
func TestContinuationAndQuota(t *testing.T) {
	n := 0
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		n++
		var wire A
		if e := json.NewDecoder(q.Body).Decode(&wire); e != nil {
			t.Error(e)
		}
		if n == 1 {
			if number(at(wire, 3, 3)) != 32768 {
				t.Error("wrong first round length")
			}
			var v A
			_ = parse(sampleStream("A", 22), &v)
			v[0] = append(arr(v[0]), array(0, A{array(8, "next")}))
			b, _ := json.Marshal(v)
			return response(200, string(b)), nil
		}
		if at(wire, 16) != "next" || number(at(wire, 3, 3)) != 65536 {
			t.Error("checkpoint missing")
		}
		return response(200, sampleStream("B", 1)), nil
	}, 1)
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if w.Code != 200 || n != 2 || !strings.Contains(w.Body.String(), `"content":"AB"`) {
		t.Fatal(n, w.Body.String())
	}
	if got := g.store.stats(); len(got) != 1 || got[0]["calls"] != int64(1) {
		t.Fatal(got)
	}
	rows, err := g.store.history("calls")
	must(t, err)
	record, err := g.store.detail("calls", rows[0].ID)
	must(t, err)
	for _, step := range record.Timeline {
		if step.Name == "自动续写" {
			if record.Rounds != 1 || step.Note != "第 2 轮" || step.OutputLimit != 65536 {
				t.Fatalf("unexpected continuation detail: %+v", step)
			}
			return
		}
	}
	t.Fatal("missing continuation in timeline")
}
func TestToolRoundTrip(t *testing.T) {
	m := M{"ok": false, "arr": A{true, nil, 2.0, "token"}, "top_k": "value"}
	original, _ := json.Marshal(m)
	decoded, _ := json.Marshal(unpack(structured(m, 0)))
	if !bytes.Equal(original, decoded) {
		t.Fatal(string(decoded))
	}
	var req M
	must(t, json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"test"},{"role":"assistant","tool_calls":[{"id":"a","function":{"name":"run","arguments":"{}"}}]},{"role":"tool","tool_call_id":"a","content":"ok"}],"reasoning_effort":"none","tools":[{"type":"function","function":{"name":"run","parameters":{"type":"object","properties":{"a":{"$ref":"#/$defs/loop"}},"$defs":{"loop":{"type":"object","properties":{"a":{"$ref":"#/$defs/loop"}}}}}}}]}`), &req))
	wire, _, _, e := encode(req, Model{Name: "gemini-4-carbon", Levels: levels[1:4]}, "", false, &signatures{})
	must(t, e)
	if at(wire, 1, 1, 0, 0, 14) == nil || number(at(wire, 3, 16, 3)) != 1 || at(wire, 1, 2, 0, 0, 11, 0) != "run" {
		t.Fatal(wire)
	}
}
func TestAdminBoundary(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	g.Stop()
	handler := g.Admin("admin-pass", http.NotFoundHandler())
	post := func(path, token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/admin/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if post("state", g.DefaultKey(), "{}").Code != 401 {
		t.Fatal("API key granted admin access")
	}
	if w := post("account", "admin-pass", `{"action":"import","cookie":"SAPISID=mock-token"}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	state := post("state", "admin-pass", "{}").Body.String()
	if strings.Contains(state, "mock-token") || strings.Contains(state, g.DefaultKey()) {
		t.Error("secret in dashboard state")
	}
}

func TestRetireBusyAccount(t *testing.T) {
	started := make(chan struct{})
	var n atomic.Int32
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		if n.Add(1) == 1 {
			close(started)
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(5 * time.Second):
				return response(500, "late"), nil
			}
		}
		return response(200, sampleStream("done", 1)), nil
	}, 2)
	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(openAIRequest))
		req.Header.Set("X-Api-Key", g.DefaultKey())
		w := httptest.NewRecorder()
		g.api(s, w, req)
		done <- w.Code
	}()
	select {
	case <-started:
	case <-time.After(time.Second * 2):
		t.Fatal("account not in use")
	}
	must(t, g.editAccount(M{"action": "toggle", "id": "acc0"}))
	select {
	case code := <-done:
		if code != 200 || n.Load() != 2 {
			t.Fatalf("failover yielded HTTP %d after %d attempts", code, n.Load())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not cancel the disabled account")
	}
}

func TestCaptureSummaries(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	lim := Limits{Days: 7, MB: 1, Enabled: true}
	for _, id := range []string{"a", "b"} {
		must(t, g.store.append("captures", Event{ID: id, Time: time.Now().UnixMilli(), Model: "m", Data: strings.Repeat("x", 700<<10)}, lim))
	}
	must(t, g.store.prune("captures", lim))
	rows, _, e := g.store.list("captures", 0, 10)
	must(t, e)
	if len(rows) != 1 || rows[0].ID != "b" || rows[0].Data != nil {
		t.Fatal("unexpected capture page")
	}
	// A corrupt large payload should not be read while displaying the list.
	_, e = g.store.db.Exec("UPDATE events SET payload = x'00' WHERE id='captures:b'")
	must(t, e)
	_, _, e = g.store.list("captures", 0, 10)
	must(t, e)
	if _, e := g.store.detail("captures", "b"); e == nil {
		t.Error("corrupt payload accepted")
	}
	must(t, g.store.clear("captures"))
	var count int
	must(t, g.store.db.QueryRow("SELECT count(*) FROM capture_index").Scan(&count))
	if count != 0 {
		t.Fatal("orphaned summaries", count)
	}
}

func TestSignatureRetention(t *testing.T) {
	o := output{cache: &signatures{}, upstream: "m"}
	must(t, o.accept(chunk{parts: []M{{"functionCall": M{"id": "id", "name": "call", "args": M{}}, "thoughtSignature": "unit-test"}}}))
	if o.cache.get("m", "id") != "" {
		t.Fatal("partial tool call polluted cache")
	}
	o.rememberSignatures()
	if o.cache.get("m", "id") != "unit-test" {
		t.Fatal("signature not retained")
	}
}

func TestLongSignatureRetention(t *testing.T) {
	cache := &signatures{byteLimit: 10}
	cache.store("m", "same", "old")
	signature := strings.Repeat("s", 262144) + "tail"
	o := output{cache: cache, upstream: "m"}
	must(t, o.accept(chunk{parts: []M{{"functionCall": M{"id": "same", "name": "lookup", "args": M{}}, "thoughtSignature": signature}}}))
	if cache.get("m", "same") != "old" {
		t.Fatal("signature changed before commit")
	}
	o.rememberSignatures()
	if cache.get("m", "same") != signature {
		t.Fatal("large signature was not retained intact")
	}
	cache.store("m", "same", "aaaa")
	cache.store("m", "b", "bbbbb")
	if cache.get("m", "same") != "aaaa" {
		t.Fatal("previous signature size still counted")
	}
	cache.store("m", "c", "ccc")
	if cache.get("m", "b") != "" || cache.get("m", "same") != "aaaa" || cache.get("m", "c") != "ccc" {
		t.Fatal("unexpected LRU eviction")
	}
}

func TestCooldownDuration(t *testing.T) {
	for seconds, want := range map[int64]string{
		1: "1 秒", 59: "59 秒", 60: "1 分钟", 90: "1 分钟 30 秒",
		3599: "59 分钟 59 秒", 3600: "1 小时", 3601: "1 小时 1 分钟",
		7199: "2 小时", 38880: "10 小时 48 分钟",
	} {
		if got := cooldownDuration(seconds); got != want {
			t.Errorf("%d seconds: got %q, want %q", seconds, got, want)
		}
	}
}

func TestAllCooldownResponse(t *testing.T) {
	g, s := testGateway(t, nil, 2)
	now := time.Now()
	g.mu.Lock()
	g.config.Accounts[0].Cooldowns = map[string]int64{"*": now.Add(12 * time.Hour).UnixMilli()}
	g.config.Accounts[1].Cooldowns = map[string]int64{"gemini-4-neon": now.Add(38855 * time.Second).UnixMilli()}
	g.mu.Unlock()
	for path, body := range map[string]string{
		"/v1/chat/completions": openAIRequest,
		"/v1beta/models/pg-gemini-4-neon:streamGenerateContent": `{"contents":[{"parts":[{"text":"hi"}]}]}`,
	} {
		w := apiCall(t, g, s, path, body)
		if w.Code != 429 || !strings.Contains(w.Body.String(), "10 小时 48 分钟后重试") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		var seconds int
		if _, err := fmt.Sscan(w.Header().Get("Retry-After"), &seconds); err != nil || seconds < 38821 || seconds > 38855 {
			t.Fatalf("%s: unexpected Retry-After %q", path, w.Header().Get("Retry-After"))
		}
	}
}

func TestCooldownScopeAndProxyPrivacy(t *testing.T) {
	g, s := testGateway(t, nil, 1)
	exp := time.Now().Add(time.Hour).UnixMilli()
	g.mu.Lock()
	g.config.Accounts[0].Cooldowns = map[string]int64{"one": exp}
	g.config.Options.Proxy = "http://user:example-password@proxy.invalid:8080"
	g.mu.Unlock()
	serialized, err := json.Marshal(g.state())
	must(t, err)
	if bytes.Contains(serialized, []byte("example-password")) {
		t.Fatal("proxy credentials visible in state")
	}
	if _, e := g.choose(s, Model{Name: "one", Accounts: []string{"acc0"}}); e == nil {
		t.Fatal("should skip cooling model")
	}
	_, e := g.choose(s, Model{Name: "two", Accounts: []string{"acc0"}})
	must(t, e)
	g.mu.Lock()
	g.config.Accounts[0].Cooldowns = map[string]int64{"*": exp, "one": exp}
	g.mu.Unlock()
	must(t, g.editAccount(M{"action": "clearModels", "id": "acc0"}))
	if _, e := g.choose(s, Model{Name: "two", Accounts: []string{"acc0"}}); e == nil {
		t.Fatal("unexpected global cooldown reset")
	}
}

func TestUnsupportedFileURIRejectedAndUnauthorizedClientPreservesAccounts(t *testing.T) {
	var upstreamHits atomic.Int32
	const oauthClient401 = `)]}'` + "\n" + `[,[16,"OAuth error: unauthorized_client.",[["type.googleapis.com/google.internal.alkali.applications.makersuite.v1.AiStudioErrorDetails",[null,[]]]]]]`
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		upstreamHits.Add(1)
		if strings.HasSuffix(q.URL.Path, "/GenerateContent") {
			var wire A
			_ = json.NewDecoder(q.Body).Decode(&wire)
			if at(wire, 1, 0, 0, 0, 1) == "trigger-oauth" {
				return response(401, oauthClient401), nil
			}
			return response(200, sampleStream("ok", 1)), nil
		}
		return response(200, "[]"), nil
	}, 2)

	// 1. External image URLs, Files API URIs, and empty file_uri in file_data return 400 before upstream.
	for _, badBody := range []string{
		`{"contents":[{"role":"user","parts":[{"text":"hi"},{"file_data":{"mime_type":"image/webp","file_uri":"https://media.discordapp.net/attachments/1/2/test.png?format=webp"}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/png","fileUri":"https://generativelanguage.googleapis.com/v1beta/files/abc123"}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"file_data":{"mime_type":"image/png","file_uri":""}}]}]}`,
	} {
		w := apiCall(t, g, s, "/v1beta/models/pg-gemini-4-neon:generateContent", badBody)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "inline_data") {
			t.Fatalf("expected 400 for unsupported file_data, got %d %s", w.Code, w.Body.String())
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("unsupported file_data should fail before upstream, hits=%d", upstreamHits.Load())
	}

	// 2. YouTube video URLs in file_data remain allowed.
	yt := `{"contents":[{"role":"user","parts":[{"text":"summarize"},{"file_data":{"mime_type":"video/mp4","file_uri":"https://www.youtube.com/watch?v=dQw4w9WgXcQ"}}]}]}`
	if w := apiCall(t, g, s, "/v1beta/models/pg-gemini-4-neon:generateContent", yt); w.Code != 200 {
		t.Fatalf("YouTube file_data rejected: %d %s", w.Code, w.Body.String())
	}

	// 3. Upstream 401 "OAuth error: unauthorized_client." returns 400 immediately without session refresh,
	// without marking LoginRequired on acc0, and without failing over to wipe out acc1.
	upstreamHits.Store(0)
	w := apiCall(t, g, s, "/v1beta/models/pg-gemini-4-neon:generateContent", `{"contents":[{"parts":[{"text":"trigger-oauth"}]}]}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "unauthorized_client") {
		t.Fatalf("expected 400 unauthorized_client, got %d %s", w.Code, w.Body.String())
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream attempt (no refresh or failover), got %d", upstreamHits.Load())
	}
	for _, a := range g.Snapshot().Accounts {
		if a.LoginRequired {
			t.Fatalf("account %s falsely marked LoginRequired", a.ID)
		}
	}
}

func TestImportedCookieScopesRemainDistinct(t *testing.T) {
	got, err := parseCookies(`[
      {"name":"SAPISID","value":"session","domain":".google.com"},
      {"name":"SAPISID","value":"fresh","domain":".google.com","expires":4102444800},
      {"name":"SAPISID","value":"other","domain":".google.com","path":"/sample"}
    ]`)
	must(t, err)
	if len(got) != 2 || got[0].Value != "fresh" || got[1].Path != "/sample" {
		t.Fatal("incorrect scope merge")
	}
}
