package gateway

import (
	"net/http"
	"strings"
)

// The external format determines routing and output framing.
// The upstream adapter always consumes the same native generation envelope.
type clientProtocol uint8

const (
	protocolChat clientProtocol = iota
	protocolGemini
	protocolResponses
	protocolInteractions
)

func (p clientProtocol) label() string {
	switch p {
	case protocolGemini:
		return "Gemini"
	case protocolResponses:
		return "Responses"
	case protocolInteractions:
		return "Interactions"
	default:
		return "OpenAI"
	}
}

func (p clientProtocol) stateless() bool {
	return p == protocolResponses || p == protocolInteractions
}

func (p clientProtocol) google() bool {
	return p == protocolGemini || p == protocolInteractions
}

func (p clientProtocol) sse(stream bool, alt string) bool {
	return stream && (p != protocolGemini || strings.EqualFold(alt, "sse"))
}

// Keep protocol selection independent of the body. A client cannot switch
// request formats just by adding a field used by a different API.
func protocolForRoute(path string, nativeTarget bool) clientProtocol {
	switch {
	case path == "/v1/responses" || strings.HasPrefix(path, "/v1/responses/"):
		return protocolResponses
	case path == "/v1/interactions" || path == "/v1beta/interactions" ||
		strings.HasPrefix(path, "/v1/interactions/") || strings.HasPrefix(path, "/v1beta/interactions/"):
		return protocolInteractions
	case nativeTarget || strings.HasPrefix(path, "/v1beta/"):
		return protocolGemini
	default:
		return protocolChat
	}
}

func (p clientProtocol) prepare(selected requestedModel, raw M, recovery *argumentRecovery) (M, error) {
	if p.stateless() {
		native, err := statelessInputWithSearch(p, raw, recovery, selected.search)
		selected.search = false // Already applied before tool restrictions.
		if err != nil {
			return nil, err
		}
		raw = native
	}
	return selected.prepare(raw, p != protocolChat, recovery)
}

// Interactions uses the same string error code for HTTP and event-stream
// errors. GenerateContent uses a numeric code and a separate RPC status.
func (o *output) clientError(problem *problem) M {
	if o.protocol != protocolInteractions {
		return errorBody(o.gemini, problem)
	}
	if problem.Kind == "interactionGeneration" && problem.RPCStatus != "" {
		return M{"error": M{"code": problem.RPCStatus, "message": problem.Message}}
	}
	code := ""
	switch problem.Code {
	case 400:
		code = "invalid_request"
	case 401:
		code = "authentication"
	case 403:
		code = "permission_denied"
	case 404:
		code = "not_found"
		if problem.Kind == "model_not_found" {
			code = problem.Kind
		}
	case 416:
		code = "out_of_range"
	case 429:
		code = "rate_limit_exceeded"
	case 499:
		code = "cancelled"
	case 500:
		code = "api_error"
	case 501:
		code = "unimplemented"
	case 504:
		code = "deadline_exceeded"
	default:
		code = strings.ReplaceAll(strings.ToLower(http.StatusText(problem.Code)), " ", "_")
		if code == "" {
			code = "api_error"
		}
	}
	return M{"error": M{"code": code, "message": problem.Message}}
}
