package llm

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/genai-io/sdk-go/pkg/ai"
)

// TODO(sdk-go): Parsing /v1/messages and preferring /responses from Copilot's
// supported_endpoints belongs in sdk-go's model listing and endpoint.MergeListing.

const copilotModelsMaxSniffBytes = 8 << 20

// copilotRoute holds the wire protocol and base Compat selected for one Copilot
// model from the endpoint's live supported_endpoints list.
type copilotRoute struct {
	api    ai.API
	compat any
}

// copilotRouteTable records per-model supported_endpoints observed from
// Copilot's GET /models responses so each model opens on its native wire API
// (Anthropic Messages, OpenAI Responses, or OpenAI Chat Completions).
type copilotRouteTable struct {
	mu     sync.RWMutex
	routes map[string]copilotRoute
}

func newCopilotRouteTable() *copilotRouteTable {
	return &copilotRouteTable{routes: make(map[string]copilotRoute)}
}

// wrapClient returns a shallow copy of client whose Transport observes GET
// /models responses without altering caller ownership or making extra requests.
func (r *copilotRouteTable) wrapClient(client *http.Client) *http.Client {
	if client == nil {
		return &http.Client{Transport: &copilotRouteSniffer{base: http.DefaultTransport, routes: r}}
	}
	out := *client
	inner := out.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	out.Transport = &copilotRouteSniffer{base: inner, routes: r}
	return &out
}

// apply stamps a Copilot model with the protocol advertised in its live
// supported_endpoints list. When the protocol changes from the endpoint's
// default, Compat is replaced with that protocol's base Compat and Reasoning is
// cleared so vendorModels.resolve rebuilds the reasoning ladder for the real
// wire dialect.
func (r *copilotRouteTable) apply(m ai.Model) ai.Model {
	if r == nil || m.ID == "" {
		return m
	}
	r.mu.RLock()
	route, ok := r.routes[strings.ToLower(m.ID)]
	r.mu.RUnlock()
	if !ok {
		return m
	}
	if m.API != route.api {
		m.API = route.api
		m.Compat = route.compat
		m.Reasoning = nil
	}
	return m
}

func (r *copilotRouteTable) recordModelsJSON(raw []byte) {
	var listing struct {
		Data []struct {
			ID                 string   `json:"id"`
			SupportedEndpoints []string `json:"supported_endpoints"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &listing) != nil || len(listing.Data) == 0 {
		return
	}
	next := make(map[string]copilotRoute, len(listing.Data))
	for _, item := range listing.Data {
		if item.ID == "" || len(item.SupportedEndpoints) == 0 {
			continue
		}
		if api, compat, ok := selectCopilotProtocol(item.SupportedEndpoints); ok {
			next[strings.ToLower(item.ID)] = copilotRoute{api: api, compat: compat}
		}
	}
	r.mu.Lock()
	r.routes = next
	r.mu.Unlock()
}

// selectCopilotProtocol maps a Copilot model's advertised supported_endpoints to
// the wire protocol San should speak for it:
//  1. Anthropic Messages (/v1/messages) when advertised (native for Claude
//     models; enterprise endpoints that omit /v1/messages fall through cleanly).
//  2. OpenAI Responses (/responses) when advertised (required for Responses-only
//     models and preferred over Chat Completions for dual-endpoint GPT-5+ models).
//  3. OpenAI Chat Completions (/chat/completions) otherwise.
func selectCopilotProtocol(endpoints []string) (ai.API, any, bool) {
	var hasMessages, hasResponses, hasChat bool
	for _, ep := range endpoints {
		switch strings.ToLower(strings.TrimSpace(ep)) {
		case "/v1/messages", "/messages":
			hasMessages = true
		case "/responses", "/v1/responses":
			hasResponses = true
		case "/chat/completions", "/v1/chat/completions":
			hasChat = true
		}
	}
	switch {
	case hasMessages:
		return ai.APIAnthropicMessages, ai.AnthropicCompat{
			BearerAuth:            true,
			ForceAdaptiveThinking: true,
			NoTemperature:         true,
		}, true
	case hasResponses:
		return ai.APIOpenAIResponses, ai.OpenAIResponsesCompat{NoMaxOutputTokens: true}, true
	case hasChat:
		return ai.APIOpenAIChat, ai.OpenAIChatCompat{}, true
	default:
		return "", nil, false
	}
}

type copilotRouteSniffer struct {
	base   http.RoundTripper
	routes *copilotRouteTable
}

func (s *copilotRouteSniffer) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	if req.Method != http.MethodGet || resp.StatusCode != http.StatusOK || !isCopilotModelsPath(req.URL.Path) {
		return resp, nil
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, copilotModelsMaxSniffBytes+1))
	if readErr != nil {
		_ = resp.Body.Close()
		return nil, readErr
	}
	if len(raw) <= copilotModelsMaxSniffBytes {
		_ = resp.Body.Close()
		s.routes.recordModelsJSON(raw)
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return resp, nil
	}
	// Oversized listing: pass the entire original stream through without truncating.
	orig := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{
		Reader: io.MultiReader(bytes.NewReader(raw), orig),
		Closer: orig,
	}
	return resp, nil
}

func isCopilotModelsPath(path string) bool {
	trimmed := strings.TrimRight(path, "/")
	return trimmed == "/models" || strings.HasSuffix(trimmed, "/models")
}
