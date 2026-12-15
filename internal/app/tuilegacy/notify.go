// Main-loop notifications: the small events that wake the TUI's Update loop —
// a finished background subagent, an interim message, or a display-only notice.
// They arrive on m.mainNotices; deliverNotice (model_turn_queue.go) places them.
//
// A notice has two halves with different constraints. Its content goes to the
// agent at once: with a turn running it enters at the next step boundary (the
// agent's queue sees to that, and a turn does not end with it unread);
// otherwise it starts a fresh turn. Its display line appears immediately,
// including during inference: stream updates belong to their message ID, not
// the last display row. The agent never waits on the screen.
//
// m.mainNotices is a TUI staging channel, not the agent's queue: the main
// conversation is UI-attached and has the display half to place, which is why
// the channel carries a mainNotice rather than a raw message.
package tuilegacy

import (
	"fmt"
	"html"
	"strings"
	"unicode/utf8"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
)

// A mainNotice carries a display line and optional agent-facing content.
// An empty Content makes it display-only.
type mainNotice struct {
	// cancelled invalidates a queued notice when its producer is torn down.
	cancelled   <-chan struct{}
	recorded    bool // Display is already in the session log.
	SessionID   string
	Source      *session.EventRef
	Destination *session.Session
	Display     string
	Content     string
	// FromAgent marks a notice relayed in from a background agent (a subagent
	// completion or interim report), so the UI renders its Display line as an
	// inbound agent message rather than a plain system notice.
	FromAgent bool
	// FinishedTaskID ties a terminal task notice to its tracker row.
	FinishedTaskID  string
	FinishedAttempt int
}

// fromBrokerMessage converts a message the broker routed to "main" (a subagent
// completion or an interim message) into a main-loop notice.
func fromBrokerMessage(m mail.Message) mainNotice {
	n := mainNotice{SessionID: m.SessionID, Display: m.Subject, Content: m.Content, FromAgent: true}
	if m.SourceSession != "" || m.SourceSeq != 0 {
		n.Source = &session.EventRef{Session: m.SourceSession, Seq: m.SourceSeq}
	}
	if completion := m.TaskCompletion; completion != nil {
		n.FinishedTaskID = completion.TaskID
		n.FinishedAttempt = completion.Attempt
	}
	return n
}

// bindMainBroker captures the receiving handle before mail enters the UI queue.
func (m *model) bindMainBroker(owner *session.Session) {
	mail.Register(mail.Main, func(message mail.Message) bool {
		if message.SessionID != "" && message.SessionID != owner.ID() {
			return false
		}
		n := fromBrokerMessage(message)
		n.Destination = owner
		return m.notifyMain(n)
	})
}

func (n mainNotice) input(message core.Message) pendingMessage {
	input := pendingMessage{Message: message, Source: n.Source}
	if n.Source != nil {
		input.Destination = n.Destination
	}
	return input
}

// maxTaskOutputInNotification bounds ordinary model-facing notifications.
// Completed Flow reports are display-only and retain their full result.
const maxTaskOutputInNotification = 20000

// taskCompletionMessage addresses a terminal result to its launching agent.
func taskCompletionMessage(info task.TaskInfo) (mail.Message, bool) {
	status := formatStatus(info.Status)
	if status == "" {
		return mail.Message{}, false
	}
	return taskMessage(info, status), true
}

func taskMessage(info task.TaskInfo, status string) mail.Message {
	description := taskSubject(info)
	if description == "" {
		description = "Background task"
	}

	result := strings.TrimSpace(info.Output)
	fullResult := info.Scheduler && status == "completed" && info.OwnerAgentID == ""
	if fullResult && info.Result != "" {
		result = strings.TrimSpace(info.Result)
	}
	resultTruncated := info.Scheduler && status == "completed" && !fullResult && len(result) > maxTaskOutputInNotification
	if resultTruncated {
		result = utf8Head(result, maxTaskOutputInNotification)
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<task-notification task-id="%s" status="%s"`, html.EscapeString(info.ID), status)
	if info.Attempt > 0 {
		fmt.Fprintf(&b, ` attempt="%d"`, info.Attempt)
	}
	if info.Failure.Kind != "" {
		fmt.Fprintf(&b, ` failure-kind="%s" exit-code="%d"`, html.EscapeString(string(info.Failure.Kind)), info.ExitCode)
		if info.Failure.Signal != "" {
			fmt.Fprintf(&b, ` signal="%s"`, html.EscapeString(info.Failure.Signal))
		}
		if info.Failure.Timeout > 0 {
			fmt.Fprintf(&b, ` timeout-ms="%d"`, info.Failure.Timeout.Milliseconds())
		}
	}
	if info.Lifetime != "" {
		fmt.Fprintf(&b, ` lifetime="%s"`, html.EscapeString(string(info.Lifetime)))
	}
	if info.AgentSessionID != "" {
		fmt.Fprintf(&b, ` agent-id="%s"`, html.EscapeString(info.AgentSessionID))
	}
	if info.Scheduler {
		b.WriteString(` scheduler="true"`)
		if fullResult && info.ResultDisplayed {
			b.WriteString(` result-displayed="true"`)
		}
		if resultTruncated {
			b.WriteString(` result-truncated="true"`)
		}
	}
	if info.SchedulerManaged() {
		fmt.Fprintf(&b, ` agent-name="%s"`, html.EscapeString(info.AgentName))
		if !info.EndTime.IsZero() && info.EndTime.After(info.StartTime) {
			fmt.Fprintf(&b, ` duration-ms="%d"`, info.EndTime.Sub(info.StartTime).Milliseconds())
		}
	}
	if description != "" {
		fmt.Fprintf(&b, ` description="%s"`, html.EscapeString(description))
	}
	oversized := !fullResult && len(result) > maxTaskOutputInNotification
	needsOutputFile := oversized || resultTruncated || (result == "" && (info.Error == "" || info.Type == task.TaskTypeAgent))
	if info.OutputFile != "" && info.OutputError == "" && needsOutputFile {
		fmt.Fprintf(&b, ` output-file="%s"`, html.EscapeString(info.OutputFile))
	}
	b.WriteString(">\n")
	if info.Error != "" {
		b.WriteString("Error: ")
		b.WriteString(tool.EscapeXMLText(info.Error))
		b.WriteString("\n")
	}
	if info.OutputError != "" {
		b.WriteString(tool.EscapeXMLText("Output log unavailable: " + info.OutputError))
		b.WriteString("\n")
	}
	if info.Error != "" && result != "" {
		b.WriteString("\nPartial output:\n")
	}
	switch {
	case fullResult:
		b.WriteString(tool.EscapeXMLText(result))
	case len(result) > maxTaskOutputInNotification && info.OutputError != "":
		head := utf8Head(result, maxTaskOutputInNotification)
		b.WriteString(tool.EscapeXMLText(head))
		fmt.Fprintf(&b, "\n… %d retained bytes omitted. The output log is incomplete; this is only a preview.", len(result)-len(head))
	case len(result) > maxTaskOutputInNotification && info.OutputFile != "":
		// Too large to inline without bloating the main context. Point at the
		// full result instead of dumping a partial preview.
		fmt.Fprintf(&b, "Output is %d bytes — too large to inline. Read the full result from the output file above.", len(result))
	case result != "":
		b.WriteString(tool.EscapeXMLText(result))
	}
	if !info.SchedulerManaged() && info.Status == task.StatusFailed && info.Type == task.TaskTypeAgent && info.AgentSessionID != "" {
		b.WriteString("\n\nRecovery decision required: inspect the failure and available partial findings. Choose whether to finish directly, continue the existing worker, or report a blocker. For a safe continuation, use SendMessage with to set to this task ID and message containing only a short corrective instruction; the original child session is restored internally. Do not copy its full history into the parent or blindly repeat uncertain side effects. Never bypass a denied command.")
	}
	b.WriteString("\n</task-notification>")

	subject := fmt.Sprintf("%s %s", description, status)
	if info.OutputError != "" {
		subject += " · output log unavailable"
	}
	recipient := info.OwnerAgentID
	if recipient == "" {
		recipient = mail.Main
	}
	return mail.Message{
		SourceSession: taskSourceSession(info),
		SourceSeq:     info.SourceMessageSeq,
		SessionID:     info.ParentSessionID,
		From:          info.ID,
		To:            recipient,
		Subject:       subject,
		Content:       b.String(),
		TaskCompletion: &mail.TaskCompletion{
			TaskID: info.ID, Attempt: info.Attempt,
		},
	}
}

// utf8Head returns at most n bytes of s without splitting a rune.
func utf8Head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func taskSourceSession(info task.TaskInfo) string {
	if info.SourceMessageSeq != 0 {
		return info.AgentSessionID
	}
	return ""
}

// taskSubject generates a human-readable subject line from task info.
func taskSubject(info task.TaskInfo) string {
	if info.Scheduler {
		title := strings.TrimSpace(info.AgentName)
		if title == "" {
			title = "Untitled flow"
		}
		return "Flow · " + title
	}
	switch info.Type {
	case task.TaskTypeAgent:
		if s := joinNameDesc(info.AgentName, info.Description); s != "" {
			return s
		}
	case task.TaskTypeBash:
		if info.Description != "" {
			return info.Description
		}
		if info.Command != "" {
			return info.Command
		}
	}
	return info.Description
}

// (XML-body escaping now lives in tool.EscapeXMLText — newline-preserving and
// shared with the SendMessage envelope builder.)

func formatStatus(status task.TaskStatus) string {
	switch status {
	case task.StatusCompleted:
		return "completed"
	case task.StatusFailed:
		return "failed"
	case task.StatusKilled:
		return "killed"
	case task.StatusStopped:
		return "stopped"
	default:
		return ""
	}
}

func joinNameDesc(name, desc string) string {
	name = strings.TrimSpace(name)
	desc = strings.TrimSpace(desc)
	switch {
	case strings.EqualFold(name, "agent") && desc != "":
		return desc
	case name != "" && desc != "" && !strings.EqualFold(name, desc):
		return name + ": " + desc
	case desc != "":
		return desc
	case name != "":
		return name
	default:
		return ""
	}
}
