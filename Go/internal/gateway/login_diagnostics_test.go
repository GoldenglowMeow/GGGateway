package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestLoginDiagnosticKeepsSendAndAfterResponseSeparate(t *testing.T) {
	items, err := parseCookies("SID=private-a; HSID=x; SSID=x; __Secure-1PSID=x; __Secure-3PSID=x; SAPISID=private-b; __Secure-1PAPISID=x; __Secure-3PAPISID=x; private-name=x")
	must(t, err)
	hits := 0
	client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		hits++
		if req.Header.Get("Authorization") == "" || !strings.Contains(req.Header.Get("Cookie"), "SAPISID=private-b") {
			t.Fatal("outgoing request changed")
		}
		if hits == 3 {
			reply := response(401, "unauthenticated")
			reply.Header.Add("Set-Cookie", "SID=; Domain=.google.com; Path=/; Max-Age=0")
			return reply, nil
		}
		return response(200, "[1]"), nil
	})}
	ss := newSession(Account{ID: "test", Cookies: items}, client, nil, nil)
	defer ss.retire()
	ss.pool = localSigner{}
	var logs []string
	ss.logDiagnostic = func(_, _, text string) { logs = append(logs, sanitize(text)) }
	for i := 1; i <= 4; i++ {
		_, err := ss.fetch(context.Background(), rpcBase+"/GetAiStudioBenefitTier", []byte("[]"), "private-key", nil)
		if (err != nil) != (i == 3) {
			t.Fatalf("unexpected result on request %d", i)
		}
	}
	if hits != 4 {
		t.Fatal("diagnostics sent extra requests")
	}
	got := strings.Join(logs, "\n")
	for _, want := range []string{"上次成功[八项齐全", "本次发出[八项齐全", "响应后[缺 SID]", "成功[缺 SID auth=有 user=0]"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "private") || strings.Contains(got, "HASH") || strings.Count(got, "200 · 成功") != 2 {
		t.Fatal("secret or repeated unchanged success in diagnostics")
	}
}

func TestLoginDiagnosticsHandleHTTPAndInBand401(t *testing.T) {
	for _, status := range []int{200, 401} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			g, s := testGateway(t, func(r *http.Request) (*http.Response, error) {
				switch endpointForLog(r.URL.String()) {
				case "AIStudioPage":
					return response(200, "{}"), nil
				case "GetLoggingContext":
					return response(200, "[1,true]"), nil
				case "GenerateContent":
					return response(status, "[,[16,\"Request is missing required authentication credential.\"]]"), nil
				}
				t.Fatal("unexpected endpoint")
				return nil, nil
			}, 1)
			w := apiCall(t, g, s, "/v1/chat/completions", openAIRequest)
			if w.Code != 401 {
				t.Fatalf("unexpected status %d", w.Code)
			}
			call := storedCall(t, g)
			checkReport(t, call.Diagnosis, "认证诊断 GenerateContent 401", "上次成功[无记录]", "本次发出[缺 __Secure-1PSID", "类型=missing")
			if s.sessions["acc0"].login.previous("GenerateContent").known {
				t.Fatal("error promoted to success")
			}
		})
	}
}
