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
	// Persisted branch.update survives Close + Open even before sending a message.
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
	if got := reopenSnap.ActiveMessages(); len(got) != 1 || got[0].ID != "u1" {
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

	// ProjectAt(branchAHead) isolates branch A without switching live Head.
	projA, err := s.ProjectAt(branchAHead)
	if err != nil {
		t.Fatal(err)
	}
	if s.Head() != branchBHead {
		t.Fatalf("ProjectAt mutated live Head: %d", s.Head())
	}
	if msgs := projA.ActiveMessages(); len(msgs) != 2 || msgs[1].ID != "u-a" {
		t.Fatalf("ProjectAt(A) messages = %+v", msgs)
	}
	if cfg := projA.Config(); cfg.Model == nil || *cfg.Model != "model-a" {
		t.Fatalf("ProjectAt(A) config = %+v", cfg)
	}
}

func TestBranchCompactAndContextUpdate(t *testing.T) {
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

	// Branch back to seq 2 with a branch.compact summary of seq 3.
	summary := eventText("bsum-1", ai.RoleUser, "Branch summary: explored attempt and found X")
	details := &CompactDetails{ReadFiles: []string{"a.go"}, ModifiedFiles: []string{"b.go"}}
	if err := s.CompactBranch(ctx, 2, 3, summary, nil, details); err != nil {
		t.Fatal(err)
	}
	bsumSeq := s.Head()
	bsumSnap := s.Snapshot()
	if got := bsumSnap.ActiveMessages(); len(got) != 2 || got[0].ID != "u1" || got[1].ID != "bsum-1" {
		t.Fatalf("after CompactBranch active = %+v", got)
	}

	// Append seq 5: u3, then omit u3 from model context via context.update.
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u3", ai.RoleUser, "noisy output")}}}); err != nil {
		t.Fatal(err)
	}
	u3Seq := s.Head()
	if err := s.UpdateContext(ctx, ContextUpdatePayload{
		Target:    u3Seq,
		MessageID: "u3",
		Content:   ClearField[ai.Content](),
		Reason:    "overflow_recovery",
	}); err != nil {
		t.Fatal(err)
	}
	snap := s.Snapshot()
	if !snap.ContextOmitted("u3") {
		t.Fatal("u3 should be marked omitted")
	}
	if active := snap.ActiveMessages(); len(active) != 2 || active[1].ID != "bsum-1" {
		t.Fatalf("omitted message still in ActiveMessages: %+v", active)
	}
	// Raw history still contains u3.
	if raw := snap.Messages(); len(raw) != 3 || raw[2].ID != "u3" {
		t.Fatalf("raw Messages should preserve omitted message: %+v", raw)
	}

	// Replace u1 content on this branch only.
	if err := s.UpdateContext(ctx, ContextUpdatePayload{
		Target:    2,
		MessageID: "u1",
		Content:   SetField(ai.TextContent("edited first")),
		Reason:    "trim",
	}); err != nil {
		t.Fatal(err)
	}
	editSnap := s.Snapshot()
	if active := editSnap.ActiveMessages(); len(active) != 2 || active[0].Text() != "edited first" {
		t.Fatalf("replaced content not applied: %+v", active)
	}

	// Switching to a sibling branch before the context.update reveals original u1.
	if err := s.SwitchBranch(ctx, 3); err != nil {
		t.Fatal(err)
	}
	siblingSnap := s.Snapshot()
	if active := siblingSnap.ActiveMessages(); len(active) != 2 || active[0].Text() != "first" {
		t.Fatalf("context.update leaked across branches: %+v", active)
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
	// seq 4: branch.compact onto seq 2 summarizing seq 3
	if err := s.CompactBranch(ctx, 2, 3, eventText("bsum", ai.RoleUser, "summary of A"), nil, nil); err != nil {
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
	if msgs := ep.ActiveMessages(); len(msgs) != 3 || msgs[0].ID != "u1" || msgs[1].ID != "bsum" || msgs[2].ID != "u-b" {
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
