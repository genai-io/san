package llm

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/setting"
)

func TestClassifyTaskConservativeQualityFirst(t *testing.T) {
	cases := []struct {
		name      string
		prompt    string
		hasImages bool
		prefix    int
		want      TaskComplexity
	}{
		{"simple greeting", "hello", false, 0, ComplexitySimple},
		{"simple git check", "check git status", false, 0, ComplexitySimple},
		{"simple chinese lookup", "查一下这个函数在哪里", false, 0, ComplexitySimple},
		{"standard feature edit", "implement a retry helper in client.go", false, 0, ComplexityStandard},
		{"standard chinese fix", "修复一下 parser 的边界 bug", false, 0, ComplexityStandard},
		{"complex architecture", "Design the architecture for multi-tenant caching", false, 0, ComplexityComplex},
		{"complex chinese concurrency", "排查一下这里的并发竞态和死锁问题", false, 0, ComplexityComplex},
		{"complex stack trace", "panic: runtime error: invalid memory address", false, 0, ComplexityComplex},
		{"complex code review", "Review PR #961 for subtle bugs", false, 0, ComplexityComplex},
		{"complex multi-step", "1. read foo\n2. edit bar\n3. run baz", false, 0, ComplexityComplex},
		{"complex large context", "continue", false, 120_000, ComplexityComplex},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := ClassifyTask(tc.prompt, tc.hasImages, tc.prefix)
			if got != tc.want {
				t.Fatalf("ClassifyTask(%q) = %q, want %q", tc.prompt, got, tc.want)
			}
		})
	}
}

func TestAutoRouterQualityCostAndCacheStickiness(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const vendor ProviderID = "router-test-vendor"
	prov := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(vendor, AuthAPIKey)},
		efforts:           []string{"low", "medium", "high"},
		defaultEffort:     "medium",
	}
	RegisterProviderDisplay(vendor, ProviderDisplay{Name: "Router Test"})
	Register(Meta{Provider: vendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return prov, nil })
	t.Cleanup(func() { Unregister(vendor, AuthAPIKey) })

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(vendor, AuthAPIKey); err != nil {
		t.Fatal(err)
	}
	_ = store.CacheModels(vendor, AuthAPIKey, []ModelInfo{
		{ID: "flash", ContextWindow: 64_000, TextOnly: true},
		{ID: "sonnet", ContextWindow: 200_000},
		{ID: "opus", ContextWindow: 200_000},
	})

	cfg := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotMain: {Model: "auto"},
		},
		Routes: map[string]setting.RouteConfig{
			"auto": {
				Sticky:          setting.RouteStickyCache,
				CacheTTLSeconds: 270,
				CacheMinTokens:  4096,
				Rules: []setting.RouteRule{
					{
						Name:   "complex",
						When:   setting.RouteCondition{Complexity: []string{"complex"}},
						Target: setting.ModelConfig{Model: string(vendor) + ":api_key/opus", Effort: "high"},
						Tier:   3,
					},
					{
						Name:   "simple",
						When:   setting.RouteCondition{Complexity: []string{"simple"}},
						Target: setting.ModelConfig{Model: string(vendor) + ":api_key/flash", Effort: "low"},
						Tier:   1,
					},
				},
				Default:  setting.ModelConfig{Model: string(vendor) + ":api_key/sonnet", Effort: "medium"},
				Fallback: []setting.ModelConfig{{Model: string(vendor) + ":api_key/sonnet", Effort: "medium"}},
			},
		},
	}

	resolver := NewResolver(store, func() *setting.Data { return cfg })
	ctx := context.Background()
	t0 := time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)

	// 1. Cold start with complex prompt -> opus @ high effort.
	got, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "Design the architecture for distributed locks", Now: t0},
	})
	if err != nil {
		t.Fatalf("Resolve(complex) error = %v", err)
	}
	if got.ModelID != "opus" || got.ThinkingEffort != "high" || got.RouteName != "auto" || got.RouteTier != 3 {
		t.Fatalf("Resolve(complex) = %+v", got)
	}

	// 2. Warm cache (1 min later, 18k prefix tokens) + simple follow-up -> STAYS on opus @ high (no cache bust!).
	sessionState := &RouteSessionState{
		RouteName:       "auto",
		Active:          got,
		ActiveTier:      got.RouteTier,
		LastInferenceAt: t0,
		PrefixTokens:    18_000,
	}
	warm, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "check git status", Now: t0.Add(time.Minute), Session: sessionState},
	})
	if err != nil {
		t.Fatalf("Resolve(warm simple) error = %v", err)
	}
	if warm.ModelID != "opus" || warm.ThinkingEffort != "high" || !strings.HasPrefix(warm.RouteReason, "cache-sticky") {
		t.Fatalf("expected cache-sticky retention on opus, got %+v", warm)
	}

	// 3. Cache expired (6 min later) + simple prompt -> switches to flash @ low to save cost!
	cold, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "check git status", Now: t0.Add(6 * time.Minute), Session: sessionState},
	})
	if err != nil {
		t.Fatalf("Resolve(expired simple) error = %v", err)
	}
	if cold.ModelID != "flash" || cold.ThinkingEffort != "low" || cold.RouteTier != 1 {
		t.Fatalf("expected cold downgrade to flash@low, got %+v", cold)
	}

	// 4. Warm cache on flash (tier 1) + genuinely complex task -> ESCALATES UPWARD to opus @ high immediately!
	flashState := &RouteSessionState{
		RouteName:       "auto",
		Active:          cold,
		ActiveTier:      cold.RouteTier,
		LastInferenceAt: t0.Add(6 * time.Minute),
		PrefixTokens:    12_000,
	}
	escalated, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "排查并发死锁根因并重构", Now: t0.Add(7 * time.Minute), Session: flashState},
	})
	if err != nil {
		t.Fatalf("Resolve(escalate) error = %v", err)
	}
	if escalated.ModelID != "opus" || escalated.ThinkingEffort != "high" || !strings.HasPrefix(escalated.RouteReason, "escalate:") {
		t.Fatalf("expected upward escalation to opus@high, got %+v", escalated)
	}

	// 5. Post-compaction resets stickiness -> simple prompt switches cleanly to flash @ low.
	compactedState := *sessionState
	compactedState.Compacted = true
	postCompact, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "check git status", Now: t0.Add(30 * time.Second), Session: &compactedState},
	})
	if err != nil {
		t.Fatalf("Resolve(post-compact) error = %v", err)
	}
	if postCompact.ModelID != "flash" || postCompact.ThinkingEffort != "low" {
		t.Fatalf("expected post-compact re-evaluation to flash@low, got %+v", postCompact)
	}

	// 6. Capability fallback: image turn on flash (TextOnly) falls back to multimodal sonnet!
	imgRes, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "hi", HasImages: true, Now: t0},
	})
	if err != nil {
		t.Fatalf("Resolve(image) error = %v", err)
	}
	if imgRes.ModelID != "sonnet" {
		t.Fatalf("expected multimodal fallback to sonnet, got %+v", imgRes)
	}
}

func TestRouteLocalOnlyStrictGuardAndCycleDetection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const remote ProviderID = "remote-test-vendor"
	remoteProv := selectionProvider{name: providerKey(remote, AuthAPIKey)}
	RegisterProviderDisplay(remote, ProviderDisplay{Name: "Remote"})
	Register(Meta{Provider: remote, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return remoteProv, nil })
	t.Cleanup(func() { Unregister(remote, AuthAPIKey) })

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Connect(remote, AuthAPIKey)

	cfg := &setting.Data{
		Routes: map[string]setting.RouteConfig{
			"local-only": {
				LocalOnly: true,
				Default:   setting.ModelConfig{Model: "ollama/qwen3:32b"},
				Fallback:  []setting.ModelConfig{{Model: string(remote) + ":api_key/big-model"}},
			},
			"loop-a": {Default: setting.ModelConfig{Model: "loop-b"}},
			"loop-b": {Default: setting.ModelConfig{Model: "loop-a"}},
		},
	}
	resolver := NewResolver(store, func() *setting.Data { return cfg })
	remoteFallback := ResolvedModel{Provider: remoteProv, ProviderID: remote, AuthMethod: AuthAPIKey, ModelID: "big-model"}

	// localOnly MUST fail closed when Ollama is offline, never falling back to remote!
	if _, err := resolver.Resolve(context.Background(), ResolveRequest{
		Override: setting.ModelConfig{Model: "local-only"},
		Fallback: remoteFallback,
	}); err == nil {
		t.Fatal("localOnly route unexpectedly succeeded or fell back to remote provider")
	}

	// Route cycles fail cleanly with an error.
	if _, err := resolver.Resolve(context.Background(), ResolveRequest{
		Override: setting.ModelConfig{Model: "loop-a"},
		Fallback: remoteFallback,
	}); err == nil || !strings.Contains(err.Error(), "alias depth") {
		t.Fatalf("expected alias depth error for cycle, got %v", err)
	}
}
