package llm

import (
	"context"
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

func TestCopilotRouteTableParsesReasoningShapes(t *testing.T) {
	table := newCopilotRouteTable()
	table.recordModelsJSON([]byte(`{"data":[
		{"id":"gemini-4-neon","name":"Gemini 4 Neon","supported_endpoints":["/chat/completions"],"capabilities":{"limits":{"max_context_window_tokens":265536,"max_prompt_tokens":200000,"max_output_tokens":65536},"supports":{"reasoning_effort":["low","medium","high","xhigh"]}}},
		{"id":"gemini-4-argon","supported_endpoints":["/chat/completions"],"supported_reasoning_efforts":["low","high"],"default_reasoning_effort":"high"},
		{"id":"gemini-3.7-flash","supported_endpoints":["/chat/completions"],"capabilities":{"limits":{"max_prompt_tokens":200000,"max_output_tokens":32768},"supports":{"reasoning_effort":true}}},
		{"id":"gpt-4.1","name":"GPT-4.1","supported_endpoints":["/chat/completions"],"capabilities":{"limits":{"max_context_window_tokens":128000,"max_output_tokens":16384},"supports":{"reasoning_effort":false}}},
		{"id":"no-endpoints-reasoning","capabilities":{"supports":{"reasoning_effort":["none","low","high"]}}},
		{"id":"unsorted-reasoning","supported_endpoints":["/chat/completions"],"capabilities":{"supports":{"reasoning_effort":["xhigh","low","high","medium"]}}},
		{"id":"blank-reasoning","supported_endpoints":["/chat/completions"],"capabilities":{"supports":{"reasoning_effort":["","  "]}}}
	]}`))

	vendor, ok := catalog.Find(copilotVendor)
	if !ok {
		t.Fatal("the catalog has no copilot vendor")
	}
	models := newVendorModels(vendor)

	// 1. capabilities.supports.reasoning_effort array + capabilities.limits override bundled limits.
	neon := models.resolve(table.apply(ai.Model{ID: "gemini-4-neon", API: ai.APIOpenAIChat}))
	if neon.Name != "Gemini 4 Neon" || neon.ContextWindow != 265536 || neon.MaxOutput != 65536 {
		t.Fatalf("gemini-4-neon metadata = name=%q ctx=%d out=%d, want Gemini 4 Neon / 265536 / 65536", neon.Name, neon.ContextWindow, neon.MaxOutput)
	}
	if compat := ai.CompatOf[ai.OpenAIChatCompat](neon); compat.Thinking != ai.ThinkingEffort || !compat.ReasoningOpaque {
		t.Fatalf("gemini-4-neon compat = %+v, want ThinkingEffort + ReasoningOpaque", compat)
	}
	if want := []ai.Effort{ai.EffortLow, ai.EffortMedium, ai.EffortHigh, ai.EffortXHigh}; !slices.Equal(neon.Efforts(), want) {
		t.Fatalf("gemini-4-neon efforts = %v, want %v", neon.Efforts(), want)
	}
	if def, ok := defaultLevel(neon); !ok || def.Effort != ai.EffortMedium {
		t.Fatalf("gemini-4-neon default = (%+v, %v), want medium", def, ok)
	}
	if level, ok := neon.ResolveLevel(ai.EffortHigh); !ok || level.Value != "high" {
		t.Fatalf("gemini-4-neon ResolveLevel(high) = (%+v, %v), want value high", level, ok)
	}

	// 2. Top-level supported_reasoning_efforts + explicit default_reasoning_effort.
	argon := models.resolve(table.apply(ai.Model{ID: "gemini-4-argon", API: ai.APIOpenAIChat}))
	if want := []ai.Effort{ai.EffortLow, ai.EffortHigh}; !slices.Equal(argon.Efforts(), want) {
		t.Fatalf("gemini-4-argon efforts = %v, want %v", argon.Efforts(), want)
	}
	if def, ok := defaultLevel(argon); !ok || def.Effort != ai.EffortHigh {
		t.Fatalf("gemini-4-argon default = (%+v, %v), want high", def, ok)
	}

	// 3. Boolean capabilities.supports.reasoning_effort=true unlocks lineup ladder from models.dev,
	//    and max_prompt_tokens serves as fallback when max_context_window_tokens is absent.
	flash := models.resolve(table.apply(ai.Model{ID: "gemini-3.7-flash", API: ai.APIOpenAIChat}))
	if flash.ContextWindow != 200000 || flash.MaxOutput != 32768 {
		t.Fatalf("gemini-3.7-flash limits = %d/%d, want 200000/32768", flash.ContextWindow, flash.MaxOutput)
	}
	if compat := ai.CompatOf[ai.OpenAIChatCompat](flash); compat.Thinking != ai.ThinkingEffort {
		t.Fatalf("gemini-3.7-flash compat = %+v, want ThinkingEffort", compat)
	}
	if want := []ai.Effort{ai.EffortOff, ai.EffortLow, ai.EffortMedium, ai.EffortHigh}; !slices.Equal(flash.Efforts(), want) {
		t.Fatalf("gemini-3.7-flash efforts = %v, want %v", flash.Efforts(), want)
	}

	// 4. reasoning_effort=false leaves ThinkingNone and no efforts, while keeping name and limits.
	gpt41 := models.resolve(table.apply(ai.Model{ID: "gpt-4.1", API: ai.APIOpenAIChat}))
	if gpt41.Name != "GPT-4.1" || gpt41.ContextWindow != 128000 || gpt41.MaxOutput != 16384 {
		t.Fatalf("gpt-4.1 metadata = name=%q ctx=%d out=%d, want GPT-4.1 / 128000 / 16384", gpt41.Name, gpt41.ContextWindow, gpt41.MaxOutput)
	}
	if compat := ai.CompatOf[ai.OpenAIChatCompat](gpt41); compat.Thinking != ai.ThinkingNone || compat.ReasoningOpaque {
		t.Fatalf("gpt-4.1 compat = %+v, want ThinkingNone and ReasoningOpaque=false", compat)
	}
	if len(gpt41.Efforts()) != 0 {
		t.Fatalf("gpt-4.1 efforts = %v, want empty", gpt41.Efforts())
	}

	// 5. Missing supported_endpoints with reasoning_effort still applies, defaulting to off when none is offered.
	noEp := models.resolve(table.apply(ai.Model{ID: "no-endpoints-reasoning", API: ai.APIOpenAIChat}))
	if want := []ai.Effort{ai.EffortOff, ai.EffortLow, ai.EffortHigh}; !slices.Equal(noEp.Efforts(), want) {
		t.Fatalf("no-endpoints-reasoning efforts = %v, want %v", noEp.Efforts(), want)
	}
	if def, ok := defaultLevel(noEp); !ok || def.Effort != ai.EffortOff {
		t.Fatalf("no-endpoints-reasoning default = (%+v, %v), want off", def, ok)
	}

	// 6. Unsorted effort arrays are canonicalized least-to-most so ResolveLevel snaps upward/downward accurately.
	unsorted := models.resolve(table.apply(ai.Model{ID: "unsorted-reasoning", API: ai.APIOpenAIChat}))
	if want := []ai.Effort{ai.EffortLow, ai.EffortMedium, ai.EffortHigh, ai.EffortXHigh}; !slices.Equal(unsorted.Efforts(), want) {
		t.Fatalf("unsorted-reasoning efforts = %v, want %v", unsorted.Efforts(), want)
	}
	if level, ok := unsorted.ResolveLevel(ai.EffortMax); !ok || level.Effort != ai.EffortXHigh {
		t.Fatalf("unsorted-reasoning ResolveLevel(max) = (%+v, %v), want xhigh", level, ok)
	}

	// 7. Blank-only effort array does not enable ThinkingEffort.
	blank := models.resolve(table.apply(ai.Model{ID: "blank-reasoning", API: ai.APIOpenAIChat}))
	if compat := ai.CompatOf[ai.OpenAIChatCompat](blank); compat.Thinking != ai.ThinkingNone {
		t.Fatalf("blank-reasoning compat = %+v, want ThinkingNone", compat)
	}
	if len(blank.Efforts()) != 0 {
		t.Fatalf("blank-reasoning efforts = %v, want empty", blank.Efforts())
	}
}

func TestCopilotChatReasoningWireEndToEnd(t *testing.T) {
	var (
		mu       sync.Mutex
		lastBody string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[
				{"id":"gemini-4-neon","name":"Gemini 4 Neon","object":"model","supported_endpoints":["/chat/completions"],"capabilities":{"limits":{"max_context_window_tokens":265536,"max_prompt_tokens":200000,"max_output_tokens":65536},"supports":{"reasoning_effort":["low","medium","high","xhigh"]}}},
				{"id":"gpt-4.1","name":"GPT-4.1","object":"model","supported_endpoints":["/chat/completions"],"capabilities":{"limits":{"max_context_window_tokens":128000,"max_output_tokens":16384}}}
			]}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastBody = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"gemini-4-neon\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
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

	listed, err := p.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	var foundNeon *ModelInfo
	for i := range listed {
		if listed[i].ID == "gemini-4-neon" {
			foundNeon = &listed[i]
		}
	}
	if foundNeon == nil || foundNeon.Reasoning == nil {
		t.Fatalf("gemini-4-neon missing Reasoning from ListModels: %+v", foundNeon)
	}
	if foundNeon.ContextWindow != 265536 || foundNeon.MaxOutput != 65536 || foundNeon.DisplayName != "Gemini 4 Neon" {
		t.Fatalf("gemini-4-neon limits/name = %+v, want 265536/65536/Gemini 4 Neon", foundNeon)
	}
	if want := []string{"low", "medium", "high", "xhigh"}; !slices.Equal(foundNeon.Reasoning.SupportedEfforts, want) || foundNeon.Reasoning.DefaultEffort != "medium" {
		t.Fatalf("gemini-4-neon Reasoning = %+v, want efforts=%v default=medium", foundNeon.Reasoning, want)
	}

	if _, _, _, err := collect(t, p, CompletionOptions{
		Model:          "gemini-4-neon",
		MaxTokens:      32,
		ThinkingEffort: "high",
		Messages:       []core.Message{core.UserMessage("hi", nil)},
	}); err != nil {
		t.Fatalf("collect(gemini-4-neon): %v", err)
	}
	mu.Lock()
	gotBody := lastBody
	mu.Unlock()
	if !strings.Contains(gotBody, `"reasoning_effort":"high"`) {
		t.Fatalf("gemini-4-neon wire body missing reasoning_effort=high: %s", gotBody)
	}

	if _, _, _, err := collect(t, p, CompletionOptions{
		Model:          "gpt-4.1",
		MaxTokens:      32,
		ThinkingEffort: "high",
		Messages:       []core.Message{core.UserMessage("hi", nil)},
	}); err != nil {
		t.Fatalf("collect(gpt-4.1): %v", err)
	}
	mu.Lock()
	gotGPT41 := lastBody
	mu.Unlock()
	if strings.Contains(gotGPT41, `"reasoning_effort"`) {
		t.Fatalf("gpt-4.1 must not send reasoning_effort: %s", gotGPT41)
	}

	if foundNeon.MaxPromptTokens != 200000 {
		t.Fatalf("gemini-4-neon ModelInfo.MaxPromptTokens = %d, want 200000", foundNeon.MaxPromptTokens)
	}
	neonClient := NewClient(p, "gemini-4-neon", 0)
	if got := neonClient.ContextBudget(); got != 200000 {
		t.Fatalf("gemini-4-neon ContextBudget() = %d, want 200000 (max_prompt_tokens)", got)
	}
	if got := CompactionThreshold(core.CompactionPolicy{Percent: 90}, 265536, 65536, 200000); got != 180000 {
		t.Fatalf("CompactionThreshold(90%%, 265536, 65536, 200000) = %d, want 180000", got)
	}
	if got := MaxPromptTokens(p, "gpt-4.1"); got != 0 {
		t.Fatalf("gpt-4.1 MaxPromptTokens() = %d, want 0", got)
	}

	t.Setenv("HOME", t.TempDir())
	store, err := NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.CacheModels(Copilot, AuthSubscription, listed); err != nil {
		t.Fatalf("CacheModels: %v", err)
	}
	if got := store.EffectiveMaxPromptTokens(Copilot, AuthSubscription, "gemini-4-neon"); got != 200000 {
		t.Fatalf("store.EffectiveMaxPromptTokens = %d, want 200000", got)
	}
	if err := store.SetContextLimitFor(Copilot, AuthSubscription, "gemini-4-neon", 300000, 32000); err != nil {
		t.Fatalf("SetContextLimitFor: %v", err)
	}
	if got := store.EffectiveMaxPromptTokens(Copilot, AuthSubscription, "gemini-4-neon"); got != 0 {
		t.Fatalf("manual override must clear EffectiveMaxPromptTokens, got %d", got)
	}
}

func TestCopilotGeminiNeonReplaysReasoningOpaqueAcrossToolTurn(t *testing.T) {
	var (
		mu     sync.Mutex
		bodies []string
		calls  int
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[
				{"id":"gemini-4-neon","name":"Gemini 4 Neon","object":"model","supported_endpoints":["/chat/completions"],"capabilities":{"limits":{"max_context_window_tokens":265536,"max_prompt_tokens":200000,"max_output_tokens":65536},"supports":{"reasoning_effort":["low","medium","high","xhigh"]}}},
				{"id":"claude-sonnet-4.5","name":"Claude Sonnet 4.5","object":"model","supported_endpoints":["/chat/completions"],"capabilities":{"limits":{"max_context_window_tokens":200000,"max_output_tokens":16384},"supports":{"reasoning_effort":true}}},
				{"id":"gpt-4.1","name":"GPT-4.1","object":"model","supported_endpoints":["/chat/completions"],"capabilities":{"limits":{"max_context_window_tokens":128000,"max_output_tokens":16384},"supports":{"reasoning_effort":false}}}
			]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		step := calls
		calls++
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if step == 0 {
			_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"model\":\"gemini-4-neon\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_text\":\"inspect PR\"}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"model\":\"gemini-4-neon\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_gh\",\"function\":{\"name\":\"Bash\",\"arguments\":\"{\\\"command\\\":\\\"gh api ...\\\"}\"},\"extra_content\":{\"google\":{\"thought_signature\":\"c2lnLTE=\"}}}]}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"model\":\"gemini-4-neon\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_opaque\":\"opaque-sig-42\"},\"finish_reason\":\"tool_calls\"}]}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"id\":\"c2\",\"model\":\"gemini-4-neon\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"PR looks good.\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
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

	resp1, err := Complete(context.Background(), p, CompletionOptions{
		Model:          "gemini-4-neon",
		MaxTokens:      256,
		ThinkingEffort: "high",
		Messages:       []core.Message{core.UserMessage("check PR", nil)},
	})
	if err != nil {
		t.Fatalf("first call: %v", err)
	}
	if resp1.Thinking() != "inspect PR" {
		t.Fatalf("first thinking = %q, want inspect PR", resp1.Thinking())
	}

	history := []core.Message{
		core.UserMessage("check PR", nil),
		resp1.Message(),
		ai.ToolResultsMessage(ai.ToolResult{ToolCallID: "call_gh", ToolName: "Bash", Content: ai.TextContent("diff ok")}),
	}
	resp2, err := Complete(context.Background(), p, CompletionOptions{
		Model:          "gemini-4-neon",
		MaxTokens:      256,
		ThinkingEffort: "high",
		Messages:       history,
	})
	if err != nil || resp2.Text() != "PR looks good." {
		t.Fatalf("second call: resp=%+v err=%v", resp2, err)
	}

	mu.Lock()
	secondBody := bodies[1]
	mu.Unlock()
	for _, want := range []string{`"reasoning_opaque":"opaque-sig-42"`, `"reasoning_text":"inspect PR"`, `"thought_signature":"c2lnLTE="`} {
		if !strings.Contains(secondBody, want) {
			t.Fatalf("second Copilot request missing %s:\n%s", want, secondBody)
		}
	}

	for idx, target := range []string{"gpt-4.1", "claude-sonnet-4.5"} {
		if _, err := Complete(context.Background(), p, CompletionOptions{
			Model:     target,
			MaxTokens: 256,
			Messages:  history,
		}); err != nil {
			t.Fatalf("switch to %s failed: %v", target, err)
		}
		mu.Lock()
		body := bodies[2+idx]
		mu.Unlock()
		for _, forbidden := range []string{"reasoning_opaque", "reasoning_text", "thought_signature"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("switch to %s leaked %s:\n%s", target, forbidden, body)
			}
		}
	}
}
