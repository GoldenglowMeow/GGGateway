package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUpstreamCooldownAndRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		status         int
		msg            string
		attempts, wait int
	}{
		{500, "Internal server error", 2, 15}, {503, "Unavailable", 2, 15},
		{503, "This model is currently experiencing high demand.", 2, 0},
		{404, "Ambiguous request for service: test", 2, 0},
		{429, "Quota exceeded", 1, 60}, {429, "Rate limit per minute", 2, 0},
		{429, "You've reached your usage limit for this model (resets in 10 hours).", 2, 0},
	} {
		t.Run(tc.msg, func(t *testing.T) {
			count := 0
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				count++
				return response(tc.status, fmt.Sprintf("{\"error\":{\"message\":%q}}", tc.msg)), nil
			}, 1)
			g.mu.Lock()
			g.config.Options.Retry = true
			g.config.Options.RetryMS = 0
			g.config.Options.Retries = 1
			g.mu.Unlock()
			start := time.Now().UnixMilli()
			w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			until := g.Snapshot().Accounts[0].Cooldowns["gemini-4-neon"]
			ms := int64(tc.wait) * 1000
			if ms > 0 {
				rows, e := g.store.history("calls")
				must(t, e)
				v, e := g.store.detail("calls", rows[0].ID)
				must(t, e)
				found := false
				for _, step := range v.Timeline {
					if step.Name == "模型冷却" && step.ResumeAt == until && strings.Contains(step.Note, "gemini-4-neon") {
						found = true
					}
				}
				if !found {
					t.Error("missing cooldown recovery timestamp")
				}
			}
			if w.Code != tc.status || count != tc.attempts || (ms == 0 && until != 0) || (ms > 0 && (until < start+ms || until > time.Now().UnixMilli()+ms)) {
				t.Fatalf("status %d, attempts %d, cooldown until %d", w.Code, count, until)
			}
		})
	}
}

func TestDailyQuotaEnvelopes(t *testing.T) {
	target := time.Now().Add(2 * time.Hour).Unix()
	details := A{A{"type.googleapis.com/google.internal.alkali.applications.makersuite.v1.GeminiApiErrorDetails", array(28, A{A{array(4, "GenerateRequestsPerProjectPerUserPerModelPerDay", 5, A{A{"model", "gemini-4-neon"}})}}, 32, A{target})}}
	for _, v := range []any{M{"error": M{"message": "Quota exceeded", "details": details}}, A{nil, A{8, "Quota exceeded", details}}} {
		raw, _ := json.Marshal(v)
		p := rpcError(429, string(raw))
		p.matchLimit("gemini-4-neon")
		if p.Kind != "daily" || p.Limit != "requests" || p.Until != target*1000 {
			t.Errorf("%T: %+v", v, p)
		}
	}
}

func TestPartialCatalogAndCompatibleRoutes(t *testing.T) {
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) { return response(200, sampleStream("ok", 1)), nil }, 1)
	for _, tc := range []struct{ path, body, want string }{
		{"/v1/v1/chat/completions", openAIRequest, "ok"},
		{"/chat//completions/", `{"messages":[{"role":"user","content":"hi"}]}`, "pg-gemini-3.8-flash"},
		{"/v1beta/models/gemini-4-neon:streamGenerateContent?alt=SSE", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "data: "},
		{"/v1/v1beta//models/", "", "\"models\""},
	} {
		w := apiCall(t, g, s, tc.path, tc.body)
		if w.Code != 200 || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("%s: %d %.150s", tc.path, w.Code, w.Body.String())
		}
	}
	g.mu.Lock()
	g.config.Options.CompatibleRoutes = false
	g.config.Accounts[0].Models = []Model{{Name: "gemini-4-argon"}}
	g.mu.Unlock()
	if w := apiCall(t, g, s, "/v1/v1/chat/completions", openAIRequest); w.Code != 404 {
		t.Errorf("strict mode: %d", w.Code)
	}
	if w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest); w.Code != 200 {
		t.Errorf("fallback: %d %.120s", w.Code, w.Body.String())
	}
	g.mu.Lock()
	g.config.Accounts[0].Verify = "Please verify"
	g.mu.Unlock()
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Please verify") || !strings.Contains(w.Body.String(), "authentication_error") {
		t.Fatal(w.Code, w.Body)
	}
}

func TestCatalogFallbackOrderingAndTier(t *testing.T) {
	g, s := testGateway(t, nil, 4)
	g.mu.Lock()
	accounts := g.config.Accounts
	accounts[0].Tier = "Free"
	accounts[0].Models = []Model{{Name: "gemini-4-neon", Tier: "Ultra"}}
	accounts[1].Models = []Model{{Name: "gemini-4-argon"}}
	accounts[3].Models = []Model{{Name: "gemini-4-neon", Tier: "Ultra"}}
	models, _ := catalog(accounts)
	g.mu.Unlock()
	m := resolveRequest(models, "pg-gemini-4-neon").model
	sessions, e := g.choose(s, m)
	must(t, e)
	if len(sessions) != 3 || sessions[0].id != "acc3" || sessions[1].id != "acc2" || sessions[2].id != "acc1" {
		t.Fatalf("bad fallback order or tier filter: %v", sessions)
	}
}

func TestIndependentTierUpdateAndControlCapture(t *testing.T) {
	for _, tc := range []struct {
		tier     string
		status   int
		expected string
	}{
		{"[1]", 500, "Pro"}, {`["other"]`, 200, "Ultra"}, {"[null]", 200, "Free"}, {"[]", 200, "Free"},
	} {
		t.Run(tc.tier, func(t *testing.T) {
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/GetAiStudioBenefitTier") {
					return response(200, tc.tier), nil
				}
				return response(tc.status, "[[]]"), nil
			}, 1)
			err := g.refresh(s, "acc0")
			if (err == nil) != (tc.status == 200) || g.Snapshot().Accounts[0].Tier != tc.expected {
				t.Fatalf("tier %s / err %v", g.Snapshot().Accounts[0].Tier, err)
			}
			apiCall(t, g, s, "/v1/models", "")
			rows, e := g.store.history("captures")
			must(t, e)
			if len(rows) != 2 {
				t.Fatalf("expected just the two upstream controls, got %d", len(rows))
			}
			for _, row := range rows {
				checkRequestID(t, row.ID)
				detail, e := g.store.detail("captures", row.ID)
				must(t, e)
				d := obj(detail.Data)
				if row.Category != "control" || row.Source != "Upstream" || row.AccountID != "acc0" || d["request"] != "[]" || d["requestHeaders"] != nil || row.Model == "GetAiStudioBenefitTier" && d["response"] != tc.tier {
					t.Error(row.Model, d)
				}
			}
		})
	}
}

func TestWildcardAPICORS(t *testing.T) {
	g, s := testGateway(t, nil, 0)
	g.mu.Lock()
	g.config.Options.TunnelEnabled = true
	g.mu.Unlock()
	for _, tunnel := range []bool{false, true} {
		request := func(method, key string, origins ...string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, "/v1/models", nil)
			for _, origin := range origins {
				r.Header.Add("Origin", origin)
			}
			if method == "OPTIONS" {
				r.Header.Set("Access-Control-Request-Method", "GET")
				r.Header.Set("Access-Control-Request-Headers", "authorization")
			}
			if key != "" {
				r.Header.Set("Authorization", "Bearer "+key)
			}
			w := httptest.NewRecorder()
			if tunnel {
				g.routeTunnel(nil, w, r)
			} else {
				g.api(s, w, r)
			}
			return w
		}
		for _, origin := range []string{"capacitor://localhost", "ionic://localhost", "custom://app.example:8888", "https://example.com", "null"} {
			preflight := request("OPTIONS", "", origin)
			missingKey := request("GET", "", origin)
			authorized := request("GET", g.DefaultKey(), origin)
			if preflight.Code != 204 || !strings.Contains(preflight.Header().Get("Access-Control-Allow-Headers"), "Authorization") ||
				missingKey.Code != 401 || authorized.Code != 200 {
				t.Fatalf("tunnel=%t origin=%s: %d / %d / %d", tunnel, origin, preflight.Code, missingKey.Code, authorized.Code)
			}
			for _, res := range []*httptest.ResponseRecorder{preflight, missingKey, authorized} {
				if res.Header().Get("Access-Control-Allow-Origin") != "*" || res.Header().Get("Access-Control-Allow-Credentials") != "" {
					t.Fatalf("tunnel=%t origin=%s status=%d headers=%v", tunnel, origin, res.Code, res.Header())
				}
			}
		}
		for _, origins := range [][]string{nil, {""}, {"ionic://localhost", "capacitor://localhost"}} {
			if request("OPTIONS", "", origins...).Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("tunnel=%t unexpected allowed origins: %v", tunnel, origins)
			}
		}
	}
}

func TestEmptyCatalogCORSAndErrorContracts(t *testing.T) {
	g, s := testGateway(t, nil, 0)
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("Origin", "https://example.com")
	req.Header.Set("Authorization", "Bearer "+g.DefaultKey())
	w := httptest.NewRecorder()
	g.api(s, w, req)
	var catalog M
	must(t, json.Unmarshal(w.Body.Bytes(), &catalog))
	if w.Code != 200 || len(arr(catalog["data"])) == 0 || w.Header().Get("Access-Control-Expose-Headers") != "Retry-After" {
		t.Fatal(w.Code, w.Header())
	}
	for _, tc := range []struct {
		status int
		typ    string
		code   any
	}{{401, "authentication_error", nil}, {403, "authentication_error", nil}, {404, "invalid_request_error", "model_not_found"}, {503, "api_error", nil}} {
		row := obj(errorBody(false, fail(tc.status, "test"))["error"])
		if row["type"] != tc.typ || row["code"] != tc.code {
			t.Error(row)
		}
	}
}
func TestQuotaNormalizationAndUsageSamples(t *testing.T) {
	q := LimitsByTier{"Ultra": {"pg-gemini-4-neon-high": {2, 33}, "pg-gemini-flash-latest": {5, 17}}}
	must(t, normalizeQuota(q))
	if len(q["Ultra"]) != 1 || q["Ultra"]["pg-gemini-4-neon"] != (Cap{2, 33}) {
		t.Error(q)
	}
	if normalizeQuota(LimitsByTier{"Ultra": {"gemini-4-neon": {4, 5}, "pg-gemini-4-neon-high": {8, 7}}}) == nil {
		t.Error("conflicting overrides")
	}
	v := Event{Time: time.Now().UnixMilli(), Status: 200, Duration: 5000, First: 100}
	v.observeUsage(Usage{Output: 300}, 100)
	v.observeUsage(Usage{Output: 310, Thoughts: 2}, 500)
	v.observeUsage(Usage{Output: 310, Thoughts: 2}, 1500)
	if generated, ms := v.speedSample(); generated != 12 || ms != 400 {
		t.Fatal(generated, ms)
	}
	c := Event{Time: v.Time, Status: 499}
	current, _ := accumulate([]*Event{&v, &c}, time.Now())
	if len(current) != 1 || number(current[0]["calls"]) != 2 || number(current[0]["failed"]) != 0 || number(current[0]["cancelled"]) != 1 {
		t.Fatal(current)
	}
}

func TestCaptureLargeClientAndContinuationExport(t *testing.T) {
	n := 0
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		n++
		if n == 1 {
			var v A
			must(t, parse(sampleStream("A", 22), &v))
			v[0] = append(arr(v[0]), array(0, A{array(8, "private-checkpoint")}))
			data, _ := json.Marshal(v)
			return response(200, string(data)), nil
		}
		return response(200, sampleStream("B", 1)), nil
	}, 1)
	// A Unicode suffix straddles the encrypted chunk boundary.
	prefix := strings.Split(openAIRequest, "你好")[0]
	text := strings.Repeat("x", archiveChunkBytes-len(prefix)-1) + "🙂中文" + strings.Repeat("z", 2<<20) + "尾部"
	raw := strings.Replace(openAIRequest, "你好", text, 1)
	w := apiCall(t, g, s, "/v1/chat/completions", raw)
	if w.Code != 200 || n != 2 {
		t.Fatalf("generation %d, attempts %d: %.120s", w.Code, n, w.Body.String())
	}
	rows, e := g.store.history("captures")
	must(t, e)
	if len(rows) != 1 || rows[0].ByteSize < 3*len(text) || rows[0].Data != nil {
		t.Fatal("missing summary or incorrect stored size")
	}
	id := rows[0].ID
	v, e := g.store.detail("captures", id)
	must(t, e)
	if got := obj(v.Data); len(v.RequestParts) != 3 || len(str(got["request"])) > requestPreviewBytes+100 || strings.Contains(str(got["request"]), "尾部") {
		t.Fatal("expected previews for all requests", v.RequestParts)
	}
	handler := g.Admin("test-console", http.NotFoundHandler())
	post := func(req M, token string) *httptest.ResponseRecorder {
		data, _ := json.Marshal(req)
		r := httptest.NewRequest("POST", "/admin/exportCapture", strings.NewReader(string(data)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec
	}
	if code := post(M{"id": id}, g.DefaultKey()).Code; code != 401 {
		t.Fatal("API key cannot export", code)
	}
	res := post(M{"id": id}, "test-console")
	var full M
	must(t, json.Unmarshal(res.Body.Bytes(), &full))
	if str(full["request"]) != raw || len(arr(full["upstreamRounds"])) != 2 {
		t.Fatal("incomplete export")
	}
	for i, row := range arr(full["upstreamRounds"]) {
		sent := str(obj(row)["sent"])
		if !strings.Contains(sent, text) || !json.Valid([]byte(sent)) || strings.Contains(sent, "!offline") || strings.Contains(sent, "private-checkpoint") || !strings.Contains(sent, "已隐藏签名") || i == 1 && !strings.Contains(sent, "已隐藏续写标记") {
			t.Errorf("incomplete or unredacted round %d, bytes %d", i, len(sent))
		}
		if i == 1 && post(M{"id": id, "part": i + 1}, "test-console").Body.String() != sent {
			t.Error("wrong round exported")
		}
	}
	var count int
	must(t, g.store.db.QueryRow("SELECT count(*) FROM capture_parts WHERE instr(payload,'private-checkpoint') OR instr(payload,'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx')").Scan(&count))
	if count != 0 {
		t.Fatal("plaintext in stored chunks")
	}
	must(t, g.store.clear("captures"))
	must(t, g.store.db.QueryRow("SELECT count(*) FROM capture_parts").Scan(&count))
	if count != 0 {
		t.Fatal("orphaned parts", count)
	}
}

func TestCaptureArchiveBudgetIsAtomic(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	lim := Limits{Days: 1, MB: 1, Enabled: true}
	first := Event{ID: "first", Time: time.Now().UnixMilli(), Data: M{"request": "keep"}}
	must(t, g.store.append("captures", first, lim))
	a := &captureArchive{store: g.store, id: "huge", budget: 1 << 20}
	defer a.close()
	preview := a.record(0, []byte(strings.Repeat("a", 800<<10)))
	a.record(1, []byte(strings.Repeat("b", 400<<10)))
	if err := g.store.append("captures", Event{ID: a.id, Time: first.Time, archive: a, Data: M{"request": preview}}, lim); err == nil {
		t.Fatal("oversized capture accepted")
	}
	rows, e := g.store.history("captures")
	must(t, e)
	if len(rows) != 1 || rows[0].ID != "first" {
		t.Fatal("previous capture lost")
	}
	// A single large field may also be exported as plain text.
	b := &captureArchive{store: g.store, id: "ok", budget: 1 << 20}
	defer b.close()
	payload := strings.Repeat("好", 10000)
	must(t, g.store.append("captures", Event{ID: b.id, Time: first.Time, archive: b, Data: M{"request": b.record(0, []byte(payload))}}, lim))
	row, e := g.store.detail("captures", b.id)
	must(t, e)
	var body strings.Builder
	must(t, g.store.writePart(context.Background(), &body, row, 0, false))
	if body.String() != payload {
		t.Error("single request truncated")
	}
}

func TestSettingBoundsAndExistingQuotaOverrides(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	c := g.Snapshot()
	if !c.Options.CompatibleRoutes {
		t.Error("compatibility should default on")
	}
	for _, tc := range []struct {
		port, retries int
		valid         bool
	}{{1024, 1, false}, {1025, 1, true}, {65535, 5, true}, {65536, 5, false}, {18080, 0, false}, {18080, 10, true}, {18080, 11, false}} {
		o := c.Options
		o.Port = tc.port
		o.Retries = tc.retries
		if (o.check() == nil) != tc.valid {
			t.Error(tc)
		}
	}
	c.Options.CompatibleRoutes = false
	c.Quota = LimitsByTier{"Pro": {"pg-gemini-4-neon-low": {55, 123}, "pg-gemini-flash-latest": {1, 1}}}
	must(t, g.store.Save(c))
	loaded, err := g.store.Load()
	must(t, err)
	if loaded.Options.CompatibleRoutes || len(loaded.Quota["Pro"]) != 1 || loaded.Quota["Pro"]["pg-gemini-4-neon"] != (Cap{55, 123}) {
		t.Error("saved settings were not restored")
	}
}
