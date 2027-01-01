package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGoReleaseSelection(t *testing.T) {
	var items []githubRelease
	must(t, json.Unmarshal([]byte(`[
 {"tag_name":"android-v99.0.0","assets":[{"name":"GGGateway-Windows-amd64-v99.0.0.exe","state":"uploaded","size":1}]},
 {"tag_name":"go-v2.0.0","draft":true,"assets":[{"name":"GGGateway-Windows-amd64-v2.0.0.exe","state":"uploaded","size":1}]},
 {"tag_name":"go-v1.2.0","prerelease":true,"assets":[{"name":"GGGateway-Windows-amd64-v1.2.0.exe","state":"uploaded","size":1}]},
 {"tag_name":"go-v1.1.0","assets":[{"name":"GGGateway-Windows-amd64-v1.1.0.exe","state":"uploaded","size":0}]},
 {"tag_name":"go-v1.0.0","assets":[{"name":"GGGateway-Linux-arm64-v1.0.0","state":"uploaded","size":1}]},
 {"tag_name":"go-v0.10.0","assets":[{"name":"GGGateway-Windows-amd64-v0.10.0.exe","state":"uploaded","size":1}]},
 {"tag_name":"go-v0.9.9","assets":[{"name":"GGGateway-Windows-amd64-v0.9.9.exe","state":"uploaded","size":1}]}
 ]`), &items))
	const installed = "0.1.0"
	for _, tc := range []struct {
		platform, arch, installed, want string
		found                           bool
	}{
		{"windows", "amd64", installed, "0.10.0", true},
		{"linux", "arm64", installed, "1.0.0", true},
		{"linux", "amd64", installed, installed, false},
		{"windows", "amd64", "0.11.0", "0.11.0", true},
	} {
		if got, found := latestRelease(items, tc.platform, tc.arch, tc.installed); got != tc.want || found != tc.found {
			t.Fatalf("release selection for %+v: %s %v", tc, got, found)
		}
	}
	for _, s := range []string{"1.0", "1.2.3-beta", "1.2.3/", "-1.0.0", "01.0.0", "1.0.+2"} {
		if _, ok := releaseNumber(s); ok {
			t.Fatal(s)
		}
	}
}

func TestGoReleaseChecksShareDailyResult(t *testing.T) {
	var count atomic.Int32
	checker := releaseChecker{transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		count.Add(1)
		if req.URL.Host != "api.github.com" || req.URL.Query().Get("per_page") != "30" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			t.Error("wrong request")
		}
		return response(200, fmt.Sprintf(`[{"tag_name":"go-v9.0.0","assets":[{"name":%q,"state":"uploaded","size":2}]}]`, releaseAsset("9.0.0", runtime.GOOS, runtime.GOARCH))), nil
	})}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			v, e := checker.check(context.Background(), false)
			if e != nil || v.Latest != "9.0.0" || !strings.HasSuffix(v.URL, "/releases/tag/go-v9.0.0") {
				t.Error(v, e)
			}
		})
	}
	wg.Wait()
	checker.checked = time.Now().Add(-time.Hour)
	_, err := checker.check(context.Background(), false)
	must(t, err)
	if count.Load() != 1 {
		t.Fatal("repeated automatic check")
	}
	_, err = checker.check(context.Background(), true)
	must(t, err)
	if count.Load() != 2 {
		t.Fatal("manual check didn't bypass cache")
	}
	g, _ := testGateway(t, nil, 0)
	g.releases.transport = checker.transport
	o := g.Snapshot().Options
	o.AutoCheckUpdates = false
	must(t, g.Configure(o))
	dashboardRequest(t, g, "updates", M{}, 200)
	if count.Load() != 2 {
		t.Fatal("unexpected request when disabled")
	}
	dashboardRequest(t, g, "updates", M{"manual": true}, 200)
	if count.Load() != 3 {
		t.Fatal("manual check unavailable")
	}
}

func TestGoReleaseLooksPastOtherPlatforms(t *testing.T) {
	skipped := strings.Repeat(`{"tag_name":"ios-v9.0.0"},`, releasePageSize-1)
	other := "[" + skipped + `{"tag_name":"go-v2.0.0","assets":[]}]`
	valid := fmt.Sprintf(`[{"tag_name":"go-v9.0.0","assets":[{"name":%q,"state":"uploaded","size":1}]}]`, releaseAsset("9.0.0", runtime.GOOS, runtime.GOARCH))
	for _, tc := range []struct {
		name, second, want string
		pages              int
	}{
		{"next", valid, "9.0.0", 2},
		{"end", "[]", Version, 2},
		{"bad page", "not JSON", "", 2},
		{"bounded", other, "", 10},
		{"installed", "[" + skipped + strings.ReplaceAll(valid[1:], "9.0.0", Version), Version, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := releaseChecker{transport: roundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Query().Get("page") != fmt.Sprint(calls) {
					t.Fatal(req.URL)
				}
				if calls == 1 {
					return response(200, other), nil
				}
				return response(200, tc.second), nil
			})}
			got, err := c.check(t.Context(), false)
			if (err != nil) != (tc.want == "") || got.Latest != tc.want || calls != tc.pages {
				t.Fatal(got, err, calls)
			}
			if err != nil && c.last.Latest != "" {
				t.Fatal("failed search cached as current")
			}
		})
	}
}
