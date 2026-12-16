package tui

import (
	"context"
	"slices"
	"testing"

	inputhistory "github.com/genai-io/san/internal/app/tuilegacy/widgets/history"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
)

func newHistoryTestHost(t *testing.T, cwd string, noSession bool) *Host {
	t.Helper()
	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{Version: "test", NoSession: noSession},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(80, 24),
	})
	if err != nil {
		t.Fatalf("NewHost(%q): %v", cwd, err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestHostInputHistoryPersistsAcrossRestartAndSkipsExit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	// Seed pre-existing history written by an earlier session (or tuilegacy).
	inputhistory.Save(cwd, []string{"from legacy", "older\nmultiline"})

	h1 := newHistoryTestHost(t, cwd, false)

	// Up immediately recalls the pre-existing persisted history.
	h1.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if got := h1.layout.Composer.Text(); got != "older\nmultiline" {
		t.Fatalf("first Up on startup = %q, want 'older\\nmultiline'", got)
	}
	h1.layout.Composer.SetText("")

	// Submit commands/prompts and exit requests (plain and slash forms).
	h1.Submit("/help")
	h1.Submit("/help") // consecutive duplicate collapses
	h1.Submit("first line\nsecond line")
	h1.Submit("exit")
	h1.Submit("quit")
	h1.Submit("/exit")
	h1.Submit("/quit")

	want := []string{"from legacy", "older\nmultiline", "/help", "first line\nsecond line"}
	if got := inputhistory.Load(cwd); !slices.Equal(got, want) {
		t.Fatalf("persisted history = %q, want %q", got, want)
	}

	// Starting a brand-new Host in the same workspace restores all submissions.
	h2 := newHistoryTestHost(t, cwd, false)
	h2.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if got := h2.layout.Composer.Text(); got != "first line\nsecond line" {
		t.Fatalf("Up after restart = %q, want 'first line\\nsecond line'", got)
	}
	// Move from line 2 to line 1, then recall /help.
	h2.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	h2.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if got := h2.layout.Composer.Text(); got != "/help" {
		t.Fatalf("previous entry after restart = %q, want '/help'", got)
	}
}

func TestHostInputHistoryNoSessionDoesNotWriteDisk(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	inputhistory.Save(cwd, []string{"existing"})
	h := newHistoryTestHost(t, cwd, true)

	h.Submit("/help")
	// In-memory recall works during the ephemeral session...
	h.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if got := h.layout.Composer.Text(); got != "/help" {
		t.Fatalf("in-memory Up = %q, want '/help'", got)
	}
	// ...while disk history remains untouched.
	if got := inputhistory.Load(cwd); !slices.Equal(got, []string{"existing"}) {
		t.Fatalf("NoSession mutated disk history: got %q, want [existing]", got)
	}
}

func TestHostInputHistoryWorkspaceChangeKeepsHistoryLocalAndRestoresDraft(t *testing.T) {
	home, a, b := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	inputhistory.Save(a, []string{"sent A"})
	inputhistory.Save(b, []string{"sent B"})

	h := newHistoryTestHost(t, a, false)
	h.layout.Composer.SetText("/help")
	h.reloadWorkspaceOnCwdChange(b)

	h.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if got := h.layout.Composer.Text(); got != "sent B" {
		t.Fatalf("B recall = %q, want 'sent B'", got)
	}
	h.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if got := h.layout.Composer.Text(); got != "/help" {
		t.Fatalf("restored draft = %q, want '/help'", got)
	}

	h.Submit(h.layout.Composer.Text())
	if got := inputhistory.Load(b); !slices.Equal(got, []string{"sent B", "/help"}) {
		t.Fatalf("B history after submit = %q", got)
	}
	if got := inputhistory.Load(a); !slices.Equal(got, []string{"sent A"}) {
		t.Fatalf("A history polluted after B submit = %q", got)
	}

	// Changing workspace while previewing an untouched recall must restore the
	// user's stashed draft rather than leaving the old workspace's entry behind.
	h.layout.Composer.SetText("next draft")
	h.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	h.reloadWorkspaceOnCwdChange(a)
	if got := h.layout.Composer.Text(); got != "next draft" {
		t.Fatalf("draft behind recalled entry = %q, want 'next draft'", got)
	}
	h.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if got := h.layout.Composer.Text(); got != "sent A" {
		t.Fatalf("A recall after returning = %q, want 'sent A'", got)
	}
}

func TestHostInputHistoryQueuedPromptRecordedOnReleaseWithoutClearingDraft(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	h := newHistoryTestHost(t, cwd, false)
	h.streaming = true

	// Editable queued prompt must not enter history while still queued.
	h.Submit("canceled prompt")
	if len(h.pendingQueue) != 1 || len(h.layout.Composer.History()) != 0 || len(inputhistory.Load(cwd)) != 0 {
		t.Fatalf("queued prompt leaked into history early: queue=%v mem=%v disk=%v",
			h.pendingQueue, h.layout.Composer.History(), inputhistory.Load(cwd))
	}
	// Cancelling the queue via Ctrl+U leaves history clean.
	h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	if len(h.pendingQueue) != 0 || len(inputhistory.Load(cwd)) != 0 {
		t.Fatalf("canceled prompt should not be persisted: queue=%v disk=%v", h.pendingQueue, inputhistory.Load(cwd))
	}

	// Queue a slash command that will execute cleanly when the turn ends.
	const queuedCmd = "/help"
	const draft = "unfinished draft"
	h.Submit(queuedCmd)
	h.layout.Composer.SetText(draft)

	// Ending the turn releases queuedCmd in the background without wiping draft.
	h.finishStreaming(nil, core.Result{}, false)
	if got := h.layout.Composer.Text(); got != draft {
		t.Fatalf("releasing queued prompt clobbered composer draft: got %q, want %q", got, draft)
	}
	if got := inputhistory.Load(cwd); !slices.Equal(got, []string{queuedCmd}) {
		t.Fatalf("released queued prompt not persisted: got %q", got)
	}

	// Up recalls the released prompt; Down restores the composer draft.
	h.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if got := h.layout.Composer.Text(); got != queuedCmd {
		t.Fatalf("Up recalled %q, want %q", got, queuedCmd)
	}
	h.layout.Composer.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if got := h.layout.Composer.Text(); got != draft {
		t.Fatalf("Down restored %q, want %q", got, draft)
	}
}

func TestHostInputHistoryConcurrentHostsPreserveBothSubmissions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	inputhistory.Save(cwd, []string{"shared-base"})
	hA := newHistoryTestHost(t, cwd, false)
	hB := newHistoryTestHost(t, cwd, false)

	hA.Submit("/help")
	hB.Submit("/status")

	want := []string{"shared-base", "/help", "/status"}
	if got := inputhistory.Load(cwd); !slices.Equal(got, want) {
		t.Fatalf("concurrent hosts lost entries: got %q, want %q", got, want)
	}
}

func TestHostInputHistorySkipsHookBlockedPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	h := newHistoryTestHost(t, cwd, false)
	h.hooks = hook.NewEngine(setting.NewData(), "test-session", cwd, "")
	h.hooks.AddSessionFunctionHook(hook.UserPromptSubmit, "", hook.FunctionHook{
		Callback: func(_ context.Context, _ hook.HookInput) (hook.HookOutput, error) {
			allow := false
			return hook.HookOutput{Continue: &allow, StopReason: "blocked secret"}, nil
		},
	})

	// Blocked before model check.
	h.Submit("sk-secret-no-model")
	// Blocked inside dispatchTurnWithCallback when a provider/model is configured.
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}
	h.Submit("sk-secret-with-model")

	if got := h.layout.Composer.History(); len(got) != 0 {
		t.Fatalf("hook-blocked prompt leaked into composer history: %q", got)
	}
	if got := inputhistory.Load(cwd); len(got) != 0 {
		t.Fatalf("hook-blocked prompt leaked onto disk: %q", got)
	}
}
