package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func interpreterSample(i int) (string, string) {
	source := fmt.Sprintf("script-%d", i)
	sum := sha256.Sum256([]byte(source))
	return base64.RawURLEncoding.EncodeToString(sum[:]), source
}

func TestInterpreterMemoryEvictsLeastRecentlyUsed(t *testing.T) {
	cache := scriptCache{mu: make(chan struct{}, 1)}
	for _, i := range []int{0, 1, 2, 3, 0, 4} {
		hash, source := interpreterSample(i)
		got, err := cache.params(t.Context(), nil, A{nil, source, nil, hash})
		must(t, err)
		if got["interpreterSource"] != source {
			t.Fatalf("wrong interpreter for %d", i)
		}
	}
	for i := range 5 {
		hash, source := interpreterSample(i)
		got, hit := cache.lookup(hash)
		if hit != (i != 1) || hit && got != source {
			t.Fatalf("unexpected cache result for %d: %q, hit=%v", i, got, hit)
		}
	}
}

func TestInterpreterDiskKeepsLastSixteenWrites(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	dir := t.TempDir()
	store, err := OpenStore(dir)
	must(t, err)
	save := func(i int) {
		t.Helper()
		hash, source := interpreterSample(i)
		must(t, store.saveInterpreter(t.Context(), hash, source))
	}
	for i := range 16 {
		save(i)
	}
	cache := scriptCache{mu: make(chan struct{}, 1), store: store}
	first, source := interpreterSample(0)
	_, err = cache.params(t.Context(), nil, A{nil, nil, nil, first})
	must(t, err)
	save(1) // Rewriting moves this version to the end. Reading version 0 did not.
	save(16)
	save(17)
	if got, hit := cache.lookup(first); !hit || got != source {
		t.Fatal("disk eviction removed the in-memory copy")
	}
	must(t, store.Close())
	reopened, err := OpenStore(dir)
	must(t, err)
	defer reopened.Close()
	for i := range 18 {
		hash, want := interpreterSample(i)
		if i == 0 || i == 2 {
			want = ""
		}
		if got := reopened.interpreter(t.Context(), hash); got != want {
			t.Fatalf("disk cache entry %d: got %q, want %q", i, got, want)
		}
	}
}

// Optional end-to-end exercise. The directory contains just the response
// body from Waa/Create and its matching JS file. No HAR or credentials.
func TestOfflineSigning(t *testing.T) {
	dir := os.Getenv("GG_TEST_FIXTURES")
	if dir == "" {
		t.Skip("no local interpreter fixture")
	}
	script, e := os.ReadFile(filepath.Join(dir, "fixture.js"))
	must(t, e)
	raw, e := os.ReadFile(filepath.Join(dir, "fixture.json"))
	must(t, e)
	var n atomic.Int32
	var agent string
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		if agent == "" {
			agent = q.UserAgent()
		}
		if agent == "" || q.UserAgent() != agent || strings.HasPrefix(agent, "Go-http-client/") || strings.Contains(agent, "HeadlessChrome/") {
			t.Error("missing or inconsistent browser UA")
		}
		switch {
		case q.URL.Path == "/prompts/new_chat":
			return response(200, `<html></html>`), nil
		case strings.HasSuffix(q.URL.Path, "/GetLoggingContext"):
			return response(200, "[1,true]"), nil
		case q.URL.String() == challengeURL:
			n.Add(1)
			return response(200, string(raw)), nil
		case strings.HasPrefix(q.URL.Path, "/js/bg/"):
			return response(200, string(script)), nil
		case strings.HasSuffix(q.URL.Path, "/GenerateContent"):
			var wire A
			if e := json.NewDecoder(q.Body).Decode(&wire); e != nil || !strings.HasPrefix(str(at(wire, 4)), "!") {
				t.Error("empty proof")
			}
			return response(200, sampleStream("ok", 1)), nil
		default:
			t.Error("unexpected request")
			return response(500, "[]"), nil
		}
	}, 2)
	g.mu.Lock()
	g.config.Options.Sticky = false
	for _, ss := range s.sessions {
		ss.pool = s.pool
		ss.visit = ""
	}
	g.mu.Unlock()
	for i := 0; i < 4; i++ {
		w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
		if w.Code != 200 {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
	}
	if n.Load() != 2 {
		t.Fatalf("expected one initialization per account, got %d", n.Load())
	}
	s.pool.Idle(0)
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if w.Code != 200 || n.Load() != 3 {
		t.Fatalf("wake failed %d: %s", w.Code, w.Body.String())
	}
}

func TestOfflineRenewal(t *testing.T) {
	dir := os.Getenv("GG_TEST_FIXTURES")
	if dir == "" {
		t.Skip("no local interpreter fixture")
	}
	script, e := os.ReadFile(filepath.Join(dir, "fixture.js"))
	must(t, e)
	raw, e := os.ReadFile(filepath.Join(dir, "fixture.json"))
	must(t, e)
	fields, e := challengeFields(raw)
	must(t, e)
	hash := str(at(fields, 3))
	fields[1], fields[2] = nil, nil
	increment, e := json.Marshal(A{fields})
	must(t, e)
	var full, partial, downloads int
	var fallback bool
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		switch {
		case q.URL.String() == challengeURL:
			var body A
			must(t, json.NewDecoder(q.Body).Decode(&body))
			if len(body) == 3 {
				if at(body, 1) != hash || !strings.HasPrefix(str(at(body, 2)), "!") {
					t.Fatal("bad renewal material")
				}
				partial++
				if fallback {
					return response(200, "[]"), nil
				}
				return response(200, string(increment)), nil
			}
			if len(body) != 1 {
				t.Fatal("bad full request")
			}
			full++
			return response(200, string(raw)), nil
		case strings.HasPrefix(q.URL.Path, "/js/bg/"):
			downloads++
			return response(200, string(script)), nil
		}
		t.Fatal("unexpected network operation")
		return nil, nil
	}, 1)
	ss := s.sessions["acc0"]
	ss.pool = s.pool
	sign := func() {
		t.Helper()
		result, e := ss.sign(context.Background(), &g.cache, "test", "mock", false)
		must(t, e)
		if !strings.HasPrefix(result.proof, "!") || !ss.slot.Ready() || time.Until(ss.expires) < 11*time.Hour {
			t.Fatal("unusable slot")
		}
	}
	sign()
	if g.store.interpreter(context.Background(), hash) != string(script) {
		t.Fatal("missing cached interpreter")
	}
	clear(g.cache.memory[:])
	ss.expires = time.Now().Add(-time.Minute)
	sign()
	if full != 1 || partial != 1 || downloads != 1 {
		t.Fatalf("incremental: %d full, %d partial, %d downloads", full, partial, downloads)
	}
	fallback = true
	ss.expires = time.Now().Add(-time.Minute)
	sign()
	if full != 2 || partial != 2 || downloads != 1 {
		t.Fatalf("fallback: %d full, %d partial, %d downloads", full, partial, downloads)
	}
}
