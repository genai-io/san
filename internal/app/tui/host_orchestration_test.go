package tui

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go/term"
)

func TestOperationModePostureBypassClampAndResumeEscalationGuard(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)

	// Both Accept Edits and Autopilot must grant edit posture.
	h.applyOperationMode(setting.ModeAutoAccept)
	if snap := h.sessionPerms.Snapshot(); !snap.AllowAllEdits || !snap.AllowAllWrites {
		t.Fatalf("ModeAutoAccept must grant edit posture: %+v", snap)
	}
	h.applyOperationMode(setting.ModeAutoPilot)
	if snap := h.sessionPerms.Snapshot(); !snap.AllowAllEdits || !snap.AllowAllWrites {
		t.Fatalf("ModeAutoPilot must grant edit posture: %+v", snap)
	}
	h.applyOperationMode(setting.ModeNormal)
	if snap := h.sessionPerms.Snapshot(); snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("ModeNormal must reset edit posture: %+v", snap)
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
