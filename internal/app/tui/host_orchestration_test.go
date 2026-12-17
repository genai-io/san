package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go/term"
)

func TestOperationModeSwitchAndResumeEscalationGuard(t *testing.T) {
	h, ht := newTestHost(t, 100, 30)

	h.CycleOperationMode()
	h.Engine().RenderNow()
	if !h.modeHintAt.IsZero() {
		t.Fatalf("CycleOperationMode should clear startup mode hint, got %v", h.modeHintAt)
	}
	if screen := strings.Join(ht.ScreenLines(), "\n"); strings.Contains(screen, "shift+tab to cycle") {
		t.Fatalf("expected no redundant shift+tab hint after cycling mode:\n%s", screen)
	}

	editArgs := map[string]any{"file_path": filepath.Join(h.cwd, "file.go")}
	bashArgs := map[string]any{"command": "python script.py"}
	data := setting.NewData()

	// Both Accept Edits and Autopilot must auto-approve edits and writes by mode.
	h.applyOperationMode(setting.ModeAutoAccept)
	if snap := h.sessionPerms.Snapshot(); snap.Mode != setting.ModeAutoAccept || snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("ModeAutoAccept snapshot = %+v, want ModeAutoAccept without session blanket flags", snap)
	}
	if d := data.HasPermissionToUseTool("Edit", editArgs, h.sessionPerms); d.Behavior != perm.Permit || d.By != "mode" || d.Scope != "" {
		t.Fatalf("Edit under ModeAutoAccept = %+v, want Permit by mode", d)
	}
	h.applyOperationMode(setting.ModeAutoPilot)
	if snap := h.sessionPerms.Snapshot(); snap.Mode != setting.ModeAutoPilot || snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("ModeAutoPilot snapshot = %+v, want ModeAutoPilot without session blanket flags", snap)
	}
	if d := data.HasPermissionToUseTool("Write", editArgs, h.sessionPerms); d.Behavior != perm.Permit || d.By != "mode" || d.Scope != "" {
		t.Fatalf("Write under ModeAutoPilot = %+v, want Permit by mode", d)
	}
	// YOLO (bypass) must preserve ModeBypassPermissions.
	h.applyOperationMode(setting.ModeBypassPermissions)
	if snap := h.sessionPerms.Snapshot(); snap.Mode != setting.ModeBypassPermissions || snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("ModeBypassPermissions must preserve bypass mode and clear allowances: %+v", snap)
	}
	if d := data.HasPermissionToUseTool("Bash", bashArgs, h.sessionPerms); d.Behavior != perm.Permit || d.By != "mode" || d.Scope != "" {
		t.Fatalf("Bash under ModeBypassPermissions = %+v, want Permit by mode", d)
	}
	h.applyOperationMode(setting.ModeNormal)
	if snap := h.sessionPerms.Snapshot(); snap.Mode != setting.ModeNormal || snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("ModeNormal must set normal mode and clear allowances: %+v", snap)
	}
	if d := data.HasPermissionToUseTool("Edit", editArgs, h.sessionPerms); d.Behavior != perm.Prompt {
		t.Fatalf("Edit under ModeNormal = %+v, want Prompt", d)
	}

	// Resuming a session recorded in YOLO or dontAsk must never escalate a normal launch.
	if got := resumeOperationMode(setting.ModeBypassPermissions.PersistenceName(), setting.ModeNormal); got != setting.ModeNormal {
		t.Fatalf("resumeOperationMode(bypass, normal) = %v, want ModeNormal", got)
	}
	if got := resumeOperationMode(setting.ModeDontAsk.PersistenceName(), setting.ModeNormal); got != setting.ModeNormal {
		t.Fatalf("resumeOperationMode(dontAsk, normal) = %v, want ModeNormal", got)
	}
	if got := resumeOperationMode(setting.ModeAutoPilot.PersistenceName(), setting.ModeNormal); got != setting.ModeAutoPilot {
		t.Fatalf("resumeOperationMode(autopilot, normal) = %v, want ModeAutoPilot", got)
	}
	if got := resumeOperationMode("", setting.ModeBypassPermissions); got != setting.ModeBypassPermissions {
		t.Fatalf("resumeOperationMode('', bypass) = %v, want startup ModeBypassPermissions", got)
	}
}

func TestSessionResetAndForkIsolatePermissionsFileViewsAndCompaction(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)

	h.sessionPerms.AllowTool("Bash")
	origFileViews := h.fileViews
	canceled := false
	h.compacting = true
	h.compactCancel = func() { canceled = true }

	h.resetConversation()
	if !canceled || h.compacting {
		t.Fatal("resetConversation must cancel in-flight compaction")
	}
	if snap := h.sessionPerms.Snapshot(); snap.AllowedTools["Bash"] {
		t.Fatal("resetConversation leaked session-scoped Bash permission")
	}
	if h.fileViews == origFileViews {
		t.Fatal("resetConversation must replace fileViews for session isolation")
	}

	h.sessionPerms.AllowTool("Bash")
	beforeForkViews := h.fileViews
	h.forkCurrentSession()
	if snap := h.sessionPerms.Snapshot(); snap.AllowedTools["Bash"] {
		t.Fatal("forkCurrentSession leaked session-scoped Bash permission")
	}
	if h.fileViews == beforeForkViews {
		t.Fatal("forkCurrentSession must replace fileViews for session isolation")
	}
}

func TestSubmitDuringCompactionQueuesPromptInsteadOfDispatching(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)

	h.compacting = true
	h.Submit("follow up after compact")
	if len(h.pendingQueue) != 1 || h.pendingQueue[0] != "follow up after compact" {
		t.Fatalf("pendingQueue = %v, want prompt queued during compaction", h.pendingQueue)
	}
}

func TestCtrlCClosesActiveOverlayWithoutClearingComposer(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)

	h.layout.Composer.SetText("unsent draft")
	panel := overlay.NewListPanel(nil, overlay.ListPanelOptions{Title: "Test"})
	h.showWideCard(panel)
	if h.activeOverlay == nil {
		t.Fatal("expected active overlay")
	}

	handled := h.handleGlobalKey(term.KeyEvent{Rune: 'c', Mod: term.ModCtrl})
	if !handled {
		t.Fatal("expected Ctrl+C handled while overlay open")
	}
	if h.activeOverlay != nil {
		t.Fatal("expected Ctrl+C to dismiss active overlay")
	}
	if got := h.layout.Composer.Text(); got != "unsent draft" {
		t.Fatalf("Ctrl+C bled past overlay and cleared composer: got %q", got)
	}
}

func TestFormatExitHintRequiresPersistedSessionFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	store, err := session.OpenStore(context.Background(), cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// A session whose transcript file is not on disk (e.g. --no-session) must not emit a resume hint.
	draft, err := store.NewDraft(context.Background(), session.CreateOptions{ID: "ephemeral-1", InitialCWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	defer draft.Close()
	if got := formatExitHint(draft, cwd); got != "" {
		t.Fatalf("empty draft session emitted exit hint: %q", got)
	}

	// Persisted session with messages emits resume command; removing the file suppresses it.
	persisted, err := store.Create(context.Background(), session.CreateOptions{ID: "saved-1", InitialCWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	defer persisted.Close()
	msg := ai.UserMessage("hello")
	msg.ID = "msg-1"
	if err := persisted.AcceptInput(context.Background(), msg, nil); err != nil {
		t.Fatal(err)
	}
	if err := persisted.Save(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := formatExitHint(persisted, cwd); !strings.Contains(got, "san -r saved-1") {
		t.Fatalf("persisted session exit hint = %q, want san -r saved-1", got)
	}
	if err := os.Remove(persisted.Path()); err != nil {
		t.Fatal(err)
	}
	if got := formatExitHint(persisted, cwd); got != "" {
		t.Fatalf("missing transcript file still emitted exit hint: %q", got)
	}
}

func TestAsyncHookCallbackPreservesBackgroundHookContextBlock(t *testing.T) {
	ctxBlock := formatAsyncHookContinuationContext(hook.AsyncHookResult{
		Event:      hook.PostToolUse,
		HookType:   "command",
		HookSource: "project",
		HookName:   "policy-guard",
	}, "unsafe command")
	if !strings.Contains(ctxBlock, "<background-hook-result>") || !strings.Contains(ctxBlock, "policy-guard") || !strings.Contains(ctxBlock, "unsafe command") {
		t.Fatalf("unexpected async hook context block:\n%s", ctxBlock)
	}
}

func TestDetectThinkingKeywordsUpgradesOnlyAndRestoresAfterTurn(t *testing.T) {
	h, ht := newTestHost(t, 100, 30)
	cwd := t.TempDir()
	store, err := llm.NewStoreForCwd(cwd)
	if err != nil {
		t.Fatalf("NewStoreForCwd: %v", err)
	}
	const pid llm.ProviderID = "testprov"
	if err := store.Connect(pid, llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := store.CacheModels(pid, llm.AuthAPIKey, []llm.ModelInfo{
		{
			ID:        "think-model",
			Reasoning: &llm.ReasoningCapability{SupportedEfforts: []string{"low", "medium", "high"}, DefaultEffort: "low"},
		},
	}); err != nil {
		t.Fatalf("CacheModels: %v", err)
	}
	h.store = store
	h.provider = stubProvider{name: string(pid)}
	h.currentModel = &llm.CurrentModelInfo{Provider: pid, AuthMethod: llm.AuthAPIKey, ModelID: "think-model"}
	h.thinkingEffort = "low"

	// Keyword raises effort for the turn and restores afterward.
	h.detectThinkingKeywords("please think carefully about this")
	if h.thinkingEffort != "medium" {
		t.Fatalf("thinkingEffort after think carefully = %q, want medium", h.thinkingEffort)
	}
	h.restoreThinkingKeywordOverride()
	if h.thinkingEffort != "low" {
		t.Fatalf("thinkingEffort after restore = %q, want low", h.thinkingEffort)
	}

	// Higher user effort must never be downgraded by a lower keyword tier.
	h.applyThinkingEffort("high", true)
	h.detectThinkingKeywords("think carefully about this")
	if h.thinkingEffort != "high" {
		t.Fatalf("thinkingEffort downgraded to %q, want high", h.thinkingEffort)
	}

	// Explicit user change during a keyword-bumped turn supersedes the restore.
	h.applyThinkingEffort("low", true)
	h.detectThinkingKeywords("ultrathink this problem")
	if h.thinkingEffort != "high" {
		t.Fatalf("thinkingEffort after ultrathink = %q, want high", h.thinkingEffort)
	}
	h.applyThinkingEffort("medium", true)
	h.restoreThinkingKeywordOverride()
	if h.thinkingEffort != "medium" {
		t.Fatalf("explicit thinking effort was clobbered by restore: got %q, want medium", h.thinkingEffort)
	}

	// Saved per-model preference is restored when h.thinkingEffort is unset,
	// respected by keyword detection (no downgrade), and cycled from on Ctrl+T.
	if err := store.SetThinkingEffort("think-model", "high"); err != nil {
		t.Fatalf("SetThinkingEffort: %v", err)
	}
	h.thinkingEffort = ""
	if got := h.effectiveThinkingEffort(); got != "high" {
		t.Fatalf("effectiveThinkingEffort() = %q, want saved high", got)
	}
	h.detectThinkingKeywords("think carefully about this")
	if got := h.effectiveThinkingEffort(); got != "high" || h.thinkingKeywordActive {
		t.Fatalf("saved high downgraded by lower keyword: effective=%q keywordActive=%v", got, h.thinkingKeywordActive)
	}
	h.CycleThinkingEffort()
	if h.thinkingEffort != "low" {
		t.Fatalf("CycleThinkingEffort from saved high = %q, want low", h.thinkingEffort)
	}
	h.Engine().RenderNow()
	if h.toastText != "" {
		t.Fatalf("CycleThinkingEffort set redundant toast %q", h.toastText)
	}
	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "think-model (low)") {
		t.Fatalf("expected status bar to show think-model (low):\n%s", screen)
	}
	if strings.Contains(screen, "Thinking:") || strings.Contains(screen, "Thinking effort") {
		t.Fatalf("expected no redundant thinking toast or notice:\n%s", screen)
	}

	h.handleThinkCommand("high")
	if h.thinkingEffort != "high" {
		t.Fatalf("handleThinkCommand(high) = %q, want high", h.thinkingEffort)
	}
	h.handleThinkCommand("")
	if h.thinkingEffort != "low" {
		t.Fatalf("handleThinkCommand('') = %q, want low", h.thinkingEffort)
	}
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if strings.Contains(screen, "Thinking:") || strings.Contains(screen, "Thinking effort") {
		t.Fatalf("expected /think to update status bar without redundant notices:\n%s", screen)
	}

	// Catalog refresh syncs h.thinkingEffort when unset.
	if err := store.SetThinkingEffort("think-model", "medium"); err != nil {
		t.Fatalf("SetThinkingEffort: %v", err)
	}
	h.thinkingEffort = ""
	h.syncEffectiveThinkingEffort()
	if h.thinkingEffort != "medium" {
		t.Fatalf("syncEffectiveThinkingEffort() = %q, want medium", h.thinkingEffort)
	}
}

func TestSubmitAndInterruptDuringBranchSummary(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)

	canceled := false
	h.branchSummarizing = true
	h.branchSummarizeCancel = func() { canceled = true }

	h.Submit("queued during branch summary")
	if len(h.pendingQueue) != 1 || h.pendingQueue[0] != "queued during branch summary" {
		t.Fatalf("pendingQueue = %v, want prompt queued during branch summary", h.pendingQueue)
	}
	if h.drainIdleQueues() {
		t.Fatal("drainIdleQueues must not drain while branch summary is in flight")
	}

	h.Interrupt()
	if !canceled || h.branchSummarizing {
		t.Fatalf("Interrupt must cancel in-flight branch summary (canceled=%v summarizing=%v)", canceled, h.branchSummarizing)
	}
}

func TestParseMarketplaceSourceResolvesAgainstHostCWD(t *testing.T) {
	cwd := t.TempDir()
	parent := filepath.Dir(cwd)

	id, norm, _, err := parseMarketplaceSource(cwd, "./local-mkt", "")
	if err != nil {
		t.Fatalf("parseMarketplaceSource(./local-mkt): %v", err)
	}
	wantRel := filepath.Join(cwd, "local-mkt")
	if id != "local-mkt" || norm != wantRel {
		t.Fatalf("got (%q, %q), want (%q, %q)", id, norm, "local-mkt", wantRel)
	}

	id, norm, _, err = parseMarketplaceSource(cwd, "../sibling-mkt", "custom")
	if err != nil {
		t.Fatalf("parseMarketplaceSource(../sibling-mkt): %v", err)
	}
	wantSibling := filepath.Join(parent, "sibling-mkt")
	if id != "custom" || norm != wantSibling {
		t.Fatalf("got (%q, %q), want (%q, %q)", id, norm, "custom", wantSibling)
	}
}

func TestBindSessionLifecycleShutsDownPreviousHooksEngine(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)
	oldHooks := hook.NewEngine(nil, "old-sess", h.cwd, "")
	started := make(chan struct{})
	canceled := make(chan struct{})
	oldHooks.AddRuntimeFunctionHook(hook.Setup, "", hook.FunctionHook{
		Callback: func(ctx context.Context, _ hook.HookInput) (hook.HookOutput, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			return hook.HookOutput{}, nil
		},
	})
	h.hooks = oldHooks
	oldHooks.ExecuteAsync(hook.Setup, hook.HookInput{Trigger: "init"})
	<-started

	h.bindSessionLifecycle()
	select {
	case <-canceled:
	default:
		t.Fatal("bindSessionLifecycle did not shut down previous hook engine")
	}
	if h.hooks == oldHooks {
		t.Fatal("bindSessionLifecycle did not replace hooks engine for new session")
	}
}
