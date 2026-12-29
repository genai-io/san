package llm

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/genai-io/sdk-go/pkg/ai"
)

// TODO(sdk-go): Parsing /v1/messages, preferring /responses from Copilot's
// supported_endpoints, and reading capabilities (limits and reasoning_effort)
// belong in sdk-go's model listing and endpoint.MergeListing.

const copilotModelsMaxSniffBytes = 8 << 20

// copilotRoute holds the wire protocol, base Compat, token limits, and
// advertised reasoning capabilities selected for one Copilot model from the
// endpoint's live /models listing.
type copilotRoute struct {
	api               ai.API
	compat            any
	name              string
	contextWindow     int
	maxPromptTokens   int
	maxOutput         int
	supportsReasoning bool
	reasoning         []ai.ReasoningLevel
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

// apply stamps a Copilot model with the protocol and reasoning capabilities
// advertised in its live /models entry. When the protocol changes from the
// endpoint's default, Compat is replaced with that protocol's base Compat and
// Reasoning is cleared unless the live listing supplied explicit rungs. For
// /chat/completions models that advertise reasoning_effort support, Compat
// enables ThinkingEffort so the wire request carries reasoning_effort.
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
	if route.api != "" && m.API != route.api {
		m.API = route.api
		m.Compat = route.compat
		m.Reasoning = nil
	}
	if m.API == ai.APIOpenAIChat {
		compat := ai.CompatOf[ai.OpenAIChatCompat](m)
		if route.supportsReasoning {
			if compat.Thinking == ai.ThinkingNone {
				compat.Thinking = ai.ThinkingEffort
			}
			compat.ReasoningOpaque = true
			m.Compat = compat
		} else if compat.ReasoningOpaque {
			compat.ReasoningOpaque = false
			m.Compat = compat
		}
	}
	if len(route.reasoning) > 0 {
		m.Reasoning = slices.Clone(route.reasoning)
	}
	if route.name != "" && (m.Name == "" || m.Name == m.ID) {
		m.Name = route.name
	}
	if route.contextWindow > 0 {
		m.ContextWindow = route.contextWindow
	}
	if route.maxOutput > 0 {
		m.MaxOutput = route.maxOutput
	}
	return m
}

func (r *copilotRouteTable) maxPromptTokens(modelID string) int {
	if r == nil || modelID == "" {
		return 0
	}
	r.mu.RLock()
	route := r.routes[strings.ToLower(modelID)]
	r.mu.RUnlock()
	return route.maxPromptTokens
}

type copilotModelListingItem struct {
	ID                        string   `json:"id"`
	Name                      string   `json:"name"`
	SupportedEndpoints        []string `json:"supported_endpoints"`
	SupportedReasoningEfforts []string `json:"supported_reasoning_efforts"`
	DefaultReasoningEffort    string   `json:"default_reasoning_effort"`
	Capabilities              *struct {
		Limits *struct {
			MaxContextWindowTokens int `json:"max_context_window_tokens"`
			MaxPromptTokens        int `json:"max_prompt_tokens"`
			MaxOutputTokens        int `json:"max_output_tokens"`
		} `json:"limits"`
		Supports *struct {
			ReasoningEffort        json.RawMessage `json:"reasoning_effort"`
			DefaultReasoningEffort string          `json:"default_reasoning_effort"`
		} `json:"supports"`
	} `json:"capabilities"`
}

func (r *copilotRouteTable) recordModelsJSON(raw []byte) {
	var listing struct {
		Data []copilotModelListingItem `json:"data"`
	}
	if json.Unmarshal(raw, &listing) != nil || len(listing.Data) == 0 {
		return
	}
	next := make(map[string]copilotRoute, len(listing.Data))
	for _, item := range listing.Data {
		if item.ID == "" {
			continue
		}
		api, compat, hasProtocol := selectCopilotProtocol(item.SupportedEndpoints)
		supportsReasoning, reasoning := parseCopilotReasoning(item)
		var contextWindow, maxPromptTokens, maxOutput int
		if item.Capabilities != nil && item.Capabilities.Limits != nil {
			lim := item.Capabilities.Limits
			contextWindow = cmp.Or(lim.MaxContextWindowTokens, lim.MaxPromptTokens)
			maxPromptTokens = lim.MaxPromptTokens
			maxOutput = lim.MaxOutputTokens
		}
		name := strings.TrimSpace(item.Name)
		if !hasProtocol && !supportsReasoning && contextWindow == 0 && maxOutput == 0 && name == "" {
			continue
		}
		if api == ai.APIOpenAIChat && supportsReasoning {
			compat = ai.OpenAIChatCompat{Thinking: ai.ThinkingEffort, ReasoningOpaque: true}
		}
		next[strings.ToLower(item.ID)] = copilotRoute{
			api:               api,
			compat:            compat,
			name:              name,
			contextWindow:     contextWindow,
			maxPromptTokens:   maxPromptTokens,
			maxOutput:         maxOutput,
			supportsReasoning: supportsReasoning,
			reasoning:         reasoning,
		}
	}
	r.mu.Lock()
	r.routes = next
	r.mu.Unlock()
}

func parseCopilotReasoning(item copilotModelListingItem) (bool, []ai.ReasoningLevel) {
	var (
		supports    bool
		hasList     bool
		rawEfforts  []string
		defaultText = item.DefaultReasoningEffort
	)
	if item.Capabilities != nil && item.Capabilities.Supports != nil {
		sup := item.Capabilities.Supports
		defaultText = cmp.Or(defaultText, sup.DefaultReasoningEffort)
		if raw := bytes.TrimSpace(sup.ReasoningEffort); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
			var list []string
			if json.Unmarshal(raw, &list) == nil {
				rawEfforts = list
				hasList = true
			} else {
				var flag bool
				if json.Unmarshal(raw, &flag) == nil {
					supports = flag
				}
			}
		}
	}
	if !hasList && len(item.SupportedReasoningEfforts) > 0 {
		rawEfforts = item.SupportedReasoningEfforts
		hasList = true
	}
	if hasList {
		levels := buildCopilotReasoningLevels(rawEfforts, defaultText)
		if len(levels) == 0 {
			return false, nil
		}
		return true, levels
	}
	if !supports {
		return false, nil
	}
	return true, nil
}

func buildCopilotReasoningLevels(rawEfforts []string, defaultText string) []ai.ReasoningLevel {
	if len(rawEfforts) == 0 {
		return nil
	}
	levels := make([]ai.ReasoningLevel, 0, len(rawEfforts))
	seen := make(map[ai.Effort]struct{}, len(rawEfforts))
	for _, raw := range rawEfforts {
		effort, ok := normalizeCopilotEffort(raw)
		if !ok {
			continue
		}
		if _, dup := seen[effort]; dup {
			continue
		}
		seen[effort] = struct{}{}
		levels = append(levels, ai.ReasoningLevel{Effort: effort})
	}
	if len(levels) == 0 {
		return nil
	}
	slices.SortStableFunc(levels, func(a, b ai.ReasoningLevel) int {
		return cmp.Compare(copilotEffortRank(a.Effort), copilotEffortRank(b.Effort))
	})

	var wantDefault ai.Effort
	if def, ok := normalizeCopilotEffort(defaultText); ok {
		wantDefault = def
	} else if _, hasOff := seen[ai.EffortOff]; hasOff {
		wantDefault = ai.EffortOff
	} else {
		wantDefault = ai.EffortMedium
	}
	chosen, ok := ai.Model{Reasoning: levels}.ResolveLevel(wantDefault)
	if !ok {
		chosen = levels[0]
	}
	for i := range levels {
		levels[i].Default = levels[i].Effort == chosen.Effort
	}
	return levels
}

func copilotEffortRank(e ai.Effort) int {
	switch e {
	case ai.EffortOff:
		return 0
	case ai.EffortMinimal:
		return 1
	case ai.EffortLow:
		return 2
	case ai.EffortMedium:
		return 3
	case ai.EffortHigh:
		return 4
	case ai.EffortXHigh:
		return 5
	case ai.EffortMax:
		return 6
	default:
		return 7
	}
}

func normalizeCopilotEffort(raw string) (ai.Effort, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "":
		return "", false
	case "none", "off":
		return ai.EffortOff, true
	default:
		return ai.Effort(s), true
	}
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
