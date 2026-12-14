package tuilegacy

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	xansi "github.com/charmbracelet/x/ansi"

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
	for _, want := range []string{"Session Tree · 2 branches · all", "first prompt", "branch A prompt", "branch B prompt", "[good-spot]", "HEAD"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("tree render missing %q:\n%s", want, rendered)
		}
	}

	// Verify indentation: root and linear trunk stay unindented; only the fork indents.
	for _, r := range m.tree.rows {
		switch r.seq {
		case 1, 2:
			if r.prefix != "" {
				t.Fatalf("linear trunk node #%d should have empty prefix, got %q", r.seq, r.prefix)
			}
		case 3:
			if r.prefix != "├─ " {
				t.Fatalf("first fork child #3 prefix = %q, want %q", r.prefix, "├─ ")
			}
		case 5:
			if r.prefix != "└─ " {
				t.Fatalf("last fork child #5 prefix = %q, want %q", r.prefix, "└─ ")
			}
		}
	}

	// f cycles filters: all -> turns -> user -> labeled -> all.
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "f"})
	if m.tree.filter != treeFilterTurns {
		t.Fatalf("after 1st f: filter = %v, want turns", m.tree.filter)
	}
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "f"})
	if m.tree.filter != treeFilterUser {
		t.Fatalf("after 2nd f: filter = %v, want user", m.tree.filter)
	}
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "f"})
	if m.tree.filter != treeFilterLabeled || len(m.tree.rows) != 1 || m.tree.rows[0].seq != 5 {
		t.Fatalf("labeled filter rows = %+v, filter=%v", m.tree.rows, m.tree.filter)
	}
	// Next f returns to all.
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "f"})
	if m.tree.filter != treeFilterAll || len(m.tree.rows) < 4 {
		t.Fatalf("expected all rows restored, filter=%v got %d", m.tree.filter, len(m.tree.rows))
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

func TestTreeLinearLayoutToolCallsAndHeadAnchoring(t *testing.T) {
	ctx := context.Background()
	m := commitTestModel()
	m.env.CWD = t.TempDir()
	m.env.Width = 72
	m.env.Height = 24
	store := session.OpenMemoryStore("proj", m.env.CWD, m.env.CWD)
	t.Cleanup(func() { _ = store.Close() })
	m.features.SessionStore = store

	s, err := store.Create(ctx, session.CreateOptions{ID: "tui-tree-linear", InitialCWD: m.env.CWD, Workspace: m.env.CWD})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.replaceSession(s); err != nil {
		t.Fatal(err)
	}

	userMsg := ai.Message{
		ID:      "u1",
		Role:    ai.RoleUser,
		Content: ai.TextContent("检查状态 <system-reminder source=\"environment\">cwd: /tmp</system-reminder>"),
	}
	singleToolMsg := ai.Message{
		ID:   "a-tool-1",
		Role: ai.RoleAssistant,
		Content: ai.Content{
			ai.ToolCallBlock(ai.ToolCall{ID: "c1", Name: "Bash", Input: `{"command":"git status"}`}),
		},
	}
	multiToolMsg := ai.Message{
		ID:   "a-tool-3",
		Role: ai.RoleAssistant,
		Content: ai.Content{
			ai.ToolCallBlock(ai.ToolCall{ID: "c2", Name: "Read", Input: `{"file_path":"docs/guide.md"}`}),
			ai.ToolCallBlock(ai.ToolCall{ID: "c3", Name: "Grep", Input: `{"pattern":"Session Tree"}`}),
			ai.ToolCallBlock(ai.ToolCall{ID: "c4", Name: "Write", Input: `{"file_path":"notes/out.md"}`}),
		},
	}
	finalAssistant := ai.Message{
		ID:      "a-final",
		Role:    ai.RoleAssistant,
		Content: ai.TextContent("已通过只读检查，本机环境满足要求，不需要再次升级，可以继续后续任务。"),
	}
	provider, modelName := "test", "test-model"
	snap := s.Snapshot()
	instDigest, toolDigest := snap.CatalogueDigests()

	// seq 2: user, seq 3: inference.start, seq 4: single tool, seq 5: multi tool,
	// seq 6: final assistant, seq 7: inference.finish (HEAD on plumbing event).
	if err := s.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{userMsg}}},
		session.Event{Payload: session.InferenceStartPayload{
			Purpose:            session.PurposeTurn,
			TurnID:             "turn-1",
			Request:            session.EventConfig{Provider: &provider, Model: &modelName},
			Input:              session.InferenceInput{Conversation: &session.ConversationInput{}},
			InstructionsDigest: instDigest,
			ToolsetDigest:      toolDigest,
		}},
		session.Event{Source: &session.EventRef{Seq: 3}, Payload: session.MessageAppendPayload{Messages: []ai.Message{singleToolMsg}}},
		session.Event{Source: &session.EventRef{Seq: 3}, Payload: session.MessageAppendPayload{Messages: []ai.Message{multiToolMsg}}},
		session.Event{Source: &session.EventRef{Seq: 3}, Payload: session.MessageAppendPayload{Messages: []ai.Message{finalAssistant}}},
		session.Event{
			Source:  &session.EventRef{Seq: 3},
			Payload: session.InferenceFinishPayload{Outcome: session.OutcomeSuccess},
		},
	); err != nil {
		t.Fatal(err)
	}

	_, _, handled := m.executeCommand(ctx, "/tree")
	if !handled || !m.tree.IsActive() {
		t.Fatalf("expected /tree to activate")
	}

	// 1. Linear chain: every row must have empty prefix (no staircase indentation).
	for _, r := range m.tree.rows {
		if r.prefix != "" {
			t.Fatalf("linear tree row #%d (%s) has unexpected prefix %q", r.seq, r.kind, r.prefix)
		}
		if r.kind == "inference.finish" {
			t.Fatalf("plumbing event inference.finish should not appear in tree rows: %+v", m.tree.rows)
		}
	}

	// 2. HEAD anchors on the last visible node (#6 final assistant), not #7 inference.finish.
	last := m.tree.rows[len(m.tree.rows)-1]
	if last.seq != 6 || !last.isHead {
		t.Fatalf("last visible row = %+v, want seq=6 isHead=true", last)
	}
	if m.tree.selected != len(m.tree.rows)-1 {
		t.Fatalf("selected = %d, want HEAD row %d", m.tree.selected, len(m.tree.rows)-1)
	}

	// 3. Tool calls show names and key args; user retains full text including <system-reminder>.
	rendered := xansi.Strip(m.tree.Render())
	for _, want := range []string{
		"Session Tree · 1 branch · all",
		"<system-reminder",
		"Bash git status",
		"Read docs/guide.md · Grep Session Tree · +1",
		"HEAD",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered tree missing %q:\n%s", want, rendered)
		}
	}
	if strings.Contains(rendered, "tool call(s)") {
		t.Fatalf("rendered tree still contains opaque placeholder:\n%s", rendered)
	}

	// 4. Every rendered line stays within display width (including CJK truncation).
	for line := range strings.SplitSeq(rendered, "\n") {
		if w := lipgloss.Width(line); w > m.env.Width {
			t.Fatalf("line exceeds width %d (got %d): %q", m.env.Width, w, line)
		}
	}

	// 5. Selecting the 3-tool node (#5) reveals all 3 tool calls in the detail bar.
	for i, r := range m.tree.rows {
		if r.seq == 5 {
			m.tree.selected = i
			break
		}
	}
	withDetail := xansi.Strip(m.tree.Render())
	if !strings.Contains(withDetail, "Write notes/out.md") {
		t.Fatalf("expected 3rd tool call in detail bar:\n%s", withDetail)
	}

	// 6. Search matches the 3rd tool call even though the list row shows +1.
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "/"})
	for _, ch := range "notes/out.md" {
		m.tree.HandleKeypress(tea.KeyPressMsg{Text: string(ch)})
	}
	m.tree.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.tree.rows) != 1 || m.tree.rows[0].seq != 5 {
		t.Fatalf("search for 3rd tool call returned %+v, want only #5", m.tree.rows)
	}
	m.tree.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyEsc})

	// 7. Filter 'turns' hides pure tool nodes (#4 and #5) while keeping root, user & assistant.
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "f"})
	if m.tree.filter != treeFilterTurns {
		t.Fatalf("filter = %v, want turns", m.tree.filter)
	}
	wantTurnsSeqs := []uint64{1, 2, 6}
	if len(m.tree.rows) != len(wantTurnsSeqs) {
		t.Fatalf("turns filter rows = %+v, want seqs %v", m.tree.rows, wantTurnsSeqs)
	}
	for i, want := range wantTurnsSeqs {
		if m.tree.rows[i].seq != want {
			t.Fatalf("turns filter row[%d].seq = %d, want %d", i, m.tree.rows[i].seq, want)
		}
	}

	// 8. Pressing s or Enter on displayHead (#6 when raw Head is #7 inference.finish) is a no-op.
	m.tree.selected = len(m.tree.rows) - 1
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "s"})
	if m.tree.IsActive() {
		t.Fatal("tree panel should close on s")
	}
	if s.Head() != 7 || m.pendingBranchSummary != nil {
		t.Fatalf("s on HEAD should not switch or start summary: head=%d pending=%v", s.Head(), m.pendingBranchSummary)
	}

	// 9. /tree label targets displayHead (#6), not hidden trailing inference.finish (#7).
	out, _, handled := m.executeCommand(ctx, "/tree label checkpoint-with-a-very-long-descriptive-name-that-would-overflow-narrow-widths")
	if !handled || !strings.Contains(out, "#6") {
		t.Fatalf("/tree label = %q, want #6", out)
	}
	if s.Tree().Label(6) == "" || s.Tree().Label(7) != "" {
		t.Fatalf("labels: #6=%q #7=%q, want label on #6 only", s.Tree().Label(6), s.Tree().Label(7))
	}
	_, _, _ = m.executeCommand(ctx, "/tree")
	for _, r := range m.tree.rows {
		if r.kind == "inference.finish" {
			t.Fatalf("/tree label resurrected inference.finish: %+v", m.tree.rows)
		}
	}
	longLabelRendered := xansi.Strip(m.tree.Render())
	for line := range strings.SplitSeq(longLabelRendered, "\n") {
		if w := lipgloss.Width(line); w > m.env.Width {
			t.Fatalf("long-label line exceeds width %d (got %d): %q", m.env.Width, w, line)
		}
	}
	m.tree.close()
	out, _, handled = m.executeCommand(ctx, "/tree label clear")
	if !handled || !strings.Contains(out, "#6") || s.Tree().Label(6) != "" {
		t.Fatalf("/tree label clear = %q, label(#6)=%q", out, s.Tree().Label(6))
	}
}

func TestTreePlumbingForkAndToolHeadInTurnsFilter(t *testing.T) {
	ctx := context.Background()
	m := commitTestModel()
	m.env.CWD = t.TempDir()
	m.env.Width = 80
	m.env.Height = 24
	store := session.OpenMemoryStore("proj", m.env.CWD, m.env.CWD)
	t.Cleanup(func() { _ = store.Close() })
	m.features.SessionStore = store

	s, err := store.Create(ctx, session.CreateOptions{ID: "tui-tree-fork-plumbing", InitialCWD: m.env.CWD, Workspace: m.env.CWD})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.replaceSession(s); err != nil {
		t.Fatal(err)
	}

	provider, modelName := "test", "test-model"
	snap := s.Snapshot()
	instDigest, toolDigest := snap.CatalogueDigests()
	startPayload := func(turnID string) session.InferenceStartPayload {
		return session.InferenceStartPayload{
			Purpose:            session.PurposeTurn,
			TurnID:             turnID,
			Request:            session.EventConfig{Provider: &provider, Model: &modelName},
			Input:              session.InferenceInput{Conversation: &session.ConversationInput{}},
			InstructionsDigest: instDigest,
			ToolsetDigest:      toolDigest,
		}
	}

	// Turn 1: seq 2 user, seq 3 start, seq 4 assistant, seq 5 inference.finish.
	// Turn 2A (child of seq 5 inference.finish): seq 6 user.
	if err := s.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("turn 1")}}}},
		session.Event{Payload: startPayload("t1")},
		session.Event{Source: &session.EventRef{Seq: 3}, Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "a1", Role: ai.RoleAssistant, Content: ai.TextContent("answer 1")}}}},
		session.Event{Source: &session.EventRef{Seq: 3}, Payload: session.InferenceFinishPayload{Outcome: session.OutcomeSuccess}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u2a", Role: ai.RoleUser, Content: ai.TextContent("branch A")}}}},
	); err != nil {
		t.Fatal(err)
	}

	// Branch from seq 6 (user "branch A"): ResolveTarget moves Head to Parent(6) == seq 5 (inference.finish).
	if err := s.SwitchBranch(ctx, 5); err != nil {
		t.Fatal(err)
	}
	// Turn 2B (also child of seq 5 inference.finish), ending in a tool call + trailing inference.finish:
	// seq 8 user, seq 9 start, seq 10 tool, seq 11 inference.finish.
	toolOnly := ai.Message{
		ID:      "a-tool",
		Role:    ai.RoleAssistant,
		Content: ai.Content{ai.ToolCallBlock(ai.ToolCall{ID: "c1", Name: "Bash", Input: `{"command":"pwd"}`})},
	}
	if err := s.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u2b", Role: ai.RoleUser, Content: ai.TextContent("branch B")}}}},
		session.Event{Payload: startPayload("t2b")},
		session.Event{Source: &session.EventRef{Seq: 9}, Payload: session.MessageAppendPayload{Messages: []ai.Message{toolOnly}}},
		session.Event{Source: &session.EventRef{Seq: 9}, Payload: session.InferenceFinishPayload{Outcome: session.OutcomeCancelled, Reason: "user cancelled"}},
	); err != nil {
		t.Fatal(err)
	}

	_, _, handled := m.executeCommand(ctx, "/tree")
	if !handled || !m.tree.IsActive() {
		t.Fatal("expected /tree to activate")
	}

	// 1. inference.finish (#5) must NOT appear as a fork row; #6 and #8 fork cleanly under #4 assistant.
	prefixes := map[uint64]string{}
	for _, r := range m.tree.rows {
		if r.kind == "inference.finish" {
			t.Fatalf("inference.finish leaked at fork point: %+v", m.tree.rows)
		}
		prefixes[r.seq] = r.prefix
	}
	if prefixes[4] != "" || prefixes[6] != "├─ " || prefixes[8] != "└─ " {
		t.Fatalf("unexpected fork prefixes: #4=%q #6=%q #8=%q", prefixes[4], prefixes[6], prefixes[8])
	}

	// 2. In 'turns' filter, the active tool HEAD (#10, behind #11 inference.finish) stays visible as HEAD,
	//    so earlier assistant (#4) is NOT falsely marked HEAD and remains switchable via Enter.
	m.tree.HandleKeypress(tea.KeyPressMsg{Text: "f"})
	if m.tree.filter != treeFilterTurns {
		t.Fatalf("filter = %v, want turns", m.tree.filter)
	}
	var foundToolHead bool
	assistantIdx := -1
	for i, r := range m.tree.rows {
		if r.seq == 10 {
			foundToolHead = r.isHead && r.kind == "tool"
		}
		if r.seq == 4 {
			if r.isHead {
				t.Fatalf("earlier assistant #4 should not be marked HEAD in turns filter: %+v", r)
			}
			assistantIdx = i
		}
	}
	if !foundToolHead {
		t.Fatalf("expected active tool node #10 to remain visible as HEAD in turns filter: %+v", m.tree.rows)
	}
	if assistantIdx < 0 {
		t.Fatalf("expected #4 assistant in turns filter rows: %+v", m.tree.rows)
	}

	m.tree.selected = assistantIdx
	m.tree.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyEnter})
	if s.Head() != 4 {
		t.Fatalf("Head after switching to #4 in turns filter = %d, want 4", s.Head())
	}
}
