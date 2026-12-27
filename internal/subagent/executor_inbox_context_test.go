package subagent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	agenttools "github.com/genai-io/san/internal/tool/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func TestSubagentExcludesPeerAndRejectsSubagentContext(t *testing.T) {
	store, parent := continuationSessions(t, "context-owner")
	driver := aitest.New(
		aitest.Asks(ai.ToolCall{ID: "call-peer", Name: tool.ToolPeer, Input: `{"action":"list"}`}),
		aitest.Says("finished"),
	)
	e := NewExecutor(continuationProvider{driver}, t.TempDir(), "aitest", nil)
	e.SetParentPermissionMode(func() PermissionMode { return PermissionBypass })
	e.SetDisabledTools(map[string]bool{tool.ToolPeer: false})
	bindContinuationSessions(t, e, store, parent)
	worker, err := e.RunBackground(tool.AgentExecRequest{Agent: "no-peer", Prompt: "try peer"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { task.Default().Remove(worker.GetID()) })
	if !worker.WaitForCompletion(5 * time.Second) {
		t.Fatal("worker did not finish")
	}

	// Peer must never be exposed in subagent tool schemas.
	for _, s := range driver.Last().Tools {
		if s.Name == tool.ToolPeer {
			t.Fatalf("subagent received parent-only tool %s", s.Name)
		}
	}
	// Direct invocation from a subagent context is also rejected.
	res := agenttools.NewPeerTool().Execute(tool.WithAgentID(context.Background(), worker.GetID()), map[string]any{
		"action":  "send",
		"to":      "desk",
		"message": "from worker",
	}, ".")
	if res.Success || !strings.Contains(res.Error, "only the main conversation") {
		t.Fatalf("expected subagent Peer rejection, got %+v", res)
	}
}
