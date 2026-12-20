package hook

import (
	"context"
	"testing"

	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

type hookTestProvider struct {
	name      string
	driver    *aitest.Driver
	lastModel string
}

func (p *hookTestProvider) Name() string { return p.name }
func (p *hookTestProvider) ListModels(context.Context) ([]llm.ModelInfo, error) {
	return nil, nil
}
func (p *hookTestProvider) Client(modelID string, _ map[string]string) (*ai.Client, error) {
	p.lastModel = modelID
	return p.driver.Client(), nil
}

func TestCompleterResolvesHookSlotAndCrossAuthModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const vendor llm.ProviderID = "hook-bind-test"
	apiProv := &hookTestProvider{
		name:   string(vendor) + ":" + string(llm.AuthAPIKey),
		driver: aitest.New(aitest.Says(`{"ok":true}`)),
	}
	subProv := &hookTestProvider{
		name:   string(vendor) + ":" + string(llm.AuthSubscription),
		driver: aitest.New(aitest.Says(`{"ok":true}`)),
	}
	mainProv := &hookTestProvider{
		name:   "main:api_key",
		driver: aitest.New(aitest.Says(`{"ok":true}`)),
	}
	llm.RegisterProviderDisplay(vendor, llm.ProviderDisplay{Name: "Hook Test"})
	llm.Register(llm.Meta{Provider: vendor, AuthMethod: llm.AuthAPIKey}, func(context.Context) (llm.Provider, error) { return apiProv, nil })
	llm.Register(llm.Meta{Provider: vendor, AuthMethod: llm.AuthSubscription}, func(context.Context) (llm.Provider, error) { return subProv, nil })
	t.Cleanup(func() {
		llm.Unregister(vendor, llm.AuthAPIKey)
		llm.Unregister(vendor, llm.AuthSubscription)
	})

	store, err := llm.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(vendor, llm.AuthAPIKey); err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(vendor, llm.AuthSubscription); err != nil {
		t.Fatal(err)
	}

	settings := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotUtilityHook: {Model: string(vendor) + ":api_key/slot-hook-model"},
		},
	}
	resolver := llm.NewResolver(store, func() *setting.Data { return settings })

	sessStore := session.OpenMemoryStore("hook-test", t.TempDir(), t.TempDir())
	t.Cleanup(func() { _ = sessStore.Close() })
	owner, err := sessStore.Create(context.Background(), session.CreateOptions{InitialCWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })

	completer := Completer(mainProv, "main-model", owner, resolver)

	// 1. Default model (matches session defaultModel) resolves through settings.models["utility.hook"].
	res, err := completer(context.Background(), "sys", "user", "main-model")
	if err != nil {
		t.Fatalf("Completer(default) error = %v", err)
	}
	if err := res.Finish(context.Background(), hook.HookFiredAudit{Source: "test-hook", Event: "PreToolUse", Outcome: session.HookRan}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if apiProv.lastModel != "slot-hook-model" {
		t.Fatalf("apiProv.lastModel = %q, want slot-hook-model", apiProv.lastModel)
	}

	// 2. Explicit hook cmd.Model with provider:auth/model overrides slot and routes to subscription auth.
	res, err = completer(context.Background(), "sys", "user", string(vendor)+":subscription/explicit-hook-model")
	if err != nil {
		t.Fatalf("Completer(explicit) error = %v", err)
	}
	if err := res.Finish(context.Background(), hook.HookFiredAudit{Source: "test-hook", Event: "PreToolUse", Outcome: session.HookRan}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if subProv.lastModel != "explicit-hook-model" {
		t.Fatalf("subProv.lastModel = %q, want explicit-hook-model", subProv.lastModel)
	}
	if mainProv.lastModel != "" {
		t.Fatalf("mainProv should not have been called, got %q", mainProv.lastModel)
	}

	// 3. Explicit hook cmd.Model = "inherit" bypasses utility.hook and uses mainProv.
	res, err = completer(context.Background(), "sys", "user", "inherit")
	if err != nil {
		t.Fatalf("Completer(inherit) error = %v", err)
	}
	if err := res.Finish(context.Background(), hook.HookFiredAudit{Source: "test-hook", Event: "PreToolUse", Outcome: session.HookRan}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if mainProv.lastModel != "main-model" {
		t.Fatalf("mainProv.lastModel = %q, want main-model", mainProv.lastModel)
	}
}
