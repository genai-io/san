package session

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/sdk-go/pkg/ai"
	sdksession "github.com/genai-io/sdk-go/pkg/session"
)

func TestMemoryStoreFullLifecycle(t *testing.T) {
	ctx := context.Background()
	store := OpenMemoryStore("proj-mem", "/ws", "/ws")
	defer store.Close()

	s, err := store.NewDraft(ctx, CreateOptions{ID: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u1", ai.RoleUser, "hi")}}}); err != nil {
		t.Fatal(err)
	}
	// Busy check matches disk store.
	if _, err := store.Open(ctx, "m1"); !errors.Is(err, sdksession.ErrBusy) {
		t.Fatalf("Open while active = %v, want ErrBusy", err)
	}
	// Standalone request blob works in memory.
	digest, err := s.PutRequest(ctx, StandaloneRequest{System: "sys", Messages: []ai.Message{eventText("u1", ai.RoleUser, "hi")}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := s.Request(ctx, digest)
	if err != nil || req.System != "sys" {
		t.Fatalf("Request = %+v, %v", req, err)
	}
	if err := s.SetAttrs(ctx, AttrsPatch{Title: SetField("Ephemeral"), Pinned: SetField(true)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// List & Get work without writer.
	page, err := store.List(ctx, ListQuery{WithMessages: true})
	if err != nil || len(page.Items) != 1 || page.Items[0].DisplayTitle() != "Ephemeral" {
		t.Fatalf("List = %+v, %v", page, err)
	}
	// Pinned blocks Delete.
	if err := store.Delete(ctx, "m1", DeleteOptions{}); !errors.Is(err, ErrPinned) {
		t.Fatalf("Delete pinned = %v, want ErrPinned", err)
	}
	if err := store.SetAttrs(ctx, "m1", AttrsPatch{Pinned: SetField(false)}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "m1", DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Restore(ctx, "m1"); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopenedSnap := reopened.Snapshot()
	if got := reopenedSnap.Messages(); len(got) != 1 || got[0].Text() != "hi" {
		t.Fatalf("reopened messages = %+v", got)
	}

	// Standalone InferenceRequest reconstruction works on both Session and Store.
	inf, err := reopened.StartInference(ctx, InferenceOptions{
		Purpose:  PurposeRecap,
		Provider: "test",
		Model:    ai.Model{ID: "m1"},
		Request:  &ai.Request{System: "recap-sys", Messages: []ai.Message{eventText("r1", ai.RoleUser, "recap")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := inf.Finish(ctx, &ai.Response{Content: ai.TextContent("ok"), StopReason: ai.StopEndTurn}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.InferenceRequest(ctx, inf.Ref().Seq); err != nil || got.System != "recap-sys" {
		t.Fatalf("Session.InferenceRequest = %+v, %v", got, err)
	}
	if got, err := store.InferenceRequest(ctx, "m1", inf.Ref().Seq); err != nil || got.System != "recap-sys" {
		t.Fatalf("Store.InferenceRequest = %+v, %v", got, err)
	}

	// Attrs returns an isolated copy of Labels.
	if err := store.SetAttrs(ctx, "m1", AttrsPatch{Labels: map[uint64]PatchField[string]{2: SetField("checkpoint")}}); err != nil {
		t.Fatal(err)
	}
	attrsCopy, err := store.Attrs(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	attrsCopy.Labels[2] = "mutated"
	attrsFresh, err := store.Attrs(ctx, "m1")
	if err != nil || attrsFresh.Labels[2] != "checkpoint" {
		t.Fatalf("Attrs mutated internal map: %+v, %v", attrsFresh.Labels, err)
	}

	// PersistToolResult never touches disk on a memory store.
	if err := store.PersistToolResult("m1", "call-1", "data"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("PersistToolResult on memory store = %v, want os.ErrNotExist", err)
	}

	// Fork on memory store clears GroupHint and tombstones unfinished background todos.
	bgItem := todo.Item{
		ID:       "t1",
		Subject:  "bg worker",
		Status:   todo.StatusInProgress,
		Metadata: map[string]any{"background_task_id": "bg-1"},
	}
	if err := reopened.Append(ctx, Event{Payload: SessionUpdatePayload{State: &StatePatch{
		GroupHint: SetField(GroupHint{GroupID: "team", MemberID: "lead"}),
		Todos:     SetField([]todo.Item{bgItem}),
	}}}); err != nil {
		t.Fatal(err)
	}
	forked, err := store.Fork(ctx, "m1", ForkOptions{ID: "m1-fork"})
	if err != nil {
		t.Fatal(err)
	}
	defer forked.Close()
	forkSnap := forked.Snapshot()
	forkState := forkSnap.State()
	if forkState.GroupHint != nil {
		t.Fatalf("memory fork retained GroupHint: %+v", forkState.GroupHint)
	}
	if forkState.Todos == nil || len(*forkState.Todos) != 1 || (*forkState.Todos)[0].Status != todo.StatusDeleted {
		t.Fatalf("memory fork did not tombstone background todo: %+v", forkState.Todos)
	}

	if err := store.Delete(ctx, "m1-fork", DeleteOptions{Permanent: true}); !errors.Is(err, sdksession.ErrBusy) {
		t.Fatalf("Delete(Permanent) open memory session = %v, want ErrBusy", err)
	}
	_ = forked.Close()
	if err := store.SetAttrs(ctx, "m1-fork", AttrsPatch{Pinned: SetField(true)}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "m1-fork", DeleteOptions{Permanent: true}); !errors.Is(err, ErrPinned) {
		t.Fatalf("Delete(Permanent) pinned memory session = %v, want ErrPinned", err)
	}
	if err := store.SetAttrs(ctx, "m1-fork", AttrsPatch{Pinned: ClearField[bool]()}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "m1-fork", DeleteOptions{Permanent: true}); err != nil {
		t.Fatalf("Delete(Permanent) live memory session: %v", err)
	}
	if err := store.Delete(ctx, "m1-fork", DeleteOptions{Permanent: true}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Delete(Permanent) missing memory session = %v, want ErrNotExist", err)
	}
	_ = reopened.Close()
	if err := store.Delete(ctx, "m1", DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "m1", DeleteOptions{Permanent: true}); err != nil {
		t.Fatalf("Delete(Permanent) trashed memory session: %v", err)
	}
	if page, err := store.List(ctx, ListQuery{Visibility: VisibleAll}); err != nil || len(page.Items) != 0 {
		t.Fatalf("List after Delete(Permanent) = %+v, %v", page, err)
	}

	if _, err := store.Clean(ctx, CleanOptions{IDs: []string{"../bad"}}); err == nil {
		t.Fatalf("Clean on memory store accepted invalid ID")
	}
	if _, err := store.Clean(ctx, CleanOptions{Limit: -1}); err == nil {
		t.Fatalf("Clean on memory store accepted negative limit")
	}
	if _, err := store.Clean(ctx, CleanOptions{InactiveAfter: -1}); err == nil {
		t.Fatalf("Clean on memory store accepted negative retention age")
	}
	if res, err := store.Clean(ctx, CleanOptions{}); err != nil || len(res.Trashed) != 0 || len(res.Purged) != 0 {
		t.Fatalf("Clean on memory store = %+v, %v", res, err)
	}
}
