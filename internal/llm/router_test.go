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
		{"simple greeting", "hello!", false, 0, ComplexitySimple},
		{"simple chinese ack", "好的。", false, 0, ComplexitySimple},
		{"simple git check", "check git status", false, 0, ComplexitySimple},
		{"simple chinese lookup", "查一下这个函数在哪里", false, 0, ComplexitySimple},
		{"simple continue even at 120k prefix", "continue", false, 120_000, ComplexitySimple},
		{"no false downgrade on hi/ok substrings", "This webhook drops retries and returns 500 instead of 429 — why?", false, 0, ComplexityStandard},
		{"no false downgrade on no substring", "The cache layer returns stale entries when another worker writes to the same key — why is invalidation not firing?", false, 0, ComplexityStandard},
		{"no false downgrade on hey substring", "Why are tests flaking in internal/runtime/session.go? They pass locally but fail on CI.", false, 0, ComplexityStandard},
		{"no false downgrade on short bug fix", "Fix nil deref in internal/llm/router.go:90", false, 0, ComplexityStandard},
		{"no false downgrade on short write task", "Write a lock-free ring buffer in Go", false, 0, ComplexityStandard},
		{"no false downgrade on short chinese engineering prompt", "请分析一下为什么数据库连接池在高负载下出现连接耗尽，并给出连接数配置建议", false, 0, ComplexityStandard},
		{"no false downgrade on chinese xing substring", "执行命令行脚本失败了", false, 0, ComplexityStandard},
		{"standard feature edit", "implement a retry helper in client.go", false, 0, ComplexityStandard},
		{"standard chinese fix", "修复一下 parser 的边界 bug", false, 0, ComplexityStandard},
		{"complex thinking keyword", "think carefully about this bug", false, 0, ComplexityComplex},
		{"complex architecture", "Design the architecture for multi-tenant caching", false, 0, ComplexityComplex},
		{"complex chinese concurrency", "排查一下这里的并发竞态和死锁问题", false, 0, ComplexityComplex},
		{"complex stack trace", "panic: runtime error: invalid memory address", false, 0, ComplexityComplex},
		{"complex code review", "Review PR #961 for subtle bugs", false, 0, ComplexityComplex},
		{"complex multi-step", "1. read foo\n2. edit bar\n3. run baz", false, 0, ComplexityComplex},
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
			"session-pinned": {
				Sticky: setting.RouteStickySession,
				Rules: []setting.RouteRule{
					{
						Name:   "complex",
						When:   setting.RouteCondition{Complexity: []string{"complex"}},
						Target: setting.ModelConfig{Model: string(vendor) + ":api_key/opus", Effort: "high"},
						Tier:   3,
					},
				},
				Default: setting.ModelConfig{Model: string(vendor) + ":api_key/sonnet", Effort: "medium"},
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
	if warm.ModelID != "opus" || warm.ThinkingEffort != "high" || !strings.HasPrefix(warm.RouteReason, "sticky ") {
		t.Fatalf("expected cache-sticky retention on opus, got %+v", warm)
	}

	// 2b. Warm 120k-token tier-2 session + "continue" must NOT bust its warm KV cache!
	sonnetTarget, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "implement helper", Now: t0},
	})
	if err != nil || sonnetTarget.ModelID != "sonnet" {
		t.Fatalf("Resolve(standard) = %+v, %v", sonnetTarget, err)
	}
	bigWarmState := &RouteSessionState{
		RouteName:       "auto",
		Active:          sonnetTarget,
		ActiveTier:      sonnetTarget.RouteTier,
		LastInferenceAt: t0,
		PrefixTokens:    120_000,
	}
	stayWarm, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "continue", Now: t0.Add(time.Minute), Session: bigWarmState},
	})
	if err != nil {
		t.Fatalf("Resolve(warm 120k continue) error = %v", err)
	}
	if stayWarm.ModelID != "sonnet" || !strings.HasPrefix(stayWarm.RouteReason, "sticky ") {
		t.Fatalf("expected 120k warm sonnet cache to stay hot on continue, got %+v", stayWarm)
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

	// 6. Capability fallback: image turn on flash (TextOnly) falls back to multimodal sonnet with tier 2!
	imgRes, err := resolver.Resolve(ctx, ResolveRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "hi", HasImages: true, Now: t0},
	})
	if err != nil {
		t.Fatalf("Resolve(image) error = %v", err)
	}
	if imgRes.ModelID != "sonnet" || imgRes.RouteTier != 2 {
		t.Fatalf("expected multimodal fallback to sonnet (tier 2), got %+v", imgRes)
	}

	// 7. sticky: "session" must still evaluate Turn 1 when LastInferenceAt is zero, then pin on Turn 2.
	startupState := &RouteSessionState{
		RouteName:  "session-pinned",
		Active:     sonnetTarget,
		ActiveTier: 2,
	}
	turn1, err := resolver.Resolve(ctx, ResolveRequest{
		Override: setting.ModelConfig{Model: "session-pinned"},
		Hints:    RouteHints{Prompt: "Design the architecture for billing", Now: t0, Session: startupState},
	})
	if err != nil {
		t.Fatalf("Resolve(session turn 1) error = %v", err)
	}
	if turn1.ModelID != "opus" || turn1.RouteTier != 3 {
		t.Fatalf("sticky=session turn 1 should evaluate prompt to opus, got %+v", turn1)
	}
	turn1State := &RouteSessionState{
		RouteName:       "session-pinned",
		Active:          turn1,
		ActiveTier:      turn1.RouteTier,
		LastInferenceAt: t0,
		PrefixTokens:    200,
	}
	turn2, err := resolver.Resolve(ctx, ResolveRequest{
		Override: setting.ModelConfig{Model: "session-pinned"},
		Hints:    RouteHints{Prompt: "hello", Now: t0.Add(10 * time.Minute), Session: turn1State},
	})
	if err != nil {
		t.Fatalf("Resolve(session turn 2) error = %v", err)
	}
	if turn2.ModelID != "opus" || turn2.RouteReason != "session" {
		t.Fatalf("sticky=session turn 2 should stay pinned on opus, got %+v", turn2)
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

	// Remote OLLAMA_BASE_URL MUST be rejected by localOnly even if Ollama is connected!
	t.Setenv("OLLAMA_BASE_URL", "https://remote-ollama.example.com/v1")
	if isLocalProviderID(Ollama, store) {
		t.Fatal("isLocalProviderID returned true for remote OLLAMA_BASE_URL")
	}
	t.Setenv("OLLAMA_BASE_URL", "http://127.0.0.1:11434/v1")
	if !isLocalProviderID(Ollama, store) {
		t.Fatal("isLocalProviderID returned false for localhost OLLAMA_BASE_URL")
	}

	// Route cycles fail cleanly with an error.
	if _, err := resolver.Resolve(context.Background(), ResolveRequest{
		Override: setting.ModelConfig{Model: "loop-a"},
		Fallback: remoteFallback,
	}); err == nil || !strings.Contains(err.Error(), "alias depth") {
		t.Fatalf("expected alias depth error for cycle, got %v", err)
	}
}

func TestRouteFallbackTierAndDisconnectFailover(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const primaryVendor ProviderID = "router-primary-vendor"
	const backupVendor ProviderID = "router-backup-vendor"
	primaryProv := selectionProvider{name: providerKey(primaryVendor, AuthAPIKey)}
	backupProv := selectionProvider{name: providerKey(backupVendor, AuthAPIKey)}
	RegisterProviderDisplay(primaryVendor, ProviderDisplay{Name: "Primary"})
	RegisterProviderDisplay(backupVendor, ProviderDisplay{Name: "Backup"})
	Register(Meta{Provider: primaryVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return primaryProv, nil })
	Register(Meta{Provider: backupVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return backupProv, nil })
	t.Cleanup(func() {
		Unregister(primaryVendor, AuthAPIKey)
		Unregister(backupVendor, AuthAPIKey)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Connect(backupVendor, AuthAPIKey)

	cfg := &setting.Data{
		Routes: map[string]setting.RouteConfig{
			"auto": {
				Sticky: setting.RouteStickyCache,
				Rules: []setting.RouteRule{
					{
						Name:   "complex",
						When:   setting.RouteCondition{Complexity: []string{"complex"}},
						Target: setting.ModelConfig{Model: string(primaryVendor) + ":api_key/opus"},
						Tier:   3,
					},
				},
				Default: setting.ModelConfig{Model: string(backupVendor) + ":api_key/sonnet"},
			},
		},
	}
	resolver := NewResolver(store, func() *setting.Data { return cfg })
	ctx := context.Background()
	t0 := time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)

	// Complex primary is disconnected -> falls back to default (sonnet) with tier 2 (NOT 3).
	fb, err := resolver.Resolve(ctx, ResolveRequest{
		Override: setting.ModelConfig{Model: "auto"},
		Hints:    RouteHints{Prompt: "Design the architecture", Now: t0},
	})
	if err != nil {
		t.Fatalf("Resolve(fallback) error = %v", err)
	}
	if fb.ModelID != "sonnet" || fb.RouteTier != 2 || fb.RouteReason != "fallback" {
		t.Fatalf("expected tier-2 fallback to sonnet, got %+v", fb)
	}

	// Once primary reconnects, next warm complex turn sees desiredTier(3) > ActiveTier(2) and recovers to opus!
	_ = store.Connect(primaryVendor, AuthAPIKey)
	st := &RouteSessionState{
		RouteName:       "auto",
		Active:          fb,
		ActiveTier:      fb.RouteTier,
		LastInferenceAt: t0,
		PrefixTokens:    12_000,
	}
	recovered, err := resolver.Resolve(ctx, ResolveRequest{
		Override: setting.ModelConfig{Model: "auto"},
		Hints:    RouteHints{Prompt: "Design the architecture", Now: t0.Add(time.Minute), Session: st},
	})
	if err != nil {
		t.Fatalf("Resolve(recover) error = %v", err)
	}
	if recovered.ModelID != "opus" || recovered.RouteTier != 3 {
		t.Fatalf("expected recovery escalation to opus (tier 3), got %+v", recovered)
	}

	// If primary is disconnected later, sticky session must NOT keep returning the disconnected provider.
	_ = store.Disconnect(primaryVendor, AuthAPIKey)
	stOpus := &RouteSessionState{
		RouteName:       "auto",
		Active:          recovered,
		ActiveTier:      recovered.RouteTier,
		LastInferenceAt: t0.Add(time.Minute),
		PrefixTokens:    15_000,
	}
	failover, err := resolver.Resolve(ctx, ResolveRequest{
		Override: setting.ModelConfig{Model: "auto"},
		Hints:    RouteHints{Prompt: "hello", Now: t0.Add(2 * time.Minute), Session: stOpus},
	})
	if err != nil {
		t.Fatalf("Resolve(disconnect failover) error = %v", err)
	}
	if failover.ModelID != "sonnet" {
		t.Fatalf("expected failover to connected backup sonnet, got %+v", failover)
	}
}
