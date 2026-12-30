package llm

import (
	"context"
	"testing"

	"github.com/genai-io/san/internal/setting"
)

type effortSelectionProvider struct {
	selectionProvider
	efforts       []string
	defaultEffort string
}

func (p effortSelectionProvider) ThinkingEfforts(string) []string     { return p.efforts }
func (p effortSelectionProvider) DefaultThinkingEffort(string) string { return p.defaultEffort }

func TestRouterSlotsMultiAuthEffortAndStrict(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")

	const vendor ProviderID = "resolver-test"
	apiProv := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(vendor, AuthAPIKey)},
		efforts:           []string{"low", "medium", "high"},
		defaultEffort:     "medium",
	}
	subProv := effortSelectionProvider{
		selectionProvider: selectionProvider{name: providerKey(vendor, AuthSubscription)},
		efforts:           []string{"low", "high"},
		defaultEffort:     "low",
	}
	RegisterProviderDisplay(vendor, ProviderDisplay{Name: "Resolver Test"})
	Register(Meta{Provider: vendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return apiProv, nil })
	Register(Meta{Provider: vendor, AuthMethod: AuthSubscription}, func(context.Context) (Provider, error) { return subProv, nil })
	t.Cleanup(func() {
		Unregister(vendor, AuthAPIKey)
		Unregister(vendor, AuthSubscription)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(vendor, AuthAPIKey); err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(vendor, AuthSubscription); err != nil {
		t.Fatal(err)
	}

	cfg := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotCompaction:    {Model: providerKey(vendor, AuthAPIKey) + "/fast-compact", Effort: "low"},
			setting.SlotReflect:       {Model: providerKey(vendor, AuthSubscription) + "/reflect-model"},
			setting.SlotReflectMemory: {Model: "inherit"},
			setting.SlotHook:          {Model: "anthropic:api_key/unconnected-model", Strict: true},
			setting.SlotSuggest:       {Model: "anthropic:api_key/unconnected-model"},
		},
	}
	router := NewRouter(store, func() *setting.Data { return cfg })

	mainTarget := ResolvedModel{
		Provider:       subProv,
		ProviderID:     vendor,
		AuthMethod:     AuthSubscription,
		ModelID:        "main-model",
		ThinkingEffort: "low",
	}
	ctx := context.Background()

	// Explicit slot with different auth method + effort.
	got, err := router.Route(ctx, RouteRequest{Slot: setting.SlotCompaction, Fallback: mainTarget})
	if err != nil {
		t.Fatalf("Route(compaction) error = %v", err)
	}
	if got.ProviderID != vendor || got.AuthMethod != AuthAPIKey || got.ModelID != "fast-compact" || got.ThinkingEffort != "low" {
		t.Fatalf("Route(compaction) = %+v", got)
	}
	if got.SameTarget(mainTarget) {
		t.Fatal("compaction should not match mainTarget")
	}

	// Child slot inherits category slot (reflect.recall -> reflect) with DefaultLowestEffort.
	got, err = router.Route(ctx, RouteRequest{Slot: setting.SlotReflectRecall, Fallback: mainTarget, DefaultLowestEffort: true})
	if err != nil {
		t.Fatalf("Route(reflect.recall) error = %v", err)
	}
	if got.AuthMethod != AuthSubscription || got.ModelID != "reflect-model" || got.ThinkingEffort != "low" {
		t.Fatalf("Route(reflect.recall) = %+v", got)
	}

	// Explicit "inherit" resets category override back to mainTarget.
	got, err = router.Route(ctx, RouteRequest{Slot: setting.SlotReflectMemory, Fallback: mainTarget})
	if err != nil {
		t.Fatalf("Route(reflect.memory) error = %v", err)
	}
	if !got.SameTarget(mainTarget) || got.ThinkingEffort != "low" {
		t.Fatalf("Route(reflect.memory) = %+v, want mainTarget", got)
	}

	// Override with effort only (e.g. reviewer agent inheriting main model at high effort).
	got, err = router.Route(ctx, RouteRequest{
		Slot:     setting.SlotSubagent,
		Override: setting.ModelConfig{Effort: "high"},
		Fallback: mainTarget,
	})
	if err != nil {
		t.Fatalf("Route(effort-only override) error = %v", err)
	}
	if !got.SameTarget(mainTarget) || got.ThinkingEffort != "high" {
		t.Fatalf("Route(effort-only override) = %+v, want mainTarget with high effort", got)
	}

	// Strict unconnected target fails closed.
	if _, err := router.Route(ctx, RouteRequest{Slot: setting.SlotHook, Fallback: mainTarget}); err == nil {
		t.Fatal("expected error for strict unconnected slot")
	}

	// Non-strict unconnected target falls back to mainTarget with FellBack=true
	// and applies DefaultLowestEffort on fallback.
	highMain := mainTarget
	highMain.ThinkingEffort = "high"
	got, err = router.Route(ctx, RouteRequest{Slot: setting.SlotSuggest, Fallback: highMain, DefaultLowestEffort: true})
	if err != nil {
		t.Fatalf("Route(non-strict unconnected) error = %v", err)
	}
	if !got.FellBack || !got.SameTarget(highMain) || got.FallbackReason == "" || got.ThinkingEffort != "low" {
		t.Fatalf("Route(non-strict unconnected) = %+v, want fallback with lowest effort", got)
	}

	// SameTarget distinguishes auth methods even when AuthMethod is only on Provider.Name(),
	// and rejects targets with empty provider identity.
	subTarget := ResolvedModel{Provider: subProv, ProviderID: vendor, ModelID: "shared-model"}
	apiTarget := ResolvedModel{Provider: apiProv, ProviderID: vendor, AuthMethod: AuthAPIKey, ModelID: "shared-model"}
	if subTarget.SameTarget(apiTarget) {
		t.Fatal("SameTarget must distinguish different auth methods inferred from Provider.Name()")
	}
	if (ResolvedModel{ModelID: "m"}).SameTarget(ResolvedModel{ModelID: "m"}) {
		t.Fatal("SameTarget must return false when ProviderID is empty")
	}
}
