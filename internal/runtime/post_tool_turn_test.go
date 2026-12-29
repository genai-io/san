package runtime

import (
	"context"
	"iter"
	"testing"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/setting"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func TestRecordedRuntimeDeliversToolResultBeforeEmptyEndTurn(t *testing.T) {
	mainSession := mainSessionFixture(t)
	data := setting.NewData()
	const toolName = "mcp__fixture__preview"
	data.Permissions.Allow = []string{toolName}

	fixture := sdkagent.ToolFunc(toolName, "generate preview", func(context.Context, struct{}) (sdkagent.Result, error) {
		return sdkagent.TextResult("SAFE PREVIEW SUMMARY"), nil
	})
	sawToolResult := false
	emptyStep := func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
		for _, m := range req.Messages {
			for _, tr := range m.ToolResults() {
				if tr.ToolCallID == "call-1" && tr.Content.Text() == "SAFE PREVIEW SUMMARY" {
					sawToolResult = true
				}
			}
		}
		return aitest.Replies(ai.Response{
			Content: ai.Content{
				ai.ReasoningBlock(ai.ReasoningItem{
					API:              ai.APIOpenAIResponses,
					ID:               "rs_empty",
					EncryptedContent: "enc_only",
				}),
			},
			StopReason: ai.StopEndTurn,
		})(ctx, req)
	}
	driver := aitest.New(
		aitest.Replies(ai.Response{
			Content:    ai.Content{ai.ToolCallBlock(ai.ToolCall{ID: "call-1", Name: toolName, Input: `{}`})},
			StopReason: ai.StopToolUse,
		}),
		emptyStep,
		emptyStep,
		emptyStep,
	)

	policy := PermissionPolicy{Settings: data, Session: setting.NewSessionPermissions()}
	params := BuildParams{
		Provider:         headlessProvider{driver},
		ModelID:          "fake",
		CWD:              t.TempDir(),
		MCPTools:         []core.Tool{fixture},
		SessionID:        mainSession.Session.ID(),
		Recording:        mainSession.Session,
		PermissionRules:  policy.Decide,
		CanApproveByHook: policy.CanApproveByHook,
	}
	rt := &Runtime{}
	if err := rt.Start(params, nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopRuntime(t, rt)

	if err := rt.SendInput(PendingInput{
		Message:     core.UserMessage("generate preview", nil),
		FromUser:    true,
		UserRequest: "generate preview",
	}); err != nil {
		t.Fatalf("SendInput: %v", err)
	}

	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	var turnEnd core.TurnEnded
	for done := false; !done; {
		select {
		case ev, ok := <-rt.Outbox():
			if !ok {
				t.Fatal("outbox closed before TurnEnded")
			}
			switch e := ev.(type) {
			case core.TurnEnded:
				turnEnd = e
				if e.Result.Finalization != nil {
					e.Result.Finalization.Acknowledge(core.ErrTurnCompleted)
				}
				done = true
			case core.AgentStopped:
				t.Fatalf("unexpected AgentStopped: %v", e.Err)
			}
		case <-timeout.C:
			t.Fatal("timed out waiting for TurnEnded")
		}
	}

	if !sawToolResult {
		t.Fatal("second inference did not receive the executed tool result")
	}
	// Step 1 tool call + Step 2 initial attempt + 2 default post-tool empty-reply retries.
	if driver.Calls() != 4 {
		t.Fatalf("driver calls = %d, want 4", driver.Calls())
	}
	if turnEnd.Result.StopReason != core.StopEndTurn || turnEnd.Result.ToolUses != 1 || turnEnd.Result.Steps != 2 {
		t.Fatalf("result = %+v, want StopEndTurn with 1 tool use and 2 steps", turnEnd.Result)
	}
	if err := mainSession.Session.Err(); err != nil {
		t.Fatalf("session recording error: %v", err)
	}
	snap := mainSession.Session.Snapshot()
	if got := snap.State().UserTurns; got == nil || *got != 1 {
		t.Fatalf("UserTurns = %v, want 1", got)
	}
}
