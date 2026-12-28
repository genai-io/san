package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestReloadWorkspaceOnCwdChangePersistsExecutionCWDForEnsureRuntime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dirA := t.TempDir()
	dirB := t.TempDir()

	h, _ := newTestHost(t, 100, 30)
	h.cwd = dirA
	h.runtime = &runtime.Runtime{}
	h.provider = driverTestProvider{driver: aitest.New()}
	h.currentModel = &llm.CurrentModelInfo{ModelID: "test-model"}

	store, err := session.OpenStore(context.Background(), dirA)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	sess, err := store.Create(context.Background(), session.CreateOptions{
		ID:         session.NewSessionID(),
		InitialCWD: dirA,
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	defer func() { _ = sess.Close() }()
	h.sessions = store
	h.session = sess

	msg1 := core.UserMessage("first turn", nil)
	msg1.ID = "msg-1"
	if err := sess.Append(context.Background(), session.Event{
		Payload: session.MessageAppendPayload{
			Messages: []ai.Message{msg1},
		},
	}); err != nil {
		t.Fatalf("Append user message: %v", err)
	}

	if err := h.ensureRuntime(); err != nil {
		t.Fatalf("initial ensureRuntime: %v", err)
	}
	defer func() {
		h.stopPumps()
		_ = h.runtime.Stop(context.Background())
	}()

	h.reloadWorkspaceOnCwdChange(dirB)

	if !h.agentReloadPending {
		t.Fatal("expected reloadWorkspaceOnCwdChange to mark agentReloadPending=true")
	}
	snap := h.session.Snapshot()
	if got := snap.ExecutionCWD(); got != dirB {
		t.Fatalf("session ExecutionCWD = %q, want %q", got, dirB)
	}
	if err := h.ensureRuntime(); err != nil {
		t.Fatalf("ensureRuntime after cwd change failed: %v", err)
	}

	savedID := sess.ID()
	h.stopPumps()
	_ = h.runtime.Stop(context.Background())
	_ = h.closeActiveSession()

	h.cwd = dirB
	if err := h.resumeSessionByID(context.Background(), savedID); err != nil {
		t.Fatalf("resumeSessionByID from new dir: %v", err)
	}
	if err := h.ensureRuntime(); err != nil {
		t.Fatalf("ensureRuntime after resume from new dir: %v", err)
	}
	h.stopPumps()
	_ = h.runtime.Stop(context.Background())
	_ = h.closeActiveSession()

	h.cwd = dirA
	if err := h.resumeSessionByID(context.Background(), savedID); err != nil {
		t.Fatalf("resumeSessionByID from initial dir: %v", err)
	}
	if err := h.ensureRuntime(); err != nil {
		t.Fatalf("ensureRuntime after resume from initial dir: %v", err)
	}
}

func TestReloadWorkspaceOnCwdChangeValidationAndCanonicalDedup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	alias := filepath.Join(t.TempDir(), "sub-alias")
	if err := os.Symlink(sub, alias); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	h, _ := newTestHost(t, 100, 30)
	h.cwd = root
	store, err := session.OpenStore(context.Background(), root)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	sess, err := store.NewDraft(context.Background(), session.CreateOptions{
		ID:         session.NewSessionID(),
		InitialCWD: root,
	})
	if err != nil {
		t.Fatalf("NewDraft: %v", err)
	}
	defer func() { _ = sess.Close() }()
	h.sessions = store
	h.session = sess

	// Deleted or non-existent directory must be ignored without corrupting state.
	h.agentReloadPending = false
	h.reloadWorkspaceOnCwdChange(filepath.Join(root, "does-not-exist"))
	if h.cwd != root || h.agentReloadPending {
		t.Fatalf("non-existent cwd mutated state: cwd=%q reload=%v", h.cwd, h.agentReloadPending)
	}

	// Relative path resolves against h.cwd and keeps draft unpublished on disk.
	h.reloadWorkspaceOnCwdChange("sub" + string(os.PathSeparator) + ".")
	if h.cwd != sub {
		t.Fatalf("relative cwd = %q, want %q", h.cwd, sub)
	}
	snap := sess.Snapshot()
	if got := snap.ExecutionCWD(); got != sub {
		t.Fatalf("draft ExecutionCWD = %q, want %q", got, sub)
	}
	if _, err := os.Stat(sess.Path()); !os.IsNotExist(err) {
		t.Fatalf("expected draft session to stay unpublished on disk, stat err=%v", err)
	}

	// Symlink-equivalent path must not trigger a reload or append another event.
	headBefore := sess.Head()
	h.agentReloadPending = false
	h.reloadWorkspaceOnCwdChange(alias)
	if h.agentReloadPending || sess.Head() != headBefore {
		t.Fatalf("symlink alias triggered reload=%v head=%d (want false, %d)", h.agentReloadPending, sess.Head(), headBefore)
	}
}

func TestSwitchBranchSyncsCWDForEnsureRuntime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dirA := t.TempDir()
	dirB := t.TempDir()

	// Place an untrusted project hook in dirA so switching back emits a warning.
	if err := os.MkdirAll(filepath.Join(dirA, ".san"), 0o755); err != nil {
		t.Fatalf("MkdirAll(.san): %v", err)
	}
	if err := os.WriteFile(filepath.Join(dirA, ".san", "settings.json"), []byte(`{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`), 0o600); err != nil {
		t.Fatalf("WriteFile(settings.json): %v", err)
	}

	h, _ := newTestHost(t, 100, 30)
	h.cwd = dirA
	h.runtime = &runtime.Runtime{}
	h.provider = driverTestProvider{driver: aitest.New()}
	h.currentModel = &llm.CurrentModelInfo{ModelID: "test-model"}

	store, err := session.OpenStore(context.Background(), dirA)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	sess, err := store.Create(context.Background(), session.CreateOptions{
		ID:         session.NewSessionID(),
		InitialCWD: dirA,
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	defer func() { _ = sess.Close() }()
	h.sessions = store
	h.session = sess

	msgA := core.UserMessage("turn in dirA", nil)
	msgA.ID = "msg-a"
	if err := sess.Append(context.Background(), session.Event{
		Payload: session.MessageAppendPayload{
			Messages: []ai.Message{msgA},
		},
	}); err != nil {
		t.Fatalf("Append turn 1: %v", err)
	}
	beforeCD := sess.Head()

	h.reloadWorkspaceOnCwdChange(dirB)
	msgB := core.UserMessage("turn in dirB", nil)
	msgB.ID = "msg-b"
	if err := sess.Append(context.Background(), session.Event{
		Payload: session.MessageAppendPayload{
			Messages: []ai.Message{msgB},
		},
	}); err != nil {
		t.Fatalf("Append turn 2: %v", err)
	}

	if err := h.ensureRuntime(); err != nil {
		t.Fatalf("ensureRuntime in dirB: %v", err)
	}
	defer func() {
		h.stopPumps()
		_ = h.runtime.Stop(context.Background())
	}()

	if !h.switchBranch(beforeCD, false, "") {
		t.Fatal("switchBranch(beforeCD) returned false")
	}
	if h.cwd != dirA {
		t.Fatalf("h.cwd after switchBranch = %q, want %q", h.cwd, dirA)
	}
	if got := sess.Head(); got != beforeCD {
		t.Fatalf("session head = %d, want %d (no extra event)", got, beforeCD)
	}
	if !h.agentReloadPending {
		t.Fatal("expected switchBranch restoring dirA to mark agentReloadPending=true")
	}
	rendered := ansi.Strip(strings.Join(h.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if !strings.Contains(rendered, "is not trusted") {
		t.Fatalf("expected untrusted workspace warning to survive rebuildTranscriptFromSession, got:\n%s", rendered)
	}
	if err := h.ensureRuntime(); err != nil {
		t.Fatalf("ensureRuntime after switchBranch to existing dirA: %v", err)
	}

	ephemeralDir := filepath.Join(t.TempDir(), "ephemeral")
	if err := os.MkdirAll(ephemeralDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	h.reloadWorkspaceOnCwdChange(ephemeralDir)
	ephemeralSeq := sess.Head()

	h.reloadWorkspaceOnCwdChange(dirB)
	if err := os.RemoveAll(ephemeralDir); err != nil {
		t.Fatalf("RemoveAll(ephemeralDir): %v", err)
	}
	if !h.switchBranch(ephemeralSeq, false, "") {
		t.Fatal("switchBranch(ephemeralSeq) returned false")
	}
	if h.cwd != dirB {
		t.Fatalf("h.cwd after switching to deleted branch dir = %q, want %q", h.cwd, dirB)
	}
	snap := sess.Snapshot()
	if got := snap.ExecutionCWD(); got != dirB {
		t.Fatalf("ExecutionCWD after switching to deleted branch dir = %q, want %q", got, dirB)
	}
	h.agentReloadPending = true
	if err := h.ensureRuntime(); err != nil {
		t.Fatalf("ensureRuntime after switchBranch to deleted dir: %v", err)
	}
}

func TestDeskSwitchBranchDoesNotMutateCWD(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dirA := t.TempDir()
	dirB := t.TempDir()

	h1, err := NewHost(dirA, Options{
		Run:      setting.RunOptions{DeskMode: setting.DeskModeHost},
		Terminal: term.NewHeadless(100, 30),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost(dirA): %v", err)
	}
	msg1 := core.UserMessage("first desk turn", nil)
	msg1.ID = "desk-1"
	if err := h1.session.Append(context.Background(), session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{msg1}},
	}); err != nil {
		t.Fatalf("Append msg1: %v", err)
	}
	targetHead := h1.session.Head()
	msg2 := core.UserMessage("second desk turn", nil)
	msg2.ID = "desk-2"
	if err := h1.session.Append(context.Background(), session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{msg2}},
	}); err != nil {
		t.Fatalf("Append msg2: %v", err)
	}
	sessID := h1.session.ID()
	h1.exitDeskHost()
	_ = h1.closeActiveSession()
	_ = h1.sessions.Close()

	h2, err := NewHost(dirB, Options{
		Run:      setting.RunOptions{DeskMode: setting.DeskModeHost, Resume: true, ResumeID: sessID},
		Terminal: term.NewHeadless(100, 30),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost(dirB, resume): %v", err)
	}
	defer func() {
		h2.exitDeskHost()
		_ = h2.closeActiveSession()
		_ = h2.sessions.Close()
	}()

	h2.agentReloadPending = false
	if !h2.switchBranch(targetHead, false, "") {
		t.Fatal("Desk switchBranch returned false")
	}
	if h2.cwd != dirB {
		t.Fatalf("Desk h.cwd = %q, want %q (unchanged)", h2.cwd, dirB)
	}
	if h2.agentReloadPending {
		t.Fatal("Desk switchBranch unexpectedly marked agentReloadPending=true")
	}
	if got := h2.session.Head(); got != targetHead {
		t.Fatalf("Desk session head = %d, want %d (no extra event)", got, targetHead)
	}
}
