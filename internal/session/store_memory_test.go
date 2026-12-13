package session

import (
	"context"
	"errors"
	"testing"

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
	if err := store.Delete(ctx, "m1"); !errors.Is(err, ErrPinned) {
		t.Fatalf("Delete pinned = %v, want ErrPinned", err)
	}
	if err := store.SetAttrs(ctx, "m1", AttrsPatch{Pinned: SetField(false)}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "m1"); err != nil {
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
	if got := reopenedSnap.ActiveMessages(); len(got) != 1 || got[0].Text() != "hi" {
		t.Fatalf("reopened messages = %+v", got)
	}
}
