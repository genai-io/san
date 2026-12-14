package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestTreeCommandOpenSwitchAndLabel(t *testing.T) {
	ctx := context.Background()
	m := commitTestModel()
	m.env.CWD = t.TempDir()
	store := session.OpenMemoryStore("proj", m.env.CWD, m.env.CWD)
	t.Cleanup(func() { _ = store.Close() })
	m.features.SessionStore = store

	s, err := store.Create(ctx, session.CreateOptions{ID: "tui-tree", InitialCWD: m.env.CWD, Workspace: m.env.CWD})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.replaceSession(s); err != nil {
		t.Fatal(err)
	}
	// seq 2: shared u1, seq 3: branch A u-a
	if err := s.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("first prompt")}}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u-a", Role: ai.RoleUser, Content: ai.TextContent("branch A prompt")}}}},
	); err != nil {
		t.Fatal(err)
	}
	// Switch to seq 2 and add branch B u-b (seq 5).
	if err := s.SwitchBranch(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u-b", Role: ai.RoleUser, Content: ai.TextContent("branch B prompt")}}}}); err != nil {
		t.Fatal(err)
	}

	// /tree label <name> sets label on active head (seq 5).
	out, _, handled := m.executeCommand(ctx, "/tree label good-spot")
	if !handled || !strings.Contains(out, "good-spot") {
		t.Fatalf("/tree label = %q, handled=%v", out, handled)
	}
	if s.Tree().Label(5) != "good-spot" {
		t.Fatalf("label on seq 5 = %q, want good-spot", s.Tree().Label(5))
	}

	// /tree opens the interactive overlay panel.
	_, _, handled = m.executeCommand(ctx, "/tree")
	if !handled || !m.tree.IsActive() {
		t.Fatalf("expected /tree to activate tree panel")
	}
	rendered := m.tree.Render()
	for _, want := range []string{"Session Tree · 2 branch(es)", "first prompt", "branch A prompt", "branch B prompt", "[good-spot]", "HEAD"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("tree render missing %q:\n%s", want, rendered)
		}
	}

	// f filters to labeled nodes (and HEAD).
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "f"})
	if !m.tree.filterLabeled || len(m.tree.rows) != 1 || m.tree.rows[0].seq != 5 {
		t.Fatalf("labeled filter rows = %+v, filterLabeled=%v", m.tree.rows, m.tree.filterLabeled)
	}
	// Toggle f off restores all rows.
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "f"})
	if m.tree.filterLabeled || len(m.tree.rows) < 4 {
		t.Fatalf("expected all rows restored, got %d", len(m.tree.rows))
	}

	// / enters live search and narrows to matching branch preview.
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "/"})
	for _, ch := range "branch A" {
		m.tree.HandleKeypress(tea.KeyPressMsg{Text: string(ch)})
	}
	m.tree.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.tree.rows) != 1 || m.tree.rows[0].seq != 3 {
		t.Fatalf("search 'branch A' rows = %+v, want only #3", m.tree.rows)
	}
	// Esc clears active search without closing panel.
	m.tree.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyEsc})
	if !m.tree.IsActive() || m.tree.searchBuf != "" || len(m.tree.rows) < 4 {
		t.Fatalf("Esc should clear search first: active=%v buf=%q rows=%d", m.tree.IsActive(), m.tree.searchBuf, len(m.tree.rows))
	}

	// Move selection up to branch A user node (#3) and press Enter -> jumps to parent (#2) and pre-fills editor.
	for i, r := range m.tree.rows {
		if r.seq == 3 {
			m.tree.selected = i
			break
		}
	}
	m.tree.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.tree.IsActive() {
		t.Fatal("tree panel should close on Enter")
	}
	if s.Head() != 2 {
		t.Fatalf("Head after selecting user node #3 = %d, want parent #2", s.Head())
	}
	if got := m.userInput.Textarea.Value(); got != "branch A prompt" {
		t.Fatalf("editor pre-fill = %q, want %q", got, "branch A prompt")
	}

	// /tree label clear clears label on current head (#2) without error.
	if out, _, handled := m.executeCommand(ctx, "/tree label clear"); !handled || !strings.Contains(out, "Cleared label") {
		t.Fatalf("/tree label clear = %q, handled=%v", out, handled)
	}

	// Unknown subcommand starting with "label" must return usage, not set a label.
	if out, _, handled := m.executeCommand(ctx, "/tree labelxyz"); !handled || !strings.Contains(out, "Usage:") {
		t.Fatalf("/tree labelxyz = %q, handled=%v, want usage", out, handled)
	}

	// Streaming guards against tree navigation mid-turn.
	m.conv.Stream.Active = true
	if out, _, handled := m.executeCommand(ctx, "/tree"); !handled || !strings.Contains(out, "Wait for the current turn") || m.tree.IsActive() {
		t.Fatalf("expected streaming guard, got %q active=%v", out, m.tree.IsActive())
	}
	m.conv.Stream.Active = false

	// Pending branch summary also guards /tree and cancels cleanly.
	sumCtx, sumCancel := context.WithCancel(context.Background())
	m.pendingBranchSummary = &pendingBranchSummary{
		ctx:        sumCtx,
		cancel:     sumCancel,
		owner:      s,
		completion: s.Completion(session.PurposeBranchSummary),
	}
	if out, _, handled := m.executeCommand(ctx, "/tree"); !handled || !strings.Contains(out, "Wait for the current turn") || m.tree.IsActive() {
		t.Fatalf("expected pendingBranchSummary guard, got %q active=%v", out, m.tree.IsActive())
	}
	if err := m.cancelBranchSummary(); err != nil {
		t.Fatalf("cancelBranchSummary failed: %v", err)
	}
	if m.pendingBranchSummary != nil || sumCtx.Err() == nil {
		t.Fatalf("cancelBranchSummary did not clear/cancel: pending=%v ctxErr=%v", m.pendingBranchSummary, sumCtx.Err())
	}
}

func TestParseResumeTarget(t *testing.T) {
	if id, seq, err := parseResumeTarget("abc-123"); err != nil || id != "abc-123" || seq != 0 {
		t.Fatalf("plain id: %q %d %v", id, seq, err)
	}
	if id, seq, err := parseResumeTarget("abc-123@7"); err != nil || id != "abc-123" || seq != 7 {
		t.Fatalf("branch target: %q %d %v", id, seq, err)
	}
	for _, bad := range []string{"abc@0", "abc@nope", "abc@"} {
		if _, _, err := parseResumeTarget(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
