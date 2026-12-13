package inspector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestInspectorTreeEndpointAndBranchState(t *testing.T) {
	ctx := context.Background()
	store, err := session.OpenStore(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	s, err := store.Create(ctx, session.CreateOptions{ID: "insp-tree"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("root")}}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u-a", Role: ai.RoleUser, Content: ai.TextContent("branch A")}}}},
	); err != nil {
		t.Fatal(err)
	}
	if err := s.SwitchBranch(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u-b", Role: ai.RoleUser, Content: ai.TextContent("branch B")}}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAttrs(ctx, session.AttrsPatch{Labels: map[uint64]session.PatchField[string]{2: session.SetField("fork-here")}}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	srv := New(store)
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/sessions/insp-tree/tree", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tree status = %d body = %s", rec.Code, rec.Body.String())
	}
	var tv treeView
	if err := json.Unmarshal(rec.Body.Bytes(), &tv); err != nil {
		t.Fatal(err)
	}
	if tv.Head != 5 || tv.Branches != 2 || tv.Labels[2] != "fork-here" {
		t.Fatalf("unexpected treeView: %+v", tv)
	}
	if len(tv.Nodes) != 4 { // seq 1, 2, 3, 5 (seq 4 is branch.update meta event)
		t.Fatalf("tree nodes = %d, want 4: %+v", len(tv.Nodes), tv.Nodes)
	}

	// GET /state/0 returns active branch context (root + branch B, NOT branch A).
	stReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/sessions/insp-tree/state/0", nil)
	stRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /state/0 status = %d body = %s", stRec.Code, stRec.Body.String())
	}
	var st nativeState
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Head != 5 || st.Branches != 2 || len(st.Context.Messages) != 2 || st.Context.Messages[1].ID != "u-b" {
		t.Fatalf("unexpected branch state: head=%d branches=%d msgs=%+v", st.Head, st.Branches, st.Context.Messages)
	}
}
