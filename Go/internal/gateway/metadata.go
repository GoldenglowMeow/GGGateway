package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
)

var accountPath = regexp.MustCompile(`^/u/([0-9]+)/`)

func isRegionPage(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "aistudio.google.com", "ai.google.dev":
		return strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/available-regions")
	}
	return false
}

func regionFailure() *problem {
	return &problem{Code: 403, Kind: "region", Message: regionMessage, RawReason: "Region not supported"}
}

func optionalFailure(endpoint string, err error) string {
	var p *problem
	if errors.As(err, &p) {
		return fmt.Sprintf("%s 返回 HTTP %d", endpoint, p.Code)
	}
	if err == nil {
		return endpoint + " 返回格式无效"
	}
	var invalid *json.SyntaxError
	var mismatch *json.UnmarshalTypeError
	if errors.As(err, &invalid) || errors.As(err, &mismatch) {
		return endpoint + " 返回格式无效"
	}
	return endpoint + " 请求失败"
}
func (s *session) warn(ctx context.Context, text string) {
	s.diagnostic(ctx, "Session", text)
}

// Page hints may be unavailable even while the signed-in session still works.
// Do not downgrade explicit account, region or quota errors.
func requiredFailure(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return true
	}
	var p *problem
	return errors.As(err, &p) && (p.Code == 401 || p.Code == 403 || p.Code == 429 || p.Kind == "invalid")
}

func (s *session) readPage(ctx context.Context) error {
	data, final, e := s.fetchResponse(ctx, browser.PageURL(s.auth), nil, "", nil)
	if e != nil {
		return e
	}
	if isRegionPage(final) {
		return regionFailure()
	}
	if m := siteRE.FindSubmatch(data); len(m) > 1 {
		s.site = string(m[1])
	}
	if m := mailRE.FindSubmatch(data); len(m) > 1 && len(m[1]) <= 160 && !strings.HasSuffix(string(m[1]), ".gserviceaccount.com") {
		s.email = string(m[1])
	}
	var index string
	if m := authRE.FindSubmatch(data); len(m) > 1 {
		index = string(m[1])
	} else if final != nil {
		if m := accountPath.FindStringSubmatch(final.Path); len(m) > 1 {
			index = m[1]
		}
	}
	if value, e := strconv.Atoi(index); e == nil && value >= 0 && value <= 9999 {
		s.auth = value
	}
	return nil
}

type pendingTerms struct {
	primary   int64
	secondary int64
	surface   int64
}

func (t pendingTerms) plaintext() string {
	return fmt.Sprintf("accept_terms %d %d 0 %d", t.primary, t.secondary, t.surface)
}

func (t pendingTerms) digest() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(t.plaintext())))
}

func (t pendingTerms) payload(proof string) A {
	out := array(0, "users/me", 5, 1, 8, t.surface)
	if t.primary > 0 {
		out[2] = t.primary
	}
	if t.secondary > 0 {
		out[6] = t.secondary
	}
	if p := strings.TrimSpace(proof); p != "" {
		out = put(out, 11, p)
	}
	return out
}

// Match the mobile clients' pending-terms flow. Missing or malformed state
// must never be treated as an outstanding agreement.
func parsePendingTerms(fields A) *pendingTerms {
	switch flag := at(fields, 5).(type) {
	case bool:
		if flag {
			return nil
		}
	case float64, int, int64, json.Number:
		if n, ok := integer(flag); !ok || n != 0 {
			return nil
		}
	default:
		return nil
	}
	primary, ok := integer(at(fields, 6))
	if !ok || primary < 0 {
		return nil
	}
	var secondary int64
	if n, ok := integer(at(fields, 14)); ok && n > 0 {
		secondary = n
	}
	surface := int64(5)
	if number(at(fields, 9)) != 0 {
		surface = 1
	}
	return &pendingTerms{primary: primary, secondary: secondary, surface: surface}
}

func termsPayload(fields A) A {
	terms := parsePendingTerms(fields)
	if terms == nil {
		return nil
	}
	return terms.payload("")
}

func (s *session) metadata(ctx context.Context, cache *scriptCache) (termsCreatedNew bool, failure error) {
	// A previous, partially successful visit must not hide a failed terms
	// update or an explicit refusal on the next attempt.
	defer func() {
		if failure != nil {
			s.visit, s.extension = "", ""
		}
	}()
	s.retryMetadataAt = time.Time{}
	previous, previousEmail := s.auth, s.email
	if err := s.readPage(ctx); err != nil {
		if requiredFailure(ctx, err) {
			return false, err
		}
		s.warn(ctx, optionalFailure("AIStudioPage", err)+"，沿用已有参数")
		s.retryMetadataAt = time.Now().Add(time.Minute)
	}
	if s.auth != previous || (previousEmail != "" && s.email != "" && !strings.EqualFold(previousEmail, s.email)) {
		s.extension = ""
		s.visit = ""
		s.slot.Release()
		s.scriptHash = ""
	}
	visit := visitID()
	h := http.Header{}
	h.Set("X-Aistudio-Visit-Id", visit)
	raw, err := s.fetch(ctx, rpcBase+"/GetLoggingContext", []byte("[]"), s.site, h)
	var fields A
	if err == nil {
		err = parse(string(raw), &fields)
	}
	ext := logExtension(fields)
	if err != nil || ext == "" {
		if requiredFailure(ctx, err) {
			return false, err
		}
		// The extension belongs to its original visit. Never pair it with a new ID.
		fallback := "沿用上一组访问上下文"
		if s.visit == "" || s.extension == "" {
			s.visit = visit
			s.extension = ""
			fallback = "暂不附带上下文"
		}
		s.warn(ctx, optionalFailure("GetLoggingContext", err)+"，"+fallback+"，条款状态未知，60 秒后下次调用再获取")
		s.retryMetadataAt = time.Now().Add(time.Minute)
		return false, nil
	}
	if terms := parsePendingTerms(fields); terms != nil {
		proof, createdNew, e := s.signDigest(ctx, cache, terms.digest(), "", false)
		if e != nil {
			s.warn(ctx, optionalFailure("AcceptTerms", e)+"，未能获取 AI Studio 使用条款签名")
			return false, e
		}
		termsCreatedNew = createdNew
		payload, e := json.Marshal(terms.payload(proof))
		if e != nil {
			return termsCreatedNew, e
		}
		acceptHeaders := http.Header{}
		acceptHeaders.Set("X-Aistudio-Visit-Id", visit)
		if ext != "" {
			acceptHeaders.Set("X-Goog-Ext-519733851-Bin", ext)
		}
		if _, e = s.fetch(ctx, rpcBase+"/AcceptTerms", payload, s.site, acceptHeaders); e != nil {
			s.warn(ctx, optionalFailure("AcceptTerms", e)+"，未能确认 AI Studio 使用条款")
			return termsCreatedNew, e
		}
		s.report(ctx, "Session", "INFO", "已自动确认 AI Studio 使用条款")
	}
	s.extension = ext
	s.visit = visit
	return termsCreatedNew, nil
}
