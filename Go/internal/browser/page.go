package browser

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"strconv"
)

const StudioOrigin = "https://aistudio.google.com"

// Use the same logical document in the offline renderer and the Go metadata request.
// The renderer has a temporary profile, no account cookies, and never fetches the page.
func PageURL(authUser int) string {
	prefix := StudioOrigin
	if authUser > 0 {
		prefix += "/u/" + strconv.Itoa(authUser)
	}
	return prefix + "/prompts/new_chat?temporary=true&model=gemini-3.8-flash"
}

type document struct{ body, policy string }

func page(html, policy string) document {
	return document{base64.StdEncoding.EncodeToString([]byte(html)), policy}
}

var (
	rootPage = page("<!doctype html><meta charset=utf-8><body></body>",
		"default-src 'none'; frame-src 'self'; base-uri 'none'; form-action 'none'")
	slotPage = page(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Google AI Studio</title></head><body><ms-prompt-box><textarea id="gg-prompt-input"></textarea></ms-prompt-box><script>`+bridge+`</script></body></html>`,
		"default-src 'none'; script-src 'unsafe-inline' 'unsafe-eval'; frame-src 'self'; style-src 'unsafe-inline'; img-src data: blob:; base-uri 'none'; form-action 'none'")
	childPage = page("<!DOCTYPE html>", "default-src 'none'; script-src 'unsafe-eval'; require-trusted-types-for 'script'; object-src 'none'; base-uri 'none'; form-action 'none'")
	framePath = regexp.MustCompile(`^/(?:u/[0-9]+/)?app/_/bscframe/?$`)
	slotPath  = regexp.MustCompile(`^/(?:u/[0-9]+/)?prompts/new_chat$`)
)

func localDocument(raw string) (document, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Scheme != "https" || u.Host != "aistudio.google.com" {
		return document{}, false
	}
	switch {
	case u.Path == "/":
		return rootPage, true
	case slotPath.MatchString(u.Path):
		return slotPage, true
	case framePath.MatchString(u.Path):
		return childPage, true
	}
	return document{}, false
}

func (p *process) respondToFetch(r rpcResult) error {
	data := obj{"requestId": r.Params.ID}
	doc, ok := localDocument(r.Params.Request.URL)
	if !ok || r.Params.ResourceType != "Document" {
		data["errorReason"] = "BlockedByClient"
		return p.write(p.seq.Add(1), r.Session, "Fetch.failRequest", data)
	}
	data["responseCode"] = 200
	data["responseHeaders"] = []obj{
		{"name": "Content-Type", "value": "text/html; charset=utf-8"},
		{"name": "Cache-Control", "value": "no-store"},
		{"name": "Content-Security-Policy", "value": doc.policy},
	}
	data["body"] = doc.body
	return p.write(p.seq.Add(1), r.Session, "Fetch.fulfillRequest", data)
}
