package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

// All cases use only the synthetic upstream on the test HTTP transport.
func TestRetryAndSwitchLimits(t *testing.T) {
	for _, tc := range []struct {
		name               string
		action             retryAction
		retry, change      bool
		accounts, attempts int
		want               string
	}{
		{"independent", retryAndSwitch, true, true, 0, 0, "000111222"},
		{"account limit", retryAndSwitch, true, true, 2, 0, "000111"},
		{"total limit", retryAndSwitch, true, true, 0, 4, "0001"},
		{"one attempt", retryAndSwitch, true, true, 0, 1, "0"},
		{"no retry", retryAndSwitch, false, true, 0, 0, "012"},
		{"no switching", retryAndSwitch, true, false, 0, 0, "000"},
		{"both off", retryAndSwitch, false, false, 0, 0, "0"},
		{"retry only", retryOnly, true, true, 0, 0, "000"},
		{"switch only", switchOnly, true, true, 0, 0, "012"},
		{"return", stopTrying, true, true, 0, 0, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits strings.Builder
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				cookie, _ := r.Cookie("SAPISID")
				hits.WriteString(strings.TrimPrefix(cookie.Value, "acc"))
				return response(503, `{"error":{"message":"Unavailable"}}`), nil
			}, 3)
			g.mu.Lock()
			o := &g.config.Options
			o.Retry, o.Retries, o.RetryMS = tc.retry, 2, 0
			p := &o.RetryPolicy
			p.Switch, p.MaxAccounts, p.MaxAttempts = tc.change, tc.accounts, tc.attempts
			p.Rules.Service, p.ServiceSeconds = tc.action, 0
			g.mu.Unlock()
			w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			if w.Code != 503 || hits.String() != tc.want {
				t.Fatalf("status %d, attempts %q, want %q", w.Code, hits.String(), tc.want)
			}
			v := storedCall(t, g)
			if v.Attempts != len(tc.want) || v.UpstreamRequests != len(tc.want) || v.Switches != int(tc.want[len(tc.want)-1]-'0') || v.Retries != v.Attempts-v.Switches-1 || v.Refreshes != 0 {
				t.Fatalf("attempts=%d, upstream=%d, switches=%d, retries=%d, refreshes=%d", v.Attempts, v.UpstreamRequests, v.Switches, v.Retries, v.Refreshes)
			}
			for _, a := range g.Snapshot().Accounts {
				if len(a.Cooldowns) != 0 {
					t.Fatal("disabled cooldown applied")
				}
			}
		})
	}
}

func dailyError(t *testing.T, model string, rpc bool) *http.Response {
	t.Helper()
	quota := array(4, "GenerateRequestsPerProjectPerUserPerModelPerDay", 5, A{A{"model", model}})
	details := A{A{"type.googleapis.com/google.internal.alkali.applications.makersuite.v1.GeminiApiErrorDetails", array(28, A{A{quota}}, 32, A{time.Now().Add(2 * time.Hour).Unix()})}}
	if rpc {
		raw, _ := json.Marshal(A{8, "Quota exceeded", details})
		return response(200, "[,"+string(raw)+"]")
	}
	raw, _ := json.Marshal(M{"error": M{"message": "Quota exceeded", "details": details}})
	return response(429, string(raw))
}

func TestRetryDailyLimit(t *testing.T) {
	const model = "gemini-4-neon"
	for _, tc := range []struct {
		name                string
		daily, success, rpc bool
	}{
		{"recovered", true, true, false},
		{"recovered RPC", true, true, true},
		{"still exhausted", true, false, false},
		{"cooldown disabled", false, false, false},
		{"cooldown disabled RPC", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := 0
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				hits++
				if hits >= 3 && tc.success || hits >= 4 {
					return response(200, sampleStream("ok", 1)), nil
				}
				return dailyError(t, model, tc.rpc), nil
			}, 1)
			g.mu.Lock()
			o := &g.config.Options
			o.Retry, o.Retries, o.RetryMS = true, 2, 1
			o.RetryPolicy.DailyCooldown = tc.daily
			o.RetryPolicy.Rules.Daily = retryAndSwitch
			g.mu.Unlock()
			w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			if hits != 3 || tc.success != (w.Code == 200) {
				t.Fatalf("attempts %d, result %d", hits, w.Code)
			}
			v := storedCall(t, g)
			if v.Retries != 2 || v.RetryWaitMS < 2 || v.Refreshes != 0 || !slices.ContainsFunc(v.Timeline, func(step Step) bool {
				return step.Name == "自动重试" && strings.Contains(step.Note, "每日额度耗尽")
			}) {
				t.Errorf("timeline %v, wait %d", v.Timeline, v.RetryWaitMS)
			}
			var accepted, denied int
			for _, c := range v.Charges {
				if c.Accepted {
					accepted++
				}
				if c.Limit == "requests" {
					denied++
				}
			}
			if (tc.success && (accepted != 1 || denied != 2)) || (!tc.success && (accepted != 0 || denied != 3)) {
				t.Errorf("misreported quota: %+v", v.Charges)
			}
			a := g.Snapshot().Accounts[0]
			if tc.daily && !tc.success {
				if a.CooldownKinds[model] != "requests" || a.Cooldowns[model] <= time.Now().Add(time.Hour).UnixMilli() {
					t.Error("missing daily cooldown")
				}
			} else if len(a.Cooldowns) > 0 || apiCall(t, g, s, "/v1/chat/completions", openAIRequest).Code != 200 {
				t.Error("account should be reusable")
			}
		})
	}
}

func TestRetryClearDailyLeavesOtherLimits(t *testing.T) {
	g, s := testGateway(t, nil, 1)
	until := time.Now().Add(time.Hour).UnixMilli()
	g.mu.Lock()
	a := &g.config.Accounts[0]
	a.Cooldowns = map[string]int64{"a": until, "b": until, "c": until, "rate": until, "*": until}
	a.CooldownKinds = map[string]string{"a": "requests", "b": "tokens", "c": "both"}
	previous := *a
	version := g.settingsVersion
	g.mu.Unlock()
	patch := fmt.Sprintf(`{"version":%q,"options":{"retryPolicy":{"dailyCooldown":false,"maxAccounts":3,"rules":{"daily":"retry"}}}}`, version)
	must(t, g.savePreferences([]byte(patch)))
	if len(previous.Cooldowns) != 5 {
		t.Fatal("mutated running snapshot")
	}
	g.recordFailure(s, s.sessions["acc0"], previous, "a", &Event{}, &problem{Code: 429, Limit: "requests"}, until)
	cfg, e := g.store.Load()
	must(t, e)
	a = &cfg.Accounts[0]
	policy := cfg.Options.RetryPolicy
	if len(a.Cooldowns) != 2 || a.Cooldowns["rate"] != until || a.Cooldowns["*"] != until || len(a.CooldownKinds) != 0 || policy.DailyCooldown || !policy.Switch || policy.MaxAccounts != 3 || policy.Rules.Daily != retryOnly || policy.Rules.Service != retryAndSwitch {
		t.Fatalf("wrong save after disabling: %+v %v", policy, a.Cooldowns)
	}
}

func TestRetryAuthSeparateAndBounded(t *testing.T) {
	for _, tc := range []struct {
		name        string
		refresh     bool
		limit, want int
	}{
		{"disabled", false, 0, 1}, {"once despite other errors", true, 0, 3}, {"no spare attempts", true, 1, 1}, {"refresh consumes budget", true, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := 0
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				switch endpointForLog(r.URL.String()) {
				case "AIStudioPage":
					return response(200, "{}"), nil
				case "GetLoggingContext":
					return response(200, "[1,true]"), nil
				}
				hits++
				if hits == 2 {
					return response(503, `{"error":{"message":"Unavailable"}}`), nil
				}
				return response(403, deniedRPC), nil
			}, 2)
			g.mu.Lock()
			o := &g.config.Options
			o.Retry, o.RetryMS = true, 0
			o.RetryPolicy.Refresh, o.RetryPolicy.MaxAttempts = tc.refresh, tc.limit
			o.RetryPolicy.Rules.Auth = stopTrying
			g.mu.Unlock()
			apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			v := storedCall(t, g)
			if hits != tc.want || v.Refreshes != min(1, tc.want-1) || v.Retries != max(tc.want-2, 0) || v.Switches != 0 {
				t.Fatalf("hits=%d, refreshes=%d, retries=%d, switches=%d", hits, v.Refreshes, v.Retries, v.Switches)
			}
		})
	}
}

func TestRetryWaitPolicy(t *testing.T) {
	o := defaults().Options
	for _, tc := range []struct {
		mode  string
		waits []int
	}{
		{"fixed", []int{5, 5, 5, 5}}, {"linear", []int{5, 10, 15, 20}}, {"exponential", []int{5, 10, 20, 40, 60, 60}},
	} {
		o.RetryPolicy.Interval = tc.mode
		for i, want := range tc.waits {
			if got, ok := o.retryWait(i+1, 0); !ok || got != time.Duration(want)*time.Second {
				t.Errorf("%s %d: %s", tc.mode, i, got)
			}
		}
	}
	now := time.Now().Truncate(time.Second).UTC()
	for k, n := range map[string]int64{"8": 8, "bad": 0, "-1": 0, now.Add(8 * time.Second).Format(http.TimeFormat): 8} {
		if v := parseRetryAfter(k, now); v != n {
			t.Errorf("bad Retry-After: %d", v)
		}
	}
	if wait, ok := o.retryWait(1, 9); !ok || wait != 9*time.Second {
		t.Error("ignored server delay")
	}
	if _, ok := o.retryWait(1, 61); ok {
		t.Error("would send before upstream permits")
	}
	var count atomic.Int32
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		count.Add(1)
		resp := response(429, `{"error":{"message":"rate limit per minute"}}`)
		resp.Header.Set("Retry-After", "120")
		return resp, nil
	}, 1)
	g.mu.Lock()
	g.config.Options.Retry = true
	g.config.Options.RetryMS = 0
	g.mu.Unlock()
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if count.Load() != 1 || w.Code != 429 || w.Header().Get("Retry-After") != "120" {
		t.Fatalf("got %d attempts, response %d, Retry-After %q", count.Load(), w.Code, w.Header().Get("Retry-After"))
	}
}

func TestRetryCancellationDuringBackoff(t *testing.T) {
	first := make(chan struct{}, 1)
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
		first <- struct{}{}
		return response(503, `{"error":{"message":"Unavailable"}}`), nil
	}, 2)
	g.mu.Lock()
	g.config.Options.Retry = true
	g.config.Options.RetryMS = 60000
	g.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(openAIRequest)).WithContext(ctx)
	req.Header.Set("X-Api-Key", g.DefaultKey())
	done := make(chan struct{})
	go func() { defer close(done); g.api(s, httptest.NewRecorder(), req) }()
	select {
	case <-first:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not start")
	}
	time.Sleep(40 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation stuck")
	}
	if len(first) > 0 {
		t.Fatal("retried after cancellation")
	}
	v := storedCall(t, g)
	if v.Retries != 0 || v.Switches != 0 || v.Status != 499 {
		t.Fatalf("cancelled retry: %d %d %d", v.Retries, v.Switches, v.Status)
	}
}

func TestCommonUpstreamErrors(t *testing.T) {
	var rows []struct {
		HTTP                    int
		Body                    json.RawMessage
		Category                string
		Retry, Switch, Cooldown bool
	}
	must(t, json.Unmarshal([]byte(wireFixture(t, "upstream-errors")), &rows))
	for _, row := range rows {
		p := rpcError(row.HTTP, string(row.Body))
		p.matchLimit("gemini-4-neon")
		policy := defaultRetryPolicy()
		rule := policy.failure(p, p, false)
		if rule.name != row.Category || rule.retry() != row.Retry || rule.switchAccount() != row.Switch || (rule.cooldown > 0) != row.Cooldown {
			t.Errorf("%d %s: wrong retry defaults: %+v", row.HTTP, row.Category, rule)
		}
		if row.Category == "" {
			policy.Rules.Other = retryAndSwitch
			if got := policy.failure(p, p, false); got.action != rejectRequest {
				t.Errorf("fixed rejection %d is configurable: %+v", row.HTTP, got)
			}
		}
		policy.DailyCooldown = false
		if (policy.failure(p, p, false).cooldown > 0) != (row.Cooldown && row.Category != "每日额度耗尽") {
			t.Errorf("daily toggle: %s", row.Category)
		}
	}
}

// First send fails as specified, the next always succeeds. Count actual
// requests and the selected accounts independently of the gateway trace.
func TestSharedRetryExchanges(t *testing.T) {
	var cases []struct {
		Name, Body, Accounts string
		HTTP, Result, Limit  int
		Failures             int
		After                *int
		Rules                json.RawMessage
	}
	must(t, json.Unmarshal([]byte(wireFixture(t, "retry-exchanges")), &cases))
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			var sent strings.Builder
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/GenerateContent") {
					return response(200, "[]"), nil
				}
				cookie, _ := r.Cookie("SAPISID")
				if cookie == nil || (cookie.Value != "acc0" && cookie.Value != "acc1") {
					return nil, fmt.Errorf("unexpected test account")
				}
				sent.WriteByte('A' + cookie.Value[3] - '0')
				if sent.Len() > max(tc.Failures, 1) {
					return response(200, sampleStream("ok", 1)), nil
				}
				res := response(tc.HTTP, tc.Body)
				if tc.After != nil {
					res.Header.Set("Retry-After", strconv.Itoa(*tc.After))
				}
				return res, nil
			}, 2)
			policy := defaultRetryPolicy()
			policy.MaxAttempts = tc.Limit
			if len(tc.Rules) > 0 {
				must(t, json.Unmarshal(tc.Rules, &policy.Rules))
			}
			must(t, policy.check())
			g.mu.Lock()
			o := &g.config.Options
			o.Retry, o.Retries, o.RetryMS = true, 1, 0
			o.RetryPolicy = policy
			g.mu.Unlock()
			w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			v := storedCall(t, g)
			if sent.String() != tc.Accounts || w.Code != tc.Result || v.Status != tc.Result {
				t.Fatalf("sent %s, HTTP %d, record %d, want %s and %d · %v", sent.String(), w.Code, v.Status, tc.Accounts, tc.Result, v.Timeline)
			}
			if v.Retries != strings.Count(tc.Accounts, "A")-1 || v.Switches != strings.Count(tc.Accounts, "B") {
				t.Errorf("retry/switch %d/%d for %s", v.Retries, v.Switches, sent.String())
			}
			if tc.After != nil && *tc.After > 60 && w.Code != 200 && w.Header().Get("Retry-After") != strconv.Itoa(*tc.After) {
				t.Errorf("missing Retry-After: %v", w.Header())
			}
			if tc.HTTP == 404 && len(g.Snapshot().Accounts[0].Cooldowns) > 0 {
				t.Error("routing error cooled down the model")
			}
			if tc.Name == "routing-stop" && strings.Contains(w.Body.String(), "model_not_found") {
				t.Error("routing glitch reported as missing model")
			}
			if tc.HTTP == 499 && strings.Count(w.Body.String(), "HTTP 499") != 1 {
				t.Error("response should identify the upstream 499 once")
			}
			if tc.Name == "verify-stop" && g.Snapshot().Accounts[0].Verify == "" {
				t.Error("verification status missing")
			}
		})
	}
}

func TestMisdirectedConnectionIsIsolated(t *testing.T) {
	remote := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.RemoteAddr)
	}))
	remote.EnableHTTP2 = true
	remote.StartTLS()
	defer remote.Close()
	s := &session{http: remote.Client()}
	send := func(fresh bool) string {
		req, err := http.NewRequest(http.MethodPost, remote.URL, nil)
		must(t, err)
		res, err := s.doUpstream(req, fresh)
		must(t, err)
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		must(t, err)
		return string(body)
	}
	first := send(false)
	if send(true) == first || send(false) != first {
		t.Fatal("fresh retry must use its own connection without replacing the shared transport")
	}
}

func TestRetryTimeAndErrorClasses(t *testing.T) {
	policy := defaultRetryPolicy()
	policy.RateSeconds = 17
	policy.ServiceSeconds = 0
	policy.Rules.Timeout = switchOnly
	policy.Rules.Disconnect = stopTrying
	policy.Rules.Signing = retryOnly
	cases := []struct {
		err     error
		signing bool
		want    string
		action  retryAction
	}{
		{context.DeadlineExceeded, false, "上游连接超时", switchOnly},
		{broken, false, "上游连接中断", stopTrying},
		{fmt.Errorf("failed"), true, "签名失败", retryOnly},
		{rpcError(504, "{}"), false, "上游服务异常", retryAndSwitch},
		{rpcError(429, `{"error":{"message":"rate limit per minute"}}`), false, "临时限流", retryAndSwitch},
		{rpcError(503, `{"error":{"message":"This model is currently experiencing high demand."}}`), false, "模型高负载", retryAndSwitch},
		{rpcError(403, `{"error":{"message":"Your account must be verified before it can continue using the Gemini API."}}`), false, "账号需要验证", switchOnly},
	}
	for _, c := range cases {
		got := policy.failure(c.err, classify(c.err), c.signing)
		if got.name != c.want || got.action != c.action || got.cooldown != 0 {
			t.Errorf("%v: got %+v", c.err, got)
		}
	}
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		return dailyError(t, "gemini-4-carbon", false), nil
	}, 1)
	g.mu.Lock()
	g.config.Options.RetryPolicy = policy
	g.mu.Unlock()
	start := time.Now()
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	a := g.Snapshot().Accounts[0]
	if w.Code != 429 || a.Cooldowns["gemini-4-neon"] < start.Add(17*time.Second).UnixMilli() || a.Cooldowns["gemini-4-neon"] > time.Now().Add(17*time.Second).UnixMilli() || len(a.CooldownKinds) > 0 {
		t.Fatal("unrelated daily quota should use generic limit policy")
	}
}

func TestRetryPreferenceChanges(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	patch := func(options string) error {
		g.mu.Lock()
		version := g.settingsVersion
		g.mu.Unlock()
		return g.savePreferences([]byte(fmt.Sprintf(`{"version":%q,"options":%s}`, version, options)))
	}
	must(t, patch(`{"retry":true,"retries":10,"retryPolicy":{"interval":"exponential","rules":{"daily":"retrySwitch","other":"retry"}}}`))
	before := g.Snapshot().Options
	for _, policy := range []string{`{"maxAttempts":-1}`, `{"maxAccounts":1}`, `{"interval":"random"}`, `{"rateSeconds":86401}`, `{"serviceSeconds":-1}`, `{"rules":{"daily":"unknown"}}`, `{"rules":{"auth":"retry"}}`, `{"rules":{"verify":"retrySwitch"}}`} {
		if patch(`{"retryPolicy":`+policy+`}`) == nil || g.Snapshot().Options != before {
			t.Errorf("accepted invalid %s", policy)
		}
	}
	loaded, e := g.store.Load()
	must(t, e)
	if loaded.Options != before || before.RetryPolicy.Rules.Daily != retryAndSwitch || before.RetryPolicy.Rules.Other != retryOnly || before.Retries != 10 || !before.RetryPolicy.Refresh {
		t.Fatal("round-trip lost settings")
	}
	old := defaults().Options
	must(t, json.Unmarshal([]byte(`{"retry":true,"retries":4,"retryMs":123}`), &old))
	if !old.Retry || old.Retries != 4 || old.RetryMS != 123 || old.RetryPolicy != defaultRetryPolicy() {
		t.Error("old configuration lost defaults")
	}
	must(t, json.Unmarshal([]byte(`{"retryPolicy":{"rules":{"service":"switch"}}}`), &old))
	if old.RetryPolicy.Rules.Other != stopTrying || old.RetryPolicy.Rules.Service != switchOnly {
		t.Error("adding the catch-all overwrote old settings")
	}
}

func TestRetryDoesNotRestartPartialGenerationOrContinuation(t *testing.T) {
	for _, continuation := range []bool{false, true} {
		calls := 0
		g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				if !continuation {
					b := sampleStream("part", 1)
					return response(200, b[:len(b)-4]), nil
				}
				var v A
				_ = parse(sampleStream("part", 22), &v)
				v[0] = append(arr(v[0]), array(0, A{array(8, "next")}))
				b, _ := json.Marshal(v)
				return response(200, string(b)), nil
			}
			return response(503, "{}"), nil
		}, 2)
		g.mu.Lock()
		g.config.Options.Retry = true
		g.config.Options.RetryMS = 0
		g.config.Options.RetryPolicy.Rules.Disconnect = retryAndSwitch
		if continuation {
			g.config.Options.RetryPolicy.MaxAttempts = 1
		}
		g.mu.Unlock()
		apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
		want := 1
		if continuation {
			want = 2
		}
		v := storedCall(t, g)
		if calls != want || v.Rounds != want-1 || v.Retries != 0 || v.Switches != 0 || v.UpstreamRequests != want || v.Attempts != 1 {
			t.Fatalf("continuation=%v requests=%d attempts=%d switches=%d retries=%d rounds=%d", continuation, calls, v.Attempts, v.Switches, v.Retries, v.Rounds)
		}
	}
}

func TestRetryTimeoutWhileWaitingForBody(t *testing.T) {
	hits := 0
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		hits++
		if hits == 1 {
			resp := response(200, "")
			resp.Body = io.NopCloser(iotest.ErrReader(context.DeadlineExceeded))
			return resp, nil
		}
		return response(200, sampleStream("ok", 1)), nil
	}, 1)
	g.mu.Lock()
	g.config.Options.Retry = true
	g.config.Options.RetryMS = 0
	g.config.Options.RetryPolicy.Rules.Disconnect = stopTrying
	g.mu.Unlock()
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	v := storedCall(t, g)
	if w.Code != 200 || hits != 2 || v.Retries != 1 || len(v.Charges) != 1 || !slices.ContainsFunc(v.Timeline, func(step Step) bool {
		return step.Name == "自动重试" && strings.Contains(step.Note, "上游连接超时")
	}) {
		t.Fatalf("HTTP %d, attempts %d: %+v", w.Code, hits, v.Timeline)
	}
}

func TestSearchPreludeDoesNotCommitFailedAttempt(t *testing.T) {
	hits := 0
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		hits++
		query := "discard-me"
		end := A{14, "Unavailable"}
		var frames A
		if hits > 1 {
			query, end = "keep-me", A{0}
			frames = append(frames, A{A{array(0, A{A{A{nil, "done"}}, "model"}, 1, 1)}})
		}
		meta := A{A{array(7, array(4, A{query}))}}
		body, err := json.Marshal(A{append(A{meta}, frames...), end})
		must(t, err)
		return response(200, string(body)), nil
	}, 1)
	g.mu.Lock()
	g.config.Options.Retry = true
	g.config.Options.RetryMS = 0
	g.mu.Unlock()
	w := apiCall(t, g, s, jsonStreamPath, geminiHeartbeatRequest)
	v := storedCall(t, g)
	body := w.Body.String()
	if w.Code != 200 || hits != 2 || v.Retries != 1 || strings.Contains(body, "discard-me") ||
		strings.Count(body, "keep-me") != 1 || !strings.Contains(body, "done") {
		t.Fatalf("HTTP %d after %d attempts (%d retries): %s", w.Code, hits, v.Retries, body)
	}
}

func TestDailyCooldownOnFailedContinuation(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		hits := 0
		g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
			hits++
			if hits != 1 {
				return dailyError(t, "gemini-4-neon", true), nil
			}
			var v A
			_ = parse(sampleStream("first", 22), &v)
			v[0] = append(arr(v[0]), array(0, A{array(8, "next")}))
			b, _ := json.Marshal(v)
			return response(200, string(b)), nil
		}, 1)
		g.mu.Lock()
		g.config.Options.RetryPolicy.DailyCooldown = enabled
		g.config.Options.RetryPolicy.Rules.Daily = retryAndSwitch
		g.config.Options.Retry = true
		g.config.Options.RetryMS = 0
		g.mu.Unlock()
		w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
		v := storedCall(t, g)
		cool := g.Snapshot().Accounts[0].Cooldowns["gemini-4-neon"] > time.Now().UnixMilli()
		if w.Code != 429 || hits != 2 || v.Rounds != 1 || v.Retries != 0 || cool != enabled {
			t.Fatalf("daily cooldown %t: HTTP %d after %d sends, cooled=%t", enabled, w.Code, hits, cool)
		}
		if enabled {
			w = apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			if w.Code != 429 || hits != 2 {
				t.Fatal("sent another request for the cooled model")
			}
		}
	}
}

func TestRetryContinuationPreservesCheckpointAndOutput(t *testing.T) {
	for _, code := range []int{503, 429, 403} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var calls int
			var stamps []string
			var bodyLimit []int64
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				switch endpointForLog(r.URL.String()) {
				case "AIStudioPage":
					return response(200, "{}"), nil
				case "GetLoggingContext":
					return response(200, "[1,true]"), nil
				}
				var wire A
				must(t, json.NewDecoder(r.Body).Decode(&wire))
				stamps = append(stamps, str(at(wire, 16)))
				bodyLimit = append(bodyLimit, number(at(wire, 3, 3)))
				calls++
				switch calls {
				case 1:
					var v A
					must(t, parse(sampleStream("first", 22), &v))
					v[0] = append(arr(v[0]), array(0, A{array(8, "resume")}))
					b, err := json.Marshal(v)
					must(t, err)
					return response(200, string(b)), nil
				case 2:
					if code == 403 {
						return response(403, deniedRPC), nil
					}
					return response(code, `{"error":{"message":"Request limit per minute"}}`), nil
				default:
					return response(200, sampleStream("last", 1)), nil
				}
			}, 2)
			g.mu.Lock()
			g.config.Options.Retry = true
			g.config.Options.RetryMS = 0
			g.mu.Unlock()
			w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			v := storedCall(t, g)
			if w.Code != 200 || !strings.Contains(w.Body.String(), "firstlast") || !slices.Equal(stamps, []string{"", "resume", "resume"}) ||
				len(bodyLimit) != 3 || bodyLimit[1] != bodyLimit[2] || bodyLimit[1] <= bodyLimit[0] || v.Switches != 0 || v.Rounds != 1 ||
				v.Attempts != 2 || v.UpstreamRequests != 3 || v.Refreshes+v.Retries != 1 || (v.Refreshes == 1) != (code == 403) ||
				len(v.Charges) != 1 || v.Charges[0].Tokens != 26 {
				t.Fatalf("http=%d calls=%d checkpoints=%v ceilings=%v attempts=%d rounds=%d retry=%d refresh=%d charges=%+v", w.Code, calls, stamps, bodyLimit, v.Attempts, v.Rounds, v.Retries, v.Refreshes, v.Charges)
			}
		})
	}
}

func TestFailedPreludeDoesNotReplaceNextAccountUsage(t *testing.T) {
	for _, prefix := range []string{"", `[null,null,[900,100,1000]]`} {
		calls := 0
		g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return response(200, `[[`+prefix+`],[14,"Unavailable"]]`), nil
			}
			return response(200, sampleStream("ok", 1)), nil
		}, 2)
		w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
		v := storedCall(t, g)
		if w.Code != 200 || calls != 2 || len(v.Charges) != 2 || v.Charges[0].Accepted != (prefix != "") || v.Usage.Total != 19 ||
			!v.Charges[1].Accepted || v.Charges[1].Tokens != 19 || !inScope(&v, recordSelection{v.Charges[0].AccountID: true}, 0, 0) ||
			prefix != "" && v.Charges[0].Tokens != 1000 {
			t.Fatalf("http=%d attempts=%d usage=%+v charges=%+v", w.Code, calls, v.Usage, v.Charges)
		}
	}
}

func TestRPCNamePreservedForGemini(t *testing.T) {
	for code, want := range map[int]string{1: "CANCELLED", 2: "UNKNOWN", 6: "ALREADY_EXISTS", 9: "FAILED_PRECONDITION", 10: "ABORTED", 11: "OUT_OF_RANGE", 12: "UNIMPLEMENTED", 15: "DATA_LOSS"} {
		p := rpcError(0, fmt.Sprintf(`[%d,"synthetic"]`, code))
		if p.RPCStatus != want {
			t.Errorf("%d: %s", code, p.RPCStatus)
		}
	}
}
