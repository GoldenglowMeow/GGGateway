package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSingletonCandidatesPreserveRoundRobin(t *testing.T) {
	g, s := testGateway(t, nil, 2)
	g.mu.Lock()
	g.config.Accounts[0].Tier, g.config.Accounts[1].Tier = "Pro", "Free"
	g.config.Options.Sticky = false
	models, _ := catalog(g.config.Accounts)
	g.mu.Unlock()
	flash := resolveRequest(models, "gemini-3.8-flash").model
	neon := resolveRequest(models, "gemini-4-neon").model
	check := func(m Model, id string) {
		t.Helper()
		candidates, err := g.choose(s, m)
		must(t, err)
		if len(candidates) == 0 || candidates[0].id != id {
			t.Fatalf("want %s first for %s", id, m.Name)
		}
	}
	check(flash, "acc0")
	check(neon, "acc0")
	check(flash, "acc1")
	check(flash, "acc0")
	g.mu.Lock()
	g.config.Accounts[1].Cooldowns = map[string]int64{flash.Name: time.Now().Add(time.Hour).UnixMilli()}
	g.mu.Unlock()
	check(flash, "acc0")
	g.mu.Lock()
	g.config.Accounts[1].Cooldowns = nil
	g.mu.Unlock()
	check(flash, "acc1")
	g.mu.Lock()
	g.config.Options.Sticky = true
	g.mu.Unlock()
	check(flash, "acc0")
	check(flash, "acc0")
}

type onFirstRead struct {
	*strings.Reader
	apply func()
}

func (r *onFirstRead) Read(p []byte) (int, error) {
	if r.apply != nil {
		r.apply()
		r.apply = nil
	}
	return r.Reader.Read(p)
}

func TestModelTierRefreshedDuringUpload(t *testing.T) {
	for _, size := range []int{1, 2} {
		sends := 0
		g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/new_chat") {
				return response(200, "<html></html>"), nil
			}
			if strings.HasSuffix(r.URL.Path, "/GetAiStudioBenefitTier") {
				return response(200, "[0]"), nil
			}
			if strings.HasSuffix(r.URL.Path, "/ListModels") {
				return response(200, "[[]]"), nil
			}
			sends++
			return response(200, sampleStream("ok", 1)), nil
		}, size)
		g.mu.Lock()
		g.config.Accounts[0].Tier = "Pro"
		g.config.Options.Sticky = true
		g.mu.Unlock()
		body := &onFirstRead{strings.NewReader(openAIRequest), func() {
			must(t, g.editAccount(M{"id": "acc0", "action": "refresh"}))
		}}
		req := httptest.NewRequest("POST", "/v1/chat/completions", body)
		req.Header.Set("x-api-key", g.DefaultKey())
		w := httptest.NewRecorder()
		g.api(s, w, req)
		if size == 1 && (w.Code != 403 || sends != 0) || size == 2 && (w.Code != 200 || sends != 1 || storedCall(t, g).AccountID != "acc1") {
			t.Fatalf("pool %d: status=%d sends=%d", size, w.Code, sends)
		}
	}
}

func TestThinkingSuffixMatchesActualCandidate(t *testing.T) {
	sends := 0
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
		sends++
		return response(200, sampleStream("ok", 1)), nil
	}, 2)
	full, _ := builtInModel("gemini-4-neon")
	limited := full
	limited.Levels = []string{"low", "high"}
	g.mu.Lock()
	g.config.Accounts[0].Models = []Model{full}
	g.config.Accounts[1].Models = []Model{limited}
	g.config.Accounts[0].Cooldowns = map[string]int64{full.Name: time.Now().Add(time.Minute).UnixMilli()}
	g.mu.Unlock()
	call := func() int { return apiCall(t, g, s, "/v1/chat/completions", openAIRequest).Code }
	if got := call(); got != 429 || sends != 0 {
		t.Fatal(got, sends)
	}
	g.mu.Lock()
	g.config.Accounts[0].Enabled = false
	g.mu.Unlock()
	if got := call(); got != 404 || sends != 0 {
		t.Fatal(got, sends)
	}
	g.mu.Lock()
	g.config.Accounts[0].Enabled = true
	g.config.Accounts[0].Cooldowns = nil
	g.config.Accounts[0].Models = []Model{limited}
	g.config.Accounts[1].Models = []Model{full}
	models, _ := catalog(g.config.Accounts)
	g.mu.Unlock()
	m := resolveRequest(models, "pg-gemini-4-neon-search-xhigh").model
	if !slices.Equal(m.Levels, full.Levels) || !slices.Equal(limited.Levels, []string{"low", "high"}) {
		t.Fatal(m.Levels, limited.Levels)
	}
	candidates, err := g.choose(s, m)
	must(t, err)
	if len(candidates) != 1 || candidates[0].id != "acc1" {
		t.Fatal(candidates)
	}
	if got := call(); got != 200 || sends != 1 {
		t.Fatal(got, sends)
	}
	g.mu.Lock()
	g.config.Accounts[1].Models = []Model{limited}
	g.mu.Unlock()
	if g.valid(s, candidates[0], m) {
		t.Fatal("stale capability survived retry check")
	}
}

func TestQuotaAccessIncludesUnlistedBuiltinsOnlyWhenAllowed(t *testing.T) {
	g, _ := testGateway(t, nil, 3)
	g.mu.Lock()
	for i := range g.config.Accounts {
		g.config.Accounts[i].Models = []Model{{Name: "gemini-3.8-flash"}}
	}
	g.config.Accounts[1].Tier = "Free"
	g.config.Accounts[2].Enabled = false
	g.mu.Unlock()
	state := g.stateParts(accountsChanged)
	access := state["quotaAccess"].(map[string][]string)
	if !slices.Equal(access["gemini-4-neon"], []string{"acc0"}) || len(state["models"].([]Model)) != 1 {
		t.Fatal(access)
	}
}

func TestQuotaRetryRecoveryKeepsSingleCharge(t *testing.T) {
	n := 0
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
		n++
		switch n {
		case 1:
			body, err := json.Marshal(A{A{A{A{array(1, 1)}, nil, A{2, 1, 3}}}, A{14, "Unavailable"}})
			must(t, err)
			return response(200, string(body)), nil
		case 2:
			return dailyError(t, "gemini-4-neon", false), nil
		default:
			return response(200, sampleStream("ok", 1)), nil
		}
	}, 1)
	g.mu.Lock()
	o := &g.config.Options
	o.Retry, o.Retries, o.RetryMS = true, 2, 5
	o.RetryPolicy.Rules.Daily = retryOnly
	g.mu.Unlock()
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	v := storedCall(t, g)
	current, _ := accumulate([]*Event{&v}, time.Now())
	if w.Code != 200 || n != 3 || len(v.Charges) != 3 || !v.Charges[2].Recovered ||
		number(current[0]["accepted"]) != 1 || number(current[0]["spent"]) != 19 ||
		number(current[0]["successAt"]) < number(current[0]["requestsAt"]) {
		t.Fatalf("status=%d sends=%d charges=%+v current=%v", w.Code, n, v.Charges, current)
	}
	_, start, _ := cycleBounds(time.Now())
	v.Time, v.Charges[0].Time, v.Charges[1].Time, v.Charges[2].Time = start-2, start-2, start-1, start
	current, previous := accumulate([]*Event{&v}, time.Now())
	if number(current[0]["accepted"]) != 0 || number(current[0]["successAt"]) != start ||
		number(previous[0]["accepted"]) != 1 || number(previous[0]["successAt"]) >= number(previous[0]["requestsAt"]) {
		t.Fatalf("current=%v previous=%v", current, previous)
	}
}

func TestQuotaTierUsesLatestAttemptTimestamp(t *testing.T) {
	now := time.Date(2026, 3, 8, 12, 0, 0, 0, pacific)
	_, start, _ := cycleBounds(now)
	rows := []*Event{
		{ID: "first", Time: start - 10, Model: "flash", AccountID: "a", Tier: "Free",
			Charges: []Charge{{AccountID: "a", Time: start - 1, Tier: "Ultra", Accepted: true}}},
		{ID: "later", Time: start - 2, Model: "flash", AccountID: "a", Tier: "Pro"},
	}
	_, previous := accumulate(rows, now)
	if len(previous) != 1 || previous[0]["tier"] != "Ultra" || number(previous[0]["tierAt"]) != start-1 {
		t.Fatal(previous)
	}
}

func TestAccountSuccessOnlyCountsFinishedCalls(t *testing.T) {
	now := time.Date(2026, 3, 8, 12, 0, 0, 0, pacific)
	var rows []*Event
	for i, status := range []int{0, 200, 499, 400} {
		rows = append(rows, &Event{AccountID: "a", Model: "flash", Tier: "Free", Time: now.UnixMilli() + int64(i), Status: status})
	}
	_, start, end := cycleBounds(now)
	counts := accountParticipation{}
	for _, row := range rows {
		counts.add(row, start, end)
	}
	if counts["a"] != (accountCallCounts{Calls: 4, Succeeded: 1, Failed: 1}) {
		t.Fatal(counts)
	}
}

func TestAccountParticipationMatchesHistoryWithoutExtraCharges(t *testing.T) {
	n := 0
	g, s := testGateway(t, func(*http.Request) (*http.Response, error) {
		n++
		if n == 1 {
			return dailyError(t, "gemini-4-neon", false), nil
		}
		return response(200, sampleStream("ok", 1)), nil
	}, 2)
	if status := apiCall(t, g, s, "/v1/chat/completions", openAIRequest).Code; status != 200 {
		t.Fatal(status)
	}
	snapshot := g.stateParts(callsChanged)
	counts := snapshot["accountCounts"].(accountParticipation)
	for _, id := range []string{"acc0", "acc1"} {
		result, err := g.queryRecords("calls", M{"period": "day", "account": id})
		must(t, err)
		if counts[id].Calls != 1 || counts[id].Calls != result["stats"].(Metrics).Total {
			t.Fatal(id, counts, result["stats"])
		}
	}
	var charges int64
	for _, row := range snapshot["stats"].([]M) {
		charges += number(row["accepted"])
	}
	if snapshot["metrics"].(Metrics).Total != 1 || charges != 1 {
		t.Fatal(snapshot["metrics"], charges)
	}
}

func TestAccountParticipationUsesAttemptDatesAndCountsRetriesOnce(t *testing.T) {
	record := &Event{ID: "x", Time: 10, AccountID: "final", Status: 200, Charges: []Charge{
		{AccountID: "prior", Time: 10, Limit: "requests"}, {AccountID: "second", Time: 20, Limit: "tokens"},
		{AccountID: "second", Time: 22, Accepted: true}, {AccountID: "second", Time: 23, Recovered: true},
	}}
	for _, window := range [][2]int64{{10, 20}, {20, 30}} {
		counts := accountParticipation{}
		counts.add(record, window[0], window[1])
		for _, id := range []string{"prior", "second", "final"} {
			want := 0
			if inScope(record, recordValues(id), window[0], window[1]) {
				want = 1
			}
			if counts[id].Calls != want || counts[id].Succeeded != want {
				t.Fatal(window, id, counts)
			}
		}
	}
}
