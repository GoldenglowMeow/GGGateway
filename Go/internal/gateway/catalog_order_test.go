package gateway

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"
)

func modelIDs(models []Model) []string {
	ids := make([]string, len(models))
	for i, m := range models {
		ids[i] = m.Name
	}
	return ids
}

func TestCatalogPreservesReferenceOrderAndPoolPriority(t *testing.T) {
	first := Account{ID: "one", Enabled: true, Cookies: catalogTestCookies(), Models: []Model{
		{Name: "gemini-4-neon", Display: "first"}, {Name: "gemini-3.8-flash"}, {Name: "extra"},
	}}
	second := Account{ID: "two", Enabled: true, Cookies: catalogTestCookies(), Models: []Model{
		{Name: "gemini-4-neon"}, {Name: "gemini-4-hydrogen"}, {Name: "gemini-3.8-flash"},
		{Name: "gemini-3.1-pro-preview"}, {Name: "gemini-3.6-flash"},
	}}
	disabled := Account{ID: "off", Models: builtin()}
	got, fallback := catalog([]Account{disabled, first, second})
	want := append(modelIDs(second.Models), "extra")
	if fallback || !slices.Equal(modelIDs(got), want) {
		t.Fatalf("catalog: %v, want %v", modelIDs(got), want)
	}
	if got[0].Display != "first" || !slices.Equal(got[0].Accounts, []string{"one", "two"}) {
		t.Fatalf("account priority changed: %v", got[0])
	}
	if !slices.Equal(got[1].Accounts, []string{"two"}) || !slices.Equal(got[len(got)-1].Accounts, []string{"one"}) {
		t.Fatalf("incorrect model availability: %v", got)
	}
}

func TestBuiltInCatalogOrder(t *testing.T) {
	want := []string{
		"gemini-4-neon", "gemini-helium", "gemini-4-hydrogen", "gemini-4-carbon",
		"gemini-3.8-flash", "gemini-3.5-flash-lite", "gemini-3.1-pro-preview", "gemini-3.6-flash",
		"gemini-3.1-flash-lite", "gemini-3-flash-preview", "gemini-robotics-er-2-preview",
		"gemma-4-26b-a4b-it", "gemma-4-31b-it",
	}
	for _, accounts := range [][]Account{nil, {{ID: "one", Enabled: true, Cookies: catalogTestCookies(), Tier: "Ultra"}}} {
		got, fallback := catalog(accounts)
		if !fallback || !slices.Equal(modelIDs(got), want) {
			t.Fatalf("wrong fallback order: %v", modelIDs(got))
		}
	}
}

func TestModelListOrderAndPagination(t *testing.T) {
	g, s := testGateway(t, nil, 2)
	g.mu.Lock()
	g.config.Accounts[0].Models = []Model{{Name: "gemini-4-neon"}, {Name: "gemini-3.8-flash"}}
	g.config.Accounts[1].Models = []Model{
		{Name: "gemini-4-neon"}, {Name: "gemini-4-hydrogen"}, {Name: "gemini-4-carbon"},
		{Name: "gemini-4-argon"}, {Name: "gemini-3.8-flash"},
	}
	g.mu.Unlock()
	models := g.state()["models"].([]Model)
	if !slices.Equal(modelIDs(models), []string{"gemini-4-neon", "gemini-4-hydrogen", "gemini-4-carbon", "gemini-4-argon", "gemini-3.8-flash"}) {
		t.Fatalf("unexpected merged catalog %v", modelIDs(models))
	}
	var want []string
	for _, m := range models {
		want = append(want, "pg-"+m.Name)
	}
	var open struct{ Data []struct{ ID string } }
	must(t, json.Unmarshal(apiCall(t, g, s, "/v1/models", "").Body.Bytes(), &open))
	for _, q := range []string{"pageToken=", "pageSize="} {
		if got := apiCall(t, g, s, "/v1beta/models?"+q, "").Code; got != 400 {
			t.Errorf("%s returned %d", q, got)
		}
	}
	var openNames, gemNames []string
	for _, item := range open.Data {
		openNames = append(openNames, item.ID)
	}
	token := ""
	for page := 0; ; page++ {
		if page >= 3 {
			t.Fatal("Gemini pagination did not end after three pages")
		}
		var result struct {
			Models        []struct{ BaseModelID string }
			NextPageToken string
		}
		path := "/v1beta/models?pageSize=2"
		if token != "" {
			path += "&pageToken=" + url.QueryEscape(token)
		}
		must(t, json.Unmarshal(apiCall(t, g, s, path, "").Body.Bytes(), &result))
		for _, item := range result.Models {
			gemNames = append(gemNames, "pg-"+item.BaseModelID)
		}
		token = result.NextPageToken
		if token == "" {
			break
		}
	}
	if !slices.Equal(openNames, want) || !slices.Equal(gemNames, want) {
		t.Fatalf("console %v, OpenAI %v, Gemini %v", want, openNames, gemNames)
	}
}

func TestBenefitTierTrialParsingAndPaidOnlyModelGating(t *testing.T) {
	cases := map[string]string{
		"[]":             "Free",
		"[0]":            "Free",
		"[1]":            "Pro",
		"[1,null,1]":     "Pro",
		"[1,null,0]":     "ProTrial",
		"[2]":            "Ultra",
		"[2,null,1]":     "Ultra",
		"[2,null,0]":     "UltraTrial",
		"[3,null,0]":     "Free",
		"[1,null,false]": "ProTrial",
		"[2,null,true]":  "Ultra",
	}
	for raw, want := range cases {
		if got := parseBenefitTier([]byte(raw)); got != want {
			t.Errorf("parseBenefitTier(%s) = %q, want %q", raw, got, want)
		}
	}

	makeRow := func(name string, modes A, paidOnly bool) A {
		r := make(A, 96)
		r[0] = "models/" + name
		r[3] = name
		r[7] = A{"generateContent"}
		r[64] = A{1}
		if modes != nil {
			r[82] = modes
		}
		if paidOnly {
			r[95] = 1
		}
		return r
	}
	raw, err := json.Marshal(A{A{
		makeRow("gemini-4-neon", A{1, 3}, true),
		makeRow("gemini-3.1-pro-preview", A{1, 3}, false),
		makeRow("gemini-4-carbon", A{1, 4}, true),
		makeRow("gemini-4-hydrogen", nil, false),
	}})
	must(t, err)
	parsed, err := readCatalog(string(raw))
	must(t, err)

	proTrial := Account{ID: "trial", Enabled: true, Cookies: catalogTestCookies(), Tier: "ProTrial", Models: parsed}
	ultraTrial := Account{ID: "utrial", Enabled: true, Cookies: catalogTestCookies(), Tier: "UltraTrial", Models: parsed}
	proPaid := Account{ID: "pro", Enabled: true, Cookies: catalogTestCookies(), Tier: "Pro", Models: parsed}
	ultraPaid := Account{ID: "ultra", Enabled: true, Cookies: catalogTestCookies(), Tier: "Ultra", Models: parsed}

	merged, _ := catalog([]Account{proTrial, ultraTrial, proPaid, ultraPaid})
	byName := map[string]Model{}
	for _, m := range merged {
		byName[m.Name] = m
	}
	if !byName["gemini-4-neon"].PaidOnly || byName["gemini-3.1-pro-preview"].PaidOnly || !byName["gemini-4-carbon"].PaidOnly {
		t.Fatalf("unexpected PaidOnly flags: %+v", byName)
	}
	if !slices.Equal(byName["gemini-4-neon"].Accounts, []string{"pro", "ultra"}) {
		t.Fatalf("neon should exclude ProTrial and UltraTrial, got %v", byName["gemini-4-neon"].Accounts)
	}
	if !slices.Equal(byName["gemini-3.1-pro-preview"].Accounts, []string{"trial", "utrial", "pro", "ultra"}) {
		t.Fatalf("3.1-pro should allow trial tiers, got %v", byName["gemini-3.1-pro-preview"].Accounts)
	}
	if !slices.Equal(byName["gemini-4-carbon"].Accounts, []string{"ultra"}) {
		t.Fatalf("carbon should allow only paid Ultra, got %v", byName["gemini-4-carbon"].Accounts)
	}
	if !slices.Equal(byName["gemini-4-hydrogen"].Accounts, []string{"trial", "utrial", "pro", "ultra"}) {
		t.Fatalf("hydrogen should allow all accounts, got %v", byName["gemini-4-hydrogen"].Accounts)
	}
}
