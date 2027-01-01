package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHistoryBeforeFilteringAndClear(t *testing.T) {
	g, r := testGateway(t, nil, 0)
	for i := 0; i < 101; i++ {
		w := apiCall(t, g, r, "/v1/chat/completions", fmt.Sprintf(`{"model":"unique-model-%d","messages":[]}`, i))
		if w.Code != 404 {
			t.Fatal(w.Code)
		}
	}
	summary := g.state()
	n := int64(0)
	for _, x := range summary["stats"].([]M) {
		n += number(x["calls"])
	}
	if n != 101 {
		t.Fatalf("unassigned calls counted %d", n)
	}
	list, e := g.queryRecords("calls", M{"period": "all", "search": "unique-model-0", "status": "fail"})
	must(t, e)
	if list["counts"].(Metrics).Errors != 1 || len(list["items"].([]Event)) != 1 {
		t.Fatal("oldest event not searchable")
	}
	list, e = g.queryRecords("calls", M{"period": "all"})
	must(t, e)
	if list["stats"].(Metrics).Total != 101 || len(list["items"].([]Event)) != 100 || list["before"] != 100 {
		t.Fatal("pagination should not affect aggregates")
	}
	must(t, g.store.clear("calls"))
	if len(g.store.stats()) != 0 || len(g.state()["recent"].([]*Event)) != 0 {
		t.Fatal("stale totals after clear")
	}
}
func TestTemporaryRetentionAndCaptureHours(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	dir := t.TempDir()
	s, e := OpenStore(dir)
	must(t, e)
	now := time.Now()
	for _, k := range []string{"calls", "logs"} {
		l := Limits{Days: 30, MB: 1, Enabled: false}
		e := s.append(k, Event{ID: k, Time: now.UnixMilli(), Message: "memory"}, l)
		must(t, e)
		rows, e := s.history(k)
		must(t, e)
		if len(rows) != 1 {
			t.Fatalf("%s not visible", k)
		}
		_, e = s.detail(k, k)
		must(t, e)
		if s.sizes()[k] != nil {
			t.Fatalf("%s persisted when disabled", k)
		}
	}
	l := Limits{Days: 1, Hours: 1, MB: 2, Enabled: true}
	for j := 0; j < 2; j++ {
		id := fmt.Sprint(j)
		must(t, s.append("captures", Event{ID: id, Time: now.Add(-time.Duration(j) * time.Hour * 2).UnixMilli(), Data: M{"response": "example"}}, l))
	}
	must(t, s.prune("captures", l))
	rows, e := s.history("captures")
	must(t, e)
	if len(rows) != 1 || rows[0].ByteSize <= 0 {
		t.Fatal("incorrect capture expiration or size")
	}
	v, e := s.detail("captures", "0")
	must(t, e)
	if v.ByteSize != rows[0].ByteSize || v.Data == nil {
		t.Fatal("missing or inconsistent byte size")
	}
	must(t, s.Close())
	s, e = OpenStore(dir)
	must(t, e)
	defer s.Close()
	for _, k := range []string{"calls", "logs"} {
		rows, e := s.history(k)
		must(t, e)
		if len(rows) != 0 {
			t.Fatal("temporary rows survived restart")
		}
	}
}
func TestAttemptScopeAndCycleBoundaries(t *testing.T) {
	// Pacific midnight advances by 23 hours on the spring transition.
	now := time.Date(2026, 3, 8, 12, 30, 0, 0, pacific)
	_, start, end := cycleBounds(now)
	if end-start != 23*3600000 {
		t.Fatal("wrong DST boundary")
	}
	v := Event{ID: "first", Time: start - 1, AccountID: "second", Account: "B", Model: "pg-gemini-4-neon-high", Status: 499}
	v.Charges = []Charge{{AccountID: "first", Time: start - 1, Limit: "tokens"}, {AccountID: "second", Time: start, Accepted: true, Tokens: 480}}
	cur, prev := accumulate([]*Event{&v}, now)
	if len(cur) != 1 || number(cur[0]["calls"]) != 0 || number(cur[0]["accepted"]) != 1 || number(cur[0]["spent"]) != 480 || cur[0]["model"] != "gemini-4-neon" {
		t.Fatal(cur)
	}
	if len(prev) != 2 || !slices.ContainsFunc(prev, func(r M) bool { return r["id"] == "first" && number(r["tokensAt"]) == start-1 }) {
		t.Fatal(prev)
	}
	if !inScope(&v, recordValues("first"), start-1, start) || !inScope(&v, recordValues("second"), start, end) || inScope(&v, recordValues("first"), start, end) {
		t.Fatal("missing attempt account")
	}
}
func TestKeyFilterUsesStableIDBeforePagination(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	id := g.Snapshot().Keys[0].ID
	now := time.Now().UnixMilli()
	for i, row := range []Event{
		{ID: "one", Key: "Before rename", KeyID: id, Protocol: "OpenAI"},
		{ID: "two", Key: "After rename", KeyID: id, Protocol: "Gemini"},
		{ID: "three", Key: "After rename", KeyID: "removed", Protocol: "Gemini"},
		{ID: "four", Key: "Other", KeyID: "removed2", Protocol: "OpenAI"},
	} {
		row.Time = now + int64(i)
		row.Status = 200
		must(t, g.store.append("calls", row, g.Snapshot().Options.Calls))
	}
	all, err := g.queryRecords("calls", M{})
	must(t, err)
	if all["hasDeletedKeys"] != true {
		t.Fatal("missing deleted keys group")
	}
	for _, tt := range []struct {
		keys     any
		protocol string
		n        int
		want     string
	}{
		{id, "", 2, "two"},
		{A{id}, "OpenAI", 1, "one"},
		{"@deleted", "", 2, "four"},
		{A{id, "@deleted"}, "Gemini", 2, "three"},
	} {
		res, err := g.queryRecords("calls", M{"keyIds": tt.keys, "protocol": tt.protocol, "limit": 1})
		must(t, err)
		rows := res["items"].([]Event)
		if res["stats"].(Metrics).Total != tt.n || len(rows) != 1 || rows[0].ID != tt.want {
			t.Fatalf("unexpected key filter result: %+v", res)
		}
	}
}

func TestCallMultiSelectionBeforePagination(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	now := time.Now().UnixMilli()
	makeRow := func(id, owner, model, proto string) Event {
		return Event{ID: id, Time: now, AccountID: owner, Model: "pg-gemini-4-" + model, Protocol: proto, Status: 200}
	}
	a := makeRow("a", "second", "neon-high", "OpenAI")
	a.Charges = []Charge{{AccountID: "first", Time: now - 20}, {AccountID: "second", Time: now}}
	for _, row := range []Event{a, makeRow("b", "first", "carbon", "Gemini"),
		makeRow("c", "third", "carbon", "Gemini"), makeRow("d", "first", "argon", "OpenAI"),
		makeRow("e", "first", "neon", "Debug")} {
		must(t, g.store.append("calls", row, g.Snapshot().Options.Calls))
	}
	g.publish(a)
	q := M{"account": A{"first", "second"}, "protocol": A{"OpenAI", "Gemini"},
		"model": A{"gemini-4-carbon", "gemini-4-neon", "gemini-4-neon"}, "limit": 1}
	page, err := g.queryRecords("calls", q)
	must(t, err)
	if len(page["items"].([]Event)) != 1 || page["stats"].(Metrics).Total != 2 || page["counts"].(Metrics).Total != 2 || page["before"] != 1 {
		t.Fatal(page)
	}
	if page["models"].(map[string]int)["gemini-4-argon"] != 1 {
		t.Fatal("model options must still include unselected models")
	}
	q["account"], q["protocol"] = A{"first"}, "OpenAI"
	narrow, err := g.queryRecords("calls", q)
	must(t, err)
	if narrow["stats"].(Metrics).Total != 1 || narrow["items"].([]Event)[0].ID != "a" {
		t.Fatal(narrow)
	}
	all, err := g.queryRecords("calls", M{"account": A{}, "protocol": A{}, "model": A{}})
	must(t, err)
	if all["stats"].(Metrics).Total != 5 {
		t.Fatal(all)
	}
}

func TestLiveDetailsAndMetricScope(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	v := Event{ID: "x", Time: time.Now().UnixMilli(), AccountID: "a", Model: "pg-gemini-4-neon", Protocol: "OpenAI", Stream: true}
	v.mark("收到请求", "")
	g.publish(v)
	v.Timeline[0].Name = "changed"
	if g.active["x"].Timeline[0].Name != "收到请求" {
		t.Fatal("live snapshot aliased")
	}
	v.Usage = Usage{Input: 1100, Tools: 200, Thoughts: 160, Output: 320, Cached: 420}
	v.First = 500
	v.Duration = 2500
	v.Status = 200
	must(t, g.store.append("calls", v, g.Snapshot().Options.Calls))
	page, e := g.queryRecords("calls", M{"period": "day", "account": "a", "model": "gemini-4-neon", "protocol": "OpenAI"})
	must(t, e)
	m := page["stats"].(Metrics)
	if m.Total != 1 || m.OK != 1 || m.Input != 1300 || m.Output != 480 || m.Generated != 480 || m.Window != 2000 {
		t.Fatal(m)
	}
}
func TestLongTimelineKeepsFirstAndLastSteps(t *testing.T) {
	v := Event{Time: time.Now().UnixMilli()}
	v.mark("收到请求", "POST /v1/chat/completions")
	for i := 0; i < 500; i++ {
		v.mark("工具调用", fmt.Sprint(i))
	}
	v.mark("请求结束", "200")
	steps := v.Timeline
	if len(steps) > 192 || steps[0].Name != "收到请求" || steps[len(steps)-1].Name != "请求结束" || steps[len(steps)-2].Note != "499" {
		t.Fatal("missing head or tail of timeline")
	}
	markers := 0
	for _, step := range steps {
		if step.Name == "部分事件已省略" {
			markers++
		}
	}
	if markers != 1 {
		t.Fatalf("got %d markers", markers)
	}
}

func TestCallDetailDoesNotLinkToExpiredCapture(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	o := g.Snapshot().Options
	now := time.Now().UnixMilli()
	must(t, g.store.append("captures", Event{ID: "saved", Time: now}, o.Captures))
	for _, id := range []string{"disk", "temporary"} {
		o.Calls.Enabled = id == "disk"
		must(t, g.store.append("calls", Event{ID: id, Time: now, Capture: "saved", Status: 499, Details: Details{ResponseSaved: true}}, o.Calls))
		v, err := g.store.detail("calls", id)
		must(t, err)
		if v.Capture != "saved" {
			t.Fatal("missing available capture", id)
		}
	}
	check := func(available bool) {
		t.Helper()
		list, err := g.queryRecords("calls", M{})
		must(t, err)
		overview := M{}
		must(t, g.store.callOverview(overview, nil, time.Now()))
		rows := list["items"].([]Event)
		recent := overview["recent"].([]*Event)
		if len(rows) != 2 || len(recent) != 2 {
			t.Fatal("lost calls after cleaning captures")
		}
		for i := range rows {
			for _, row := range []*Event{&rows[i], recent[i]} {
				if (row.Capture != "") != available || row.ResponseSaved != available {
					t.Fatalf("wrong capture link: %+v", row)
				}
			}
		}
	}
	check(true)
	links := g.store.activity()["links"]
	must(t, g.store.clear("captures"))
	if g.store.activity()["links"] == links {
		t.Fatal("detail invalidation not published")
	}
	check(false)
	for _, id := range []string{"disk", "temporary"} {
		v, err := g.store.detail("calls", id)
		must(t, err)
		if v.Capture != "" {
			t.Fatal("stale capture link", id)
		}
	}
}

func TestCookieLabelsAndQuotaValidation(t *testing.T) {
	g, _ := testGateway(t, nil, 1)
	for _, label := range []string{"SIDCC=example; NID=dummy", "cookie: name=mock", "__Secure-3PSIDTS=mock", `{"name":"SAPISID","value":"mock"}`, ".google.com TRUE / TRUE 0 SID example"} {
		if g.editAccount(M{"id": "acc0", "action": "rename", "label": label}) == nil {
			t.Fatal("accepted a cookie as an account label")
		}
	}
	must(t, g.setQuota(LimitsByTier{"Free": {"pg-gemini-4-new": Cap{-1, -1}}}))
	must(t, g.setQuota(LimitsByTier{"Free": {"pg-gemini-4-new": Cap{0, 0}}}))
	if g.setQuota(LimitsByTier{"Free": {"pg-test": Cap{-2, 100}}}) == nil {
		t.Fatal("invalid cap accepted")
	}
}
func TestControlCaptureAndRedaction(t *testing.T) {
	g, s := testGateway(t, nil, 1)
	req := httptest.NewRequest(http.MethodGet, "/v1/unknown?key="+g.DefaultKey(), nil)
	req.Header.Set("Cookie", "SID=sample-private")
	w := httptest.NewRecorder()
	g.api(s, w, req)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	listing, e := g.queryRecords("captures", M{"category": "control"})
	must(t, e)
	items := listing["items"].([]Event)
	if len(items) != 1 || items[0].Category != "control" {
		t.Fatal(items)
	}
	checkRequestID(t, items[0].ID)
	detail, e := g.store.detail("captures", items[0].ID)
	must(t, e)
	data, _ := json.Marshal(detail)
	if strings.Contains(string(data), "sample-private") || strings.Contains(string(data), g.DefaultKey()) {
		t.Error("capture included local authentication data")
	}
}
func TestStreamRoundBoundariesAndTrace(t *testing.T) {
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		return response(200, sampleStream("done", 1)), nil
	}, 1)
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	rows, e := g.store.history("calls")
	must(t, e)
	v, e := g.store.detail("calls", rows[0].ID)
	must(t, e)
	if len(v.Timeline) < 5 || v.Timeline[0].Name != "收到请求" || v.Timeline[len(v.Timeline)-1].Name != "请求结束" || v.Thinking == "" || v.Tier == "" || v.Upstream == "" || len(v.Charges) != 1 || v.Charges[0].Tokens != 19 {
		t.Fatal(v)
	}
	if v.Timeline[0].Note != "POST /v1/chat/completions" {
		t.Fatal(v.Timeline[0])
	}
	c, e := g.store.detail("captures", v.Capture)
	must(t, e)
	expandCapture(context.Background(), c)
	if !strings.Contains(str(obj(c.Data)["merged"]), "done") {
		t.Fatal("missing merged upstream preview")
	}
	for _, id := range []string{v.ID, c.ID} {
		list, err := g.queryRecords("captures", M{"search": id})
		must(t, err)
		if items := list["items"].([]Event); len(items) != 1 || items[0].ID != c.ID {
			t.Fatalf("failed to find capture by %s", id)
		}
	}
}

func TestDailyLimitsMatchOnlyRequestedModel(t *testing.T) {
	target := time.Now().Add(2 * time.Hour).Unix()
	violation := func(name, metric string) A { return array(4, metric+"PerDay", 5, A{A{"model", name}}) }
	details := A{A{"type.googleapis.com/google.internal.alkali.applications.makersuite.v1.GeminiApiErrorDetails", array(28, A{A{violation("models/gemini-4-neon", "GenerateRequests"), violation("gemini-4-argon", "InputTokens")}}, 32, A{target})}}
	raw, _ := json.Marshal(A{nil, A{8, "Quota exceeded", details}})
	for _, c := range []struct{ name, kind string }{{"pg-gemini-4-neon", "requests"}, {"gemini-4-argon", "tokens"}, {"gemini-4-carbon", ""}} {
		p := rpcError(429, string(raw))
		p.matchLimit(c.name)
		if p.Limit != c.kind || (c.kind != "" && p.Until != target*1000) {
			t.Fatalf("daily limit on %s: %v", c.name, p)
		}
	}
	p := rpcError(429, `[null,[8,"You've reached your usage limit for this model (resets in 10 hours)."]]`)
	if p.Until != 0 || p.Kind != "busy" {
		t.Fatal(p)
	}
}
func TestContinuationRedaction(t *testing.T) {
	var b upstreamCapture
	b.captureWire([]byte(`["model","!private",null,"secret-continue"]`), "!private", "secret-continue")
	if raw := b.request.text(); strings.Contains(raw, "private") || strings.Contains(raw, "secret-continue") || !json.Valid([]byte(raw)) {
		t.Fatal(raw)
	}
}
func TestSessionLabelAndFractionalExpiry(t *testing.T) {
	if _, err := parseCookies(`[{"name":"SAPISID","value":"example","expirationDate":1700000000.5}]`); err == nil {
		t.Fatal("expired fractional timestamp became permanent")
	}
	a := Account{Enabled: true, Cookies: []Cookie{{Name: "SAPISID", Value: "test", Domain: "google.com", Path: "/", Expires: time.Now().Add(-1 * time.Minute).Unix()}}}
	if eligible(a) {
		t.Fatal("expired credential appeared usable")
	}
}
func TestLogPageIndependentOfGatewayLock(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	g.log("INFO", "log during settings change")
	g.mu.Lock()
	defer g.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, err := g.queryRecords("logs", M{"launch": "current"})
		done <- err
	}()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("reading logs waited on the unrelated gateway lock")
	}
}

func TestStatsScopesAndLogs(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	base := time.Now().UnixMilli()
	for i, code := range []int{200, 499, 500, 200} {
		e := Event{ID: fmt.Sprint(i), Time: base + int64(i), Protocol: "OpenAI", Status: code, Stream: i != 3, First: 125, Duration: 345, Usage: Usage{Input: 4, Cached: 10, Output: 3}}
		must(t, g.store.append("calls", e, g.Snapshot().Options.Calls))
	}
	data, e := g.queryRecords("calls", M{"status": "fail"})
	must(t, e)
	if c := data["counts"].(Metrics); c.Cancelled != 1 || c.Errors != 1 || c.Samples != 1 || c.Cached != 16 {
		t.Fatal(c)
	}
	if m := data["stats"].(Metrics); m.Total != 2 || m.Cancelled != 1 {
		t.Fatal(m)
	}
	data, e = g.queryRecords("calls", M{"search": "取消"})
	must(t, e)
	if data["stats"].(Metrics).Total != 1 {
		t.Fatal(data)
	}
	g.log("INFO", "running")
	g.log("WARN", "warning")
	must(t, g.store.append("logs", Event{ID: "last", Launch: "old", Time: base - 1000, Protocol: "ERROR", Message: "old launch"}, g.Snapshot().Options.Logs))
	data, e = g.queryRecords("logs", M{"launch": "current", "level": "WARN"})
	must(t, e)
	rows := data["items"].([]Event)
	if len(rows) != 1 || rows[0].Message != "warning" || len(data["launches"].(map[string]int64)) != 2 {
		t.Fatal(rows)
	}
}

func TestLogFiltersExpandOnlyReturnedRows(t *testing.T) {
	idx := &eventIndex{logRows: []*logRecord{}}
	g := &Gateway{store: &Store{indexes: map[string]*eventIndex{"logs": idx}}}
	for i := range 2048 {
		idx.addLog(&logRecord{ID: fmt.Sprint(i), Time: int64(i), Launch: "run", Protocol: "INFO", Source: "HTTP", Message: "ordinary"})
	}
	idx.addLog(&logRecord{ID: "first", Time: 2048, Launch: "run", Protocol: "WARN", Message: "Model-X", ByteSize: 20})
	idx.addLog(&logRecord{ID: "second", Time: 2049, Launch: "run", Protocol: "ERROR", Message: "Model-X", ByteSize: 10})
	query := M{"launch": "run", "level": "WARN", "sources": A{"其他"}, "search": "model-x", "limit": 1}
	for _, window := range []bool{true, false} {
		query["logWindow"] = window
		allocs := testing.AllocsPerRun(3, func() {
			page, err := g.queryRecords("logs", query)
			must(t, err)
			items := page["items"].([]Event)
			if len(items) != 1 || items[0].ID != "second" || items[0].Source != "其他" || page["stats"].(Metrics).Total != 2 {
				t.Fatal("filtering changed the window or its totals")
			}
		})
		if allocs > 256 {
			t.Fatalf("allocated per scanned log: %.0f allocations", allocs)
		}
	}
	query["sort"] = "size"
	page, err := g.queryRecords("logs", query)
	must(t, err)
	if page["items"].([]Event)[0].ID != "first" || page["before"] != 1 {
		t.Fatal("wrong size order")
	}
	query["offset"] = 1
	page, err = g.queryRecords("logs", query)
	must(t, err)
	if page["items"].([]Event)[0].ID != "second" || page["before"] != 0 {
		t.Fatal("wrong offset")
	}
}

func TestLogWindowBoundariesAndResets(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	must(t, err)
	defer s.Close()
	g := &Gateway{store: s, launch: "run"}
	write := func(id string, stamp int64, source string) {
		t.Helper()
		must(t, s.append("logs", Event{ID: id, Time: stamp, Launch: "run", Protocol: "WARN", Source: source, Message: "test"}, Limits{Enabled: true, MB: 1}))
	}
	boundary := func(id string, stamp int64) M { return M{"id": id, "time": stamp} }
	query := func(opts M, ids ...string) M {
		t.Helper()
		opts["logWindow"], opts["limit"], opts["launch"] = true, 2, "current"
		res, err := g.queryRecords("logs", opts)
		must(t, err)
		got := res["items"].([]Event)
		var values []string
		for _, v := range got {
			values = append(values, v.ID)
		}
		if !slices.Equal(values, ids) {
			t.Fatalf("wanted %v, got %v for %v", ids, values, opts)
		}
		return res
	}
	for _, id := range []string{"a", "b", "d", "e"} {
		write(id, 1000, "HTTP")
	}
	first := query(M{}, "e", "d")
	if first["more"] != true || first["stats"].(Metrics).Total != 4 {
		t.Fatal(first)
	}
	cursor := first["logCursor"]
	write("f", 1001, "Session")
	last := query(M{"beforeRow": boundary("d", 1000)}, "b", "a")
	if last["more"] != false || last["logCursor"] != cursor {
		t.Fatal("wrong continuation")
	}
	delta := query(M{"afterRow": boundary("e", 1000), "logCursor": cursor}, "f")
	if delta["more"] != false || delta["stats"].(Metrics).Total != 5 {
		t.Fatal(delta)
	}
	query(M{"afterRow": boundary("f", 1001), "logCursor": cursor})
	filtered := query(M{"level": "INFO", "sources": A{"HTTP"}, "search": "tes", "afterRow": boundary("d", 1000), "logCursor": cursor}, "e")
	if filtered["stats"].(Metrics).Total != 4 || len(filtered["sources"].(map[string]bool)) != 2 {
		t.Fatal("filtered totals or source choices lost")
	}
	write("c", 1000, "HTTP")
	changed := query(M{"afterRow": boundary("f", 1001), "logCursor": cursor}, "f", "e")
	if changed["logCursor"] == cursor {
		t.Fatal("late insertion must invalidate the window")
	}
	query(M{"beforeRow": boundary("d", 1000)}, "c", "b")
	must(t, s.clearLogLaunch("run"))
	write("new", 900, "HTTP")
	if query(M{"afterRow": boundary("f", 1001), "logCursor": changed["logCursor"]}, "new")["logCursor"] == changed["logCursor"] {
		t.Fatal("cleared window reused")
	}
	fresh := query(M{}, "new")
	write("z", 2000, "HTTP")
	write("x", 2000, "HTTP")
	burst := query(M{"afterRow": boundary("new", 900), "logCursor": fresh["logCursor"]}, "z", "x")
	if burst["logCursor"] != fresh["logCursor"] || burst["more"] != false {
		t.Fatal("out-of-order IDs in a new batch forced a full refresh")
	}
}

func TestCaptureBudgetEnforcedOnCommit(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	must(t, err)
	defer func() { s.Close() }()
	limits := Limits{Days: 7, MB: 1, Enabled: true}
	put := func(id string, stamp int64) error {
		a := &captureArchive{store: s, id: id, budget: 1 << 20}
		defer a.close()
		preview := a.record(0, []byte(strings.Repeat("x", 550<<10)))
		return s.append("captures", Event{ID: id, Time: stamp, archive: a, Data: M{"request": preview}}, limits)
	}
	check := func(want string) {
		t.Helper()
		rows, err := s.history("captures")
		must(t, err)
		usage := obj(s.sizes()["captures"])
		var size, count, orphaned int64
		must(t, s.db.QueryRow("SELECT sum("+eventBytes+"),count(*) FROM events WHERE kind='captures'").Scan(&size, &count))
		must(t, s.db.QueryRow("SELECT (SELECT count(*) FROM capture_parts WHERE id NOT IN(SELECT id FROM events))+(SELECT count(*) FROM capture_index WHERE id NOT IN(SELECT id FROM events))").Scan(&orphaned))
		if len(rows) != 1 || rows[0].ID != want || count != 1 || orphaned != 0 || size > 1<<20 || size != number(usage["bytes"]) || number(usage["count"]) != count {
			t.Fatalf("want %s, rows=%d, %d bytes in %d records, orphaned=%d, cache=%v", want, len(rows), size, count, orphaned, usage)
		}
	}
	must(t, put("b", 2000))
	check("b")
	must(t, s.Close())
	s, err = OpenStore(dir)
	must(t, err)
	must(t, put("a", 2000)) // sequence breaks the timestamp tie
	check("a")
	must(t, put("late", 1000)) // the new record is itself too old
	check("a")
	_, err = s.db.Exec("CREATE TRIGGER reject_eviction BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT,'rollback'); END")
	must(t, err)
	if err = put("bad", 3000); err == nil {
		t.Fatal("expected transaction rollback")
	}
	check("a")
	_, err = s.db.Exec("DROP TRIGGER reject_eviction")
	must(t, err)
	must(t, put("c", 3000))
	check("c")
}

func TestTemporaryRetentionUpdatesQueueAndIndex(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	must(t, err)
	defer s.Close()
	now := time.Now()
	for _, kind := range []string{"calls", "logs"} {
		l := Limits{Days: 1, MB: 1}
		must(t, s.append(kind, Event{ID: "fresh", Time: now.UnixMilli()}, l))
		must(t, s.append(kind, Event{ID: "expired", Time: now.AddDate(0, 0, -3).UnixMilli()}, l))
		_, err := s.history(kind)
		must(t, err)
		l.Enabled = true
		must(t, s.prune(kind, l))
		rows, err := s.history(kind)
		must(t, err)
		if len(rows) != 1 || rows[0].ID != "fresh" || s.bytes[kind] != rows[0].ByteSize || len(s.temporary[kind]) != 1 {
			t.Fatalf("%s: wrong retained rows or byte count", kind)
		}
		if _, err := s.detail(kind, "expired"); err == nil {
			t.Fatalf("%s: expired temporary detail remained", kind)
		}
		l.Enabled, l.MB = false, 2
		for _, id := range []string{"older", "newer"} {
			must(t, s.append(kind, Event{ID: id, Time: now.UnixMilli(), Message: strings.Repeat("x", 550<<10)}, l))
		}
		l.MB = 1
		must(t, s.prune(kind, l))
		rows, err = s.history(kind)
		must(t, err)
		if len(rows) != 1 || rows[0].ID != "newer" || s.bytes[kind] != rows[0].ByteSize {
			t.Fatalf("%s: stale temporary records after lowering the limit", kind)
		}

	}
}

func TestCallRetentionUsesLatestAttemptAndPacificDay(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	must(t, err)
	defer s.Close()
	_, today, _ := cycleBounds(time.Now())
	for _, persist := range []bool{false, true} {
		id := fmt.Sprint(persist)
		l := Limits{Days: 1, MB: 1, Enabled: persist}
		old := Event{ID: id + "-old", Time: today - 1, Status: 200}
		crossing := Event{ID: id + "-crossing", Time: today - 1, Status: 200, Charges: []Charge{{AccountID: "second", Time: today, Accepted: true}}}
		must(t, s.append("calls", old, l))
		must(t, s.append("calls", crossing, l))
		must(t, s.prune("calls", l))
		v, err := s.history("calls")
		must(t, err)
		if slices.ContainsFunc(v, func(e *Event) bool { return e.ID == old.ID }) || !slices.ContainsFunc(v, func(e *Event) bool { return e.ID == crossing.ID }) {
			t.Errorf("wrong retained rows for persist=%v", persist)
		}
	}
}

func TestMergedOutputBudgetAndStreamedToolRetention(t *testing.T) {
	const limit = 64 << 20
	if maxMergedResponseBytes != limit {
		t.Fatal("wrong merge cap")
	}
	p := M{"text": "one"}
	o := output{gemini: true, size: limit - bufferedValueBytes(p)}
	must(t, o.accept(chunk{parts: []M{p}}))
	if err := o.accept(chunk{parts: []M{p}}); err == nil || classify(err).Code != 502 {
		t.Fatal("missing merge rejection", err)
	}
	out := output{cache: &signatures{}, stream: true, sse: true, w: httptest.NewRecorder(), upstream: "test"}
	for i := range 5 {
		must(t, out.accept(chunk{parts: []M{{"functionCall": M{"id": fmt.Sprint(i), "name": "f", "args": M{"text": "input"}}, "thoughtSignature": "opaque"}}}))
	}
	if len(out.calls) != 0 || out.toolCount != 5 || out.cache.recent.Len() != 0 {
		t.Fatal("early commit or retained arguments")
	}
	must(t, out.complete())
	out.rememberSignatures()
	if out.cache.recent.Len() != 5 {
		t.Fatal("missing committed signatures")
	}
}

func TestInProgressUsageIncludesMatchingLaterPages(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	now := time.Now().UnixMilli()
	g.publish(Event{ID: "first", Time: now - 5, Protocol: "Gemini", Usage: Usage{Output: 10}})
	g.publish(Event{ID: "second", Time: now - 3, Protocol: "OpenAI", Usage: Usage{Output: 50}})
	must(t, g.store.append("calls", Event{ID: "last", Time: now, Protocol: "Gemini", Status: 200}, g.Snapshot().Options.Calls))
	for _, proto := range []string{"", "Gemini"} {
		result, err := g.queryRecords("calls", M{"limit": 1, "protocol": proto})
		must(t, err)
		baseline := result["activeUsage"].(map[string]Usage)
		if result["items"].([]Event)[0].ID != "last" || baseline["first"].Output != 10 {
			t.Fatal(result)
		}
		if _, ok := baseline["second"]; ok != (proto == "") {
			t.Fatal(baseline)
		}
	}
}
