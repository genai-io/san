package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
)

// SendMessageTool sends cross-session messages to horizontal Group peers or
// San Desk. Subagent communication belongs exclusively to the Agent tool.
type SendMessageTool struct{}

func NewSendMessageTool() *SendMessageTool { return &SendMessageTool{} }

func (t *SendMessageTool) Name() string { return tool.ToolSendMessage }
func (t *SendMessageTool) Description() string {
	return "Send a message to a horizontal group member (by name) or \"desk\" when connected to San Desk"
}
func (t *SendMessageTool) RequiresPermission() bool { return true }

func (t *SendMessageTool) PreparePermission(_ context.Context, params map[string]any, _ string) (*perm.PermissionRequest, error) {
	message, err := tool.RequireString(params, "message")
	if err != nil {
		return nil, err
	}
	subject := strings.TrimSpace(tool.GetString(params, "subject"))
	to := strings.TrimSpace(tool.GetString(params, "to"))
	if to == "" {
		return nil, fmt.Errorf("to is required (\"desk\" or a group member's name)")
	}
	return &perm.PermissionRequest{
		ID:          tool.GenerateRequestID(),
		ToolName:    t.Name(),
		Description: fmt.Sprintf("Message %s: %s", peerLabel(to), strings.TrimSpace(subject+"\n\n"+message)),
	}, nil
}

func (t *SendMessageTool) ExecuteApproved(ctx context.Context, params map[string]any, _ string) toolresult.ToolResult {
	return t.execute(ctx, params)
}

func (t *SendMessageTool) Execute(ctx context.Context, params map[string]any, _ string) toolresult.ToolResult {
	return t.execute(ctx, params)
}

func (t *SendMessageTool) execute(ctx context.Context, params map[string]any) toolresult.ToolResult {
	if tool.AgentIDFromContext(ctx) != "" {
		return toolresult.NewErrorResult("only the main conversation can use SendMessage; return findings in your final response")
	}
	message := tool.GetString(params, "message")
	if strings.TrimSpace(message) == "" {
		return toolresult.NewErrorResult("message is required")
	}
	subject := strings.TrimSpace(tool.GetString(params, "subject"))
	to := strings.TrimSpace(tool.GetString(params, "to"))
	if to == "" {
		return toolresult.NewErrorResult("to is required (\"desk\" or a group member's name)")
	}

	if to == desk.DeskName {
		if _, ok := desk.Current(); !ok {
			return toolresult.NewErrorResult("not connected to San Desk")
		}
		broadcastID := strings.TrimSpace(tool.GetString(params, "broadcast_id"))
		hostOnline, err := desk.Report(subject, message, broadcastID)
		if err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		return toolresult.ToolResult{
			Success: true,
			Output:  deskQueueStatus(hostOnline),
		}
	}

	if g, _ := group.Current(); g != "" {
		memberName := strings.TrimPrefix(to, "@")
		member, err := group.Send(memberName, subject, message)
		if err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		return toolresult.ToolResult{
			Success: true,
			Output:  sentTo(member),
		}
	}

	return toolresult.NewErrorResult(fmt.Sprintf("SendMessage only delivers to San Desk (\"desk\") or group members; use Agent(action=\"continue\", name=%q, prompt=...) for subagents", to))
}

func peerLabel(to string) string {
	if to == desk.DeskName {
		if _, ok := desk.Current(); ok {
			return "desk"
		}
	}
	name := strings.TrimPrefix(to, "@")
	if g, _ := group.Current(); g != "" {
		return "@" + name + " in group " + g
	}
	return to
}

func sentTo(m group.Member) string {
	return groupQueueStatus(m) + " Queued mail is not an acknowledgment or completion."
}

func groupQueueStatus(m group.Member) string {
	switch {
	case !m.Online():
		return fmt.Sprintf("Queued · offline; @%s sees it when its session resumes.", m.Name)
	case m.Hold:
		return fmt.Sprintf("Queued · waits for its user; @%s holds messages until its user next types — don't wait for a reply.", m.Name)
	case m.State == group.Approval:
		return fmt.Sprintf("Queued · waits on its user's approval; @%s is stopped on an approval, so a reply may take a while.", m.Name)
	case m.State == group.Working:
		return fmt.Sprintf("Queued · reads it between steps; @%s is busy, so it reads it between its current steps.", m.Name)
	}
	return fmt.Sprintf("Queued · awaiting next turn; @%s is idle and can handle it at its next turn boundary.", m.Name)
}

func deskQueueStatus(hostOnline bool) string {
	if hostOnline {
		return "Queued · Desk is online and will show your report. Queued mail is not an acknowledgment or completion."
	}
	return "Queued · Desk is offline; it will see your report when san desk starts. Queued mail is not an acknowledgment or completion."
}

func init() {
	tool.Register(NewSendMessageTool())
}
