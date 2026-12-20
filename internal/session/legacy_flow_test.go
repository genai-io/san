package session

import (
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestLegacyFlowInferencePurposeReplays(t *testing.T) {
	store := cleanStore(t)
	owner := createTyped(t, store, CreateOptions{ID: "legacy-flow-purpose"})
	c := owner.Completion("flow", eventText("goal", ai.RoleUser, "historical draft"))
	finish, err := c.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{Messages: []ai.Message{eventText("goal", ai.RoleUser, "historical draft")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(t.Context(), &ai.Response{Content: ai.TextContent("ok")}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := store.Open(t.Context(), "legacy-flow-purpose")
	if err != nil {
		t.Fatalf("reopen session with legacy flow purpose: %v", err)
	}
	defer func() { _ = reloaded.Close() }()
	p := reloaded.Snapshot()
	if len(p.Messages()) != 0 || len(p.Unfinished().Inferences) != 0 {
		t.Fatalf("unexpected replay state: msgs=%d unfinished=%d", len(p.Messages()), len(p.Unfinished().Inferences))
	}
}
