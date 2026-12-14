package runtime

import (
	"context"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestAbandonedBranchMessagesHonorsContextUpdateAndCumulativeFiles(t *testing.T) {
	ctx := context.Background()
	store := session.OpenMemoryStore("proj", "/ws", "/ws")
	defer store.Close()

	s, err := store.Create(ctx, session.CreateOptions{ID: "rt-branch"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	u1 := ai.Message{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("base")}
	u2 := ai.Message{ID: "u2", Role: ai.RoleUser, Content: ai.TextContent("keep me")}
	u3 := ai.Message{ID: "u3", Role: ai.RoleUser, Content: ai.TextContent("omit me")}
	if err := s.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{u1}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{u2}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{u3}}},
	); err != nil {
		t.Fatal(err)
	}
	// Omit u3 on branch A before branching back to seq 2.
	if err := s.EditContext(ctx, session.ContextEditPayload{
		Target:    4,
		MessageID: "u3",
		Content:   session.ClearField[ai.Content](),
		Reason:    "prune",
	}); err != nil {
		t.Fatal(err)
	}

	tree := s.Tree()
	abandoned := tree.Abandoned(s.Head(), 2)
	msgs, _, _ := abandonedBranchMessages(abandoned)
	if len(msgs) != 1 || msgs[0].ID != "u2" {
		t.Fatalf("abandoned messages = %+v, want only u2", msgs)
	}

	// Verify SwitchBranch resets runtime projection cleanly.
	rt := &Runtime{}
	proj, err := rt.SwitchBranch(ctx, s, 2)
	if err != nil {
		t.Fatal(err)
	}
	if proj.Head() != 2 || len(proj.ActiveMessages()) != 1 || proj.ActiveMessages()[0].ID != "u1" {
		t.Fatalf("SwitchBranch projection = head:%d msgs:%+v", proj.Head(), proj.ActiveMessages())
	}
	_ = core.KeepRecentTokens
}

func TestAbandonedBranchMessagesDeduplicatesAcceptedAndCompacted(t *testing.T) {
	ctx := context.Background()
	store := session.OpenMemoryStore("proj", "/ws", "/ws")
	defer store.Close()

	s, err := store.Create(ctx, session.CreateOptions{ID: "rt-dedup"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	uBase := ai.Message{ID: "u-base", Role: ai.RoleUser, Content: ai.TextContent("base")}
	uOld := ai.Message{ID: "u-old", Role: ai.RoleUser, Content: ai.TextContent("old before compact")}
	uQueued := ai.Message{ID: "u-q", Role: ai.RoleUser, Content: ai.TextContent("queued once")}
	sum := ai.Message{ID: "sum-1", Role: ai.RoleUser, Content: ai.TextContent(core.FormatCompactSummary("compacted old"))}
	if err := s.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{uBase}}}, // seq 2
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{uOld}}},  // seq 3
		session.Event{Payload: session.ContextCompactPayload{
			Summary: sum,
			Through: 3,
			Details: &session.CompactDetails{ReadFiles: []string{"old.go"}},
		}}, // seq 4
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{uQueued}, Accepted: true}}, // seq 5
	); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, session.Event{
		Source:  &session.EventRef{Seq: 5},
		Payload: session.MessageAppendPayload{Messages: []ai.Message{uQueued}},
	}); err != nil {
		t.Fatal(err)
	}

	tree := s.Tree()
	abandoned := tree.Abandoned(s.Head(), 2)
	msgs, prevRead, _ := abandonedBranchMessages(abandoned)
	if len(msgs) != 2 || msgs[0].ID != "sum-1" || msgs[1].ID != "u-q" {
		t.Fatalf("abandoned messages = %+v, want [sum-1 u-q]", msgs)
	}
	if len(prevRead) != 1 || prevRead[0] != "old.go" {
		t.Fatalf("prevRead = %v, want [old.go]", prevRead)
	}
}
