package tui

import (
	"context"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
	"github.com/genai-io/tui-go/term"
)

func TestOperationModeSwitchAndResumeEscalationGuard(t *testing.T) {
	h, ht := newTestHost(t, 100, 30)

	h.CycleOperationMode()
	h.Engine().RenderNow()
	if h.modeHint {
		t.Fatalf("CycleOperationMode should clear startup mode hint")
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
	if got := h.pendingQueue.texts(); len(got) != 1 || got[0] != "follow up after compact" {
		t.Fatalf("pendingQueue = %v, want prompt queued during compaction", got)
	}
}

func TestCtrlCClosesActiveOverlayWithoutClearingComposer(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)

	h.view.Composer.SetText("unsent draft")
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
	if got := h.view.Composer.Text(); got != "unsent draft" {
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
	t.Setenv("HOME", t.TempDir())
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
	if h.statusMsg != "" {
		t.Fatalf("CycleThinkingEffort set redundant status message %q", h.statusMsg)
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
	if got := h.pendingQueue.texts(); len(got) != 1 || got[0] != "queued during branch summary" {
		t.Fatalf("pendingQueue = %v, want prompt queued during branch summary", got)
	}
	if h.drainIdleQueues() {
		t.Fatal("drainIdleQueues must not drain while branch summary is in flight")
	}

	h.Interrupt()
	if !canceled || h.branchSummarizing {
		t.Fatalf("Interrupt must cancel in-flight branch summary (canceled=%v summarizing=%v)", canceled, h.branchSummarizing)
	}
	if h.pendingQueue.len() != 0 {
		t.Fatalf("Interrupt must drain queued prompt after canceling branch summary, got %v", h.pendingQueue.texts())
	}
}

func TestInterruptCancelsInFlightAutoRouting(t *testing.T) {
	h, ht := newTestHost(t, 100, 30)

	canceled := false
	cleanedUp := false
	h.streaming = true
	h.routing = true
	h.autoPilot.Mission = "finish refactor"
	h.autoPilot.MissionState = setting.MissionRunning
	h.routeCancel = func() { canceled = true }
	h.routeCleanup = func() { cleanedUp = true }
	h.view.Wait.Start("Routing…")

	h.Interrupt()
	if !canceled || !cleanedUp || h.routing || h.streaming {
		t.Fatalf("Interrupt must cancel and clean up in-flight routing (canceled=%v cleanedUp=%v routing=%v streaming=%v)", canceled, cleanedUp, h.routing, h.streaming)
	}
	if h.autoPilot.MissionState != setting.MissionPaused {
		t.Fatalf("Interrupt during routing must pause active autopilot mission, got %q", h.autoPilot.MissionState)
	}
	if h.view.Wait.Active() {
		t.Fatal("Interrupt must stop Routing… wait spinner")
	}

	// applyTurnRoute must clear AutoPending in the status bar immediately on Turn 1 (contextTokens == 0).
	h.activeRoute = setting.AutoRouteName
	h.autoAnnounced = false
	h.contextTokens = 0
	h.applyTurnRoute(llm.ResolvedModel{}, 0, llm.ResolvedModel{
		ProviderID:  "google",
		AuthMethod:  llm.AuthAPIKey,
		ModelID:     "gemini-4-helium",
		RouteName:   setting.AutoRouteName,
		RouteReason: "simple greeting",
	})
	h.Engine().RenderNow()
	if got := strings.Join(ht.ScreenLines(), "\n"); strings.Contains(got, "◈ auto") || (!strings.Contains(got, "◈ Gemini 4 Helium") && !strings.Contains(got, "◈ gemini-4-helium")) {
		t.Fatalf("status bar after applyTurnRoute on Turn 1 missing resolved physical model:\n%s", got)
	}
}

func TestInterruptDrainsQueuedPromptWithoutPendingTurnReceipt(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)

	h.streaming = true
	h.Submit("/theme")
	if got := h.pendingQueue.texts(); len(got) != 1 || got[0] != "/theme" {
		t.Fatalf("pendingQueue = %v, want [/theme]", got)
	}

	h.Interrupt()
	if h.streaming {
		t.Fatal("expected Interrupt to clear streaming")
	}
	if h.pendingQueue.len() != 0 {
		t.Fatalf("expected Interrupt to drain pendingQueue when runtime has no in-flight receipt, got %v", h.pendingQueue.texts())
	}
	if h.view.Queue.Visible() {
		t.Fatal("expected QueuePreview to hide after draining pendingQueue")
	}
}

type driverTestProvider struct{ driver *aitest.Driver }

func (p driverTestProvider) Name() string { return "driver-test" }
func (p driverTestProvider) Client(string, map[string]string) (*ai.Client, error) {
	return ai.NewClientWithDriver(p.driver, ai.Model{ID: "test-model", ContextWindow: 16000, MaxOutput: 512}), nil
}
func (p driverTestProvider) ListModels(context.Context) ([]llm.ModelInfo, error) {
	return []llm.ModelInfo{{ID: "test-model", ContextWindow: 16000, MaxOutput: 512}}, nil
}

func TestInterruptMidTurnDispatchesQueuedPromptEndToEnd(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, _ := newTestHost(t, 100, 30)

	turn1Entered := make(chan struct{})
	turn2Got := make(chan string, 1)
	turn2Done := make(chan struct{})

	driver := aitest.New(
		func(ctx context.Context, _ *ai.Request) iter.Seq2[ai.Delta, error] {
			return func(yield func(ai.Delta, error) bool) {
				close(turn1Entered)
				<-ctx.Done()
				yield(ai.Delta{}, ctx.Err())
			}
		},
		func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
			return func(yield func(ai.Delta, error) bool) {
				var lastUser string
				for _, m := range req.Messages {
					if m.Role == ai.RoleUser {
						lastUser = m.Text()
					}
				}
				turn2Got <- lastUser
				for d, err := range aitest.Says("queued turn completed")(ctx, req) {
					if !yield(d, err) {
						return
					}
				}
				close(turn2Done)
			}
		},
	)
	h.provider = driverTestProvider{driver: driver}
	h.currentModel = &llm.CurrentModelInfo{Provider: "driver-test", ModelID: "test-model"}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- h.engine.Run(ctx) }()
	defer func() {
		cancel()
		h.engine.Stop()
		<-runDone
	}()

	h.engine.Update(func() {
		h.Submit("first slow prompt")
	})
	select {
	case <-turn1Entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn 1 to start")
	}

	queued := make(chan bool, 1)
	h.engine.Update(func() {
		h.Submit("second queued prompt")
		got := h.pendingQueue.texts()
		queued <- len(got) == 1 && got[0] == "second queued prompt"
	})
	if !<-queued {
		t.Fatal("expected second prompt to be queued while turn 1 is running")
	}

	h.engine.Update(func() {
		h.Interrupt()
	})

	select {
	case got := <-turn2Got:
		if !strings.Contains(got, "second queued prompt") {
			t.Fatalf("turn 2 user prompt = %q, want it to contain %q", got, "second queued prompt")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for queued prompt to dispatch after Interrupt")
	}

	select {
	case <-turn2Done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn 2 to complete")
	}

	idle := make(chan bool, 1)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		h.engine.Update(func() {
			idle <- !h.streaming && h.pendingQueue.len() == 0 && !h.view.Queue.Visible()
		})
		if <-idle {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("host did not settle idle with empty queue after turn 2")
}

type midTurnGateTool struct {
	name    string
	started chan struct{}
	release chan struct{}
}

func (g *midTurnGateTool) Name() string        { return g.name }
func (g *midTurnGateTool) Description() string { return "blocking test tool" }
func (g *midTurnGateTool) Icon() string        { return "" }
func (g *midTurnGateTool) Schema() core.ToolSchema {
	return ai.ToolSchema[struct{}](g.name, "blocking test tool")
}
func (g *midTurnGateTool) Execute(ctx context.Context, _ map[string]any, _ string) toolresult.ToolResult {
	close(g.started)
	select {
	case <-g.release:
		return toolresult.ToolResult{Success: true, Output: "tool1_ok"}
	case <-ctx.Done():
		return toolresult.NewErrorResult(g.name, ctx.Err().Error())
	}
}

func TestMidTurnQueuedPromptInjectsAtStepBoundaryBeforeNextInference(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	prevBash, hadBash := tool.Default().Get(tool.ToolBash)
	gate := &midTurnGateTool{
		name:    tool.ToolBash,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	tool.Register(gate)
	t.Cleanup(func() {
		if hadBash && prevBash != nil {
			tool.Register(prevBash)
		} else {
			tool.Default().Unregister(gate.name)
		}
	})

	h, ht := newTestHost(t, 100, 30)
	h.settings = setting.New(setting.NewData())
	h.applyOperationMode(setting.ModeBypassPermissions)

	step2Msgs := make(chan []ai.Message, 1)
	step2Release := make(chan struct{})
	step2Done := make(chan struct{})

	driver := aitest.New(
		aitest.Asks(ai.ToolCall{
			ID:    "call-mid-1",
			Name:  gate.name,
			Input: `{}`,
		}),
		func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
			return func(yield func(ai.Delta, error) bool) {
				copied := append([]ai.Message(nil), req.Messages...)
				step2Msgs <- copied
				select {
				case <-step2Release:
				case <-ctx.Done():
					yield(ai.Delta{}, ctx.Err())
					return
				}
				for d, err := range aitest.Says("steered ok")(ctx, req) {
					if !yield(d, err) {
						return
					}
				}
				close(step2Done)
			}
		},
	)
	h.provider = driverTestProvider{driver: driver}
	h.currentModel = &llm.CurrentModelInfo{Provider: "driver-test", ModelID: "test-model"}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- h.engine.Run(ctx) }()
	defer func() {
		cancel()
		h.engine.Stop()
		<-runDone
	}()

	h.engine.Update(func() {
		h.Submit("run step 1")
	})

	select {
	case <-gate.started:
	case <-time.After(3 * time.Second):
		h.engine.Update(func() { h.engine.RenderNow() })
		time.Sleep(50 * time.Millisecond)
		t.Fatalf("timed out waiting for step 1 tool to start (calls=%d, screen=\n%s)", driver.Calls(), strings.Join(ht.ScreenLines(), "\n"))
	}

	queued := make(chan bool, 1)
	h.engine.Update(func() {
		h.Submit("steer mid-turn now")
		h.Submit("/theme")
		h.engine.RenderNow()
		screen := strings.Join(ht.ScreenLines(), "\n")
		got := h.pendingQueue.texts()
		queued <- len(got) == 2 &&
			got[0] == "steer mid-turn now" &&
			got[1] == "/theme" &&
			h.view.Queue.Visible() &&
			strings.Contains(screen, "❭ steer mid-turn now") &&
			strings.Contains(screen, "❭ /theme") &&
			strings.Contains(screen, "↑ edit · Ctrl+U clear")
	})
	if !<-queued {
		t.Fatalf("expected mid-turn prompt and slash command queued while tool is running, screen:\n%s", strings.Join(ht.ScreenLines(), "\n"))
	}

	close(gate.release)

	var msgs []ai.Message
	select {
	case msgs = <-step2Msgs:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for step 2 inference")
	}

	toolIdx, steerIdx := -1, -1
	for i, m := range msgs {
		if len(m.ToolResults()) > 0 {
			toolIdx = i
		}
		if m.Role == ai.RoleUser && strings.Contains(m.Text(), "steer mid-turn now") {
			steerIdx = i
		}
		if strings.Contains(m.Text(), "/theme") {
			t.Fatalf("slash command /theme must not be injected mid-turn into inference messages: %+v", msgs)
		}
	}
	if toolIdx < 0 || steerIdx <= toolIdx {
		t.Fatalf("expected mid-turn prompt after tool result in step 2 (toolIdx=%d steerIdx=%d), msgs=%+v", toolIdx, steerIdx, msgs)
	}

	midCheck := make(chan string, 1)
	h.engine.Update(func() {
		h.engine.RenderNow()
		screen := strings.Join(ht.ScreenLines(), "\n")
		got := h.pendingQueue.texts()
		switch {
		case !h.streaming:
			midCheck <- "expected streaming=true during step 2"
		case len(got) != 1 || got[0] != "/theme":
			midCheck <- "pendingQueue=" + strings.Join(got, ",") + " want [/theme]"
		case !h.view.Queue.Visible():
			midCheck <- "expected QueuePreview still visible for trailing /theme"
		case !strings.Contains(screen, "❭ /theme"):
			midCheck <- "expected QueuePreview to now show /theme, screen:\n" + screen
		case !strings.Contains(screen, "❭ steer mid-turn now"):
			midCheck <- "expected injected prompt visible in transcript, screen:\n" + screen
		default:
			midCheck <- ""
		}
	})
	if errMsg := <-midCheck; errMsg != "" {
		close(step2Release)
		t.Fatal(errMsg)
	}

	close(step2Release)

	select {
	case <-step2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for step 2 completion")
	}

	idle := make(chan bool, 1)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.engine.Update(func() {
			idle <- !h.streaming && h.pendingQueue.len() == 0 && !h.view.Queue.Visible()
		})
		if <-idle {
			if err := h.session.Err(); err != nil {
				t.Fatalf("session recording error after mid-turn steer: %v", err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("host did not settle idle and drain trailing /theme slash command after turn end")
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
