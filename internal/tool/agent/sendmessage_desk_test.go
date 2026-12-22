package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/tool"
)

func TestSendMessageToDesk(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	desk.BindSession(func() string { return "sess-worker" })
	t.Cleanup(func() {
		desk.Leave()
		desk.BindSession(nil)
	})

	if _, err := desk.Join(desk.Member{Name: "api", Role: "API worker", Cwd: "/tmp/api"}); err != nil {
		t.Fatalf("desk.Join: %v", err)
	}

	sm := NewSendMessageTool()
	res := sm.Execute(context.Background(), map[string]any{
		"to":           "desk",
		"subject":      "migrations ready",
		"message":      "done with step 1",
		"broadcast_id": "bc-42",
	}, ".")
	if !res.Success {
		t.Fatalf("Execute to desk failed: %s", res.Error)
	}
	if !strings.Contains(res.Output, "Desk is offline") {
		t.Fatalf("unexpected output: %q", res.Output)
	}

	inbox := desk.DeskInbox()
	if len(inbox) != 1 || inbox[0].From != "api" || inbox[0].Broadcast == nil || inbox[0].Broadcast.ID != "bc-42" || inbox[0].Content != "done with step 1" {
		t.Fatalf("unexpected desk inbox: %+v", inbox)
	}

	subCtx := tool.WithAgentID(context.Background(), "sub-1")
	subRes := sm.Execute(subCtx, map[string]any{"to": "desk", "message": "from subagent"}, ".")
	if subRes.Success || !strings.Contains(subRes.Error, "only the main conversation") {
		t.Fatalf("subagent should be blocked from reporting to desk: %+v", subRes)
	}
}
