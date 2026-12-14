package llm

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/catalog"
	"github.com/genai-io/sdk-go/pkg/ai/endpoint"

	"github.com/genai-io/san/internal/core"
)

func TestSelectCopilotProtocol(t *testing.T) {
	for _, tc := range []struct {
		name      string
		endpoints []string
		wantAPI   ai.API
		wantOK    bool
	}{
		{"anthropic only", []string{"/v1/messages"}, ai.APIAnthropicMessages, true},
		{"anthropic preferred over chat", []string{"/chat/completions", "/v1/messages"}, ai.APIAnthropicMessages, true},
		{"anthropic short path", []string{" /Messages "}, ai.APIAnthropicMessages, true},
		{"responses only", []string{"/responses"}, ai.APIOpenAIResponses, true},
		{"responses preferred over chat", []string{"/chat/completions", "/responses"}, ai.APIOpenAIResponses, true},
		{"responses v1 path", []string{"/v1/responses"}, ai.APIOpenAIResponses, true},
		{"chat only", []string{"/chat/completions"}, ai.APIOpenAIChat, true},
		{"chat v1 path", []string{"/v1/chat/completions"}, ai.APIOpenAIChat, true},
		{"empty", nil, "", false},
		{"unknown", []string{"/embeddings"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, _, ok := selectCopilotProtocol(tc.endpoints)
			if ok != tc.wantOK || api != tc.wantAPI {
				t.Fatalf("selectCopilotProtocol(%v) = (%q, %v), want (%q, %v)", tc.endpoints, api, ok, tc.wantAPI, tc.wantOK)
			}
		})
	}
}

func TestCopilotSupportedEndpointsRoutingEndToEnd(t *testing.T) {
	const modelsListing = `{"object":"list","data":[
		{"id":"claude-fable-5","object":"model","supported_endpoints":["/chat/completions","/v1/messages"]},
		{"id":"claude-opus-4.7","object":"model","supported_endpoints":["/chat/completions","/v1/messages"]},
		{"id":"claude-haiku-4.5","object":"model","supported_endpoints":["/v1/messages"]},
		{"id":"claude-sonnet-4.5","object":"model","supported_endpoints":["/chat/completions"]},
		{"id":"gpt-5.4","object":"model","supported_endpoints":["/chat/completions","/responses"]},
		{"id":"gpt-6-luna","object":"model","supported_endpoints":["/responses"]},
		{"id":"gpt-4.1","object":"model","supported_endpoints":["/chat/completions"]}
	]}`

	var (
		mu         sync.Mutex
		lastPath   string
		lastHeader http.Header
		lastBody   string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, modelsListing)
			return
		}
		rawBody, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastPath = r.URL.Path
		lastHeader = r.Header.Clone()
		lastBody = string(rawBody)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude\",\"usage\":{\"input_tokens\":4}}}\n\n")
			_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n")
		case "/responses":
			_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"model\":\"gpt\",\"status\":\"completed\",\"output\":[]}}\n\n")
		case "/chat/completions":
			_, _ = fmt.Fprint(w, "data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	vendor, ok := catalog.Find(copilotVendor)
	if !ok {
		t.Fatal("the catalog has no copilot vendor")
	}
	p := newVendorProvider("copilot:subscription", vendor, endpoint.Config{
		APIKey:     "test-copilot-token",
		BaseURL:    server.URL,
		HTTPClient: server.Client(),
	})

	cases := []struct {
		model       string
		wantAPI     ai.API
		wantPath    string
		wantEfforts bool
	}{
		{"claude-fable-5", ai.APIAnthropicMessages, "/v1/messages", true},
		{"claude-opus-4.7", ai.APIAnthropicMessages, "/v1/messages", true},
		{"claude-haiku-4.5", ai.APIAnthropicMessages, "/v1/messages", true},
		{"claude-sonnet-4.5", ai.APIOpenAIChat, "/chat/completions", false},
		{"gpt-5.4", ai.APIOpenAIResponses, "/responses", true},
		{"gpt-6-luna", ai.APIOpenAIResponses, "/responses", true},
		{"gpt-4.1", ai.APIOpenAIChat, "/chat/completions", false},
	}

	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			client, err := p.Client(tc.model, nil)
			if err != nil {
				t.Fatalf("Client(%s): %v", tc.model, err)
			}
			if got := client.Model().API; got != tc.wantAPI {
				t.Fatalf("Model().API = %s, want %s", got, tc.wantAPI)
			}
			efforts := p.ThinkingEfforts(tc.model)
			if (len(efforts) > 0) != tc.wantEfforts {
				t.Fatalf("ThinkingEfforts(%s) = %v, want non-empty=%v", tc.model, efforts, tc.wantEfforts)
			}
			if tc.model == "claude-fable-5" {
				if slices.Contains(efforts, string(ai.EffortOff)) {
					t.Fatalf("claude-fable-5 efforts = %v, must not offer off", efforts)
				}
				if def := p.DefaultThinkingEffort(tc.model); def == "" || def == string(ai.EffortOff) {
					t.Fatalf("claude-fable-5 default effort = %q, want non-off", def)
				}
			}
			if tc.model == "claude-opus-4.7" {
				compat := ai.CompatOf[ai.AnthropicCompat](client.Model())
				if !compat.BearerAuth || !compat.ForceAdaptiveThinking || !compat.NoTemperature {
					t.Fatalf("claude-opus-4.7 compat = %+v", compat)
				}
			}
			if tc.model == "claude-haiku-4.5" {
				compat := ai.CompatOf[ai.AnthropicCompat](client.Model())
				if !compat.BearerAuth || compat.ForceAdaptiveThinking || compat.NoTemperature {
					t.Fatalf("claude-haiku-4.5 compat = %+v, want budget_tokens + temperature allowed", compat)
				}
			}

			if _, _, _, err := collect(t, p, CompletionOptions{
				Model:     tc.model,
				MaxTokens: 32,
				Messages:  []core.Message{core.UserMessage("hi", nil)},
			}); err != nil {
				t.Fatalf("collect(%s): %v", tc.model, err)
			}

			mu.Lock()
			gotPath := lastPath
			gotHeader := lastHeader
			gotBody := lastBody
			mu.Unlock()
			if gotPath != tc.wantPath {
				t.Fatalf("wire path = %q, want %q", gotPath, tc.wantPath)
			}
			if tc.model == "claude-fable-5" && strings.Contains(gotBody, `"disabled"`) {
				t.Fatalf("claude-fable-5 default request disabled thinking: %s", gotBody)
			}
			if tc.wantAPI == ai.APIAnthropicMessages {
				if gotHeader.Get("Authorization") != "Bearer test-copilot-token" {
					t.Fatalf("anthropic Copilot request Authorization = %q", gotHeader.Get("Authorization"))
				}
				if gotHeader.Get("X-Api-Key") != "" {
					t.Fatalf("anthropic Copilot request should not send x-api-key, got %q", gotHeader.Get("X-Api-Key"))
				}
				if gotHeader.Get("Anthropic-Version") == "" {
					t.Fatal("anthropic Copilot request missing anthropic-version header")
				}
			}
		})
	}
}

func TestCopilotRouteTableReplacesStaleRoutesOnRefresh(t *testing.T) {
	table := newCopilotRouteTable()
	table.recordModelsJSON([]byte(`{"data":[{"id":"claude-opus-4.7","supported_endpoints":["/v1/messages"]},{"id":"old-model","supported_endpoints":["/responses"]}]}`))
	table.recordModelsJSON([]byte(`{"data":[{"id":"claude-opus-4.7","supported_endpoints":["/chat/completions"]}]}`))

	if got := table.apply(ai.Model{ID: "claude-opus-4.7", API: ai.APIAnthropicMessages}); got.API != ai.APIOpenAIChat {
		t.Fatalf("claude-opus-4.7 API = %s, want openai-chat-completions", got.API)
	}
	if got := table.apply(ai.Model{ID: "old-model", API: ai.APIOpenAIChat}); got.API != ai.APIOpenAIChat {
		t.Fatalf("removed model retained stale route: %s", got.API)
	}
}
