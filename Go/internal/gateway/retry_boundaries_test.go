package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

// Wait until A is already generating, then cool it through a second real API
// request. Only future sends should be affected by the new cooldown.
func TestConcurrentCooldownDoesNotInvalidateResponse(t *testing.T) {
	for _, mode := range []string{"success", "stream", "login", "verify", "daily"} {
		t.Run(mode, func(t *testing.T) {
			hold, release := make(chan struct{}), make(chan struct{})
			var hits atomic.Int32
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				if hits.Add(1) != 1 {
					return response(503, "{}"), nil
				}
				if mode == "stream" {
					pr, pw := io.Pipe()
					go func() {
						defer pw.Close()
						// The separate space write cannot complete until the decoder has consumed the preceding frame.
						_, _ = io.WriteString(pw, `[[[[[[[[null,"first"]],"model"]]]],`)
						_, _ = io.WriteString(pw, " ")
						close(hold)
						<-release
						_, _ = io.WriteString(pw, `[[[[[[null,"last"]],"model"],1]],null,[12,7,19]]],[0]]`)
					}()
					res := response(200, "")
					res.Body = pr
					return res, nil
				}
				close(hold)
				<-release
				switch mode {
				case "login":
					return response(401, "{}"), nil
				case "verify":
					return response(403, "Your account must be verified before it can continue using the Gemini API."), nil
				case "daily":
					return dailyError(t, "gemini-4-neon", false), nil
				}
				return response(200, sampleStream("original", 1)), nil
			}, 2)
			g.mu.Lock()
			o := &g.config.Options
			o.Sticky = true
			o.Retry = false
			o.RetryPolicy.Refresh = false
			rules := &o.RetryPolicy.Rules
			rules.Service = stopTrying
			rules.Auth = stopTrying
			rules.Verify = stopTrying
			rules.Daily = stopTrying
			g.mu.Unlock()
			first := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				req := openAIRequest
				if mode == "stream" {
					req = strings.TrimSuffix(req, "}") + `,"stream":true}`
				}
				first <- apiCall(t, g, s, "/v1/chat/completions", req)
			}()
			select {
			case <-hold:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("request did not reach upstream")
			}
			second := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			close(release)
			var res *httptest.ResponseRecorder
			select {
			case res = <-first:
			case <-time.After(5 * time.Second):
				t.Fatal("request did not finish")
			}
			a := g.Snapshot().Accounts[0]
			if second.Code != 503 || hits.Load() != 2 || a.Cooldowns["gemini-4-neon"] <= time.Now().UnixMilli() {
				t.Fatalf("second=%d sends=%d cooldown=%v", second.Code, hits.Load(), a.Cooldowns)
			}
			ok := false
			switch mode {
			case "login":
				ok = res.Code == 401 && a.LoginRequired
			case "verify":
				ok = res.Code == 403 && a.Verify != ""
			case "daily":
				ok = res.Code == 429 && a.CooldownKinds["gemini-4-neon"] == "requests" && a.Cooldowns["gemini-4-neon"] > time.Now().Add(time.Hour).UnixMilli()
			case "stream":
				ok = res.Code == 200 && strings.Contains(res.Body.String(), "first") && strings.Contains(res.Body.String(), "last") && !strings.Contains(res.Body.String(), `"error"`)
			default:
				ok = res.Code == 200 && strings.Contains(res.Body.String(), "original")
			}
			if !ok {
				t.Fatalf("first response or account state lost: HTTP %d: %s", res.Code, res.Body.String())
			}
		})
	}
}

func TestRetryBoundaryPreludeAndTerminal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		candidate A
		replay    bool
	}{
		{"signature", array(0, A{A{array(14, "discard-this")}, "model"}), true},
		{"stop", array(1, 1), true}, {"checkpoint", array(1, 22, 8, "resume"), true},
		{"safety", array(1, 3), false}, {"thought", array(0, A{A{array(1, "private text", 12, true)}, "model"}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, err := json.Marshal(A{A{A{A{tc.candidate}, nil, A{900, 100, 1000}}}, A{14, "Unavailable"}})
			must(t, err)
			hits := 0
			g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
				hits++
				if hits == 1 {
					return response(200, string(first)), nil
				}
				return response(200, sampleStream("ok", 1)), nil
			}, 2)
			w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			v := storedCall(t, g)
			if !tc.replay {
				if hits != 1 || w.Code != 503 || v.Status != 503 || v.Blocked != (tc.name == "safety") {
					t.Fatalf("replayed committed output or lost block: hits=%d http=%d blocked=%t", hits, w.Code, v.Blocked)
				}
			} else if hits != 2 || w.Code != 200 || v.Usage.Total != 19 || v.GenerationStartTokens != 7 || len(v.Charges) != 2 || v.Charges[0].Tokens != 1000 || v.Charges[1].Tokens != 19 || strings.Contains(w.Body.String(), "discard-this") {
				t.Fatalf("failed attempt contaminated reply: hits=%d status=%d usage=%+v charges=%+v", hits, w.Code, v.Usage, v.Charges)
			}
		})
	}
}

func TestContinuationRetainsOnlySuccessfulSignatures(t *testing.T) {
	sig := func(s string) A { return A{A{array(0, A{A{array(14, s)}, "model"})}} }
	mk := func(frames A, tail A) string { b, err := json.Marshal(A{frames, tail}); must(t, err); return string(b) }
	hits := 0
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
		hits++
		switch hits {
		case 1:
			return response(200, mk(A{sig("keep-1"), A{A{array(1, 22, 8, "cursor")}, nil, A{12, 7, 30}}}, A{0})), nil
		case 2:
			return dailyError(t, "gemini-4-carbon", false), nil
		case 3:
			return response(200, mk(A{sig("discard")}, A{14, "Unavailable"})), nil
		default:
			return response(200, mk(A{sig("keep-2"), A{A{array(0, A{A{A{nil, "ok"}}, "model"}, 1, 1)}, nil, A{12, 7, 19}}}, A{0})), nil
		}
	}, 2)
	g.mu.Lock()
	o := &g.config.Options
	o.Retry, o.Retries, o.RetryMS = true, 2, 0
	o.RetryPolicy.Rules.Rate = retryOnly
	g.mu.Unlock()
	w := apiCall(t, g, s, "/v1beta/models/pg-gemini-4-neon:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`)
	v := storedCall(t, g)
	if hits != 4 || w.Code != 200 || v.Usage.Total != 37 || v.Switches != 0 || v.Rounds != 1 || len(v.Charges) != 1 || v.Charges[0].Tokens != 37 || strings.Contains(w.Body.String(), "discard") || strings.Count(w.Body.String(), "keep-1") != 1 || strings.Count(w.Body.String(), "keep-2") != 1 {
		t.Fatalf("bad recovery: sends=%d HTTP %d usage=%+v body=%s", hits, w.Code, v.Usage, w.Body.String())
	}
	if got := (Usage{Total: math.MaxInt64 - 1}).next(Usage{Output: 2}); got.Total != math.MaxInt64 {
		t.Fatal("continuation total overflow")
	}
}

func TestPlainDenialAndBrokenErrorBody(t *testing.T) {
	for _, tc := range []struct {
		code int
		msg  string
		want int
		kind string
	}{
		{401, "OAuth error: unauthorized_client.", 400, "invalid"}, {403, "The caller does not have permission.", 403, "auth"},
		{400, "Region not supported.", 403, "region"}, {429, "Rate limit per minute.", 429, "busy"},
		{503, "This model is currently experiencing high demand.", 503, "busy"}, {302, "", 502, "other"},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
				res := response(tc.code, tc.msg)
				res.Body = io.NopCloser(io.MultiReader(res.Body, iotest.ErrReader(io.ErrUnexpectedEOF)))
				res.Header.Set("Retry-After", "120")
				return res, nil
			}, 1)
			ss := s.sessions["acc0"]
			_, err := ss.request(t.Context(), rpcBase+"/GenerateContent", []byte("[]"), ss.site, nil, false)
			if err == nil {
				t.Fatal("unexpected success")
			}
			p := classify(err)
			if p.Code != tc.want || p.Kind != tc.kind || p.RetryAfter != 120 {
				t.Fatalf("classification %d %q retry-after=%d", p.Code, p.Kind, p.RetryAfter)
			}
			if tc.code == 401 {
				w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
				v := storedCall(t, g)
				if w.Code != 400 || v.Refreshes != 0 || g.Snapshot().Accounts[0].LoginRequired {
					t.Fatal("invalid request affected login state")
				}
			}
		})
	}
}
