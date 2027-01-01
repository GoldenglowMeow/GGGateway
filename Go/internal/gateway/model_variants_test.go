package gateway

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestSearchModelRequests(t *testing.T) {
	var wire A
	g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/GenerateContent") {
			var body A
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			wire = body
			return response(200, sampleStream("done", 1)), nil
		}
		return response(200, "[]"), nil
	}, 1)
	const base = "pg-gemini-4-neon"
	for _, suffix := range []string{"-search", "-low-search", "-search-low"} {
		name := base + suffix
		display, expected := base+"-search", int64(3)
		if strings.Contains(suffix, "low") {
			display += "-low"
			expected = 1
		}
		if canonical(name) != "gemini-4-neon" {
			t.Fatal(name)
		}
		for _, gem := range []bool{false, true} {
			wire = nil
			path := "/v1/chat/completions"
			body := `{"model":"` + name + `","messages":[{"role":"user","content":"test"}],"tools":[{"type":"function","function":{"name":"lookup"}}]}`
			if gem {
				path = "/v1beta/models/" + name + ":generateContent"
				body = `{"contents":[{"parts":[{"text":"test"}]}],"tools":[{"google_search":{}},{"functionDeclarations":[{"name":"lookup"}]}]}`
			}
			w := apiCall(t, g, s, path, body)
			if w.Code != 200 {
				t.Fatal(name, w.Code, w.Body.String())
			}
			if !gem {
				var result M
				must(t, json.Unmarshal(w.Body.Bytes(), &result))
				if result["model"] != display {
					t.Fatal(result)
				}
			}
			if at(wire, 0) != "models/gemini-4-neon" || number(at(wire, 3, 16, 3)) != expected {
				t.Fatal(name, at(wire, 0), at(wire, 3, 16))
			}
			tools := arr(at(wire, 6))
			if len(tools) != 2 || at(tools, 0, 3) == nil || at(tools, 1, 1, 0, 0) != "lookup" {
				t.Fatal(name, tools)
			}
		}
	}
	for _, suffix := range []string{"-search-search", "-low-search-high", "-search-high-search", "-minimal-search"} {
		if m := resolveRequest(builtin(), base+suffix).model; m.Name != "" {
			t.Fatal("unexpected resolution", suffix)
		}
	}
	page, err := g.queryRecords("calls", M{"model": "gemini-4-neon"})
	must(t, err)
	if page["stats"].(Metrics).Total != 6 {
		t.Fatal(page)
	}
	for _, row := range page["items"].([]Event) {
		if row.Model != base+"-search" && row.Model != base+"-search-low" {
			t.Fatal(row.Model)
		}
	}
}

func TestModelListingVariants(t *testing.T) {
	const base = "pg-gemini-4-neon"
	models := []Model{{Name: "gemini-4-neon", Display: "Neon", Levels: []string{"low", "high"}}, {Name: "plain-model", Display: "Plain"}, {Name: "hidden", Tier: "Ultra"}}
	plain := "pg-plain-model"
	ids := func(opt ModelListing) []string {
		t.Helper()
		res, err := listModels(buildListedModelEntries(models, opt), false, nil)
		must(t, err)
		ids := []string{}
		for _, item := range arr(res["data"]) {
			ids = append(ids, str(obj(item)["id"]))
		}
		return ids
	}
	common := []string{base, base + "-low", base + "-high", base + "-search"}
	all := ModelListing{Thinking: true, Search: true, Combined: true}
	expected := append(slices.Clone(common), base+"-search-low", base+"-search-high", plain, plain+"-search")
	for _, test := range []struct {
		options ModelListing
		want    []string
	}{
		{ModelListing{}, []string{base, plain}},
		{ModelListing{Search: true, Combined: true}, []string{base, base + "-search", plain, plain + "-search"}},
		{ModelListing{Thinking: true, Combined: true}, []string{base, base + "-low", base + "-high", plain}},
		{ModelListing{Thinking: true, Search: true}, append(slices.Clone(common), plain, plain+"-search")},
		{all, expected},
	} {
		if got := ids(test.options); !slices.Equal(got, test.want) {
			t.Fatal(test.options, got)
		}
	}
	first, err := listModels(buildListedModelEntries(models, all), true, url.Values{"pageSize": {"5"}})
	must(t, err)
	if first["nextPageToken"] != base+"-search-low" {
		t.Fatal(first)
	}
	next, err := listModels(buildListedModelEntries(models, all), true, url.Values{"pageToken": {str(first["nextPageToken"])}})
	must(t, err)
	rows := append(arr(first["models"]), arr(next["models"])...)
	if len(rows) != len(expected) || next["nextPageToken"] != nil {
		t.Fatal(rows)
	}
	for i, item := range rows {
		v := obj(item)
		if v["name"] != "models/"+expected[i] || resolveRequest(models, expected[i]).display != expected[i] {
			t.Fatal(i, v)
		}
	}
	if row := obj(rows[5]); row["baseModelId"] != "gemini-4-neon" || row["displayName"] != "Neon · Google 搜索 · HIGH" {
		t.Fatal(row)
	}
}

func TestListingOptionsApplyToBothAPIEndpoints(t *testing.T) {
	g, s := testGateway(t, nil, 1)
	fetch := func(path string) M {
		t.Helper()
		w := apiCall(t, g, s, path, "")
		if w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
		var payload M
		must(t, json.Unmarshal(w.Body.Bytes(), &payload))
		return payload
	}
	const base = "pg-gemini-4-neon"
	initial := fetch("/v1/models")
	for _, row := range arr(initial["data"]) {
		id := str(obj(row)["id"])
		if strings.HasSuffix(id, "-search") || strings.HasSuffix(id, "-high") {
			t.Fatal("unexpected default variant", id)
		}
	}
	listing := ModelListing{Thinking: true, Search: true, Combined: true}
	data, err := json.Marshal(M{"version": g.settingsVersion, "options": M{"modelListing": listing}})
	must(t, err)
	must(t, g.savePreferences(data))
	if g.Snapshot().Options.ModelListing != listing {
		t.Fatal("options not saved")
	}
	variants := arr(fetch("/v1/models")["data"])
	native := fetch("/v1beta/models?pageSize=1000")
	count := 0
	if len(variants) != len(arr(native["models"])) {
		t.Fatal("different listing sizes")
	}
	for i, rec := range variants {
		name := str(obj(rec)["id"])
		if obj(at(native["models"], i))["name"] != "models/"+name {
			t.Fatal(i, name)
		}
		if name == base+"-search-high" {
			count++
		}
	}
	if count != 1 {
		t.Fatal(count)
	}
}
