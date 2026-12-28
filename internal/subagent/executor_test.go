package subagent

import (
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"

	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	infrashell "github.com/genai-io/san/internal/infra/shell"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	_ "github.com/genai-io/san/internal/tool/register" // registers built-in schemas used by tool.Set.Tools
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

// llm.ParseVendorModel gates "vendor/model" routing on registered providers, so
// the tests that exercise routing register the vendors they reference. (The app
// wires these via blank imports in cmd/san/main.go.)
func init() {
	llm.RegisterProviderDisplay(llm.DeepSeek, llm.ProviderDisplay{Name: "DeepSeek"})
	llm.RegisterProviderDisplay(llm.Anthropic, llm.ProviderDisplay{Name: "Anthropic"})
}

func TestPrepareRunConfigRespectsOverrides(t *testing.T) {
	executor := &Executor{parentModelID: "parent-model"}

	rc, err := executor.prepareRunConfig(context.Background(), tool.AgentExecRequest{
		Model:    "override-model",
		MaxSteps: 700,
		Mode:     "edit",
	})
	if err != nil {
		t.Fatalf("prepareRunConfig() error: %v", err)
	}

	if rc.displayName != "Agent" {
		t.Fatalf("expected mode-based display name, got %q", rc.displayName)
	}
	if rc.modelID != "override-model" {
		t.Fatalf("expected model override, got %q", rc.modelID)
	}
	if rc.maxSteps != 700 {
		t.Fatalf("expected max steps override, got %d", rc.maxSteps)
	}
	if rc.permMode != PermissionAcceptEdits {
		t.Fatalf("expected permission mode override, got %q", rc.permMode)
	}
	if rc.brief.Mode != string(PermissionAcceptEdits) {
		t.Fatalf("expected accept-edits mode in brief, got %q", rc.brief.Mode)
	}
}

func TestPrepareRunConfigHonorsSmallerStepBudget(t *testing.T) {
	executor := &Executor{parentModelID: "parent-model"}

	rc, err := executor.prepareRunConfig(context.Background(), tool.AgentExecRequest{
		MaxSteps: 20,
	})
	if err != nil {
		t.Fatalf("prepareRunConfig() error: %v", err)
	}

	if rc.maxSteps != 20 {
		t.Fatalf("expected explicit budget of 20, got %d", rc.maxSteps)
	}
}

func TestPrepareRunConfigHonorsAgentStepBudget(t *testing.T) {
	executor := &Executor{parentModelID: "parent-model"}
	rc, err := executor.prepareRunConfig(context.Background(), tool.AgentExecRequest{
		ResolvedAgentConfig: &AgentConfig{Name: "reviewer", MaxSteps: 10},
	})
	if err != nil || rc.maxSteps != 10 {
		t.Fatalf("configured budget ignored: config=%+v, err=%v", rc, err)
	}
}

func TestResolveModelUsesConfigBeforeParent(t *testing.T) {
	executor := &Executor{parentModelID: "parent-model"}
	ctx := context.Background()

	if _, got, _ := executor.resolveModel(ctx, "", ""); got != "parent-model" {
		t.Fatalf("empty config model = %q, want parent", got)
	}
	if _, got, _ := executor.resolveModel(ctx, "", "sonnet"); got != "claude-sonnet-4-6" {
		t.Fatalf("config model = %q, want sonnet alias", got)
	}
	if _, got, _ := executor.resolveModel(ctx, "", "inherit"); got != "parent-model" {
		t.Fatalf("inherit model = %q, want parent", got)
	}
	if _, got, _ := executor.resolveModel(ctx, "override-model", "sonnet"); got != "override-model" {
		t.Fatalf("request override = %q, want override", got)
	}
}

type stubProvider struct{}

func (stubProvider) Client(string, map[string]string) (*ai.Client, error) {
	return nil, errors.New("no client: this double never streams")
}
func (stubProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }
func (stubProvider) Name() string                                        { return "stub" }

// stubResolver records the vendor it was asked to resolve.
type stubResolver struct {
	provider llm.Provider
	vendor   llm.ProviderID
	auth     llm.AuthMethod
	modelID  string
	err      error
}

func (s *stubResolver) Resolve(_ context.Context, p llm.ProviderID, auth llm.AuthMethod, modelID string) (llm.Provider, error) {
	s.vendor = p
	s.auth = auth
	s.modelID = modelID
	return s.provider, s.err
}

func TestResolveModelRoutesQualifiedRefToResolver(t *testing.T) {
	stub := &stubResolver{provider: stubProvider{}}
	executor := &Executor{parentModelID: "parent-model", resolver: stub}

	_, modelID, err := executor.resolveModel(context.Background(), "deepseek/deepseek-v4", "")
	if err != nil {
		t.Fatalf("resolveModel() error: %v", err)
	}
	if stub.vendor != llm.DeepSeek {
		t.Fatalf("resolver vendor = %q, want %q", stub.vendor, llm.DeepSeek)
	}
	if modelID != "deepseek-v4" {
		t.Fatalf("modelID = %q, want deepseek-v4", modelID)
	}
}

func TestResolveModelRoutesAuthQualifiedRefToResolver(t *testing.T) {
	stub := &stubResolver{provider: stubProvider{}}
	executor := &Executor{parentModelID: "parent-model", resolver: stub}

	_, modelID, err := executor.resolveModel(context.Background(), "openai:subscription/gpt-5.3-codex", "")
	if err != nil {
		t.Fatalf("resolveModel() error: %v", err)
	}
	if stub.vendor != llm.OpenAI || stub.auth != llm.AuthSubscription || stub.modelID != "gpt-5.3-codex" {
		t.Fatalf("resolver got (%q, %q, %q), want (openai, subscription, gpt-5.3-codex)", stub.vendor, stub.auth, stub.modelID)
	}
	if modelID != "gpt-5.3-codex" {
		t.Fatalf("modelID = %q, want gpt-5.3-codex", modelID)
	}
}

type effortStubProvider struct {
	stubProvider
	efforts       []string
	defaultEffort string
}

func (p effortStubProvider) ThinkingEfforts(string) []string     { return p.efforts }
func (p effortStubProvider) DefaultThinkingEffort(string) string { return p.defaultEffort }

func TestResolveTargetWithModelResolverEffortAndStrict(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const vendor llm.ProviderID = "subagent-resolver-test"
	childProv := &effortStubProvider{
		stubProvider:  stubProvider{},
		efforts:       []string{"low", "medium", "high"},
		defaultEffort: "low",
	}
	llm.RegisterProviderDisplay(vendor, llm.ProviderDisplay{Name: "Subagent Test"})
	llm.Register(llm.Meta{Provider: vendor, AuthMethod: llm.AuthAPIKey}, func(context.Context) (llm.Provider, error) { return childProv, nil })
	t.Cleanup(func() { llm.Unregister(vendor, llm.AuthAPIKey) })

	store, err := llm.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(vendor, llm.AuthAPIKey); err != nil {
		t.Fatal(err)
	}

	parentProv := &effortStubProvider{
		efforts:       []string{"low", "medium", "high"},
		defaultEffort: "low",
	}
	cfg := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotSubagent: {Model: string(vendor) + ":api_key/worker-model", Effort: "low", Strict: true},
		},
	}
	e := &Executor{
		provider:      parentProv,
		parentModelID: "parent-model",
		modelRouter:   llm.NewRouter(store, func() *setting.Data { return cfg }),
	}

	// Default subagent inherits SlotSubagent model, effort, and strictness.
	got, err := e.resolveTarget(context.Background(), "", "", "", false)
	if err != nil {
		t.Fatalf("resolveTarget(default) error = %v", err)
	}
	if got.modelID != "worker-model" || got.effort != "low" || !got.strict {
		t.Fatalf("resolveTarget(default) = %+v, want (worker-model, low, true)", got)
	}

	// Reviewer agent specifying only effort="high" keeps SlotSubagent model at high effort.
	got, err = e.resolveTarget(context.Background(), "", "high", "", false)
	if err != nil {
		t.Fatalf("resolveTarget(effort-only) error = %v", err)
	}
	if got.modelID != "worker-model" || got.effort != "high" {
		t.Fatalf("resolveTarget(effort-only) = %+v, want (worker-model, high)", got)
	}

	// Explicit "inherit" with effort="high" runs parent model at high effort.
	got, err = e.resolveTarget(context.Background(), "inherit", "high", "", false)
	if err != nil {
		t.Fatalf("resolveTarget(inherit+high) error = %v", err)
	}
	if got.provider != parentProv || got.modelID != "parent-model" || got.effort != "high" {
		t.Fatalf("resolveTarget(inherit+high) = %+v", got)
	}

	// SetDefaultModel must not wipe SlotSubagent Effort/Strict when modelRouter is wired.
	e.SetDefaultModel(cfg.ResolveModelConfig(setting.SlotSubagent).Model)
	run, err := e.prepareRun(context.Background(), tool.AgentExecRequest{Prompt: "default worker"})
	if err != nil {
		t.Fatalf("prepareRun(default worker) error = %v", err)
	}
	if run.cfg.modelID != "worker-model" || run.cfg.effort != "low" || !run.cfg.strict {
		t.Fatalf("prepareRun(default worker) = (%q, %q, %v), want (worker-model, low, true)", run.cfg.modelID, run.cfg.effort, run.cfg.strict)
	}

	// Named AgentConfig.Effort survives AgentConfig.snapshot() through prepareRun.
	run, err = e.prepareRun(context.Background(), tool.AgentExecRequest{
		Prompt:              "review code",
		ResolvedAgentConfig: &AgentConfig{Name: "reviewer", Effort: "high"},
	})
	if err != nil {
		t.Fatalf("prepareRun(named effort) error = %v", err)
	}
	if run.cfg.effort != "high" {
		t.Fatalf("prepareRun(named effort) effort = %q, want high", run.cfg.effort)
	}
}

func TestResolveTargetAutoSelectedRoutesStrictlyAndLabelsSelected(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const vendor llm.ProviderID = "subagent-auto-select-test"
	childProv := &effortStubProvider{
		stubProvider:  stubProvider{},
		efforts:       []string{"low", "medium", "high"},
		defaultEffort: "medium",
	}
	llm.RegisterProviderDisplay(vendor, llm.ProviderDisplay{Name: "Auto Select Test"})
	llm.Register(llm.Meta{Provider: vendor, AuthMethod: llm.AuthAPIKey}, func(context.Context) (llm.Provider, error) { return childProv, nil })
	t.Cleanup(func() { llm.Unregister(vendor, llm.AuthAPIKey) })

	store, err := llm.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(vendor, llm.AuthAPIKey); err != nil {
		t.Fatal(err)
	}
	modelRef := string(vendor) + ":api_key/worker-pro"
	cfg := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotSubagent: {Model: setting.AutoRouteName},
		},
		Auto: []setting.AutoModelEntry{
			{Model: modelRef, Efforts: []string{"low", "high"}},
		},
	}
	e := &Executor{
		provider:      childProv,
		parentModelID: "parent-model",
		modelRouter:   llm.NewRouter(store, func() *setting.Data { return cfg }),
	}

	if !e.SupportsAutoModelSelection() {
		t.Fatal("expected SupportsAutoModelSelection() = true")
	}
	normModel, normEffort, err := e.ValidateAutoModelSelection("worker-pro", "high")
	if err != nil {
		t.Fatalf("ValidateAutoModelSelection error = %v", err)
	}
	if normModel != modelRef || normEffort != "high" {
		t.Fatalf("ValidateAutoModelSelection = (%q, %q), want (%q, high)", normModel, normEffort, modelRef)
	}

	run, err := e.prepareRun(context.Background(), tool.AgentExecRequest{
		Prompt:       "review patch",
		Model:        normModel,
		Effort:       normEffort,
		AutoSelected: true,
	})
	if err != nil {
		t.Fatalf("prepareRun(autoSelected) error = %v", err)
	}
	if run.cfg.modelID != "worker-pro" || run.cfg.effort != "high" || !run.cfg.strict {
		t.Fatalf("prepareRun(autoSelected) = (%q, %q, strict=%v), want (worker-pro, high, strict=true)", run.cfg.modelID, run.cfg.effort, run.cfg.strict)
	}
	if run.cfg.routeName != setting.AutoRouteName || run.cfg.routeReason != "selected" {
		t.Fatalf("prepareRun(autoSelected) route = (%q, %q), want (auto, selected)", run.cfg.routeName, run.cfg.routeReason)
	}
	if label := formatSubagentModelActivity(run.cfg); label != "Model: auto → worker-pro (high) · selected" {
		t.Fatalf("formatSubagentModelActivity = %q, want %q", label, "Model: auto → worker-pro (high) · selected")
	}

	// Omitting effort on a pool entry with restricted efforts defaults to the
	// lowest allowed effort and cannot be bypassed by custom agent config.Effort.
	cfg.Auto = []setting.AutoModelEntry{{Model: modelRef, Efforts: []string{"low"}}}
	normModel2, normEffort2, err := e.ValidateAutoModelSelection(modelRef, "")
	if err != nil || normEffort2 != "low" {
		t.Fatalf("ValidateAutoModelSelection(omit effort) = (%q, %q, %v), want (%q, low, nil)", normModel2, normEffort2, err, modelRef)
	}
	run2, err := e.prepareRun(context.Background(), tool.AgentExecRequest{
		Prompt:              "quick check",
		Model:               normModel2,
		Effort:              normEffort2,
		AutoSelected:        true,
		ResolvedAgentConfig: &AgentConfig{Name: "reviewer", Model: "inherit", Effort: "high"},
	})
	if err != nil {
		t.Fatalf("prepareRun(restricted effort omit) error = %v", err)
	}
	if run2.cfg.effort != "low" {
		t.Fatalf("prepareRun(restricted effort omit) effort = %q, want low", run2.cfg.effort)
	}
}

func TestResolveModelQualifiedRefWithoutResolverInheritsParent(t *testing.T) {
	executor := &Executor{parentModelID: "parent-model"} // no resolver wired

	provider, modelID, err := executor.resolveModel(context.Background(), "deepseek/deepseek-v4", "")
	if err != nil {
		t.Fatalf("resolveModel() error: %v", err)
	}
	if provider != executor.provider || modelID != executor.parentModelID {
		t.Fatalf("resolveModel() = (%v, %q), want parent (%v, %q)", provider, modelID, executor.provider, executor.parentModelID)
	}
}

func TestResolveModelResolverErrorInheritsParent(t *testing.T) {
	stub := &stubResolver{err: errors.New("provider \"deepseek\" is not connected")}
	executor := &Executor{parentModelID: "parent-model", resolver: stub}

	provider, modelID, err := executor.resolveModel(context.Background(), "deepseek/deepseek-v4", "")
	if err != nil {
		t.Fatalf("resolveModel() error: %v", err)
	}
	if provider != executor.provider || modelID != executor.parentModelID {
		t.Fatalf("resolveModel() = (%v, %q), want parent (%v, %q)", provider, modelID, executor.provider, executor.parentModelID)
	}
}

// A bare override goes to the parent provider as asked; a model it lacks is
// caught by the retry on the parent model, not checked up front.
func TestResolveModelBareOverridePassesThrough(t *testing.T) {
	executor := &Executor{provider: stubProvider{}, parentModelID: "gpt-5.6-sol"}

	_, modelID, err := executor.resolveModel(context.Background(), "haiku", "")
	if err != nil {
		t.Fatalf("resolveModel() error: %v", err)
	}
	if modelID != "claude-haiku-4-5" {
		t.Fatalf("resolveModel() model = %q, want the override to pass through", modelID)
	}
}

func TestParseVendorModel(t *testing.T) {
	tests := []struct {
		ref    string
		vendor llm.ProviderID
		model  string
		ok     bool
	}{
		{"deepseek/deepseek-v4", llm.DeepSeek, "deepseek-v4", true},
		{"anthropic/claude-opus-4-20250514", llm.Anthropic, "claude-opus-4-20250514", true},
		{"acme/some-model", "", "", false},        // unknown vendor -> treated as a bare model id
		{"xiaomi/mimo-v2-flash", "", "", false},   // mimo ships slash ids; "xiaomi" is not a vendor name
		{"opus", "", "", false},                   // alias, not a qualified ref
		{"claude-opus-4-20250514", "", "", false}, // bare model id, no slash
		{"deepseek/", "", "", false},              // empty model
		{"/deepseek-v4", "", "", false},           // empty vendor
	}
	for _, tt := range tests {
		vendor, model, ok := llm.ParseVendorModel(tt.ref)
		if ok != tt.ok || vendor != tt.vendor || model != tt.model {
			t.Fatalf("ParseVendorModel(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tt.ref, vendor, model, ok, tt.vendor, tt.model, tt.ok)
		}
	}
}

func TestShouldRetryWithParentModelOnlyForMissingDifferentModel(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		modelID     string
		parentModel string
		want        bool
	}{
		{name: "openai model not found", err: errors.New(`infer: POST "https://api.openai.com/v1/responses": 400 Bad Request {"code":"model_not_found"}`), modelID: "claude-sonnet-4-20250514", parentModel: "gpt-5.5", want: true},
		{name: "same model", err: errors.New("model_not_found"), modelID: "gpt-5.5", parentModel: "gpt-5.5", want: false},
		{name: "no parent", err: errors.New("model_not_found"), modelID: "missing-model", parentModel: "", want: false},
		{name: "other error", err: errors.New("authentication failed"), modelID: "missing-model", parentModel: "gpt-5.5", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRetryWithParentModel(tt.err, tt.modelID, tt.parentModel); got != tt.want {
				t.Fatalf("shouldRetryWithParentModel() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFormatSubagentModelActivity(t *testing.T) {
	if got := formatSubagentModelActivity(&runConfig{modelID: "claude-sonnet"}); got != "Model: claude-sonnet" {
		t.Fatalf("plain = %q", got)
	}
	if got := formatSubagentModelActivity(&runConfig{modelID: "gemini-4-neon", effort: "high", routeName: "auto", routeReason: "complex-task"}); got != "Model: auto → gemini-4-neon (high) · complex" {
		t.Fatalf("auto complex = %q", got)
	}
	if got := formatSubagentModelActivity(&runConfig{modelID: "gemini-2.5-flash", routeName: "auto", routeReason: "simple-task"}); got != "Model: auto → gemini-2.5-flash · fast" {
		t.Fatalf("auto simple = %q", got)
	}
	if got := formatSubagentModelActivity(&runConfig{modelID: "gpt-5.4", effort: "medium", routeName: "auto", routeReason: "standard"}); got != "Model: auto → gpt-5.4 (medium)" {
		t.Fatalf("auto standard = %q", got)
	}
}

func TestBuildUnfinishedAgentResultUsesPreparedRunMetadata(t *testing.T) {
	executor := &Executor{}
	run := &preparedRun{
		req: tool.AgentExecRequest{},
		cfg: &runConfig{
			config:      &AgentConfig{Name: "Scout"},
			displayName: "Scout",
			modelID:     "test-model",
		},
		startedAt: time.Now().Add(-time.Second),
		activity:  []string{"Read(main.go)"},
	}

	result := executor.buildUnfinishedAgentResult(run, &core.Result{
		Content:    "partial",
		Messages:   []core.Message{{Role: ai.RoleAssistant, Content: ai.TextContent("partial")}},
		Steps:      2,
		ToolUses:   1,
		StopReason: core.StopCanceled,
	})
	if result == nil {
		t.Fatal("expected cancelled result")
	}
	if result.AgentName != "Scout" {
		t.Fatalf("expected prepared display name, got %q", result.AgentName)
	}
	if result.Model != "test-model" {
		t.Fatalf("expected prepared model, got %q", result.Model)
	}
	if len(result.Activity) != 1 || result.Activity[0] != "Read(main.go)" {
		t.Fatalf("unexpected activity: %#v", result.Activity)
	}
	if result.Error != "agent cancelled" {
		t.Fatalf("unexpected error: %q", result.Error)
	}
}

func TestFormatToolActivityUsesReadableAgentLabel(t *testing.T) {
	got := formatToolActivity("Subagent", map[string]any{
		"name":        "custom-reviewer",
		"description": "HA code structure",
		"prompt":      "Inspect the codebase",
	})

	if got != "Agent - Custom Reviewer: HA code structure" {
		t.Fatalf("formatToolActivity() = %q, want %q", got, "Agent - Custom Reviewer: HA code structure")
	}
}

func TestFormatToolActivityPreservesLiteralSubagentName(t *testing.T) {
	got := formatToolActivity("Subagent", map[string]any{
		"name":        "subagent",
		"description": "update repo references",
	})

	if got != "Agent - Subagent: update repo references" {
		t.Fatalf("formatToolActivity() = %q, want %q", got, "Agent - Subagent: update repo references")
	}
}

func TestFormatToolActivityUsesOneDefaultAgentLabel(t *testing.T) {
	for _, tc := range []struct {
		agent string
		mode  string
		desc  string
		want  string
	}{
		{agent: "", mode: "explore", desc: "inspect repo", want: "Agent - Agent: inspect repo"},
		{agent: "", mode: "acceptEdits", desc: "update files", want: "Agent - Agent: update files"},
		{agent: "subagent", mode: "explore", desc: "inspect repo", want: "Agent - Subagent: inspect repo"},
		{agent: "explorer", mode: "acceptEdits", desc: "update files", want: "Agent - Explorer: update files"},
	} {
		got := formatToolActivity("Subagent", map[string]any{
			"name":        tc.agent,
			"description": tc.desc,
			"mode":        tc.mode,
		})
		if got != tc.want {
			t.Fatalf("formatToolActivity(mode=%s) = %q, want %q", tc.mode, got, tc.want)
		}
	}
}

func TestFormatToolActivityFallsBackToEmptyParensForUnmappedTool(t *testing.T) {
	got := formatToolActivity("CustomTool", map[string]any{
		"task_id": "task-123",
	})

	if got != "CustomTool()" {
		t.Fatalf("formatToolActivity() = %q, want %q", got, "CustomTool()")
	}

	for _, tc := range []struct {
		params map[string]any
		want   string
	}{
		{map[string]any{"select": []any{"WebSearch", "Cron"}}, "ToolSearch(WebSearch, Cron)"},
		{map[string]any{"query": "github pr"}, "ToolSearch(github pr)"},
		{map[string]any{"server": "github"}, "ToolSearch(server: github)"},
		{map[string]any{}, "ToolSearch()"},
	} {
		if got := formatToolActivity(tool.ToolToolSearch, tc.params); got != tc.want {
			t.Fatalf("formatToolActivity(ToolSearch, %v) = %q, want %q", tc.params, got, tc.want)
		}
	}
}

func TestSubagentHasGH(t *testing.T) {
	_, _ = infrashell.DefaultShell()
	if runtime.GOOS == "windows" {
		t.Setenv("PATHEXT", ".EXE")
	}
	shells := infrashell.Shells()
	if len(shells) == 0 {
		t.Skip("no shell available")
	}
	shellToolName := shells[0].Kind.ToolName()
	withShell := []core.ToolSchema{{Name: shellToolName}}
	noShell := []core.ToolSchema{{Name: tool.ToolRead}}

	emptyDir := t.TempDir()
	t.Setenv("PATH", emptyDir)
	if subagentHasGH(withShell, nil, PermissionBypass, true) {
		t.Fatal("expected subagentHasGH=false when gh is absent from PATH")
	}

	withGH := t.TempDir()
	ghName := "gh"
	if runtime.GOOS == "windows" {
		ghName += ".exe"
	}
	if err := os.WriteFile(filepath.Join(withGH, ghName), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", withGH)

	if subagentHasGH(noShell, nil, PermissionBypass, true) {
		t.Fatal("expected subagentHasGH=false when shell tool is absent")
	}
	if subagentHasGH(withShell, nil, PermissionExplore, true) {
		t.Fatal("expected subagentHasGH=false in Explore mode")
	}
	if subagentHasGH(withShell, nil, PermissionDontAsk, true) {
		t.Fatal("expected subagentHasGH=false in DontAsk mode without allow_tools")
	}
	if subagentHasGH(withShell, nil, PermissionDefault, false) {
		t.Fatal("expected subagentHasGH=false in headless Default mode without prompt or allow_tools")
	}
	if !subagentHasGH(withShell, nil, PermissionDefault, true) {
		t.Fatal("expected subagentHasGH=true in interactive Default mode")
	}
	if !subagentHasGH(withShell, nil, PermissionBypass, false) {
		t.Fatal("expected subagentHasGH=true in Bypass mode")
	}
	denyGH := &AgentConfig{DenyTools: ToolList{{Name: shellToolName, Pattern: "gh*"}}}
	if subagentHasGH(withShell, denyGH, PermissionBypass, true) {
		t.Fatal("expected subagentHasGH=false when gh is denied")
	}
	onlyGit := &AgentConfig{AllowTools: ToolList{{Name: shellToolName, Pattern: "git diff*"}}}
	if subagentHasGH(withShell, onlyGit, PermissionDefault, true) {
		t.Fatal("expected subagentHasGH=false when allow_tools restricts shell away from gh")
	}
	allowGH := &AgentConfig{AllowTools: ToolList{{Name: shellToolName, Pattern: "gh*"}}}
	if !subagentHasGH(withShell, allowGH, PermissionDontAsk, false) {
		t.Fatal("expected subagentHasGH=true when allow_tools explicitly allows gh")
	}
}

func TestBuildSystemPrompt_IncludesAdditionalInstructionsAndPreloadedSkills(t *testing.T) {
	prev := skill.DefaultIfInit()
	t.Cleanup(func() { skill.SetDefaultRegistry(prev) })

	tmpDir := t.TempDir()
	skillFile := filepath.Join(tmpDir, "SKILL.md")
	if err := os.WriteFile(skillFile, []byte(`---
name: commit
description: Write commit messages
---
Use conventional commits.
`), 0o644); err != nil {
		t.Fatalf("WriteFile(skill): %v", err)
	}

	userStore, err := skill.NewStore(filepath.Join(tmpDir, "user-skills.json"))
	if err != nil {
		t.Fatalf("NewStore(user): %v", err)
	}
	projectStore, err := skill.NewStore(filepath.Join(tmpDir, "project-skills.json"))
	if err != nil {
		t.Fatalf("NewStore(project): %v", err)
	}

	skill.SetDefaultRegistry(skill.NewRegistryForTest(map[string]*skill.Skill{
		"git:commit": {
			Name:      "commit",
			Namespace: "git",
			FilePath:  skillFile,
			SkillDir:  tmpDir,
			State:     skill.StateActive,
		},
	}, userStore, projectStore))

	executor := &Executor{}
	brief := executor.buildBrief(&AgentConfig{
		Name:         "Reviewer",
		Description:  "Reviews code changes.",
		SystemPrompt: "Prefer minimal, surgical fixes.",
		Skills:       []string{"git:commit"},
	}, PermissionDefault)

	if !strings.Contains(brief.CustomPrompt, "Prefer minimal, surgical fixes.") {
		t.Fatal("expected custom system prompt content in brief")
	}
	if !strings.Contains(brief.CustomPrompt, `<skill-invocation name="git:commit">`) {
		t.Fatal("expected preloaded skill invocation block in brief")
	}
	if !strings.Contains(brief.CustomPrompt, "Use conventional commits.") {
		t.Fatal("expected skill instructions in brief")
	}
}

func TestExploreBriefDescribesEffectiveReadOnlyBashConstraint(t *testing.T) {
	config := &AgentConfig{
		Name: "subagent",
		AllowTools: ToolList{
			{Name: "Read"},
			{Name: "Bash", Pattern: "git diff*"},
		},
	}
	constraints := effectiveToolConstraints(config, PermissionExplore, []core.ToolSchema{{Name: "Read"}, {Name: "Bash"}})

	if !slices.Contains(constraints, "Bash limited to commands classified as read-only") {
		t.Fatalf("tool constraints = %#v, want read-only Bash policy", constraints)
	}
	if slices.Contains(constraints, "Bash(git diff*)") {
		t.Fatalf("tool constraints should describe effective policy, got %#v", constraints)
	}
	if constraints := effectiveToolConstraints(config, PermissionExplore, []core.ToolSchema{{Name: "Read"}}); len(constraints) != 0 {
		t.Fatalf("constraints describe an unavailable shell: %#v", constraints)
	}
}

func TestSubagentPrefersReadWhenReadAndShellAreAvailable(t *testing.T) {
	schemas := filterSchemasForPermission(newAgentToolSet(nil, nil, nil, nil).Tools(), PermissionExplore, nil, false)
	brief := system.SubagentBrief{ToolGuidance: fileReadToolGuidance(schemas, PermissionExplore)}
	prompt := system.Build(core.ScopeSubagent, system.WithSubagentIdentity(brief)).Prompt()
	if !strings.Contains(prompt, "Use Read for file contents") || !strings.Contains(prompt, "avoid cat/head/tail/sed") {
		t.Fatalf("subagent prompt lacks file-read guidance:\n%s", prompt)
	}
}

func TestSubagentFileReadingGuidanceFollowsEffectiveTools(t *testing.T) {
	stubDir := t.TempDir()
	catStub := "cat"
	if runtime.GOOS == "windows" {
		catStub += ".exe"
		if pathext := os.Getenv("PATHEXT"); !strings.Contains(strings.ToUpper(pathext), ".EXE") {
			if pathext == "" {
				t.Setenv("PATHEXT", ".EXE")
			} else {
				t.Setenv("PATHEXT", ".EXE;"+pathext)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(stubDir, catStub), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pathEnv := stubDir
	if existing := os.Getenv("PATH"); existing != "" {
		pathEnv += string(os.PathListSeparator) + existing
	}
	t.Setenv("PATH", pathEnv)

	for _, tc := range []struct {
		name    string
		schemas []core.ToolSchema
		want    string
	}{
		{"read only", []core.ToolSchema{{Name: "Read"}}, "Use Read for file contents"},
		{"bash only", []core.ToolSchema{{Name: "Bash"}}, "cat path"},
		{"powershell only", []core.ToolSchema{{Name: "PowerShell"}}, "Get-Content path"},
		{"no file tools", nil, "Report the task as blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guide := fileReadToolGuidance(tc.schemas, PermissionExplore)
			if !strings.Contains(guide, tc.want) {
				t.Fatalf("guidance = %q, want %q", guide, tc.want)
			}
		})
	}
	for _, shell := range []struct{ name, command string }{
		{"Bash", "cat path"}, {"PowerShell", "Get-Content path"},
	} {
		guide := fileReadToolGuidance([]core.ToolSchema{{Name: shell.name}}, PermissionExplore)
		if !strings.Contains(guide, "interpreters") || strings.Contains(guide, "Use Read") {
			t.Fatalf("shell-only explore guidance = %q", guide)
		}
		allowed, reason := subagentPermissionFunc(PermissionExplore, nil, nil)(context.Background(), shell.name, map[string]any{"command": shell.command})
		if !allowed {
			t.Fatalf("suggested command %q is denied: %s", shell.command, reason)
		}
	}
	allowed, reason := subagentPermissionFunc(PermissionExplore, nil, nil)(context.Background(), tool.ToolBash, map[string]any{"command": "python3 -c 'print(1)'"})
	if allowed || !strings.Contains(reason, "interpreters") {
		t.Fatalf("explore interpreter permission = %v, %q", allowed, reason)
	}
}

func TestBashReadFallbackGuidanceAdaptsToAvailableCommands(t *testing.T) {
	has := func(cmds ...string) func(string) bool {
		return func(name string) bool {
			for _, cmd := range cmds {
				if cmd == name {
					return true
				}
			}
			return false
		}
	}

	withRG := bashReadFallbackGuidance(has("cat", "head", "rg", "grep"))
	if !strings.Contains(withRG, "cat path, head -n 100 path, or rg -n '^' path") {
		t.Fatalf("with rg = %q", withRG)
	}

	withGrepOnly := bashReadFallbackGuidance(has("cat", "head", "grep"))
	if !strings.Contains(withGrepOnly, "cat path, head -n 100 path, or grep -n '^' path") || strings.Contains(withGrepOnly, "rg -n") {
		t.Fatalf("with grep only = %q", withGrepOnly)
	}
	if allowed, reason := subagentPermissionFunc(PermissionExplore, nil, nil)(context.Background(), tool.ToolBash, map[string]any{"command": "grep -n '^' path"}); !allowed {
		t.Fatalf("explore denied fallback grep command: %s", reason)
	}

	catAndHead := bashReadFallbackGuidance(has("cat", "head"))
	if !strings.Contains(catAndHead, "cat path or head -n 100 path") || strings.Contains(catAndHead, "rg -n") || strings.Contains(catAndHead, "grep -n") {
		t.Fatalf("cat and head = %q", catAndHead)
	}

	minimal := bashReadFallbackGuidance(has())
	if minimal != "Read is unavailable. Read file contents with Bash, subject to the tool constraints." {
		t.Fatalf("minimal = %q", minimal)
	}
}

func TestSkillsDirectoryFollowsReachableTools(t *testing.T) {
	executor := &Executor{skillsPrompt: "- review: Review changes"}

	if got := executor.skillsDirectoryFor(&AgentConfig{AllowTools: nil}); got == "" {
		t.Fatal("nil AllowTools should expose the skills directory")
	}
	if got := executor.skillsDirectoryFor(&AgentConfig{AllowTools: ToolNames("Read", "Skill")}); got == "" {
		t.Fatal("Skill-capable agent should expose the skills directory")
	}
	if got := executor.skillsDirectoryFor(&AgentConfig{AllowTools: ToolNames("Read")}); got != "" {
		t.Fatalf("agent without the Skill tool should not expose skills, got %q", got)
	}
}

func TestCanEditWorkspace(t *testing.T) {
	cases := []struct {
		name      string
		mode      PermissionMode
		allow     ToolList
		canPrompt bool
		want      bool
	}{
		{"edit mode can edit", PermissionAcceptEdits, nil, false, true},
		{"bypass mode can edit", PermissionBypass, nil, false, true},
		{"explore mode is read-only", PermissionExplore, nil, false, false},
		{"default mode alone cannot edit", PermissionDefault, nil, false, false},
		{"default with read-only allow list cannot edit", PermissionDefault, ToolNames("Read", "Grep"), false, false},
		{"default with an edit tool in the allow list can edit", PermissionDefault, ToolNames("Read", "Edit"), false, true},
		{"interactive default can ask to edit", PermissionDefault, nil, true, true},
		{"interactive readonly cannot edit", PermissionExplore, nil, true, false},
		{"interactive whitelist stays readonly", PermissionDefault, ToolNames("Read"), true, false},
	}
	for _, tc := range cases {
		if got := canEditWorkspace(tc.mode, tc.allow, tc.canPrompt); got != tc.want {
			t.Errorf("%s: canEditWorkspace(%q, %v) = %v, want %v", tc.name, tc.mode, tc.allow.Names(), got, tc.want)
		}
	}
}

func TestExploreModeFiltersMutatingToolSchemas(t *testing.T) {
	schemas := []core.ToolSchema{
		{Name: "Read"},
		{Name: "Write"},
		{Name: "Bash"},
		{Name: "WebSearch"},
	}

	allowedBash := ToolList{{Name: "Bash", Pattern: "git diff*"}}

	got := filterSchemasForPermission(schemas, PermissionExplore, allowedBash, false)
	want := []core.ToolSchema{{Name: "Bash"}}
	if !slices.Equal(got, want) {
		t.Fatalf("filtered schemas = %+v, want %+v", got, want)
	}

	// Bash stays visible without an allow list: read-only invocations are
	// explore mode's search tool. Write is still filtered out.
	got = filterSchemasForPermission(schemas, PermissionExplore, nil, false)
	want = []core.ToolSchema{{Name: "Read"}, {Name: "Bash"}, {Name: "WebSearch"}}
	if !slices.Equal(got, want) {
		t.Fatalf("filtered schemas without git diff = %+v, want %+v", got, want)
	}

	// Explore remains read-only even when a custom definition over-requests
	// mutating schemas. Bash stays visible because each call is classified.
	overbroad := ToolNames("Read", "Write", "Edit", "Bash")
	got = filterSchemasForPermission(schemas, PermissionExplore, overbroad, false)
	want = []core.ToolSchema{{Name: "Read"}, {Name: "Bash"}}
	if !slices.Equal(got, want) {
		t.Fatalf("filtered overbroad explore schemas = %+v, want %+v", got, want)
	}

	got = filterSchemasForPermission(schemas, PermissionExplore, ToolNames("Write"), false)
	if len(got) != 0 {
		t.Fatalf("write-only explore schema = %+v, want none", got)
	}
}

func TestExploreModeAllowsOnlyGitDiffBash(t *testing.T) {
	check := subagentPermissionFunc(PermissionExplore, ToolList{{Name: "Bash", Pattern: "git diff*"}}, nil)
	for _, command := range []string{
		"git diff",
		"git diff --stat",
		"git diff --cached -- internal/subagent/executor.go",
	} {
		allow, reason := check(context.Background(), "Bash", map[string]any{"command": command})
		if !allow {
			t.Fatalf("Bash(%q) blocked: %s", command, reason)
		}
	}

	// Read-only bash bypasses the whitelist constraint like the dedicated
	// read-only tools do.
	allow, reason := check(context.Background(), "Bash", map[string]any{"command": "git status"})
	if !allow {
		t.Fatalf("read-only Bash(git status) blocked: %s", reason)
	}

	// Cases that should be blocked: mutating pattern mismatch, or a
	// confirmation-floor destructive suffix hidden in a compound command that
	// the greedy Bash(git diff*) pattern would otherwise match.
	blocked := []string{
		"git commit -m msg",                   // mutating, pattern mismatch
		"git diff && rm -rf /tmp/example",     // confirmation floor: destructive
		"git diff && git push --force origin", // confirmation floor: discards work
	}
	for _, command := range blocked {
		allow, _ := check(context.Background(), "Bash", map[string]any{"command": command})
		if allow {
			t.Fatalf("Bash(%q) allowed, want blocked", command)
		}
	}

	// Without any agent permission, read-only bash still passes; mutating
	// bash is denied by explore mode.
	unlisted := subagentPermissionFunc(PermissionExplore, nil, nil)
	allow, reason = unlisted(context.Background(), "Bash", map[string]any{"command": "git diff"})
	if !allow {
		t.Fatalf("read-only git diff blocked without agent permission: %s", reason)
	}
	allow, _ = unlisted(context.Background(), "Bash", map[string]any{"command": "go build ./..."})
	if allow {
		t.Fatal("mutating bash allowed in explore mode without agent permission")
	}
}

func TestExploreModeBlocksCompoundOutputRedirects(t *testing.T) {
	for _, allowTools := range []ToolList{nil, ToolNames("Bash")} {
		check := subagentPermissionFunc(PermissionExplore, allowTools, nil)
		for _, tc := range []struct {
			command string
			allowed bool
		}{
			{"{ cat example.go; } > review-copy.go", false},
			{"(cat example.go) >> review-copy.go", false},
			{"{ (cat example.go); } > review-copy.go", false},
			{"{ cat example.go; }", true},
			{"{ cat example.go; } > /dev/null", true},
		} {
			got, reason := check(context.Background(), tool.ToolBash, map[string]any{"command": tc.command})
			if got != tc.allowed {
				t.Fatalf("explore Bash(%q), allow_tools=%v: allowed=%v, want %v (reason=%q)", tc.command, allowTools, got, tc.allowed, reason)
			}
		}
	}
}

func TestExploreModeCannotElevateThroughAllowTools(t *testing.T) {
	cases := []struct {
		name    string
		allow   ToolList
		tool    string
		input   map[string]any
		allowed bool
	}{
		{name: "write", allow: ToolNames("Write"), tool: "Write", input: map[string]any{"file_path": "x", "content": "x"}},
		{name: "edit", allow: ToolNames("Edit"), tool: "Edit", input: map[string]any{"file_path": "x", "old_string": "a", "new_string": "b"}},
		{name: "bare bash touch", allow: ToolNames("Bash"), tool: "Bash", input: map[string]any{"command": "touch x"}},
		{name: "configured npm install", allow: ToolList{{Name: "Bash", Pattern: "npm install*"}}, tool: "Bash", input: map[string]any{"command": "npm install"}},
		{name: "git commit", allow: ToolNames("Bash"), tool: "Bash", input: map[string]any{"command": "git commit -m x"}},
		{name: "git diff output", allow: ToolNames("Bash"), tool: "Bash", input: map[string]any{"command": "git diff --output=/tmp/x"}},
		{name: "git diff", allow: ToolNames("Bash"), tool: "Bash", input: map[string]any{"command": "git diff"}, allowed: true},
		{name: "git status", allow: ToolNames("Bash"), tool: "Bash", input: map[string]any{"command": "git status"}, allowed: true},
		{name: "git show", allow: ToolNames("Bash"), tool: "Bash", input: map[string]any{"command": "git show HEAD"}, allowed: true},
		{name: "git log", allow: ToolNames("Bash"), tool: "Bash", input: map[string]any{"command": "git log --oneline"}, allowed: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := subagentPermissionFunc(PermissionExplore, tc.allow, nil)
			got, reason := check(context.Background(), tc.tool, tc.input)
			if got != tc.allowed {
				t.Fatalf("allow = %v, want %v (reason=%q)", got, tc.allowed, reason)
			}
		})
	}
}

func TestDefaultModeRestrictsConfiguredBash(t *testing.T) {
	check := subagentPermissionFunc(PermissionDefault, ToolList{{Name: "Bash", Pattern: "git diff*"}}, nil)
	allow, reason := check(context.Background(), "Bash", map[string]any{"command": "git diff --stat"})
	if !allow {
		t.Fatalf("configured Bash command blocked: %s", reason)
	}

	allow, _ = check(context.Background(), "Bash", map[string]any{"command": "npm install"})
	if allow {
		t.Fatal("unconfigured mutating Bash command allowed (allow_tools whitelist constraint)")
	}

	allow, reason = check(context.Background(), "Read", map[string]any{"file_path": "README.md"})
	if !allow {
		t.Fatalf("non-Bash default mode tool blocked: %s", reason)
	}
}

func TestDenyToolRulesMatchPatterns(t *testing.T) {
	check := subagentPermissionFunc(PermissionDefault, nil, ToolList{{Name: "Bash", Pattern: "git status"}})
	allow, _ := check(context.Background(), "Bash", map[string]any{"command": "git status"})
	if allow {
		t.Fatal("denied Bash command allowed")
	}

	allow, reason := check(context.Background(), "Bash", map[string]any{"command": "npm install"})
	// Default mode + no allow_tools -> mutating Bash would Prompt -> Deny in subagent.
	if allow {
		t.Fatalf("default-mode mutating Bash unexpectedly allowed without allow_tools: %s", reason)
	}
}

func TestExploreModeAllowsConfiguredBashPattern(t *testing.T) {
	check := subagentPermissionFunc(PermissionExplore, ToolList{{Name: "Bash", Pattern: "git show*"}}, nil)
	allow, reason := check(context.Background(), "Bash", map[string]any{"command": "git show --stat HEAD"})
	if !allow {
		t.Fatalf("configured bash command blocked: %s", reason)
	}

	allow, _ = check(context.Background(), "Bash", map[string]any{"command": "sed -i s/a/b/ config.yaml"})
	if allow {
		t.Fatal("unconfigured mutating bash command allowed")
	}
}

func TestAcceptEditsModeFiltersApprovalOnlyToolSchemas(t *testing.T) {
	schemas := []core.ToolSchema{
		{Name: "Read"},
		{Name: "Edit"},
		{Name: "Write"},
		{Name: "Bash"},
		{Name: "Subagent"},
	}

	// Bash stays visible (read-only invocations auto-permit). Agent never
	// reaches this filter for workers — it is parent-only at the tool.Set
	// level.
	got := filterSchemasForPermission(schemas, PermissionAcceptEdits, nil, false)
	want := []core.ToolSchema{{Name: "Read"}, {Name: "Edit"}, {Name: "Write"}, {Name: "Bash"}}
	if !slices.Equal(got, want) {
		t.Fatalf("filtered schemas = %+v, want %+v", got, want)
	}
}

func TestBypassModeAllowsEverything(t *testing.T) {
	check := subagentPermissionFunc(PermissionBypass, nil, nil)
	allow, _ := check(context.Background(), "Bash", map[string]any{"command": "git status"})
	if !allow {
		t.Fatal("bypass mode should allow Bash")
	}
	// Bypass skips both confirmation tiers. The circuit-breaker counterpart
	// (rm -rf ~ still denied) is pinned in TestPermissionScenarios.
	allow, reason := check(context.Background(), "Bash", map[string]any{"command": "git push --force origin main"})
	if !allow {
		t.Fatalf("bypass mode should allow work-discarding git: %s", reason)
	}
	allow, reason = check(context.Background(), "Bash", map[string]any{"command": "rm -rf /tmp/example"})
	if !allow {
		t.Fatalf("bypass mode should allow destructive bash on a subpath: %s", reason)
	}
	// Parent-only tools stay denied even in bypass mode — the agent model
	// is flat, and the gate backs up the schema-level exclusion.
	allow, _ = check(context.Background(), "Subagent", map[string]any{})
	if allow {
		t.Fatal("parent-only Agent should be denied for workers even in bypass mode")
	}
}

func TestNormalizePermissionModeDefaultsEmpty(t *testing.T) {
	if got := NormalizePermissionMode(""); got != PermissionDefault {
		t.Fatalf("normalize(empty) = %q, want %q", got, PermissionDefault)
	}
	if got := NormalizePermissionMode("  explore  "); got != PermissionExplore {
		t.Fatalf("normalize(\"  explore  \") = %q, want %q", got, PermissionExplore)
	}
}

func TestResolveAgentConfigUsesUnnamedAndNamedDefinitions(t *testing.T) {
	old := Default()
	SetDefaultRegistry(NewRegistry())
	t.Cleanup(func() { SetDefaultRegistry(old) })

	named := &AgentConfig{Name: "reviewer", Description: "Reviews changes", MaxSteps: 700}
	literalSubagent := &AgentConfig{Name: "subagent", Description: "User-defined subagent"}
	Default().Register(named)
	Default().Register(literalSubagent)

	unnamed, ok := resolveAgentConfigFrom(Default(), "")
	if !ok || unnamed.Name != "" {
		t.Fatalf("unnamed config = %#v, %v; want empty name", unnamed, ok)
	}
	resolved, ok := resolveAgentConfigFrom(Default(), "reviewer")
	if !ok || resolved != named {
		t.Fatalf("named config = %#v, %v; want registered config", resolved, ok)
	}
	resolved, ok = resolveAgentConfigFrom(Default(), "subagent")
	if !ok || resolved != literalSubagent {
		t.Fatalf("explicit subagent config = %#v, %v; want registered config", resolved, ok)
	}
	resolved, ok = resolveAgentConfigFrom(Default(), "missing")
	if !ok {
		t.Fatal("unknown agent name should resolve through the base template")
	}
	if resolved.Name != "missing" || !resolved.displayOnly {
		t.Fatalf("unknown agent config = %#v; want display-only name", resolved)
	}
	if resolved.SystemPrompt != "" || len(resolved.Skills) != 0 || resolved.AllowTools != nil || resolved.DenyTools != nil {
		t.Fatalf("display-only config inherited custom behavior: %#v", resolved)
	}
}

func TestResolveAgentConfigRejectsDisabledDefinition(t *testing.T) {
	old := Default()
	SetDefaultRegistry(NewRegistry())
	t.Cleanup(func() { SetDefaultRegistry(old) })

	registry := Default()
	registry.Register(&AgentConfig{Name: "reviewer"})
	if err := registry.InitStores(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetEnabled("reviewer", false, setting.ScopeProject); err != nil {
		t.Fatal(err)
	}
	if _, ok := resolveAgentConfigFrom(Default(), "reviewer"); ok {
		t.Fatal("disabled agent should not resolve")
	}
}

func TestSubagentToolSetOwnsFilterInputs(t *testing.T) {
	allow := []string{tool.ToolRead}
	disallow := []string{tool.ToolPeer}
	disabled := map[string]bool{tool.ToolWrite: true}
	set := newAgentToolSet(allow, disallow, disabled, nil)

	allow[0] = tool.ToolWrite
	disallow[0] = tool.ToolRead
	disabled[tool.ToolWrite] = false

	if len(set.Allow) != 1 || set.Allow[0] != tool.ToolRead {
		t.Fatalf("tool set retained caller-owned allow slice: %v", set.Allow)
	}
	if len(set.Disallow) != 1 || set.Disallow[0] != tool.ToolPeer {
		t.Fatalf("tool set retained caller-owned disallow slice: %v", set.Disallow)
	}
	if !set.Disabled[tool.ToolWrite] {
		t.Fatalf("tool set retained caller-owned disabled map: %v", set.Disabled)
	}
}

func TestSubagentToolSetInheritsDisabledTools(t *testing.T) {
	const disabledName = tool.ToolPeer

	disabled := map[string]bool{disabledName: true}
	set := newAgentToolSet(nil, nil, disabled, nil)
	// Mutating the caller's map after configuration must not alter the built set.
	disabled[disabledName] = false

	for _, schema := range set.Tools() {
		if schema.Name == disabledName {
			t.Fatalf("disabled %s remained in subagent tool schema", disabledName)
		}
	}
	if executor := tool.AdaptToolRegistry(set.Tools(), func() string { return "" }).Get(disabledName); executor != nil {
		t.Fatalf("disabled %s retained a subagent executor", disabledName)
	}
}

func TestSubagentToolSetExcludesParentOnlyPeer(t *testing.T) {
	set := newAgentToolSet(nil, nil, map[string]bool{tool.ToolPeer: false}, nil)
	for _, schema := range set.Tools() {
		if schema.Name == tool.ToolPeer {
			t.Fatalf("parent-only %s leaked into subagent tool schema", tool.ToolPeer)
		}
	}
	if executor := tool.AdaptToolRegistry(set.Tools(), func() string { return "" }).Get(tool.ToolPeer); executor != nil {
		t.Fatalf("parent-only %s leaked into subagent executor", tool.ToolPeer)
	}
}

func TestExecutorDisabledToolsCopiesInputAndSnapshot(t *testing.T) {
	executor := &Executor{}
	disabled := map[string]bool{"Write": true}
	executor.SetDisabledTools(disabled)
	disabled["Write"] = false

	snapshot := executor.disabledToolsSnapshot()
	if !snapshot["Write"] {
		t.Fatal("SetDisabledTools retained caller-owned map")
	}
	snapshot["Write"] = false
	if !executor.disabledToolsSnapshot()["Write"] {
		t.Fatal("disabledToolsSnapshot exposed executor-owned map")
	}
}

func TestExecutorUsesRegistryCapturedAtConstruction(t *testing.T) {
	old := Default()
	projectA := NewRegistry()
	projectA.Register(&AgentConfig{Name: "reviewer", Description: "Project A"})
	SetDefaultRegistry(projectA)
	t.Cleanup(func() { SetDefaultRegistry(old) })

	executor := NewExecutor(nil, "/project-a", "model", nil)
	projectB := NewRegistry()
	projectB.Register(&AgentConfig{Name: "reviewer", Description: "Project B"})
	SetDefaultRegistry(projectB)

	config, ok := executor.resolveAgentConfig("reviewer")
	if !ok || config.Description != "Project A" {
		t.Fatalf("executor resolved %#v, %v; want its captured Project A registry", config, ok)
	}
}

func TestRequestPermissionModeInheritanceAndNamedConfig(t *testing.T) {
	executor := &Executor{}
	executor.SetParentPermissionMode(func() PermissionMode { return PermissionBypass })

	if got := executor.requestPermissionMode(baseAgentConfig(), tool.AgentExecRequest{}); got != PermissionBypass {
		t.Fatalf("unnamed agent mode = %q, want inherited bypass", got)
	}
	displayOnly := displayOnlyAgentConfig("autopilot-suggestion")
	if got := executor.requestPermissionMode(displayOnly, tool.AgentExecRequest{Agent: "autopilot-suggestion"}); got != PermissionBypass {
		t.Fatalf("display-only agent mode = %q, want inherited bypass", got)
	}
	named := &AgentConfig{Name: "reviewer", PermissionMode: PermissionExplore}
	if got := executor.requestPermissionMode(named, tool.AgentExecRequest{Agent: "reviewer"}); got != PermissionExplore {
		t.Fatalf("named agent mode = %q, want configured explore", got)
	}
	if got := executor.requestPermissionMode(named, tool.AgentExecRequest{Agent: "reviewer", Mode: "edit"}); got != PermissionAcceptEdits {
		t.Fatalf("named edit override = %q, want acceptEdits", got)
	}
}

func TestValidateRequestRejectsInjectedBypassMode(t *testing.T) {
	executor := &Executor{}
	for _, mode := range []string{"bypass", "bypassPermissions", "acceptEdits", "readonly"} {
		if err := executor.validateRequest(tool.AgentExecRequest{Prompt: "task", Mode: mode}); err == nil {
			t.Fatalf("validateRequest(mode=%q) unexpectedly allowed non-schema mode", mode)
		}
	}
}

func TestParentPermissionModeGetterIsReadPerRequest(t *testing.T) {
	parent := PermissionDefault
	executor := &Executor{}
	executor.SetParentPermissionMode(func() PermissionMode { return parent })
	config := baseAgentConfig()

	if got := executor.requestPermissionMode(config, tool.AgentExecRequest{Mode: "default"}); got != PermissionDefault {
		t.Fatalf("initial inherited mode = %q, want default", got)
	}
	parent = PermissionBypass
	if got := executor.requestPermissionMode(config, tool.AgentExecRequest{Mode: "default"}); got != PermissionBypass {
		t.Fatalf("updated inherited mode = %q, want bypass", got)
	}
	if got := executor.requestPermissionMode(config, tool.AgentExecRequest{Mode: "explore"}); got != PermissionExplore {
		t.Fatalf("explicit explore mode = %q, want read-only ceiling", got)
	}
}

func TestUnnamedAgentUses500Steps(t *testing.T) {
	config, ok := resolveAgentConfigFrom(Default(), "")
	if !ok {
		t.Fatal("unnamed agent config not found")
	}
	if config.Name != "" {
		t.Fatalf("unnamed agent name = %q, want empty", config.Name)
	}
	if config.MaxSteps != defaultMaxSteps {
		t.Fatalf("unnamed agent max steps = %d, want %d", config.MaxSteps, defaultMaxSteps)
	}
	if configs := NewRegistry().ListConfigs(); len(configs) != 0 {
		t.Fatalf("registry should have no built-in agent definitions, got %+v", configs)
	}
}

func TestPersistSubagentSessionUsesSessionStore(t *testing.T) {
	store, parent := continuationSessions(t, "parent-1")
	cwd := t.TempDir()
	driver := aitest.New(aitest.Says("hello"))
	executor := NewExecutor(continuationProvider{driver}, cwd, "test-model", nil)
	bindContinuationSessions(t, executor, store, parent)
	result, err := executor.Run(context.Background(), tool.AgentExecRequest{Prompt: "Inspect code", ParentToolCallID: "inspect-call"})
	if err != nil || result == nil || !result.Success {
		t.Fatalf("execution: %+v, %v", result, err)
	}
	t.Cleanup(func() { task.Default().Remove(result.Identity.ID) })
	if result.AgentID == "" || result.Identity.SessionID != result.AgentID {
		t.Fatalf("missing persisted session identity: %+v", result)
	}
	projection, err := store.Read(context.Background(), result.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	identity := projection.Identity()
	if identity.Parent == nil || identity.Parent.Session != parent.ID() || identity.Parent.CallID != "inspect-call" || identity.InitialCWD != cwd {
		t.Fatalf("unexpected native identity: %+v", identity)
	}
	config := projection.Config()
	if config.Model == nil || *config.Model != "test-model" {
		t.Fatalf("unexpected native model: %+v", config)
	}
	var user, assistant bool
	for _, message := range projection.Messages() {
		user = user || message.Role == ai.RoleUser && message.Text() == "Inspect code"
		assistant = assistant || message.Role == ai.RoleAssistant && message.Text() == "hello"
	}
	if !user || !assistant {
		t.Fatalf("native conversation not persisted: %+v", projection.Messages())
	}
	// The returned ID must reopen the real committed writer, not a synthetic path.
	child, err := store.Open(context.Background(), result.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if _, err := os.Stat(child.Path()); err != nil {
		t.Fatalf("native transcript is unavailable: %v", err)
	}
}

// TestBuildUnfinishedAgentResultPreservesFailedRun checks that an inference
// failure retains partial output and its underlying error for task inspection.
// Native transcript durability is covered by the session-backed execution tests.
func TestBuildUnfinishedAgentResultPreservesFailedRun(t *testing.T) {
	executor := &Executor{}
	run := &preparedRun{
		req:       tool.AgentExecRequest{},
		cfg:       &runConfig{config: &AgentConfig{Name: "Scout"}, displayName: "Scout", modelID: "test-model"},
		startedAt: time.Now().Add(-time.Second),
	}

	result := executor.buildUnfinishedAgentResult(run, &core.Result{
		Content:    "partial",
		Messages:   []core.Message{{Role: ai.RoleAssistant, Content: ai.TextContent("partial")}},
		Steps:      8,
		StopReason: core.StopError,
		StopDetail: "provider unavailable",
	})
	if result == nil {
		t.Fatal("a failed run must still be preserved, or its transcript is never persisted")
	}
	if result.Success {
		t.Error("Success = true, want false")
	}
	if result.Error != "provider unavailable" {
		t.Errorf("Error = %q, want the underlying failure", result.Error)
	}
	if result.Content != "partial" {
		t.Errorf("Content = %q, want the partial output", result.Content)
	}
	if result.StepCount != 8 {
		t.Errorf("StepCount = %d, want 8", result.StepCount)
	}
}

// A normally-completed run is not "unfinished" — it goes through
// buildAgentResult instead, so this guard must keep rejecting it.
func TestBuildUnfinishedAgentResultRejectsCompletedRun(t *testing.T) {
	executor := &Executor{}
	run := &preparedRun{
		req:       tool.AgentExecRequest{},
		cfg:       &runConfig{config: &AgentConfig{Name: "Scout"}, displayName: "Scout", modelID: "test-model"},
		startedAt: time.Now(),
	}

	if got := executor.buildUnfinishedAgentResult(run, &core.Result{StopReason: core.StopEndTurn}); got != nil {
		t.Fatalf("completed run treated as unfinished: %#v", got)
	}
	if got := executor.buildUnfinishedAgentResult(run, nil); got != nil {
		t.Fatalf("nil Result treated as unfinished: %#v", got)
	}
}

// Every mode a session can be in maps to the subagent mode that keeps its
// posture, and back again through operationMode.
func TestInheritedPermissionModeRoundTripsSessionModes(t *testing.T) {
	cases := map[setting.OperationMode]setting.OperationMode{
		setting.ModeNormal:            setting.ModeNormal,
		setting.ModeAutoAccept:        setting.ModeAutoAccept,
		setting.ModeAutoPilot:         setting.ModeAutoAccept,
		setting.ModeBypassPermissions: setting.ModeBypassPermissions,
		setting.ModeDontAsk:           setting.ModeDontAsk,
		setting.ModeReadOnly:          setting.ModeReadOnly,
	}
	for session, want := range cases {
		if got := operationMode(InheritedPermissionMode(session)); got != want {
			t.Errorf("session %v: subagent runs as %v, want %v", session, got, want)
		}
	}
}

// formatToolActivity creates an activity line for a tool call in ToolName(args) format.
func formatToolActivity(toolName string, params map[string]any) string {
	return formatToolActivityLimit(toolName, params, 60)
}

// subagentPermissionFunc returns the subagent permission gate. The pipeline
// matches docs/concepts/permission-model.md: deny_tools, circuit breaker,
// confirmation tiers, allow_tools, mode default. Ordinary Prompt decisions use
// the configured UI responder, or fail closed when none is available. bypassPermissions skips the
// confirmation tiers — only the root/home-removal circuit breaker holds in
// every mode.
//
// Both Agent and Peer are parent-only tools and never exposed to
// workers: subagents cannot spawn child agents or message peer sessions/Desk;
// they return their findings to the parent on completion.
func subagentPermissionFunc(mode PermissionMode, allowRules, denyRules ToolList) perm.PermissionFunc {
	return subagentPermissionFuncWithPrompt(mode, allowRules, denyRules, nil)
}

func ToolNames(names ...string) ToolList {
	tools := make(ToolList, 0, len(names))
	for _, name := range names {
		tools = append(tools, ToolRule{Name: name})
	}
	return tools
}
