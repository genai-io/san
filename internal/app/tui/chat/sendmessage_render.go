package chat

import (
	"encoding/json"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

type sendMessageInput struct {
	to, subject, body string
	member            bool
}

func parseSendMessage(tc core.ToolCall) sendMessageInput {
	if tc.Name != tool.ToolSendMessage {
		return sendMessageInput{}
	}
	var p struct{ To, Subject, Message string }
	if json.Unmarshal([]byte(tc.Input), &p) != nil {
		return sendMessageInput{}
	}
	to, member := strings.CutPrefix(strings.TrimSpace(p.To), "@")
	return sendMessageInput{to: to, subject: strings.TrimSpace(p.Subject), body: p.Message, member: member}
}

func (m sendMessageInput) render(p ToolCallsParams, groupReceipt bool, notes ...string) string {
	if m.member || groupReceipt {
		return renderMemberLine("●", "To", m.to, m.subject, p.Width, p.MemberColors, notes...) + "\n"
	}
	return renderAgentMessageLine("●", "To", m.to, m.subject, p.Width, p.AgentIdentities, p.AgentColors, p.MemberColors, notes...) + "\n"
}

func (m sendMessageInput) renderInput(width int) string {
	var input string
	if m.subject != "" {
		input = renderNestedToolBody("Subject: "+m.subject, width)
	}
	return input + renderNestedToolBody(m.body, width)
}

// Recognize successful SendMessage receipts, including saved results without details.
func sendMessageReceipt(result ToolResultData) (status, timing string) {
	if result.IsError {
		return "", ""
	}
	if strings.HasPrefix(result.Content, toolresult.SendMessageQueuedPrefix) {
		return "Queued", ""
	}
	if strings.HasPrefix(result.Content, toolresult.SendMessageResumedPrefix) {
		return "Resumed", ""
	}
	header, _, _ := strings.Cut(result.Content, "; ")
	switch header {
	case "Queued · offline":
		return "Queued", "Recipient offline"
	case "Queued · waits for its user":
		return "Queued", "Held for user input"
	case "Queued · waits on its user's approval":
		return "Queued", "Recipient awaiting approval"
	case "Queued · reads it between steps":
		return "Queued", "Delivery between tool calls"
	case "Queued · awaiting next turn":
		return "Queued", "Delivery on the next turn"
	}
	return "", ""
}

func messagePreview(text string) string {
	return strings.Join(strings.Fields(ansi.Strip(text)), " ")
}
