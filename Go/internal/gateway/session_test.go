package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
)

func TestPrefixedSparseRPCFailures(t *testing.T) {
	for _, prefix := range []string{"", ")]}'", ")]}'\n", " \n)]}'\r\n\t "} {
		for grpc, code := range map[int]int{7: 403, 8: 429, 14: 503} {
			raw := fmt.Sprintf("%s[,[%d,%q]]", prefix, grpc, "synthetic error")
			got := classify(consume(context.Background(), strings.NewReader(raw), func(chunk) error { t.Fatal("unexpected output"); return nil }))
			if got.Code != code || got.Message != "synthetic error" {
				t.Errorf("%q got %d %q", raw, got.Code, got.Message)
			}
		}
	}
	for raw, expected := range map[string]error{
		"": emptyResponse, ")]}'\r\n ": emptyResponse, "[[],[0]]": emptyResponse,
		")]}'\n[[[": broken, "[[[bad-json]]]": invalidResponse,
	} {
		if got := consume(context.Background(), strings.NewReader(raw), func(chunk) error { return nil }); !errors.Is(got, expected) {
			t.Errorf("%q: got %v, want %v", raw, got, expected)
		}
	}
}

func TestRegionRedirectStopsBeforeLoggingContext(t *testing.T) {
	for _, dst := range []string{"/available-regions", "https://aistudio.google.com/u/2/available-regions/?from=test", "https://ai.google.dev/gemini-api/docs/available-regions"} {
		t.Run(dst, func(t *testing.T) {
			n := 0
			g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
				n++
				r := response(302, "")
				r.Header.Set("Location", dst)
				return r, nil
			}, 1)
			s.sessions["acc0"].visit = ""
			for _, body := range []string{openAIRequest, "{"} {
				w := apiCall(t, g, s, "/v1/chat/completions", body)
				if w.Code != 403 || !strings.Contains(w.Body.String(), regionMessage) {
					t.Fatalf("status %d: %s", w.Code, w.Body.String())
				}
			}
			c := g.Snapshot()
			if n != 1 || !c.Paused || c.Accounts[0].LoginRequired {
				t.Fatal("did not preserve account login and pause the gateway")
			}
		})
	}
	if isRegionPage(nil) {
		t.Fatal("nil URL accepted")
	}
}

func TestMetadataVisitRecovery(t *testing.T) {
	var cases []struct {
		Name, Email, Reply, Pair string
		Index                    int
		Cold, PageMissing, Retry bool
	}
	must(t, json.Unmarshal([]byte(wireFixture(t, "waa-metadata")), &cases))
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			count := 0
			var visit string
			g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
				if strings.HasSuffix(q.URL.Path, "/new_chat") {
					if tc.PageMissing && count == 0 {
						return nil, context.DeadlineExceeded
					}
					return response(200, fmt.Sprintf(`{"QrtxK":"%d","oPEP7c":"%s"}`, tc.Index, tc.Email)), nil
				}
				if !strings.HasSuffix(q.URL.Path, "/GetLoggingContext") {
					t.Fatalf("unexpected request %s", q.URL.Path)
				}
				count++
				visit = q.Header.Get("X-Aistudio-Visit-Id")
				if count > 1 {
					return response(200, "[2]"), nil
				}
				if tc.Reply == "" {
					return nil, context.DeadlineExceeded
				}
				return response(200, tc.Reply), nil
			}, 1)
			ss := s.sessions["acc0"]
			ss.email, ss.visit, ss.extension = "first@example.invalid", "", ""
			if !tc.Cold {
				ss.visit, ss.extension = "old", "CAE="
			}
			send := func(reload bool) signed {
				cred, err := ss.sign(t.Context(), &g.cache, "", "", reload)
				must(t, err)
				return cred
			}
			got := send(!tc.Cold)
			wantID, wantExt := visit, "CAI="
			switch tc.Pair {
			case "previous":
				wantID, wantExt = "old", "CAE="
			case "visitOnly":
				wantExt = ""
			}
			if visit == "" || visit == "old" || got.visit != wantID || got.ext != wantExt || ss.retryMetadataAt.IsZero() == tc.Retry {
				t.Fatal("wrong visit, context or retry state")
			}
			if again := send(false); count != 1 || again.visit != got.visit || again.ext != got.ext {
				t.Fatal("unexpected immediate refresh")
			}
			if tc.Retry {
				if delay := time.Until(ss.retryMetadataAt); delay < 57*time.Second || delay > time.Minute {
					t.Fatalf("unexpected delay %v", delay)
				}
				ss.retryMetadataAt = time.Now().Add(-time.Second)
				if recovered := send(false); count != 2 || recovered.visit != visit || recovered.ext != "CAI=" || !ss.retryMetadataAt.IsZero() {
					t.Fatal("did not recover")
				}
			}
		})
	}
}

func TestMetadataFailureBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		location string
		expected int
	}{
		{"temporary", 503, "busy", "", 0},
		{"sign-in", 302, "", "https://accounts.google.com/ServiceLogin", 401},
		{"not signed in", 401, "", "", 401},
		{"verification", 403, `{"error":{"message":"Your account must be verified to continue"}}`, "", 403},
		{"unrecognized redirect", 302, "", "https://example.invalid/available-regions", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := 0
			g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
				count++
				if q.URL.Hostname() == "example.invalid" {
					t.Fatal("unexpected redirect followed")
				}
				r := response(tc.status, tc.body)
				if tc.location != "" {
					r.Header.Set("Location", tc.location)
				}
				return r, nil
			}, 1)
			ss := s.sessions["acc0"]
			oldSite := ss.site
			ss.visit = ""
			_, err := ss.metadata(context.Background(), &g.cache)
			if tc.expected == 0 {
				if err != nil || ss.site != oldSite || ss.visit == "" || ss.retryMetadataAt.IsZero() || count != 2 {
					t.Fatalf("no metadata fallback: %v count=%d", err, count)
				}
			} else if err == nil || classify(err).Code != tc.expected || count != 1 {
				t.Fatalf("error %v count=%d", err, count)
			}
		})
	}
}

func TestMetadataDoesNotPublishRefusedVisit(t *testing.T) {
	for _, status := range []int{401, 403, 429, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			steps := 0
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				steps++
				switch {
				case strings.HasSuffix(r.URL.Path, "/new_chat"):
					return response(200, "<html></html>"), nil
				case strings.HasSuffix(r.URL.Path, "/GetLoggingContext"):
					if status == 503 {
						return response(200, "[null,null,null,null,null,false,2]"), nil
					}
				case strings.HasSuffix(r.URL.Path, "/AcceptTerms"):
					if status != 503 || r.Header.Get("X-Aistudio-Visit-Id") == "old" || r.Header.Get("X-Goog-Ext-519733851-Bin") == "old-context" {
						t.Error("terms call reused the old visit")
					}
				default:
					t.Fatal("unexpected exchange")
				}
				return response(status, "{}"), nil
			}, 1)
			ss := s.sessions["acc0"]
			ss.visit, ss.extension = "old", "old-context"
			_, err := ss.sign(t.Context(), &g.cache, "", "", true)
			if err == nil || classify(err).Code != status || ss.visit != "" || ss.extension != "" {
				t.Fatal("a refused visit or failed terms update escaped as an available session")
			}
			if steps != 2 && status != 503 || steps != 3 && status == 503 {
				t.Fatalf("unexpected exchange count %d", steps)
			}
		})
	}
}

type recordingSigner struct {
	localSigner
	digests []string
	samples []string
}

func (r *recordingSigner) Sign(_ context.Context, _ *browser.Slot, digest, sample string, _ func() (M, error)) (string, error) {
	r.digests = append(r.digests, digest)
	r.samples = append(r.samples, sample)
	return "!offline", nil
}

func TestSessionAgentAndPendingTerms(t *testing.T) {
	var visit string
	var seen []string
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		if q.UserAgent() != "GG-Test-Browser/1.0" {
			t.Errorf("missing UA on %s", q.URL.Path)
		}
		tail := q.URL.Path[strings.LastIndex(q.URL.Path, "/")+1:]
		seen = append(seen, tail)
		switch tail {
		case "new_chat":
			return response(200, `{"QrtxK":"3","oPEP7c":"test@example.com"}`), nil
		case "GetLoggingContext":
			visit = q.Header.Get("X-Aistudio-Visit-Id")
			return response(200, `[null,null,null,null,null,false,12,null,null,2,null,null,null,null,4]`), nil
		case "AcceptTerms":
			body, e := io.ReadAll(q.Body)
			must(t, e)
			wantBody := `["users/me",null,12,null,null,1,4,null,1,null,null,"!offline"]`
			if string(body) != wantBody || q.Header.Get("X-Goog-AuthUser") != "3" || visit == "" || q.Header.Get("X-Aistudio-Visit-Id") != visit || q.Header.Get("X-Goog-Ext-519733851-Bin") == "" {
				t.Fatalf("wrong terms request: body=%s ext=%q", string(body), q.Header.Get("X-Goog-Ext-519733851-Bin"))
			}
		}
		return response(200, "[]"), nil
	}, 1)
	ss := s.sessions["acc0"]
	rec := &recordingSigner{}
	ss.pool = rec
	ctx := context.Background()
	_, err := ss.metadata(ctx, &g.cache)
	must(t, err)
	wantDigest := fmt.Sprintf("%x", sha256.Sum256([]byte("accept_terms 12 4 0 1")))
	if len(rec.digests) != 1 || rec.digests[0] != wantDigest || rec.samples[0] != "" {
		t.Fatalf("unexpected terms signing call: digests=%v samples=%v", rec.digests, rec.samples)
	}
	if ss.visit != visit || ss.email != "test@example.com" {
		t.Fatal("session metadata not committed")
	}
	_, _, _ = ss.probe(ctx)
	for _, dest := range []string{challengeURL, rpcBase + "/GenerateContent", "https://www.google.com/js/bg/test.js"} {
		var body []byte
		if !strings.HasSuffix(dest, "js") {
			body = []byte("[]")
		}
		_, err := ss.fetch(ctx, dest, body, "test", nil)
		must(t, err)
	}
	if strings.Join(seen, ",") != "new_chat,GetLoggingContext,AcceptTerms,GetAiStudioBenefitTier,ListModels,Create,GenerateContent,test.js" {
		t.Fatal(seen)
	}
	for _, fields := range []A{nil, array(5, true, 6, 1), array(5, 1, 6, 2), array(5, false), array(5, "unknown", 6, 1), array(5, false, 6, "bad")} {
		if termsPayload(fields) != nil {
			t.Error("unexpected terms submission")
		}
	}
	if terms := parsePendingTerms(array(5, 0, 6, 0)); terms == nil || terms.plaintext() != "accept_terms 0 0 0 5" {
		t.Fatalf("unexpected default pending terms: %+v", terms)
	} else if payload := terms.payload("!proof"); at(payload, 8) != int64(5) || at(payload, 2) != nil || at(payload, 11) != "!proof" {
		t.Fatalf("incorrect default terms payload: %+v", payload)
	}
}

type failingSigner struct {
	localSigner
	calls      int
	err        error
	persistent bool
}

func (f *failingSigner) Sign(_ context.Context, _ *browser.Slot, _, _ string, _ func() (M, error)) (string, error) {
	f.calls++
	if f.calls == 1 || f.persistent {
		return "", f.err
	}
	return "!offline", nil
}

func TestSignRecoveryOnceBeforeFirstAttempt(t *testing.T) {
	for _, tc := range []struct {
		persistent          bool
		err                 error
		status, tries, hits int
	}{
		{false, errors.New("mock renderer"), 200, 2, 1},
		{true, errors.New("mock renderer"), 502, 2, 0},
		{true, context.Canceled, 499, 1, 0},
		{true, fail(400, "invalid"), 400, 1, 0},
	} {
		var requests atomic.Int32
		g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
			requests.Add(1)
			return response(200, sampleStream("ok", 1)), nil
		}, 1)
		f := &failingSigner{err: tc.err, persistent: tc.persistent}
		ss := s.sessions["acc0"]
		ss.pool = f
		if tc.status == 499 {
			_, err := ss.sign(context.Background(), &g.cache, "test", "test", false)
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		} else if w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest); w.Code != tc.status {
			t.Fatalf("got %d %s", w.Code, w.Body.String())
		}
		if f.calls != tc.tries || int(requests.Load()) != tc.hits {
			t.Errorf("signed %d sent %d", f.calls, requests.Load())
		}
	}
}

func TestThinkingBudgetAndStreamUsage(t *testing.T) {
	for _, v := range []any{"abc", "", true, "NaN", 2.5, "0.1", M{}} {
		if _, e := thinking(M{"thinkingBudget": v}, Model{}, "", true); e == nil || classify(e).Code != 400 {
			t.Fatalf("invalid value %v accepted", v)
		}
	}
	low, e := thinking(M{"thinkingBudget": 0}, Model{Levels: []string{"low", "high"}}, "", true)
	must(t, e)
	if at(low, 3) != 1 {
		t.Fatal("zero must clamp to minimum supported level")
	}
	dynamic, e := thinking(M{"thinkingBudget": "-1"}, Model{}, "", true)
	must(t, e)
	if number(at(dynamic, 1)) != -1 {
		t.Fatal("lost dynamic budget")
	}
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) { return response(200, sampleStream("ok", 1)), nil }, 1)
	for _, opt := range []string{"", "true", "false"} {
		body := strings.TrimSuffix(openAIRequest, "}") + `,"stream":true`
		if opt != "" {
			body += `,"stream_options":{"include_usage":` + opt + "}"
		}
		w := apiCall(t, g, s, "/v1/chat/completions", body+"}")
		text := w.Body.String()
		expected := 1
		if opt == "false" {
			expected = 0
		}
		if w.Code != 200 || strings.Contains(text, `"usage":null`) != (opt != "false") || strings.Count(text, `"usage":{`) != expected {
			t.Errorf("wrong usage for %q: %s", opt, text)
		}
	}
	for path, raw := range map[string]string{
		"/v1beta/models/pg-gemini-4-neon:generateContent": `{"contents":[{"parts":[{"text":"a"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":"bad"}}}`,
		"/v1/chat/completions":                            `{"model":"pg-gemini-4-neon","messages":[{"role":"user","content":"a"}],"thinking_budget":"bad"}`,
	} {
		w := apiCall(t, g, s, path, raw)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "thinkingBudget") {
			t.Errorf("%s unexpected %d: %s", path, w.Code, w.Body.String())
		}
	}
}

func TestPruneKeepsWarmIndex(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	must(t, err)
	defer s.Close()
	lim := Limits{Days: 7, MB: 2, Enabled: true}
	now := time.Now()
	for _, e := range []Event{{ID: "old", Time: now.AddDate(0, 0, -10).UnixMilli()}, {ID: "b", Time: now.UnixMilli(), Message: strings.Repeat("x", 550000)}, {ID: "a", Time: now.UnixMilli(), Message: strings.Repeat("y", 550000)}} {
		must(t, s.append("calls", e, lim))
	}
	_, err = s.history("calls")
	must(t, err)
	index := s.indexes["calls"]
	must(t, s.append("calls", Event{ID: "volatile", Time: now.AddDate(0, 0, -2).UnixMilli()}, Limits{MB: 1}))
	must(t, s.append("calls", Event{ID: "expired", Time: now.AddDate(0, 0, -12).UnixMilli()}, Limits{MB: 1}))
	must(t, s.prune("calls", lim))
	if index != s.indexes["calls"] || len(index.rows) != 3 || len(s.temporary["calls"]) != 1 || s.temporary["calls"][0].ID != "volatile" || s.bytes["calls"] != s.temporary["calls"][0].ByteSize {
		t.Fatal("age prune discarded the index or a temporary record")
	}
	lim.MB = 1
	must(t, s.prune("calls", lim))
	if index != s.indexes["calls"] || len(index.rows) != 2 || index.rows[0].ID != "volatile" || index.rows[1].ID != "a" {
		t.Fatal("size prune discarded the index or chose the wrong record")
	}
}
