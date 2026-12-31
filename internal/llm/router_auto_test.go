package llm

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

type stubAutoRouterProvider struct {
	selectionProvider
	driver *aitest.Driver
}

func (p stubAutoRouterProvider) Client(model string, _ map[string]string) (*ai.Client, error) {
	return ai.NewClientWithDriver(p.driver, ai.Model{ID: model}), nil
}

func TestRouterAutoRequiresRouterModel(t *testing.T) {
	data := &setting.Data{
		Auto: []setting.AutoModelEntry{
			{Model: "google:vertex/gemini-2.5-flash"},
		},
	}
	router := NewRouter(nil, func() *setting.Data { return data })
	if router.HasAutoRouter() {
		t.Fatal("HasAutoRouter() = true, want false when models.fast is unset")
	}
	_, err := router.Route(context.Background(), RouteRequest{
		Slot:     setting.SlotMain,
		Override: setting.ModelConfig{Model: setting.AutoRouteName, Strict: true},
	})
	if err == nil || !strings.Contains(err.Error(), "Fast model") {
		t.Fatalf("expected error requiring Fast model, got %v", err)
	}
	data.Models = map[setting.ModelSlot]setting.ModelConfig{
		setting.SlotFast: {Model: "google:vertex/gemini-2.5-flash"},
	}
	if !router.HasAutoRouter() {
		t.Fatal("HasAutoRouter() = false, want true when models.fast is configured")
	}
}

func TestRouterAutoPoolRoutingAndCacheStickiness(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const (
		googleVendor ProviderID = "auto-pool-google"
		openaiVendor ProviderID = "auto-pool-openai"
		routerVendor ProviderID = "auto-pool-router"
	)
	gProv := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(googleVendor, AuthVertex)},
		efforts:           []string{"low", "medium", "high"},
		defaultEffort:     "medium",
	}
	oProv := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(openaiVendor, AuthSubscription)},
		efforts:           []string{"low", "medium", "high"},
		defaultEffort:     "medium",
	}
	rProv := stubAutoRouterProvider{
		selectionProvider: selectionProvider{name: providerKey(routerVendor, AuthAPIKey)},
		driver: aitest.New(
			aitest.Says(`{"choice": 1, "reason": "fast"}`),     // 1. simple -> flash (idx 0)
			aitest.Says(`{"choice": 2, "reason": "standard"}`), // 2. image -> skips TextOnly flash, lands on gpt-5.4/medium (idx 1)
			aitest.Says(`{"choice": 2, "reason": "standard"}`), // 2b. longCtx -> skips 272k gpt-5.4 (idx 1,2) -> neon (idx 3)
			aitest.Says(`{"choice": 2, "reason": "standard"}`), // 3. standard -> gpt-5.4/medium (idx 1)
			aitest.Says(`{"choice": 1, "reason": "fast"}`),     // 4. warm sticky -> stays on gpt-5.4/medium
			aitest.Says(`{"choice": 5, "reason": "complex"}`),  // 5. warm escalate -> neon/high (idx 4)
			aitest.Says(`{"choice": 1, "reason": "fast"}`),     // 6. cold -> back to flash
			aitest.Says(`{"choice": 1, "reason": "fast"}`),     // 7. after pool edit -> flash
			aitest.Says(`{"choice": 3, "reason": "complex"}`),  // 8a. subagent complex (pool has 3 entries now: flash, neon/low, neon/high) -> neon/high
			aitest.Says(`{"choice": 1, "reason": "fast"}`),     // 8b. subagent simple -> flash
		),
	}
	RegisterProviderDisplay(googleVendor, ProviderDisplay{Name: "Auto Pool Google"})
	RegisterProviderDisplay(openaiVendor, ProviderDisplay{Name: "Auto Pool OpenAI"})
	RegisterProviderDisplay(routerVendor, ProviderDisplay{Name: "Auto Pool Router"})
	Register(Meta{Provider: googleVendor, AuthMethod: AuthVertex}, func(context.Context) (Provider, error) { return gProv, nil })
	Register(Meta{Provider: openaiVendor, AuthMethod: AuthSubscription}, func(context.Context) (Provider, error) { return oProv, nil })
	Register(Meta{Provider: routerVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return rProv, nil })
	RegisterCostEstimator(googleVendor, AuthVertex, func(modelID string, usage Usage) (Money, bool) {
		switch modelID {
		case "gemini-2.5-flash":
			return Money{Amount: float64(usage.Input)*0.15/1e6 + float64(usage.Output)*0.60/1e6, Currency: CurrencyUSD}, true
		case "gemini-4-neon":
			return Money{Amount: float64(usage.Input)*3.0/1e6 + float64(usage.Output)*15.0/1e6, Currency: CurrencyUSD}, true
		}
		return Money{}, false
	})
	RegisterCostEstimator(openaiVendor, AuthSubscription, func(modelID string, usage Usage) (Money, bool) {
		if modelID == "gpt-5.4" {
			return Money{Amount: float64(usage.Input)*2.5/1e6 + float64(usage.Output)*10.0/1e6, Currency: CurrencyUSD}, true
		}
		return Money{}, false
	})
	t.Cleanup(func() {
		Unregister(googleVendor, AuthVertex)
		Unregister(openaiVendor, AuthSubscription)
		Unregister(routerVendor, AuthAPIKey)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Connect(googleVendor, AuthVertex)
	_ = store.CacheModels(googleVendor, AuthVertex, []ModelInfo{
		{ID: "gemini-2.5-flash", DisplayName: "Gemini 2.5 Flash", ContextWindow: 1_000_000, TextOnly: true},
		{ID: "gemini-4-neon", DisplayName: "Gemini 4 Neon", ContextWindow: 1_000_000},
	})
	_ = store.Connect(openaiVendor, AuthSubscription)
	_ = store.CacheModels(openaiVendor, AuthSubscription, []ModelInfo{
		{ID: "gpt-5.4", DisplayName: "GPT-5.4", ContextWindow: 272_000},
	})
	_ = store.Connect(routerVendor, AuthAPIKey)

	flashRef := string(googleVendor) + ":vertex/gemini-2.5-flash"
	neonRef := string(googleVendor) + ":vertex/gemini-4-neon"
	gptRef := string(openaiVendor) + ":subscription/gpt-5.4"
	routerRef := string(routerVendor) + ":api_key/router-mini"

	data := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotMain:     {Model: setting.AutoRouteName},
			setting.SlotSubagent: {Model: setting.AutoRouteName},
			setting.SlotFast:     {Model: routerRef},
		},
		Auto: []setting.AutoModelEntry{
			{Model: flashRef},
			{Model: neonRef, Efforts: []string{"low", "high"}},
			{Model: gptRef, Efforts: []string{"medium", "high"}},
		},
	}

	router := NewRouter(store, func() *setting.Data { return data })

	if !router.HasAutoPool() {
		t.Fatal("HasAutoPool() = false, want true when settings.auto is non-empty")
	}

	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	// 1. Simple prompt -> cheapest pool candidate (gemini-2.5-flash)
	simple, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "git status", Now: t0},
	})
	if err != nil {
		t.Fatalf("Route(simple) error = %v", err)
	}
	if simple.ModelID != "gemini-2.5-flash" || simple.RouteName != "auto" {
		t.Fatalf("simple = %+v, want gemini-2.5-flash via auto", simple)
	}

	// 2. Multimodal prompt -> never lands on TextOnly flash (classifies standard -> gpt-5.4/medium)
	img, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "what is this", HasImages: true, Now: t0},
	})
	if err != nil {
		t.Fatalf("Route(image) error = %v", err)
	}
	if img.ModelID == "gemini-2.5-flash" {
		t.Fatalf("image request must skip TextOnly model, got %+v", img)
	}

	// 2b. Large prefix (> 85% of gpt-5.4's 272k window) -> skips gpt-5.4 and picks 1M neon
	longCtx, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "implement helper", PrefixTokens: 250_000, Now: t0},
	})
	if err != nil {
		t.Fatalf("Route(long context) error = %v", err)
	}
	if longCtx.ModelID != "gemini-4-neon" {
		t.Fatalf("longCtx = %s, want gemini-4-neon (1M window)", longCtx.ModelID)
	}

	// 3. Standard engineering prompt -> middle candidate (gpt-5.4/medium)
	std, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "implement a unit test for ParseModelRef", Now: t0},
	})
	if err != nil {
		t.Fatalf("Route(standard) error = %v", err)
	}
	if std.ModelID != "gpt-5.4" || std.ThinkingEffort != "medium" {
		t.Fatalf("standard = %s/%s, want gpt-5.4/medium", std.ModelID, std.ThinkingEffort)
	}

	// 4. Warm cache protects against downgrade on a trivial follow-up
	state := &RouteSessionState{
		RouteName:       "auto",
		Active:          std,
		ActiveTier:      std.RouteTier,
		LastInferenceAt: t0,
		PrefixTokens:    24000,
	}
	sticky, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "ok thanks", Now: t0.Add(60 * time.Second), Session: state},
	})
	if err != nil {
		t.Fatalf("Route(sticky) error = %v", err)
	}
	if sticky.ModelID != "gpt-5.4" || sticky.ThinkingEffort != "medium" {
		t.Fatalf("warm sticky = %s/%s, want gpt-5.4/medium preserved", sticky.ModelID, sticky.ThinkingEffort)
	}

	// 5. Warm cache still escalates upward on complex tasks
	escalated, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "deep dive race condition and deadlock in router", Now: t0.Add(90 * time.Second), Session: state},
	})
	if err != nil {
		t.Fatalf("Route(escalate) error = %v", err)
	}
	if escalated.ThinkingEffort != "high" {
		t.Fatalf("escalated = %s/%s, want high effort flagship", escalated.ModelID, escalated.ThinkingEffort)
	}

	// 6. Cold boundary (after TTL expiry) re-evaluates cleanly back down to flash
	cold, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "git status", Now: t0.Add(10 * time.Minute), Session: state},
	})
	if err != nil {
		t.Fatalf("Route(cold) error = %v", err)
	}
	if cold.ModelID != "gemini-2.5-flash" {
		t.Fatalf("cold = %s, want gemini-2.5-flash", cold.ModelID)
	}

	// 7. Removing the warm model from settings.auto breaks stickiness immediately
	data.Auto = []setting.AutoModelEntry{
		{Model: flashRef},
		{Model: neonRef, Efforts: []string{"low", "high"}},
	}
	afterEdit, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "ok", Now: t0.Add(60 * time.Second), Session: state},
	})
	if err != nil {
		t.Fatalf("Route(after pool edit) error = %v", err)
	}
	if afterEdit.ModelID == "gpt-5.4" {
		t.Fatalf("expected removed pool model not to stay sticky, got %+v", afterEdit)
	}

	// 8. Subagent routes freshly per task prompt (independent of main session cache)
	subComplex, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotSubagent,
		Hints: RouteHints{Prompt: "review this PR for concurrency and security issues", Now: t0},
	})
	if err != nil {
		t.Fatalf("Route(subagent complex) error = %v", err)
	}
	if subComplex.ModelID != "gemini-4-neon" || subComplex.ThinkingEffort != "high" {
		t.Fatalf("subagent complex = %s/%s, want gemini-4-neon/high", subComplex.ModelID, subComplex.ThinkingEffort)
	}
	subSimple, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotSubagent,
		Hints: RouteHints{Prompt: "summarize these 3 lines", Now: t0},
	})
	if err != nil {
		t.Fatalf("Route(subagent simple) error = %v", err)
	}
	if subSimple.ModelID != "gemini-2.5-flash" {
		t.Fatalf("subagent simple = %s, want gemini-2.5-flash", subSimple.ModelID)
	}
}

func TestRouterAutoPoolTwoEffortSameModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const (
		googleVendor ProviderID = "auto-pool-neon"
		routerVendor ProviderID = "auto-pool-neon-router"
	)
	gProv := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(googleVendor, AuthVertex)},
		efforts:           []string{"low", "medium", "high"},
		defaultEffort:     "medium",
	}
	rProv := stubAutoRouterProvider{
		selectionProvider: selectionProvider{name: providerKey(routerVendor, AuthAPIKey)},
		driver: aitest.New(
			aitest.Says(`{"choice": 1, "reason": "standard"}`),
			aitest.Says(`{"choice": 2, "reason": "complex"}`),
		),
	}
	RegisterProviderDisplay(googleVendor, ProviderDisplay{Name: "Auto Pool Neon"})
	RegisterProviderDisplay(routerVendor, ProviderDisplay{Name: "Auto Pool Neon Router"})
	Register(Meta{Provider: googleVendor, AuthMethod: AuthVertex}, func(context.Context) (Provider, error) { return gProv, nil })
	Register(Meta{Provider: routerVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return rProv, nil })
	t.Cleanup(func() {
		Unregister(googleVendor, AuthVertex)
		Unregister(routerVendor, AuthAPIKey)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Connect(googleVendor, AuthVertex)
	_ = store.Connect(routerVendor, AuthAPIKey)
	_ = store.CacheModels(googleVendor, AuthVertex, []ModelInfo{
		{ID: "gemini-4-neon", DisplayName: "Gemini 4 Neon", ContextWindow: 1_000_000},
	})
	data := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotMain: {Model: setting.AutoRouteName},
			setting.SlotFast: {Model: string(routerVendor) + ":api_key/router-mini"},
		},
		Auto: []setting.AutoModelEntry{
			{Model: string(googleVendor) + ":vertex/gemini-4-neon", Efforts: []string{"low", "high"}},
		},
	}
	router := NewRouter(store, func() *setting.Data { return data })

	std, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "implement helper function"},
	})
	if err != nil {
		t.Fatalf("standard error = %v", err)
	}
	if std.ThinkingEffort != "low" {
		t.Fatalf("standard effort = %q, want low", std.ThinkingEffort)
	}

	cmp, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "code review this concurrency refactor"},
	})
	if err != nil {
		t.Fatalf("complex error = %v", err)
	}
	if cmp.ThinkingEffort != "high" {
		t.Fatalf("complex effort = %q, want high", cmp.ThinkingEffort)
	}
}

func TestRouterEmptyAutoPoolNeverSendsLiteralAuto(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const vendor ProviderID = "auto-empty-vendor"
	prov := selectionProvider{name: providerKey(vendor, AuthAPIKey)}
	RegisterProviderDisplay(vendor, ProviderDisplay{Name: "Empty Auto Vendor"})
	Register(Meta{Provider: vendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return prov, nil })
	t.Cleanup(func() { Unregister(vendor, AuthAPIKey) })

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	data := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotMain: {Model: setting.AutoRouteName},
		},
	}
	router := NewRouter(store, func() *setting.Data { return data })
	fallback := ResolvedModel{Provider: prov, ProviderID: vendor, AuthMethod: AuthAPIKey, ModelID: "fallback-model"}

	// Non-strict falls back cleanly to fallback-model instead of sending literal "auto".
	got, err := router.Route(context.Background(), RouteRequest{
		Slot:     setting.SlotMain,
		Fallback: fallback,
	})
	if err != nil {
		t.Fatalf("non-strict empty auto error = %v", err)
	}
	if got.ModelID != "fallback-model" || !got.FellBack {
		t.Fatalf("got = %+v, want fallback-model with FellBack=true", got)
	}

	// Self-referential "auto" entry in settings.auto is ignored and never sent as a literal model ID.
	data.Auto = []setting.AutoModelEntry{{Model: "auto"}}
	if router.HasAutoPool() {
		t.Fatal("HasAutoPool() should be false when settings.auto only contains self-referential auto")
	}
	if _, err := router.Route(context.Background(), RouteRequest{
		Slot:     setting.SlotMain,
		Override: setting.ModelConfig{Model: setting.AutoRouteName, Strict: true},
		Fallback: fallback,
	}); err == nil {
		t.Fatal("self-referential auto pool should fail closed under strict")
	}
}

func TestRouterSubagentAutoPoolReminderAndWhitelistValidation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const (
		gVendor ProviderID = "sub-auto-google"
		oVendor ProviderID = "sub-auto-openai"
	)
	RegisterProviderDisplay(gVendor, ProviderDisplay{Name: "Sub Auto Google"})
	RegisterProviderDisplay(oVendor, ProviderDisplay{Name: "Sub Auto OpenAI"})
	Register(Meta{Provider: gVendor, AuthMethod: AuthVertex}, func(context.Context) (Provider, error) {
		return selectionProvider{name: providerKey(gVendor, AuthVertex)}, nil
	})
	Register(Meta{Provider: oVendor, AuthMethod: AuthSubscription}, func(context.Context) (Provider, error) {
		return selectionProvider{name: providerKey(oVendor, AuthSubscription)}, nil
	})
	t.Cleanup(func() {
		Unregister(gVendor, AuthVertex)
		Unregister(oVendor, AuthSubscription)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Connect(gVendor, AuthVertex)
	_ = store.CacheModels(gVendor, AuthVertex, []ModelInfo{
		{ID: "gemini-2.5-flash"},
		{ID: "gemini-4-neon"},
	})
	// oVendor intentionally disconnected to verify disconnected entries are omitted & rejected.

	flashRef := string(gVendor) + ":vertex/gemini-2.5-flash"
	neonRef := string(gVendor) + ":vertex/gemini-4-neon"
	gptRef := string(oVendor) + ":subscription/gpt-5.4"

	data := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotSubagent: {Model: setting.AutoRouteName},
		},
		Auto: []setting.AutoModelEntry{
			{Model: flashRef},
			{Model: neonRef, Efforts: []string{"low", "high"}},
			{Model: gptRef, Efforts: []string{"medium", "high"}},
		},
	}
	router := NewRouter(store, func() *setting.Data { return data })

	if !router.SubagentAutoModelSelectionEnabled() {
		t.Fatal("SubagentAutoModelSelectionEnabled = false, want true")
	}
	rem := router.SubagentAutoPoolReminder()
	if !strings.Contains(rem, flashRef) || !strings.Contains(rem, neonRef+" (efforts: low, high)") {
		t.Fatalf("unexpected reminder:\n%s", rem)
	}
	if strings.Contains(rem, gptRef) {
		t.Fatalf("disconnected model should be omitted from reminder:\n%s", rem)
	}

	// Exact canonical ref + allowed effort succeeds.
	m, ef, err := router.ValidateSubagentAutoModel(neonRef, "high")
	if err != nil || m != neonRef || ef != "high" {
		t.Fatalf("Validate(exact) = (%q, %q, %v)", m, ef, err)
	}
	// Omitting effort on a model with restricted efforts defaults to lowest allowed effort.
	m, ef, err = router.ValidateSubagentAutoModel(neonRef, "")
	if err != nil || m != neonRef || ef != "low" {
		t.Fatalf("Validate(omit-effort) = (%q, %q, %v), want (%q, low, nil)", m, ef, err, neonRef)
	}
	// Unique bare model ID resolves to canonical pool ref.
	m, ef, err = router.ValidateSubagentAutoModel("gemini-4-neon", "low")
	if err != nil || m != neonRef || ef != "low" {
		t.Fatalf("Validate(bare) = (%q, %q, %v)", m, ef, err)
	}
	// Disallowed effort fails closed.
	if _, _, err := router.ValidateSubagentAutoModel(neonRef, "medium"); err == nil {
		t.Fatal("expected disallowed effort to fail")
	}
	// Cached non-reasoning model rejects arbitrary effort strings.
	if _, _, err := router.ValidateSubagentAutoModel(flashRef, "high"); err == nil {
		t.Fatal("expected effort on cached non-reasoning model to fail")
	}
	// Model outside pool or disconnected fails closed.
	if _, _, err := router.ValidateSubagentAutoModel("anthropic/claude-opus-4-7", ""); err == nil {
		t.Fatal("expected non-pool model to fail")
	}
	if _, _, err := router.ValidateSubagentAutoModel(gptRef, "high"); err == nil {
		t.Fatal("expected disconnected pool model to fail")
	}
	// Effort without model fails closed.
	if _, _, err := router.ValidateSubagentAutoModel("", "high"); err == nil {
		t.Fatal("expected effort without model to fail")
	}

	// Malformed refs and "inherit" in settings.auto are filtered out.
	data.Auto = append(data.Auto,
		setting.AutoModelEntry{Model: "inherit"},
		setting.AutoModelEntry{Model: string(gVendor) + ":badauth/gemini-4-neon"},
		setting.AutoModelEntry{Model: "bare-local-model"},
	)
	rem = router.SubagentAutoPoolReminder()
	if strings.Contains(rem, "inherit") || strings.Contains(rem, "badauth") {
		t.Fatalf("invalid entries leaked into reminder:\n%s", rem)
	}
	if _, _, err := router.ValidateSubagentAutoModel("inherit", ""); err == nil {
		t.Fatal("expected inherit to be rejected")
	}
	// Provider mismatch against bare pool entry must not match.
	if _, _, err := router.ValidateSubagentAutoModel("anthropic/bare-local-model", ""); err == nil {
		t.Fatal("expected provider mismatch against bare pool entry to fail")
	}
	// Auth mismatch against auth-less provider/model pool entry must not match.
	authlessRef := string(gVendor) + "/gemini-2.5-flash"
	data.Auto = []setting.AutoModelEntry{{Model: authlessRef}}
	if _, _, err := router.ValidateSubagentAutoModel(string(gVendor)+":api_key/gemini-2.5-flash", ""); err == nil {
		t.Fatal("expected auth mismatch against vertex-connected authless entry to fail")
	}

	// Ambiguous bare model ID across two connected pool entries fails closed.
	_ = store.Connect(oVendor, AuthSubscription)
	data.Auto = []setting.AutoModelEntry{
		{Model: string(gVendor) + ":vertex/shared-model"},
		{Model: string(oVendor) + ":subscription/shared-model"},
	}
	if _, _, err := router.ValidateSubagentAutoModel("shared-model", ""); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguous error for bare shared-model, got %v", err)
	}

	// Turning off models.subagent = "auto" disables reminder and whitelist selection.
	data.Models = nil
	if router.SubagentAutoModelSelectionEnabled() || router.SubagentAutoPoolReminder() != "" {
		t.Fatal("expected subagent Auto selection disabled when SlotSubagent != auto")
	}
}

func TestAutoRoutingInstructionAndParser(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	data := &setting.Data{
		AutoInstruction: "Always pick the fastest model for docs.",
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotSubagent: {Model: setting.AutoRouteName},
		},
		Auto: []setting.AutoModelEntry{
			{Model: "google:vertex/gemini-2.5-flash"},
		},
	}
	router := NewRouter(nil, func() *setting.Data { return data })
	if got := router.AutoRoutingInstruction(); got != data.AutoInstruction {
		t.Fatalf("AutoRoutingInstruction() = %q, want %q", got, data.AutoInstruction)
	}
	if rem := router.SubagentAutoPoolReminder(); !strings.Contains(rem, data.AutoInstruction) {
		t.Fatalf("SubagentAutoPoolReminder() missing custom instruction: %s", rem)
	}

	data.AutoInstruction = "   "
	if got := router.AutoRoutingInstruction(); got != DefaultAutoRoutingInstruction {
		t.Fatalf("blank AutoInstruction should fall back to default, got %q", got)
	}

	idx, reason, ok := parseAutoRouterChoice(`{"choice": 2, "reason": "deep debug"}`, 3)
	if !ok || idx != 1 || reason != "deep debug" {
		t.Fatalf("parseAutoRouterChoice(json) = (%d, %q, %v), want (1, %q, true)", idx, reason, ok, "deep debug")
	}
	idx, reason, ok = parseAutoRouterChoice("3", 3)
	if !ok || idx != 2 || reason != "" {
		t.Fatalf("parseAutoRouterChoice(int) = (%d, %q, %v), want (2, \"\", true)", idx, reason, ok)
	}
	if _, _, ok := parseAutoRouterChoice(`{"choice": 4}`, 3); ok {
		t.Fatal("out-of-range choice should be rejected")
	}
	if _, _, ok := parseAutoRouterChoice("not a choice", 3); ok {
		t.Fatal("invalid output should be rejected")
	}
}

func TestRouterAutoPoolPricingOrderAndUnpricedPrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const (
		pricedVendor   ProviderID = "auto-priced-vendor"
		unpricedVendor ProviderID = "auto-unpriced-vendor"
		routerVendor   ProviderID = "auto-unpriced-router"
	)
	pProv := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(pricedVendor, AuthAPIKey)},
		efforts:           []string{"low", "medium", "high"},
		defaultEffort:     "medium",
	}
	uProv := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(unpricedVendor, AuthVertex)},
		efforts:           []string{"low", "medium", "high"},
		defaultEffort:     "medium",
	}
	rProv := stubAutoRouterProvider{
		selectionProvider: selectionProvider{name: providerKey(routerVendor, AuthAPIKey)},
		driver: aitest.New(
			aitest.Says(`{"choice": 3, "reason": "trivial greeting"}`), // hi -> helium (low)
			aitest.Says(`{"choice": 4, "reason": "simple"}`),           // warm on neon (high), router suggests neon (low) -> sticky
			aitest.Says(`{"choice": 2, "reason": "deep debug"}`),       // warm on neon (high), router escalates to carbon (high)
		),
	}
	RegisterProviderDisplay(pricedVendor, ProviderDisplay{Name: "Priced Vendor"})
	RegisterProviderDisplay(unpricedVendor, ProviderDisplay{Name: "Unpriced Vendor"})
	RegisterProviderDisplay(routerVendor, ProviderDisplay{Name: "Unpriced Router"})
	Register(Meta{Provider: pricedVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return pProv, nil })
	Register(Meta{Provider: unpricedVendor, AuthMethod: AuthVertex}, func(context.Context) (Provider, error) { return uProv, nil })
	Register(Meta{Provider: routerVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return rProv, nil })
	RegisterCostEstimator(pricedVendor, AuthAPIKey, func(modelID string, usage Usage) (Money, bool) {
		switch modelID {
		case "opaque-expensive":
			return Money{Amount: float64(usage.Input)*15.0/1e6 + float64(usage.Output)*75.0/1e6, Currency: CurrencyUSD}, true
		case "opaque-cheap":
			return Money{Amount: float64(usage.Input)*0.2/1e6 + float64(usage.Output)*0.8/1e6, Currency: CurrencyUSD}, true
		}
		return Money{}, false
	})
	t.Cleanup(func() {
		Unregister(pricedVendor, AuthAPIKey)
		Unregister(unpricedVendor, AuthVertex)
		Unregister(routerVendor, AuthAPIKey)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Connect(pricedVendor, AuthAPIKey)
	_ = store.Connect(unpricedVendor, AuthVertex)
	_ = store.Connect(routerVendor, AuthAPIKey)
	_ = store.CacheModels(unpricedVendor, AuthVertex, []ModelInfo{
		{ID: "gemini-4-carbon", DisplayName: "Gemini 4 Carbon", ContextWindow: 1_000_000},
		{ID: "gemini-4-helium", DisplayName: "Gemini 4 Helium", ContextWindow: 1_000_000},
		{ID: "gemini-4-neon", DisplayName: "Gemini 4 Neon", ContextWindow: 1_000_000},
	})

	// 1. Opaque priced models sort strictly by cost without relying on model name tokens.
	pricedRouter := NewRouter(store, func() *setting.Data { return &setting.Data{} })
	pricedExpanded, ordered := pricedRouter.expandAutoPool([]setting.AutoModelEntry{
		{Model: string(pricedVendor) + ":api_key/opaque-expensive", Efforts: []string{"high", "low"}},
		{Model: string(pricedVendor) + ":api_key/opaque-cheap"},
	})
	if !ordered {
		t.Fatal("expected priced pool to be marked ordered")
	}
	if len(pricedExpanded) != 3 ||
		!strings.HasSuffix(pricedExpanded[0].cfg.Model, "/opaque-cheap") ||
		pricedExpanded[1].cfg.Effort != "low" ||
		pricedExpanded[2].cfg.Effort != "high" {
		t.Fatalf("unexpected priced order: %+v", pricedExpanded)
	}
	pricedPrompt := pricedRouter.buildAutoRouterSystemPrompt(pricedExpanded, ordered, -1, 0)
	if !strings.Contains(pricedPrompt, "ordered from lightest to strongest") || !strings.Contains(pricedPrompt, "$0.2/$0.8 per 1M in/out") {
		t.Fatalf("priced prompt missing expected order/price info:\n%s", pricedPrompt)
	}

	// 2. Unpriced models never claim lightest-to-strongest order, sort efforts per model, and pass warm context.
	carbonRef := string(unpricedVendor) + ":vertex/gemini-4-carbon"
	heliumRef := string(unpricedVendor) + ":vertex/gemini-4-helium"
	neonRef := string(unpricedVendor) + ":vertex/gemini-4-neon"
	data := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotMain: {Model: setting.AutoRouteName},
			setting.SlotFast: {Model: string(routerVendor) + ":api_key/router-mini"},
		},
		Auto: []setting.AutoModelEntry{
			{Model: carbonRef, Efforts: []string{"high", "low"}},
			{Model: heliumRef, Efforts: []string{"low"}},
			{Model: neonRef, Efforts: []string{"high", "low"}},
		},
	}
	router := NewRouter(store, func() *setting.Data { return data })
	unpricedExpanded, ordered := router.expandAutoPool(data.Auto)
	if ordered {
		t.Fatal("expected unpriced multi-model pool not to be marked ordered")
	}
	// Expected order: carbon(low), carbon(high), helium(low), neon(low), neon(high)
	if len(unpricedExpanded) != 5 ||
		unpricedExpanded[0].cfg.Effort != "low" ||
		unpricedExpanded[1].cfg.Effort != "high" ||
		!strings.HasSuffix(unpricedExpanded[2].cfg.Model, "/gemini-4-helium") ||
		unpricedExpanded[3].cfg.Effort != "low" ||
		unpricedExpanded[4].cfg.Effort != "high" {
		t.Fatalf("unexpected unpriced expansion: %+v", unpricedExpanded)
	}
	unpricedPrompt := router.buildAutoRouterSystemPrompt(unpricedExpanded, ordered, 4, 24000)
	if strings.Contains(unpricedPrompt, "ordered from lightest to strongest") {
		t.Fatalf("unpriced prompt must not claim lightest-to-strongest order:\n%s", unpricedPrompt)
	}
	if !strings.Contains(unpricedPrompt, "[Gemini 4 Helium]") || !strings.Contains(unpricedPrompt, "Warm session context:") || !strings.Contains(unpricedPrompt, "#5") {
		t.Fatalf("unpriced prompt missing display name or warm session context:\n%s", unpricedPrompt)
	}

	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	hiRes, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "hi", Now: t0},
	})
	if err != nil {
		t.Fatalf("Route(hi) error = %v", err)
	}
	if hiRes.ModelID != "gemini-4-helium" || hiRes.ThinkingEffort != "low" {
		t.Fatalf("Route(hi) = %s/%s, want gemini-4-helium/low", hiRes.ModelID, hiRes.ThinkingEffort)
	}

	neonHigh := ResolvedModel{
		Provider:       uProv,
		ProviderID:     unpricedVendor,
		AuthMethod:     AuthVertex,
		ModelID:        "gemini-4-neon",
		ThinkingEffort: "high",
	}
	warmState := &RouteSessionState{
		RouteName:       "auto",
		Active:          neonHigh,
		ActiveCandidate: setting.ModelConfig{Model: neonRef, Effort: "high"},
		LastInferenceAt: t0,
		PrefixTokens:    24000,
	}
	// Same-model downgrade (neon high -> neon low) stays sticky.
	stickyRes, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "thanks", Now: t0.Add(30 * time.Second), Session: warmState},
	})
	if err != nil {
		t.Fatalf("Route(warm same-model downgrade) error = %v", err)
	}
	if stickyRes.ModelID != "gemini-4-neon" || stickyRes.ThinkingEffort != "high" || !strings.HasPrefix(stickyRes.RouteReason, "sticky ") {
		t.Fatalf("warm same-model downgrade = %+v, want sticky gemini-4-neon/high", stickyRes)
	}

	// Cross-model escalation chosen by router (neon high -> carbon high) escalates.
	escRes, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "debug subtle memory corruption", Now: t0.Add(60 * time.Second), Session: warmState},
	})
	if err != nil {
		t.Fatalf("Route(warm escalate) error = %v", err)
	}
	if escRes.ModelID != "gemini-4-carbon" || escRes.ThinkingEffort != "high" || !strings.HasPrefix(escRes.RouteReason, "escalate:") {
		t.Fatalf("warm escalate = %+v, want escalate gemini-4-carbon/high", escRes)
	}
}

func TestRouterAutoPoolReviewRegressions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const (
		tieredVendor   ProviderID = "auto-tiered-vendor"
		unpricedVendor ProviderID = "auto-reg-unpriced"
		routerVendor   ProviderID = "auto-reg-router"
	)
	uProv := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(unpricedVendor, AuthVertex)},
		efforts:           []string{"off", "low", "medium", "high", "xhigh", "max"},
		defaultEffort:     "medium",
	}
	rProv := stubAutoRouterProvider{
		selectionProvider: selectionProvider{name: providerKey(routerVendor, AuthAPIKey)},
		driver: aitest.New(
			aitest.Says(`not valid json`), // router failure on warm unordered session must stay sticky
		),
	}
	RegisterProviderDisplay(tieredVendor, ProviderDisplay{Name: "Tiered Vendor"})
	RegisterProviderDisplay(unpricedVendor, ProviderDisplay{Name: "Unpriced Reg Vendor"})
	RegisterProviderDisplay(routerVendor, ProviderDisplay{Name: "Unpriced Reg Router"})
	Register(Meta{Provider: tieredVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) {
		return selectionProvider{name: providerKey(tieredVendor, AuthAPIKey)}, nil
	})
	Register(Meta{Provider: unpricedVendor, AuthMethod: AuthVertex}, func(context.Context) (Provider, error) { return uProv, nil })
	Register(Meta{Provider: routerVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return rProv, nil })
	RegisterCostEstimator(tieredVendor, AuthAPIKey, func(modelID string, usage Usage) (Money, bool) {
		if modelID == "tiered-model" {
			inRate := 1.25
			if usage.Input > 128_000 {
				inRate = 2.50
			}
			return Money{Amount: float64(usage.Input)*inRate/1e6 + float64(usage.Output)*10.0/1e6, Currency: CurrencyUSD}, true
		}
		return Money{}, false
	})
	t.Cleanup(func() {
		Unregister(tieredVendor, AuthAPIKey)
		Unregister(unpricedVendor, AuthVertex)
		Unregister(routerVendor, AuthAPIKey)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Connect(unpricedVendor, AuthVertex)
	_ = store.Connect(routerVendor, AuthAPIKey)

	// 1. Tiered pricing probe must read base tier, not >128k long-context tier.
	router := NewRouter(store, func() *setting.Data { return &setting.Data{} })
	tieredExpanded, ordered := router.expandAutoPool([]setting.AutoModelEntry{
		{Model: string(tieredVendor) + ":api_key/tiered-model"},
	})
	if !ordered || len(tieredExpanded) != 1 || tieredExpanded[0].inputPerM != 1.25 || tieredExpanded[0].outputPerM != 10.0 {
		t.Fatalf("tiered pricing = (%+v, ordered=%v), want base $1.25/$10", tieredExpanded, ordered)
	}

	// 2. "off" ranks below "low", and "xhigh" ranks strictly below "max".
	if got := lowestAllowedEffort([]string{"high", "low", "off"}); got != "off" {
		t.Fatalf("lowestAllowedEffort = %q, want off", got)
	}
	effortExpanded, ordered := router.expandAutoPool([]setting.AutoModelEntry{
		{Model: string(unpricedVendor) + ":vertex/model-a", Efforts: []string{"max", "high", "low", "off", "xhigh"}},
	})
	if !ordered || len(effortExpanded) != 5 {
		t.Fatalf("effortExpanded = (%+v, ordered=%v), want 5 ordered entries", effortExpanded, ordered)
	}
	wantEfforts := []string{"off", "low", "high", "xhigh", "max"}
	for i, want := range wantEfforts {
		if effortExpanded[i].cfg.Effort != want {
			t.Fatalf("effortExpanded[%d].Effort = %q, want %q", i, effortExpanded[i].cfg.Effort, want)
		}
		if i > 0 && effortExpanded[i].tier <= effortExpanded[i-1].tier {
			t.Fatalf("effortExpanded[%d].tier (%d) <= previous (%d)", i, effortExpanded[i].tier, effortExpanded[i-1].tier)
		}
	}

	// 3. Router failure or skipped classification on a warm unordered session stays sticky (never escalates to idx 0).
	modelARef := string(unpricedVendor) + ":vertex/model-a"
	modelBRef := string(unpricedVendor) + ":vertex/model-b"
	data := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotMain: {Model: setting.AutoRouteName},
			setting.SlotFast: {Model: string(routerVendor) + ":api_key/router-mini"},
		},
		Auto: []setting.AutoModelEntry{
			{Model: modelARef, Efforts: []string{"low"}},
			{Model: modelBRef, Efforts: []string{"high"}},
		},
	}
	router = NewRouter(store, func() *setting.Data { return data })
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	activeB := ResolvedModel{
		Provider:       uProv,
		ProviderID:     unpricedVendor,
		AuthMethod:     AuthVertex,
		ModelID:        "model-b",
		ThinkingEffort: "high",
	}
	warmState := &RouteSessionState{
		RouteName:       "auto",
		Active:          activeB,
		ActiveCandidate: setting.ModelConfig{Model: modelBRef, Effort: "high"},
		LastInferenceAt: t0,
		PrefixTokens:    16000,
	}
	// Router returns unparseable output -> must keep activeB sticky.
	gotFail, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "follow up", Now: t0.Add(30 * time.Second), Session: warmState},
	})
	if err != nil {
		t.Fatalf("Route(router failure on warm unordered) error = %v", err)
	}
	if gotFail.ModelID != "model-b" || !strings.HasPrefix(gotFail.RouteReason, "sticky ") {
		t.Fatalf("router failure on warm unordered = %+v, want sticky model-b", gotFail)
	}
	// Empty prompt skips classification -> must keep activeB sticky.
	gotSkip, err := router.Route(context.Background(), RouteRequest{
		Slot:  setting.SlotMain,
		Hints: RouteHints{Prompt: "", Now: t0.Add(30 * time.Second), Session: warmState},
	})
	if err != nil {
		t.Fatalf("Route(skipped classification on warm unordered) error = %v", err)
	}
	if gotSkip.ModelID != "model-b" || !strings.HasPrefix(gotSkip.RouteReason, "sticky ") {
		t.Fatalf("skipped classification on warm unordered = %+v, want sticky model-b", gotSkip)
	}

	// 4. activeAutoPoolIndex prefers exact ActiveCandidate match over earlier fuzzy Effort:"" entry.
	fuzzyPool, _ := router.expandAutoPool([]setting.AutoModelEntry{
		{Model: string(unpricedVendor) + "/model-b"},
		{Model: modelBRef, Efforts: []string{"high"}},
	})
	if idx := router.activeAutoPoolIndex(warmState, fuzzyPool); idx != 1 {
		t.Fatalf("activeAutoPoolIndex = %d, want 1 (exact ActiveCandidate match)", idx)
	}

	// 5. Candidate notes (user Note > cached Description fallback), same-model effort-first warm prompt, and session signals.
	_ = store.CacheModels(unpricedVendor, AuthVertex, []ModelInfo{
		{ID: "model-a", DisplayName: "Model A", Description: "Cached fast model description"},
		{ID: "model-b", DisplayName: "Model B", Description: "Cached heavyweight model"},
	})
	notedPool, ordered := router.expandAutoPool([]setting.AutoModelEntry{
		{Model: modelARef, Efforts: []string{"low", "high"}, Note: "fast everyday model"},
		{Model: modelBRef, Efforts: []string{"high"}},
	})
	// Active is #1 (model-a low); same model has #2 (model-a high).
	warmPrompt := router.buildAutoRouterSystemPrompt(notedPool, ordered, 0, 18000)
	if !strings.Contains(warmPrompt, "— fast everyday model") {
		t.Fatalf("warmPrompt missing user note:\n%s", warmPrompt)
	}
	if !strings.Contains(warmPrompt, "— Cached heavyweight model") {
		t.Fatalf("warmPrompt missing cached Description fallback:\n%s", warmPrompt)
	}
	if !strings.Contains(warmPrompt, "prefer raising effort on the same model (#2)") {
		t.Fatalf("warmPrompt missing same-model effort-first guidance:\n%s", warmPrompt)
	}

	userMsg := buildAutoRouterUserMessage("still failing, check again", RouteHints{
		HasImages: true,
		Session:   &RouteSessionState{TurnCount: 3, RecentError: true, ConsecutiveErrors: 2, RecentSteer: true},
	}, 24000)
	for _, want := range []string{
		"still failing, check again",
		"attachments: images",
		"context: ~24k tokens",
		"turn: 4",
		"2 consecutive turns had errors/tool failures",
		"user recently steered/interrupted the previous turn",
	} {
		if !strings.Contains(userMsg, want) {
			t.Fatalf("buildAutoRouterUserMessage missing %q:\n%s", want, userMsg)
		}
	}

	// Adaptive effort escalation on consecutive errors bumps effort on the same model
	// instead of staying stuck at low effort when warm cache would otherwise be sticky.
	data.Auto = []setting.AutoModelEntry{
		{Model: modelARef, Efforts: []string{"low", "high"}},
		{Model: modelBRef, Efforts: []string{"high"}},
	}
	lowActive, err := router.resolveDirect(context.Background(), setting.ModelConfig{Model: modelARef, Effort: "low"}, RouteRequest{Slot: setting.SlotMain}, ResolvedModel{})
	if err != nil {
		t.Fatalf("resolveDirect lowActive: %v", err)
	}
	errState := &RouteSessionState{
		RouteName:         setting.AutoRouteName,
		Active:            lowActive,
		ActiveTier:        1,
		ActiveCandidate:   setting.ModelConfig{Model: modelARef, Effort: "low"},
		LastInferenceAt:   t0,
		PrefixTokens:      20000,
		ConsecutiveErrors: 2,
	}
	errReq := RouteRequest{
		Slot:     setting.SlotMain,
		Override: setting.ModelConfig{Model: setting.AutoRouteName},
		Hints:    RouteHints{Prompt: "fix failing test", PrefixTokens: 20000, Now: t0.Add(30 * time.Second), Session: errState},
	}
	errPlan, ok := router.PrepareAutoPool(setting.AutoRouteName, errReq)
	if !ok {
		t.Fatal("expected AutoPoolPlan")
	}
	escalated, err := router.ResolveAutoPoolChoice(context.Background(), errPlan, errReq.Override, errReq, lowActive, errPlan.WarmActiveIdx, "router", true)
	if err != nil {
		t.Fatalf("ResolveAutoPoolChoice error: %v", err)
	}
	if escalated.ModelID != "model-a" || escalated.ThinkingEffort != "high" || escalated.RouteReason != "escalate:errors" {
		t.Fatalf("expected same-model effort bump to high (escalate:errors), got model=%q effort=%q reason=%q", escalated.ModelID, escalated.ThinkingEffort, escalated.RouteReason)
	}

	// Unordered pool with out-of-order efforts on the same model must sort SameModelHigher
	// by ascending effort rank in both PrepareAutoPool and the router system prompt.
	data.Auto = []setting.AutoModelEntry{
		{Model: modelARef, Efforts: []string{"low"}},
		{Model: modelARef, Efforts: []string{"high"}},
		{Model: modelARef, Efforts: []string{"medium"}},
		{Model: modelBRef, Efforts: []string{"high"}},
	}
	unpricedPlan, ok := router.PrepareAutoPool(setting.AutoRouteName, errReq)
	if !ok {
		t.Fatal("expected AutoPoolPlan for multi-entry effort pool")
	}
	gotHigher := unpricedPlan.Candidates[unpricedPlan.WarmActiveIdx].SameModelHigher
	if len(gotHigher) != 2 || unpricedPlan.expanded[gotHigher[0]-1].cfg.Effort != "medium" || unpricedPlan.expanded[gotHigher[1]-1].cfg.Effort != "high" {
		t.Fatalf("expected SameModelHigher ordered [medium, high], got %v", gotHigher)
	}
	sysPrompt := router.buildAutoRouterSystemPrompt(unpricedPlan.expanded, unpricedPlan.PoolOrdered, unpricedPlan.WarmActiveIdx, unpricedPlan.WarmPrefixTokens)
	wantOrder := fmt.Sprintf("#%d, #%d", gotHigher[0], gotHigher[1])
	if !strings.Contains(sysPrompt, wantOrder) {
		t.Fatalf("router system prompt did not list SameModelHigher in ascending effort order (%s):\n%s", wantOrder, sysPrompt)
	}
}
