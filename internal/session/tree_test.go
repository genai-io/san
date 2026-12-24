package session

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestTreeSwitchBranchIsolationAndResume(t *testing.T) {
	ctx := context.Background()
	store, err := openStoreIn(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	s, err := store.Create(ctx, CreateOptions{ID: "tree-1"})
	if err != nil {
		t.Fatal(err)
	}
	// seq 2: shared user turn
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "start")}}}); err != nil {
		t.Fatal(err)
	}
	// seq 3: branch A model + message
	if err := s.Append(ctx,
		Event{Payload: SessionUpdatePayload{Config: &ConfigPatch{Model: SetField("model-a")}}},
		Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-a", ai.RoleUser, "branch A work")}}},
	); err != nil {
		t.Fatal(err)
	}
	branchAHead := s.Head() // seq 4

	// Switch back to seq 2 and start branch B.
	if err := s.SwitchBranch(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if s.Head() != 2 {
		t.Fatalf("Head after SwitchBranch = %d, want 2", s.Head())
	}
	// Persisted branch.switch survives Close + Open even before sending a message.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(ctx, "tree-1")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Head() != 2 {
		t.Fatalf("Head after reopen = %d, want 2", s.Head())
	}
	reopenSnap := s.Snapshot()
	if got := reopenSnap.Messages(); len(got) != 1 || got[0].ID != "u1" {
		t.Fatalf("branch at seq 2 messages = %+v", got)
	}
	if cfg := reopenSnap.Config(); cfg.Model != nil {
		t.Fatalf("branch A model leaked to ancestor: %+v", cfg.Model)
	}

	// Append branch B (seq 6: model-b, seq 7: message u-b).
	if err := s.Append(ctx,
		Event{Payload: SessionUpdatePayload{Config: &ConfigPatch{Model: SetField("model-b")}}},
		Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-b", ai.RoleUser, "branch B work")}}},
	); err != nil {
		t.Fatal(err)
	}
	branchBHead := s.Head()

	// Label seq 2 without holding writer lock.
	if err := store.SetAttrs(ctx, "tree-1", AttrsPatch{Labels: map[uint64]PatchField[string]{2: SetField("fork-point")}}); err != nil {
		t.Fatal(err)
	}

	tree := s.Tree()
	if tree.BranchCount() != 2 {
		t.Fatalf("BranchCount = %d, want 2 (leaves=%v)", tree.BranchCount(), tree.Leaves())
	}
	if tree.Label(2) != "fork-point" {
		t.Fatalf("Label(2) = %q, want fork-point", tree.Label(2))
	}
	if lca := tree.CommonAncestor(branchAHead, branchBHead); lca != 2 {
		t.Fatalf("CommonAncestor(%d, %d) = %d, want 2", branchAHead, branchBHead, lca)
	}
	abandoned := tree.Abandoned(branchAHead, branchBHead)
	if len(abandoned) != 2 || abandoned[0].Seq != 3 || abandoned[1].Seq != 4 {
		t.Fatalf("Abandoned(A->B) = %+v", abandoned)
	}

	// ResolveTarget on user message u-b jumps to its parent (seq 6) and pre-fills editor.
	target, ok := tree.ResolveTarget(branchBHead)
	if !ok || target.Head != 6 || target.EditorText != "branch B work" {
		t.Fatalf("ResolveTarget(user) = %+v, %v", target, ok)
	}
	// ResolveTarget on non-message node jumps to itself with empty editor.
	target, ok = tree.ResolveTarget(6)
	if !ok || target.Head != 6 || target.EditorText != "" {
		t.Fatalf("ResolveTarget(config) = %+v, %v", target, ok)
	}

	// SnapshotAt(branchAHead) isolates branch A without switching live Head.
	projA, err := s.SnapshotAt(branchAHead)
	if err != nil {
		t.Fatal(err)
	}
	if s.Head() != branchBHead {
		t.Fatalf("SnapshotAt mutated live Head: %d", s.Head())
	}
	if msgs := projA.Messages(); len(msgs) != 2 || msgs[1].ID != "u-a" {
		t.Fatalf("SnapshotAt(A) messages = %+v", msgs)
	}
	if cfg := projA.Config(); cfg.Model == nil || *cfg.Model != "model-a" {
		t.Fatalf("SnapshotAt(A) config = %+v", cfg)
	}
}

func TestBranchSummarizeAndContextEdit(t *testing.T) {
	ctx := context.Background()
	store, err := openStoreIn(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	s, err := store.Create(ctx, CreateOptions{ID: "tree-2"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// seq 2: u1, seq 3: u2
	if err := s.Append(ctx,
		Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "first")}}},
		Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u2", ai.RoleUser, "abandoned attempt")}}},
	); err != nil {
		t.Fatal(err)
	}

	// Branch back to seq 2 with a branch.summarize summary of seq 3.
	summary := eventText("bsum-1", ai.RoleUser, "Branch summary: explored attempt and found X")
	details := &CompactDetails{ReadFiles: []string{"a.go"}, ModifiedFiles: []string{"b.go"}}
	if err := s.SummarizeBranch(ctx, 2, 3, summary, nil, details); err != nil {
		t.Fatal(err)
	}
	bsumSeq := s.Head()
	bsumSnap := s.Snapshot()
	if got := bsumSnap.Messages(); len(got) != 2 || got[0].ID != "u1" || got[1].ID != "bsum-1" {
		t.Fatalf("after SummarizeBranch active = %+v", got)
	}

	// Append seq 5: u3, then omit u3 from model context via context.edit.
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u3", ai.RoleUser, "noisy output")}}}); err != nil {
		t.Fatal(err)
	}
	u3Seq := s.Head()
	if err := s.EditContext(ctx, ContextEditPayload{
		Target:    u3Seq,
		MessageID: "u3",
		Content:   ClearField[ai.Content](),
		Reason:    "overflow_recovery",
	}); err != nil {
		t.Fatal(err)
	}
	snap := s.Snapshot()
	if !snap.IsOmitted("u3") {
		t.Fatal("u3 should be marked omitted")
	}
	if active := snap.Messages(); len(active) != 2 || active[1].ID != "bsum-1" {
		t.Fatalf("omitted message still in Messages: %+v", active)
	}
	// Raw history still contains u3.
	if raw := snap.AllMessages(); len(raw) != 3 || raw[2].ID != "u3" {
		t.Fatalf("AllMessages should preserve omitted message: %+v", raw)
	}

	// Replace u1 content on this branch only.
	if err := s.EditContext(ctx, ContextEditPayload{
		Target:    2,
		MessageID: "u1",
		Content:   SetField(ai.TextContent("edited first")),
		Reason:    "trim",
	}); err != nil {
		t.Fatal(err)
	}
	editSnap := s.Snapshot()
	if active := editSnap.Messages(); len(active) != 2 || active[0].Text() != "edited first" {
		t.Fatalf("replaced content not applied: %+v", active)
	}

	// Switching to a sibling branch before the context.edit reveals original u1.
	if err := s.SwitchBranch(ctx, 3); err != nil {
		t.Fatal(err)
	}
	siblingSnap := s.Snapshot()
	if active := siblingSnap.Messages(); len(active) != 2 || active[0].Text() != "first" {
		t.Fatalf("context.edit leaked across branches: %+v", active)
	}
	_ = bsumSeq
}

func TestDetachedInferenceFinishAcrossBranchSwitch(t *testing.T) {
	ctx := context.Background()
	store, err := openStoreIn(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	s, err := store.Create(ctx, CreateOptions{ID: "tree-3"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "root prompt")}}}); err != nil {
		t.Fatal(err)
	}
	// Start standalone utility inference on branch A (seq 3).
	inf, err := s.StartInference(ctx, InferenceOptions{
		Purpose:  PurposeRecap,
		Provider: "test",
		Model:    ai.Model{ID: "m1"},
		Request:  &ai.Request{System: "recap", Messages: []ai.Message{eventText("r1", ai.RoleUser, "summarize")}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Switch back to seq 2 and add branch B message (seq 5).
	if err := s.SwitchBranch(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-b", ai.RoleUser, "new branch")}}}); err != nil {
		t.Fatal(err)
	}
	branchBHead := s.Head()

	// Finish branch A's inference while on branch B -> detached finish (parent=0).
	if err := inf.Finish(ctx, &ai.Response{
		Content:    ai.TextContent("done"),
		StopReason: ai.StopEndTurn,
		Usage:      ai.Usage{Input: 100, Output: 25},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if s.Head() != branchBHead {
		t.Fatalf("detached finish moved Head: got %d want %d", s.Head(), branchBHead)
	}
	snap := s.Snapshot()
	if snap.TotalUsage().Input != 100 || snap.TotalUsage().Output != 25 {
		t.Fatalf("TotalUsage = %+v", snap.TotalUsage())
	}
	// Switching back to branch A sees the inference cleanly closed.
	if err := s.SwitchBranch(ctx, inf.Ref().Seq); err != nil {
		t.Fatal(err)
	}
	snapA := s.Snapshot()
	if u := snapA.Unfinished(); len(u.Inferences) != 0 {
		t.Fatalf("branch A inference still unfinished after detached finish: %+v", u)
	}
}

func TestForkBranchedExtractsActivePathAndRemapsLabels(t *testing.T) {
	ctx := context.Background()
	store, err := openStoreIn(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	s, err := store.Create(ctx, CreateOptions{ID: "branched"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// seq 2: shared u1
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "shared")}}}); err != nil {
		t.Fatal(err)
	}
	// seq 3: abandoned branch A message
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-a", ai.RoleUser, "abandoned A")}}}); err != nil {
		t.Fatal(err)
	}
	// seq 4: branch.summarize onto seq 2 summarizing seq 3
	if err := s.SummarizeBranch(ctx, 2, 3, eventText("bsum", ai.RoleUser, "summary of A"), nil, nil); err != nil {
		t.Fatal(err)
	}
	bsumSeq := s.Head() // 4
	// seq 5: branch B message
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-b", ai.RoleUser, "keep B")}}}); err != nil {
		t.Fatal(err)
	}
	uBSeq := s.Head() // 5

	if err := store.SetAttrs(ctx, "branched", AttrsPatch{
		Labels: map[uint64]PatchField[string]{
			3:     SetField("abandoned-label"),
			uBSeq: SetField("target-label"),
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Default Fork extracts ONLY active path: [1, 2, 4(bsum), 5(u-b)] -> renumbered 1..4!
	extracted, err := store.Fork(ctx, "branched", ForkOptions{ID: "extracted"})
	if err != nil {
		t.Fatal(err)
	}
	defer extracted.Close()

	ep := extracted.Snapshot()
	if len(ep.Events()) != 4 {
		t.Fatalf("extracted events = %d, want 4", len(ep.Events()))
	}
	if msgs := ep.Messages(); len(msgs) != 3 || msgs[0].ID != "u1" || msgs[1].ID != "bsum" || msgs[2].ID != "u-b" {
		t.Fatalf("extracted active messages = %+v", msgs)
	}
	ea, err := store.Attrs(ctx, "extracted")
	if err != nil {
		t.Fatal(err)
	}
	if len(ea.Labels) != 1 || ea.Labels[4] != "target-label" {
		t.Fatalf("extracted remapped labels = %+v, want {4: target-label}", ea.Labels)
	}

	// FullTree Fork preserves both branches and original seqs.
	full, err := store.Fork(ctx, "branched", ForkOptions{ID: "full-clone", FullTree: true})
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	fullSnap := full.Snapshot()
	if full.Tree().BranchCount() != 2 || len(fullSnap.Events()) != 5 {
		t.Fatalf("full clone tree branches=%d events=%d", full.Tree().BranchCount(), len(fullSnap.Events()))
	}
	_ = bsumSeq
}

func TestExportJSONLAndHTML(t *testing.T) {
	ctx := context.Background()
	store := OpenMemoryStore("mem-proj", "/mem", "/mem")
	defer store.Close()

	s, err := store.Create(ctx, CreateOptions{ID: "exp-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "hello export")}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-a", ai.RoleUser, "branch A")}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SwitchBranch(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-b", ai.RoleUser, "branch B")}}}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	// Active-branch JSONL omits branch A.
	raw, err := store.Export(ctx, "exp-1", ExportOptions{Format: ExportJSONL})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 { // seq 1, 2, 5
		t.Fatalf("active JSONL lines = %d, want 3:\n%s", len(lines), string(raw))
	}
	for _, line := range lines {
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("invalid exported JSONL line: %v", err)
		}
	}

	// FullTree JSONL includes all events.
	fullRaw, err := store.Export(ctx, "exp-1", ExportOptions{Format: ExportJSONL, FullTree: true})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(strings.Split(strings.TrimSpace(string(fullRaw)), "\n")); n != 5 {
		t.Fatalf("full-tree JSONL lines = %d, want 5", n)
	}

	// HTML export renders active branch content.
	htmlBytes, err := store.Export(ctx, "exp-1", ExportOptions{Format: ExportHTML})
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlBytes)
	if !strings.Contains(html, "hello export") || !strings.Contains(html, "branch B") || strings.Contains(html, "branch A") {
		t.Fatalf("unexpected HTML export:\n%s", html)
	}
}

func TestExportHTMLHistoryChangesAndFullTree(t *testing.T) {
	ctx := context.Background()
	store := OpenMemoryStore("mem-proj", "/mem", "/mem")
	defer store.Close()

	s, err := store.Create(ctx, CreateOptions{ID: "exp-hist"})
	if err != nil {
		t.Fatal(err)
	}
	// seq 2: initial model + shared user turn
	if err := s.Append(ctx,
		Event{Payload: SessionUpdatePayload{Config: &ConfigPatch{Model: SetField("claude-sonnet-4")}}},
		Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "initial prompt")}}},
	); err != nil {
		t.Fatal(err)
	}
	u1Seq := s.Head()
	// branch A work
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-a", ai.RoleUser, "branch A attempt")}}}); err != nil {
		t.Fatal(err)
	}
	branchASeq := s.Head()
	// branch.summarize onto u1Seq summarizing branch A
	if err := s.SummarizeBranch(ctx, u1Seq, branchASeq, eventText("bsum", ai.RoleUser, "Branch A deadlocked"), nil, &CompactDetails{ReadFiles: []string{"auth.go"}}); err != nil {
		t.Fatal(err)
	}
	// model switch on branch B (claude-sonnet-4 -> gpt-5)
	if err := s.Append(ctx, Event{Payload: SessionUpdatePayload{Config: &ConfigPatch{Model: SetField("gpt-5")}}}); err != nil {
		t.Fatal(err)
	}
	// seq 6: noisy user message
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u-noise", ai.RoleUser, "noisy log")}}}); err != nil {
		t.Fatal(err)
	}
	noiseSeq := s.Head()
	// seq 7: context.edit omitting noisy message
	if err := s.EditContext(ctx, ContextEditPayload{
		Target:    noiseSeq,
		MessageID: "u-noise",
		Content:   ClearField[ai.Content](),
		Reason:    "overflow_recovery",
	}); err != nil {
		t.Fatal(err)
	}
	// context.compact through u1Seq
	if err := s.Append(ctx, Event{Payload: ContextCompactPayload{
		Through:      u1Seq,
		TokensBefore: 12000,
		Summary:      eventText("csum", ai.RoleUser, "Compacted summary"),
		Details:      &CompactDetails{ModifiedFiles: []string{"client.go"}},
	}}); err != nil {
		t.Fatal(err)
	}
	// formatted annotation
	if err := s.Append(ctx, Event{Payload: AnnotationAddPayload{Text: `/memory-recalled {"titles":["auth-guide"]}`}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAttrs(ctx, "exp-hist", AttrsPatch{
		Labels: map[uint64]PatchField[string]{u1Seq: SetField("baseline"), branchASeq: SetField("dead-end")},
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	// Single-branch HTML shows history mutations and hides sibling branch A.
	singleBytes, err := store.Export(ctx, "exp-hist", ExportOptions{Format: ExportHTML})
	if err != nil {
		t.Fatal(err)
	}
	single := string(singleBytes)
	for _, want := range []string{
		"baseline",
		"Summarized from #4 [dead-end]",
		"read: auth.go",
		"model → gpt-5",
		"omitted",
		"overflow_recovery",
		"Compacted through #3",
		"12000 tokens before",
		"modified: client.go",
		"compacted",
		"Active model context only",
		"Memory recalled: auth-guide",
	} {
		if !strings.Contains(single, want) {
			t.Fatalf("single-branch HTML missing %q:\n%s", want, single)
		}
	}
	if strings.Contains(single, "branch A attempt") {
		t.Fatalf("single-branch HTML leaked sibling branch A:\n%s", single)
	}

	// FullTree HTML includes the interactive session tree and both branches.
	fullBytes, err := store.Export(ctx, "exp-hist", ExportOptions{Format: ExportHTML, FullTree: true})
	if err != nil {
		t.Fatal(err)
	}
	full := string(fullBytes)
	for _, want := range []string{
		"Session Tree (2 branches)",
		"branch A attempt",
		"noisy log",
		`data-branch="4"`,
		`class="tree-btn`,
		`id="tree-search"`,
		`id="toggle-tree"`,
	} {
		if !strings.Contains(full, want) {
			t.Fatalf("full-tree HTML missing %q:\n%s", want, full)
		}
	}

	// Verify bookkeeping HEAD (inference.finish) rolls up in HTML tree instead of leaking,
	// superseded compactions are marked inactive, per-response KV cache & token usage appear,
	// tool executions show name+detail in Default, reminders collapse cleanly, and ResolveTarget strips reminders.
	s2, err := store.Create(ctx, CreateOptions{ID: "exp-edge"})
	if err != nil {
		t.Fatal(err)
	}
	remUser := eventText("u-rem", ai.RoleUser, "<system-reminder source=\"environment\">\ncwd: /tmp\n</system-reminder>\n\nreal prompt")
	if err := s2.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{remUser}}}); err != nil {
		t.Fatal(err)
	}
	remSeq := s2.Head()
	snap2 := s2.Snapshot()
	inf, err := s2.StartInference(ctx, InferenceOptions{
		Purpose:  PurposeTurn,
		TurnID:   "t1",
		Provider: "test",
		Model:    ai.Model{ID: "claude-sonnet-4"},
		Request:  &ai.Request{Messages: snap2.Messages()},
	})
	if err != nil {
		t.Fatal(err)
	}
	toolCallMsg := ai.Message{
		ID:   "a1",
		Role: ai.RoleAssistant,
		Content: ai.Content{
			ai.ToolCallBlock(ai.ToolCall{ID: "call-read-1", Name: "Read", Input: `{"file_path":"internal/auth/client.go"}`}),
		},
	}
	if err := inf.Finish(ctx, &ai.Response{
		Content:    toolCallMsg.Content,
		StopReason: ai.StopToolUse,
		Usage:      ai.Usage{Input: 300, Output: 90, CacheRead: 4200, CacheWrite: 150},
	}, nil,
		Event{Payload: MessageAppendPayload{Messages: []ai.Message{toolCallMsg}}},
	); err != nil {
		t.Fatal(err)
	}
	trMsg := ai.ToolResultsMessage(ai.ToolResult{ToolCallID: "call-read-1", ToolName: "Read", Content: ai.TextContent("package auth")})
	trMsg.ID = "tr1"
	if err := s2.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{trMsg}}}); err != nil {
		t.Fatal(err)
	}
	// Repeating the same model/provider in session.update should NOT emit a noisy no-op card.
	if err := s2.Append(ctx, Event{Payload: SessionUpdatePayload{
		Config: &ConfigPatch{Provider: SetField("test"), Model: SetField("claude-sonnet-4")},
	}}); err != nil {
		t.Fatal(err)
	}
	snap2b := s2.Snapshot()
	inf2, err := s2.StartInference(ctx, InferenceOptions{
		Purpose:  PurposeTurn,
		TurnID:   "t2",
		Provider: "test",
		Model:    ai.Model{ID: "claude-sonnet-4"},
		Request:  &ai.Request{Messages: snap2b.Messages()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := inf2.Finish(ctx, &ai.Response{
		Content:    ai.TextContent("reply **two** with `san` <script>alert(1)</script>"),
		StopReason: ai.StopEndTurn,
		Usage:      ai.Usage{Input: 5000, Output: 110, CacheRead: 0},
	}, nil,
		Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("a2", ai.RoleAssistant, "reply **two** with `san` <script>alert(1)</script>")}}},
	); err != nil {
		t.Fatal(err)
	}
	if err := s2.Append(ctx,
		Event{Payload: ContextCompactPayload{Through: remSeq, Summary: eventText("cs1", ai.RoleUser, "old summary")}},
		Event{Payload: ContextCompactPayload{Through: remSeq, Summary: eventText("cs2", ai.RoleUser, "new summary")}},
	); err != nil {
		t.Fatal(err)
	}
	_ = s2.Close()

	tree2, err := store.ReadTree(ctx, "exp-edge")
	if err != nil {
		t.Fatal(err)
	}
	if target, ok := tree2.ResolveTarget(remSeq); !ok || target.EditorText != "real prompt" {
		t.Fatalf("ResolveTarget should strip system-reminder, got %+v ok=%v", target, ok)
	}
	edgeHTML, err := store.Export(ctx, "exp-edge", ExportOptions{Format: ExportHTML, FullTree: true})
	if err != nil {
		t.Fatal(err)
	}
	edge := string(edgeHTML)
	if strings.Contains(edge, "inference.finish") {
		t.Fatalf("full-tree HTML leaked inference.finish bookkeeping node:\n%s", edge)
	}
	if strings.Contains(edge, "session update") {
		t.Fatalf("no-op session.update should not render a card:\n%s", edge)
	}
	if strings.Contains(edge, `<section class="msg tool">`) {
		t.Fatalf("matched tool result should merge into assistant card rather than rendering a separate tool card:\n%s", edge)
	}
	if strings.Contains(edge, "<script>alert(1)</script>") {
		t.Fatalf("assistant markdown leaked raw script tag:\n%s", edge)
	}
	for _, want := range []string{
		"superseded",
		`data-filter="default"`,
		`data-filter="no-tools"`,
		`data-filter="user"`,
		`data-filter="labeled"`,
		`data-filter="all"`,
		`data-kind="tool" data-default="1" data-tool="1"`,
		`Read internal/auth/client.go`,
		`Tool: Read <span class="tool-detail">internal/auth/client.go</span>`,
		`<div class="tool-part-hdr">Input</div>`,
		`<div class="tool-part-hdr">Result</div>`,
		`package auth`,
		`<div class="md"><p>reply <strong>two</strong> with <code>san</code>`,
		`<summary>Reminder · Environment</summary>`,
		`Expand reminders`,
		"KV Cache:",
		"ctx 4.5k",
		"in 300 · out 90",
		"cache read 4200 (93% hit)",
		"cache write 150",
		"cache read 0 (miss)",
	} {
		if !strings.Contains(edge, want) {
			t.Fatalf("expected %q in exported HTML:\n%s", want, edge)
		}
	}
	if _, err := store.Export(ctx, "exp-edge", ExportOptions{Format: ExportJSONL, FullTree: true, Seq: 99999}); err == nil {
		t.Fatal("expected error for invalid Seq with FullTree JSONL export")
	}
}

func TestAppendInvalidSelfParentDoesNotHang(t *testing.T) {
	ctx := context.Background()
	store := OpenMemoryStore("mem-proj", "/mem", "/mem")
	defer store.Close()

	s, err := store.Create(ctx, CreateOptions{ID: "cycle-guard"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Next seq is 2; passing Parent: 2 followed by inference.finish exercises
	// onCurBranch before ApplyEventBatch validation runs.
	err = s.Append(ctx,
		Event{Parent: 2, Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "bad")}}},
		Event{Source: &EventRef{Seq: 1}, Payload: InferenceFinishPayload{Outcome: OutcomeSuccess}},
	)
	if err == nil {
		t.Fatal("expected validation error for self-parent event")
	}
}

func TestContextEditPreservesToolCallPairing(t *testing.T) {
	ctx := context.Background()
	store := OpenMemoryStore("mem-proj", "/mem", "/mem")
	defer store.Close()

	s, err := store.Create(ctx, CreateOptions{ID: "tool-pair-edit"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// seq 2: user prompt
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "run tool")}}}); err != nil {
		t.Fatal(err)
	}
	inf, err := s.StartInference(ctx, InferenceOptions{
		Purpose:  PurposeTurn,
		TurnID:   "turn-1",
		Provider: "test",
		Model:    ai.Model{ID: "m1"},
		Request:  &ai.Request{Messages: []ai.Message{eventText("u1", ai.RoleUser, "run tool")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	callMsg := ai.Message{
		ID:   "a1",
		Role: ai.RoleAssistant,
		Content: ai.Content{
			ai.TextBlock("calling tool"),
			ai.ToolCallBlock(ai.ToolCall{ID: "call-1", Name: "Read", Input: `{"path":"a.go"}`}),
		},
	}
	if err := inf.Finish(ctx, &ai.Response{Content: callMsg.Content, StopReason: ai.StopToolUse}, nil,
		Event{Payload: MessageAppendPayload{Messages: []ai.Message{callMsg}}},
	); err != nil {
		t.Fatal(err)
	}
	callSnap := s.Snapshot()
	callSeq := callSnap.MessageSeq("a1")
	resultMsg := ai.Message{
		ID:   "tr1",
		Role: ai.RoleUser,
		Content: ai.Content{
			ai.ToolResultBlock(ai.ToolResult{ToolCallID: "call-1", ToolName: "Read", Content: ai.TextContent("body")}),
		},
	}
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{resultMsg}}}); err != nil {
		t.Fatal(err)
	}
	resultSnap := s.Snapshot()
	resultSeq := resultSnap.MessageSeq("tr1")

	// Omitting the assistant message while its tool_result is active must fail.
	if err := s.EditContext(ctx, ContextEditPayload{
		Target:    callSeq,
		MessageID: "a1",
		Content:   ClearField[ai.Content](),
		Reason:    "bad-omit",
	}); err == nil {
		t.Fatal("expected error when omitting assistant message with active tool_result")
	}
	// Omitting the tool_result while its tool_call is active must also fail.
	if err := s.EditContext(ctx, ContextEditPayload{
		Target:    resultSeq,
		MessageID: "tr1",
		Content:   ClearField[ai.Content](),
		Reason:    "bad-omit-result",
	}); err == nil {
		t.Fatal("expected error when omitting tool_result with active tool_call")
	}
	// Editing text while preserving the tool_result block is allowed.
	if err := s.EditContext(ctx, ContextEditPayload{
		Target:    resultSeq,
		MessageID: "tr1",
		Content: SetField(ai.Content{
			ai.ToolResultBlock(ai.ToolResult{ToolCallID: "call-1", ToolName: "Read", Content: ai.TextContent("trimmed")}),
		}),
		Reason: "trim-result",
	}); err != nil {
		t.Fatalf("editing tool_result body while keeping pairing should succeed: %v", err)
	}
	snap := s.Snapshot()
	if snap.BranchCount() != s.Tree().BranchCount() {
		t.Fatalf("BranchCount mismatch: proj=%d tree=%d", snap.BranchCount(), s.Tree().BranchCount())
	}
}
