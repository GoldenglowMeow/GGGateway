package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
)

const deniedRPC = ")]}'\n[,[7,\"The caller does not have permission\"]]"

func TestSerializedProofMatches(t *testing.T) {
	const proof = "!abc\"<>&"
	for _, tc := range []struct {
		v  A
		ok bool
	}{
		{A{nil, "text", 0, nil, proof, nil, []int{1, 2}}, true},
		{A{proof, nil, nil, proof, "other", proof}, false},
		{A{nil, nil, nil, proof}, false},
		{A{nil, nil, nil, nil, 1}, false},
		{A{nil, nil, nil, nil, nil}, false},
	} {
		raw, err := json.Marshal(tc.v)
		must(t, err)
		if serializedProofMatches(raw, proof) != tc.ok {
			t.Error("incorrect proof comparison")
		}
	}
	if serializedProofMatches([]byte("["), proof) || serializedProofMatches([]byte(`[0,0,0,0,""]`), "") {
		t.Error("malformed or empty proof matched")
	}
}

func storedCall(t *testing.T, g *Gateway) Event {
	t.Helper()
	rows, err := g.store.history("calls")
	must(t, err)
	if len(rows) != 1 || rows[0].Diagnosis != "" {
		t.Fatal("diagnostics must be detail-only")
	}
	row, err := g.store.detail("calls", rows[0].ID)
	must(t, err)
	return row
}

func checkReport(t *testing.T, report string, expects ...string) {
	t.Helper()
	for _, want := range expects {
		if !strings.Contains(report, want) {
			t.Errorf("missing %q in diagnostic\n%s", want, report)
		}
	}
	for _, forbidden := range []string{"!offline", "secret-visit", "secret-response", "secret-user", "secret-prompt", "secret-ctx", "example.com", "SID=", "Authorization", "Bearer", "https://"} {
		if strings.Contains(report, forbidden) {
			t.Fatal("diagnostic contains sensitive material")
		}
	}
}

// Include both HTTP failures and gRPC errors carried inside a 200 response.
func TestGenerationPermissionDiagnostics(t *testing.T) {
	for _, test := range []struct {
		model      string
		httpStatus int
		check      string
	}{
		{"gemini-robotics-er-2-preview", 403, "签名写入=一致"},
		{"gemini-4-carbon", 200, "签名写入=编码前一致"},
	} {
		t.Run(test.model, func(t *testing.T) {
			hits := 0
			g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
				switch endpointForLog(q.URL.String()) {
				case "AIStudioPage":
					return response(200, `{"oPEP7c":"secret-user@example.com"}`), nil
				case "GetLoggingContext":
					return response(200, "[1,true]"), nil
				case "GenerateContent":
					hits++
					var wire A
					if json.NewDecoder(q.Body).Decode(&wire) != nil || at(wire, 4) != "!offline" || at(wire, 0) != "models/"+test.model || q.Header.Get("X-Aistudio-G1-Tier") != "TIER2" {
						t.Error("wrong wire request or tier")
					}
					resp := response(test.httpStatus, deniedRPC)
					resp.Proto = "HTTP/2.0"
					resp.Header.Set("X-Google-Ai-Studio-User-Tier", "secret-response")
					return resp, nil
				}
				t.Error("unexpected endpoint")
				return response(500, ""), nil
			}, 1)
			g.mu.Lock()
			g.config.Options.Captures.Enabled = false
			g.config.Accounts[0].Models = []Model{{Name: test.model, Display: "Test"}}
			ss := s.sessions["acc0"]
			ss.visit = "secret-visit"
			ss.extension = "secret-ctx"
			g.mu.Unlock()
			w := apiCall(t, g, s, "/v1/chat/completions", `{"model":"pg-`+test.model+`","messages":[{"role":"user","content":"secret-prompt🙂"}]}`)
			if w.Code != 403 || hits != 2 {
				t.Fatalf("status=%d hits=%d", w.Code, hits)
			}
			call := storedCall(t, g)
			if call.Capture != "" || call.Attempts != 2 {
				t.Fatal("unexpected capture or attempt count")
			}
			checkReport(t, call.Diagnosis, test.model, "第 1 次", "第 2 次", "刷新会话=true", "重签=与上次相同", "GetLoggingContext=200", "GenerateContent · 403", "proofLen=8", "sampleLen=15", "tierHeader=TIER2", "proto=h2", "responseTier=未知", test.check)
			rows, e := g.store.history("logs")
			must(t, e)
			var logs strings.Builder
			for _, row := range rows {
				logs.WriteString(row.Message + "\n")
			}
			checkReport(t, logs.String(), "选中账号", "为第 1 次尝试签名", "签名完成", "发起第 2 次上游请求", "将刷新会话并重新签名", test.check)
		})
	}
}

type challengeSigner struct{ localSigner }

func (challengeSigner) Sign(_ context.Context, _ *browser.Slot, _, _ string, prepare func() (M, error)) (string, error) {
	_, err := prepare()
	return "", err
}

func TestPermissionBeforeSigning(t *testing.T) {
	for _, stage := range []string{"AIStudioPage", "GetLoggingContext", "Waa/Create"} {
		t.Run(stage, func(t *testing.T) {
			g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
				switch endpointForLog(q.URL.String()) {
				case stage:
					return response(403, deniedRPC), nil
				case "AIStudioPage":
					return response(200, "<html></html>"), nil
				case "GetLoggingContext":
					return response(200, "[1,true]"), nil
				}
				t.Error("unexpected request after failed prerequisite")
				return response(500, ""), nil
			}, 1)
			ss := s.sessions["acc0"]
			ss.visit = ""
			ss.pool = challengeSigner{}
			if w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest); w.Code != 403 {
				t.Fatalf("status=%d", w.Code)
			}
			call := storedCall(t, g)
			checkReport(t, call.Diagnosis, stage+" · 403", "签名未完成", "第 2 次")
			if strings.Contains(call.Diagnosis, "GenerateContent") || strings.Contains(call.Diagnosis, "签名写入=") {
				t.Error("wrongly attributed to generation")
			}
		})
	}
}

func TestRecoveredAttemptDiagnosisWithoutRetention(t *testing.T) {
	hits := 0
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		switch endpointForLog(q.URL.String()) {
		case "AIStudioPage":
			return response(200, "<html></html>"), nil
		case "GetLoggingContext":
			return response(200, "[1,true]"), nil
		case "GenerateContent":
			hits++
			if hits == 1 {
				return response(403, deniedRPC), nil
			}
			return response(200, sampleStream("ok", 1)), nil
		}
		return response(500, ""), nil
	}, 1)
	g.mu.Lock()
	g.config.Options.Calls.Enabled = false
	g.mu.Unlock()
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if w.Code != 200 || hits != 2 {
		t.Fatalf("status=%d hits=%d", w.Code, hits)
	}
	call := storedCall(t, g)
	checkReport(t, call.Diagnosis, "GenerateContent · 403", "最终状态 200 · 共 2 次尝试")
	capture, err := g.store.detail("captures", call.Capture)
	must(t, err)
	if capture.Diagnosis != "" {
		t.Error("diagnosis duplicated in capture")
	}
}

func TestOfflinePermissionDiagnostics(t *testing.T) {
	dir := os.Getenv("GG_TEST_FIXTURES")
	if dir == "" {
		t.Skip("no local interpreter fixture")
	}
	script, err := os.ReadFile(filepath.Join(dir, "fixture.js"))
	must(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, "fixture.json"))
	must(t, err)
	fields, err := challengeFields(raw)
	must(t, err)
	var count int
	g, s := testGateway(t, func(q *http.Request) (*http.Response, error) {
		switch endpointForLog(q.URL.String()) {
		case "AIStudioPage":
			return response(200, "<html></html>"), nil
		case "GetLoggingContext":
			return response(200, "[1,true]"), nil
		case "Waa/Create":
			return response(200, string(raw)), nil
		case "WAAInterpreter":
			return response(200, string(script)), nil
		case "GenerateContent":
			count++
			var wire A
			if json.NewDecoder(q.Body).Decode(&wire) != nil || !strings.HasPrefix(str(at(wire, 4)), "!") || q.Header.Get("X-Aistudio-G1-Tier") != "TIER2" {
				t.Error("invalid proof or tier")
			}
			return response(403, deniedRPC), nil
		}
		t.Error("unexpected endpoint")
		return response(500, ""), nil
	}, 1)
	g.mu.Lock()
	g.config.Options.Captures.Enabled = false
	ss := s.sessions["acc0"]
	ss.visit = ""
	ss.pool = s.pool
	g.mu.Unlock()
	w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
	if w.Code != 403 || count != 2 {
		t.Fatalf("status=%d count=%d", w.Code, count)
	}
	report := storedCall(t, g).Diagnosis
	checkReport(t, report, "Waa/Create=200", "WAAInterpreter=200", "GenerateContent=403", "签名写入=一致", "WAA=新建", "interpreter="+interpreterID(str(at(fields, 3))), "tierHeader=TIER2", "第 2 次")
	if strings.Count(report, "签名写入=一致") != 2 {
		t.Error("missing attempt")
	}
	if strings.Count(report, "topLevel=true") != 2 || strings.Count(report, "viewport=") != 2 || strings.Contains(report, "viewport=0×") || strings.Contains(report, "editorWidth=0") {
		t.Error("missing signing viewport or editor layout")
	}
	t.Log(report)
}
