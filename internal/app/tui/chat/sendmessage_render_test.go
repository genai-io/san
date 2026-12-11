package chat

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

func TestUnnamedAgentMessageUsesLaunchDescription(t *testing.T) {
	launch := core.ToolCall{ID: "launch", Name: "Agent", Input: `{"description":"Audit blueprint editing workflows","prompt":"Long internal instructions"}`}
	m := NewModel(100)
	m.Messages = []core.ChatMessage{
		{ToolCalls: []core.ToolCall{launch}},
		{ToolResult: &core.ToolResult{ToolCallID: launch.ID}, ToolDetails: toolresult.AgentDetails{Identity: toolresult.AgentIdentity{ID: "b3dc75f4"}}},
	}
	params := ToolCallsParams{Width: 100, ToolCalls: []core.ToolCall{launch}, AgentIdentities: m.AgentDisplaySnapshot()}
	if got := ansi.Strip(RenderToolCalls(params)); !strings.HasPrefix(got, "● Audit blueprint editing workflows\n") {
		t.Fatalf("unexpected launch heading: %q", got)
	}
	params.ToolCalls = []core.ToolCall{{ID: "mail", Name: tool.ToolSendMessage, Input: `{"to":"b3dc75f4","subject":"Continue across progress checkpoints"}`}}
	params.ResultMap = map[string]ToolResultData{"mail": {Content: toolresult.SendMessageQueuedPrefix + "task b3dc75f4"}}
	if got := ansi.Strip(RenderToolCalls(params)); got != "● To Audit blueprint editing workflows: Continue across progress checkpoints · Queued\n" {
		t.Fatalf("unexpected message heading: %q", got)
	}
}

func TestSendMessageBrokerReceiptIsInline(t *testing.T) {
	call := core.ToolCall{ID: "message", Name: tool.ToolSendMessage, Input: `{"to":"worker-1","subject":"Finalize metadata\nbefore publication"}`}
	params := ToolCallsParams{
		ToolCalls:       []core.ToolCall{call},
		Width:           80,
		AgentIdentities: map[string]AgentDisplay{"worker-1": {ID: "worker-1", Name: "gateway-openapi"}},
	}
	if got := ansi.Strip(RenderToolCalls(params)); got != "● To gateway-openapi: Finalize metadata before publication\n" {
		t.Fatalf("pending call should not claim that it was queued: %q", got)
	}
	params.ResultMap = map[string]ToolResultData{
		call.ID: {ToolName: call.Name, Content: "Message accepted and queued for gateway-openapi (task worker-1); the recipient reads queued messages at its next step."},
	}
	if got := ansi.Strip(RenderToolCalls(params)); got != "● To gateway-openapi: Finalize metadata before publication · Queued\n" {
		t.Fatalf("expected one message row with a queue status: %q", got)
	}
	for _, width := range []int{24, 32, 40} {
		params.Width = width
		got := ansi.Strip(RenderToolCalls(params))
		if !strings.HasSuffix(got, " · Queued\n") || strings.Contains(got, ": ·") || strings.Count(got, "\n") != 1 || ansi.StringWidth(strings.TrimSuffix(got, "\n")) > width {
			t.Errorf("width %d: the recipient and status should stay on one clean row: %q", width, got)
		}
	}
	params.Width = 80
	params.ToolCalls[0].Input = `{"to":"worker-1","message":"internal body"}`
	if got := ansi.Strip(RenderToolCalls(params)); got != "● To gateway-openapi · Queued\n" {
		t.Errorf("subjectless message should show recipient and status only: %q", got)
	}
}

func TestSendMessageGroupReceiptsAreInline(t *testing.T) {
	call := core.ToolCall{ID: "message", Name: tool.ToolSendMessage, Input: `{"to":"web","subject":"API · schema","message":"Full first line\n  Second indented line"}`}
	for _, tc := range []struct{ receipt, timing string }{
		{"offline", "Recipient offline"},
		{"waits for its user", "Held for user input"},
		{"waits on its user's approval", "Recipient awaiting approval"},
		{"reads it between steps", "Delivery between tool calls"},
		{"awaiting next turn", "Delivery on the next turn"},
	} {
		t.Run(tc.receipt, func(t *testing.T) {
			data := ToolResultData{ToolName: call.Name, Content: "Queued · " + tc.receipt + "; @web will read this later."}
			// A replay need not have the member roster to display @web.
			p := ToolCallsParams{ToolCalls: []core.ToolCall{call}, Width: 80, ResultMap: map[string]ToolResultData{call.ID: data}}
			want := "● To @web: API · schema · Queued (" + tc.timing + ")\n"
			if got := ansi.Strip(RenderToolCalls(p)); got != want {
				t.Fatalf("compact receipt = %q, want %q", got, want)
			}
			p.Width = 42
			if got := ansi.Strip(RenderToolCalls(p)); got != "● To @web: API · schema · Queued\n" {
				t.Fatalf("drop the qualifier before cutting the subject: %q", got)
			}
			p.Width = 18
			if got := ansi.Strip(RenderToolCalls(p)); got != "● To @web · Queued\n" {
				t.Fatalf("narrow row should keep recipient and primary status: %q", got)
			}
			p.Width = 100
			data.Decision = &core.JudgeDecision{Approved: true}
			p.ResultMap[call.ID] = data
			if got := ansi.Strip(RenderToolCalls(p)); !strings.Contains(got, "  ↳  autopilot · approved\n  └ Queued · "+tc.receipt+"\n") {
				t.Fatalf("decision must precede queue receipt: %q", got)
			}
			data.Decision = nil
			for _, expandAll := range []bool{false, true} {
				data.Expanded = !expandAll
				p.ToolCallsExpanded = expandAll
				p.ResultMap[call.ID] = data
				got := ansi.Strip(RenderToolCalls(p))
				if !strings.HasPrefix(got, "● To @web: API · schema\n") || !strings.Contains(got, "Subject: API · schema\n  ┊ Full first line\n  ┊   Second indented line\n") || !strings.Contains(got, data.Content) {
					t.Fatalf("expanded message should preserve the subject, body and receipt: %q", got)
				}
			}
		})
	}
}

func TestSendMessageContinuationReceiptIsInline(t *testing.T) {
	call := core.ToolCall{ID: "message", Name: tool.ToolSendMessage, Input: `{"to":"worker-1","subject":"Follow up on the remaining metadata"}`}
	data := ToolResultData{ToolName: call.Name, Content: "Message accepted; agent worker-1 started its next execution in the original session. Completion will be notified separately."}
	p := ToolCallsParams{
		ToolCalls:       []core.ToolCall{call},
		Width:           80,
		AgentIdentities: map[string]AgentDisplay{"worker-1": {ID: "worker-1", Name: "gateway-openapi"}},
		ResultMap:       map[string]ToolResultData{call.ID: data},
	}
	if got := ansi.Strip(RenderToolCalls(p)); got != "● To gateway-openapi: Follow up on the remaining metadata · Resumed\n" {
		t.Fatalf("expected one row with the resumed status: %q", got)
	}
	for _, width := range []int{24, 32, 40} {
		p.Width = width
		got := ansi.Strip(RenderToolCalls(p))
		if !strings.HasSuffix(got, " · Resumed\n") || strings.Contains(got, ": ·") || strings.Count(got, "\n") != 1 || ansi.StringWidth(strings.TrimSuffix(got, "\n")) > width {
			t.Errorf("width %d: the recipient and status should stay on one clean row: %q", width, got)
		}
	}
	p.Width = 120
	data.Decision = &core.JudgeDecision{Approved: true}
	p.ResultMap[call.ID] = data
	if got := ansi.Strip(RenderToolCalls(p)); !strings.Contains(got, "  ↳  autopilot · approved\n  └ Message accepted\n") {
		t.Fatalf("decision should still precede the receipt: %q", got)
	}
}

func TestSendMessageKeepsOtherResultsAndExpandedReceipt(t *testing.T) {
	call := core.ToolCall{ID: "message", Name: tool.ToolSendMessage, Input: `{"to":"worker-1","subject":"Follow up"}`}
	for _, tc := range []struct {
		name    string
		content string
		want    string
		isError bool
		expand  bool
	}{
		{name: "failed", content: "Error: worker stopped", want: "worker stopped", isError: true},
		{name: "unrecognized receipt", content: "Message accepted for review", want: "Message accepted for review"},
		{name: "expanded continuation", content: "Message accepted; agent worker-1 started its next execution in the original session.", want: "started its next execution", expand: true},
		{name: "expanded group receipt", content: "Queued · offline; @worker-1 sees it when its session resumes.", want: "sees it when its session resumes", expand: true},
		{name: "expanded receipt", content: "Message accepted and queued for worker-1; the recipient reads it at its next step.", want: "reads it at its next step", expand: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ansi.Strip(RenderToolCalls(ToolCallsParams{
				ToolCalls: []core.ToolCall{call}, Width: 120,
				ResultMap: map[string]ToolResultData{
					call.ID: {ToolName: call.Name, Content: tc.content, IsError: tc.isError, Expanded: tc.expand},
				},
			}))
			heading, result, _ := strings.Cut(got, "\n")
			if strings.Contains(heading, " · Queued") || !strings.Contains(result, tc.want) {
				t.Fatalf("result should stay inspectable instead of folding into Queued: %q", got)
			}
		})
	}
}
