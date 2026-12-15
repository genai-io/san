package chat

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
)

// Interim notes and ordinary background completions arrive as model-visible user
// envelopes and render as one-line notices. Display-only task annotations reuse
// the same identity heading with a bounded worker-answer preview.

// IsAgentEnvelope reports whether a user message's content is one of those
// injected agent-comms envelopes rather than text the user typed.
func IsAgentEnvelope(content string) bool {
	return agentEnvelopeKindOf(strings.TrimSpace(content)) != ""
}

// RenderAgentEnvelope renders an injected background-agent completion or
// relayed message envelope with San's canonical identity colors and status.
func RenderAgentEnvelope(content string, p RenderContext, expanded bool) string {
	envelope := parseAgentEnvelope(content)
	out := envelope.renderWithIdentity(p)
	if expanded {
		if body := envelope.expandedBody(); body != "" {
			out += renderNestedToolBody(body, p.Width)
		}
	}
	return out
}

// expandedBody formats the Ctrl+O detail rows tightly without blank-line sprawl,
// and omits the output log path when the full result is already inline.
func (e agentEnvelope) expandedBody() string {
	body := strings.TrimSpace(e.text())
	var parts []string
	if e.taskID != "" {
		parts = append(parts, "Task ID: "+e.taskID)
	}
	if body != "" {
		parts = append(parts, body)
	}
	if e.shouldShowOutputFile(body) {
		parts = append(parts, "Output file: "+widgets.ShortenPath(e.outputFile))
	}
	return strings.Join(parts, "\n")
}

func (e agentEnvelope) shouldShowOutputFile(body string) bool {
	if e.outputFile == "" {
		return false
	}
	if body == "" || envelopeAttr(e.tag, "result-truncated") == "true" {
		return true
	}
	if e.agentID != "" && strings.HasPrefix(body, "Error: ") && !strings.Contains(body, "Partial output:") {
		return true
	}
	return strings.Contains(body, "too large to inline") ||
		strings.Contains(body, "output file above") ||
		strings.Contains(body, "retained bytes omitted")
}

func (e agentEnvelope) summary(width int) string {
	if width <= 0 {
		width = 80
	}
	switch e.kind {
	case envelopeGroup:
		from, subject, note := e.groupMessageHeading()
		if from != "" {
			line := "From @" + from
			if subject != "" {
				line += ": " + subject
			}
			if note != "" {
				line += " · " + note
			}
			return line
		}
	case envelopeTask:
		status := strings.Join(strings.Fields(e.status), " ")
		description := strings.Join(strings.Fields(e.description), " ")
		if status != "" || description != "" {
			line := status
			if reason, ok := strings.CutPrefix(e.text(), "Error: "); ok && (status == "failed" || status == "stopped" || status == "killed" || status == "interrupted" || status == "timeout" || status == "timed_out") {
				reason, _, _ = strings.Cut(reason, "\n")
				if status == "failed" || !widgets.IsRoutineStopReason(reason) {
					line += " · " + strings.Join(strings.Fields(reason), " ")
				}
			}
			line = widgets.TruncateText(line, max(1, width-2))
			// Reserve the outcome before shortening a task's description.
			if budget := width - 3 - ansi.StringWidth(line); budget > 0 {
				description = widgets.TruncateText(description, budget)
			} else {
				description = ""
			}
			return strings.TrimSpace(description + " " + line)
		}
	case envelopeBatch:
		return "Messages from background agents"
	case envelopeMessage:
		if e.subject != "" {
			return e.subject
		}
		if e.from != "" {
			return "Message from " + e.from
		}
	}
	return "Background agent message"
}

// Display-only worker answers use the same Agent block as their live activity.
func (e agentEnvelope) renderDisplayNotice(p RenderContext) string {
	if e.isScheduler() {
		return e.renderFlowNotice(p)
	}
	v := AgentView{
		ID: e.taskID, SessionID: e.agentID, Name: envelopeAttr(e.tag, "agent-name"),
		Description: e.description, Status: e.status, Output: e.text(),
	}
	if milliseconds, err := strconv.ParseInt(envelopeAttr(e.tag, "duration-ms"), 10, 64); err == nil && milliseconds > 0 {
		v.Duration = time.Duration(milliseconds) * time.Millisecond
	}
	switch e.status {
	case "failed", "stopped", "killed", "interrupted", "timeout", "timed_out":
		if reason, ok := strings.CutPrefix(v.Output, "Error: "); ok {
			v.Error, v.Output, _ = strings.Cut(reason, "\n")
		}
		v.Output = strings.TrimSpace(v.Output)
		v.Output = strings.TrimSpace(strings.TrimPrefix(v.Output, "Partial output:"))
		if widgets.IsRoutineStopReason(v.Output) {
			v.Output = ""
		}
	}
	return renderAgentView(v, p)
}

// Keep the subject and delivery notes separate so punctuation in a subject
// cannot be rendered as status. A batched envelope previews the first message.
func (e agentEnvelope) groupMessageHeading() (from, subject, note string) {
	head, _, _ := strings.Cut(e.content, "\n\n")
	var unattended int
	for line := range strings.SplitSeq(head, "\n") {
		if v, ok := strings.CutPrefix(line, "From: @"); ok {
			from = v
		} else if v, ok := strings.CutPrefix(line, "Subject: "); ok {
			subject = v
		} else if v, ok := strings.CutPrefix(line, "Unattended-Turns: "); ok {
			unattended, _ = strconv.Atoi(v)
		}
	}
	var notes []string
	if count, _ := strconv.Atoi(envelopeAttr(e.tag, "count")); count > 1 {
		notes = append(notes, fmt.Sprintf("(+%d more)", count-1))
	}
	if unattended >= 2 {
		notes = append(notes, fmt.Sprintf("unattended %d", unattended))
	}
	return from, subject, strings.Join(notes, ", ")
}

func (e agentEnvelope) renderWithIdentity(p RenderContext) string {
	if e.isScheduler() {
		return e.renderFlowNotice(p)
	}
	if p.Width <= 0 {
		p.Width = 80
	}
	if e.kind == envelopeMessage && e.attributed && e.from != "" {
		subject := e.subject
		// Broker subjects include a sender label for the model. The row already
		// identifies the sender, so omit that label when presenting the subject.
		if rest, ok := strings.CutPrefix(subject, "From "); ok {
			_, subject, _ = strings.Cut(rest, ": ")
		} else if strings.HasPrefix(subject, "Message from ") {
			subject = ""
		}
		if subject == "" {
			subject = e.text()
		}
		return renderAgentMessageLine("●", "From", e.from, subject, p.Width, p.AgentIdentities, p.AgentColors, p.MemberColors) + "\n"
	}
	if e.kind == envelopeTask && e.attributed {
		identity, found := p.AgentIdentities[e.taskID]
		if !found {
			identity, found = p.AgentIdentities[e.agentID]
		}
		if found {
			name := AgentDisplayName(identity, p.AgentIdentities)
			description := agentDescription(identity.Name, e.description)
			return e.renderTaskNotice(p.Width, name, description, agentIdentityColor(identity, p.AgentColors), true)
		}
	}
	return e.render(p.Width, p.MemberColors)
}

// renderAgentEnvelope derives severity from structured terminal status, never
// from a word such as "failed" in an agent's prose or task description.
func (e agentEnvelope) render(width int, colors map[string]int) string {
	if e.kind == envelopeGroup {
		if from, subject, note := e.groupMessageHeading(); from != "" {
			return renderMemberLine("●", "From", from, subject, width, colors, note) + "\n"
		}
	}
	if e.kind == envelopeTask && e.attributed {
		return e.renderTaskNotice(width, e.description, "", backgroundIdentityColor(e.taskID), false)
	}
	return RenderAgentNotice(e.summary(width), width, colors)
}

func (e agentEnvelope) isScheduler() bool {
	return e.kind == envelopeTask && e.attributed && envelopeAttr(e.tag, "scheduler") == "true"
}

func (e agentEnvelope) renderFlowNotice(p RenderContext) string {
	width := p.Width
	if width <= 0 {
		width = 80
	}
	body := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Text)
	muted := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)
	status := backgroundStatusLabel(e.status)
	if e.status == "running" {
		status = "Started"
	}
	statusStyle := backgroundStatusStyle(e.status).Bold(false)
	if status == "Stopped" {
		statusStyle = muted
	}
	outcome := statusStyle.Render(status)
	// Reserve the outcome before optional title and elapsed detail.
	if width < ansi.StringWidth("● Flow · ")+ansi.StringWidth(outcome) {
		if ansi.StringWidth("● ")+ansi.StringWidth(outcome) <= width {
			outcome = body.Render("● ") + outcome
		}
		return ansi.Truncate(outcome, width, "…") + "\n" + e.renderFlowResult(p)
	}
	elapsed := ""
	if milliseconds, err := strconv.ParseInt(envelopeAttr(e.tag, "duration-ms"), 10, 64); err == nil {
		elapsed = muted.Render(" · " + (time.Duration(max(int64(0), milliseconds)) * time.Millisecond).Truncate(time.Second).String())
	}
	detail := body.Render(" · ") + outcome
	baseWidth := ansi.StringWidth("● Flow")
	// Reserve genuine diagnostics before optional title and elapsed detail.
	diagnostic := ""
	if reason, ok := strings.CutPrefix(strings.TrimSpace(e.text()), "Error: "); ok && e.status != "completed" && e.status != "running" {
		reason, _, _ = strings.Cut(reason, "\n")
		if e.status == "failed" || !widgets.IsRoutineStopReason(reason) {
			if budget := width - baseWidth - ansi.StringWidth(detail) - 3; budget > 0 {
				diagnostic = body.Render(" · " + ansi.Truncate(reason, budget, "…"))
			}
		}
	}
	if baseWidth+ansi.StringWidth(detail)+ansi.StringWidth(diagnostic)+ansi.StringWidth(elapsed) > width {
		elapsed = ""
	}
	detail += elapsed + diagnostic
	title := strings.Join(strings.Fields(envelopeAttr(e.tag, "agent-name")), " ")
	label := body.Render("● ") + widgets.FlowLabel(title)
	label = ansi.Truncate(label, width-ansi.StringWidth(detail), "…")
	return label + detail + "\n" + e.renderFlowResult(p)
}

func (e agentEnvelope) renderFlowResult(p RenderContext) string {
	if e.status != "completed" || envelopeAttr(e.tag, "result-displayed") == "true" {
		return ""
	}
	width := p.Width
	if width <= 0 {
		width = 80
	}
	// Apply the native continuation gutter after Markdown rendering.
	gutter := ansi.Truncate(contentGutter(false), max(0, width-1), "")
	bodyWidth := width - ansi.StringWidth(gutter)
	result := e.text()
	if strings.TrimSpace(result) == "" {
		body := toolResultStyle.Render(ansi.Truncate("No final result", bodyWidth, "…"))
		return "\n" + lipgloss.JoinHorizontal(lipgloss.Top, gutter, body) + "\n"
	}
	var rendered string
	if p.RenderMarkdown != nil {
		rendered = ansi.Hardwrap(p.RenderMarkdown(result, bodyWidth), bodyWidth, true)
	} else {
		md := p.MDRenderer
		if md == nil {
			md = NewMDRenderer(width)
		}
		rendered = ansi.Hardwrap(renderMarkdownContent(md, result), bodyWidth, true)
	}
	// Older persisted notices may contain only an excerpt.
	if envelopeAttr(e.tag, "result-truncated") == "true" {
		hint := "Recorded excerpt; full result in task details"
		rendered += "\n\n" + toolResultStyle.Render(ansi.Hardwrap(hint, bodyWidth, true))
	}
	return "\n" + lipgloss.JoinHorizontal(lipgloss.Top, gutter, strings.TrimRight(rendered, "\n")) + "\n"
}

// envelopeAttr returns the value of a name="value" attribute within an opening
// tag, or "" when absent.
func envelopeAttr(tag, name string) string {
	// Attributes are space-separated and values are escaped, so a leading space
	// keeps "agent-id" from matching inside another attribute's name.
	_, after, found := strings.Cut(tag, " "+name+`="`)
	if !found {
		return ""
	}
	value, _, closed := strings.Cut(after, `"`)
	if !closed {
		return ""
	}
	return html.UnescapeString(value)
}
