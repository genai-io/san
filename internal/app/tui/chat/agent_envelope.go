package chat

import (
	"fmt"
	"html"
	"maps"
	"strconv"
	"strings"
	"time"

	xansi "github.com/charmbracelet/x/ansi"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

type agentEnvelopeKind string

const (
	envelopeTask    agentEnvelopeKind = "<task-notification"
	envelopeMessage agentEnvelopeKind = "<agent-message"
	envelopeBatch   agentEnvelopeKind = "<agent-messages"
	envelopeGroup   agentEnvelopeKind = "<group-message"
)

// IsAgentEnvelope reports whether a user message's content is an injected
// background-agent, task-notification, or group-message envelope.
func IsAgentEnvelope(content string) bool {
	return agentEnvelopeKindOf(strings.TrimSpace(content)) != ""
}

type parsedEnvelope struct {
	kind                                                            agentEnvelopeKind
	content, tag, body                                              string
	attributed                                                      bool
	taskID, agentID, from, status, description, subject, outputFile string
}

func agentEnvelopeKindOf(content string) agentEnvelopeKind {
	for _, kind := range []agentEnvelopeKind{envelopeTask, envelopeBatch, envelopeMessage, envelopeGroup} {
		if strings.HasPrefix(content, string(kind)) {
			return kind
		}
	}
	return ""
}

func parseAgentEnvelope(content string) parsedEnvelope {
	s := strings.TrimSpace(content)
	tag, body, _ := strings.Cut(s, ">")
	kind := agentEnvelopeKindOf(s)
	return parsedEnvelope{
		kind: kind, content: s, tag: tag, body: body,
		attributed:  kind != "" && strings.HasPrefix(tag, string(kind)+" "),
		taskID:      envelopeAttr(tag, "task-id"),
		agentID:     envelopeAttr(tag, "agent-id"),
		from:        envelopeAttr(tag, "from"),
		status:      envelopeAttr(tag, "status"),
		description: envelopeAttr(tag, "description"),
		subject:     envelopeAttr(tag, "subject"),
		outputFile:  envelopeAttr(tag, "output-file"),
	}
}

func (e parsedEnvelope) text() string {
	body := e.body
	if end := strings.LastIndex(body, "</"); end >= 0 {
		body = body[:end]
	}
	return html.UnescapeString(strings.TrimSpace(body))
}

func (e parsedEnvelope) isScheduler() bool {
	return e.kind == envelopeTask && e.attributed && envelopeAttr(e.tag, "scheduler") == "true"
}

func (e parsedEnvelope) expandedBody() string {
	body := strings.TrimSpace(e.text())
	var parts []string
	if e.taskID != "" {
		parts = append(parts, "Task ID: "+e.taskID)
	}
	if body != "" {
		parts = append(parts, body)
	}
	if e.shouldShowOutputFile(body) {
		parts = append(parts, "Output file: "+ShortenPath(e.outputFile))
	}
	return strings.Join(parts, "\n")
}

func (e parsedEnvelope) shouldShowOutputFile(body string) bool {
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

func (e parsedEnvelope) groupMessageHeading() (from, subject, note string) {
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

func (e parsedEnvelope) summary(width int) string {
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
				if status == "failed" || !isRoutineStopReason(reason) {
					line += " · " + strings.Join(strings.Fields(reason), " ")
				}
			}
			line = TruncateText(line, max(1, width-2))
			if budget := width - 3 - ansi.Width(line); budget > 0 {
				description = TruncateText(description, budget)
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

func backgroundStatusColor(th *theme.Theme, status string) theme.Color {
	switch status {
	case "completed", "succeeded":
		return th.Success
	case "failed":
		return th.Error
	case "interrupted", "timeout", "timed_out":
		return th.Warning
	default:
		return th.Text
	}
}

func backgroundStatusLabel(status string) string {
	switch status {
	case "completed", "succeeded":
		return "Completed"
	case "failed":
		return "Failed"
	case "stopped", "killed":
		return "Stopped"
	case "interrupted":
		return "Interrupted"
	case "timeout", "timed_out":
		return "Timed out"
	case "":
		return "Updated"
	default:
		return status
	}
}

func (e parsedEnvelope) renderTaskNoticeLine(th *theme.Theme, width int, name, description string, clr theme.Color, tintName bool) string {
	if width <= 0 {
		width = 80
	}
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		name = "Background task"
	}
	status := strings.Join(strings.Fields(e.status), " ")
	state := th.Fg(backgroundStatusColor(th, e.status), backgroundStatusLabel(status))
	suffix := th.Fg(th.Dim, " · ") + state

	outcome := e
	outcome.description = ""
	outcome.status = status
	tail := outcome.summary(width)
	if reason, ok := strings.CutPrefix(tail, status); ok && status != "" && reason != "" {
		room := max(0, width-toolIconWidth-ansi.Width(suffix))
		nameBudget := min(ansi.Width(name), room/2)
		suffix += th.Fg(th.Text, ansi.Truncate(reason, max(0, room-nameBudget), "…"))
	}

	budget := width - toolIconWidth - ansi.Width(suffix)
	if budget <= 0 {
		line := th.Fg(clr, "● ") + state
		if ansi.Width(line) > width {
			line = state
		}
		return ansi.Truncate(line, max(1, width), "…")
	}
	nameClr := th.Text
	if tintName {
		nameClr = clr
	}
	label := th.Fg(nameClr, ansi.Truncate(name, budget, "…"))
	description = strings.Join(strings.Fields(description), " ")
	if room := budget - ansi.Width(name) - 2; description != "" && room > 0 {
		label += th.Fg(th.Dim, ": "+ansi.Truncate(description, room, "…"))
	}
	line := th.Fg(clr, "●") + " " + label + suffix
	return ansi.Truncate(line, max(1, width), "…")
}

func (e parsedEnvelope) renderFlowNoticeLines(ctx tui.RenderContext, th *theme.Theme, width int) []string {
	if width <= 0 {
		width = 80
	}
	status := backgroundStatusLabel(e.status)
	if e.status == "running" {
		status = "Started"
	}
	statusClr := backgroundStatusColor(th, e.status)
	if status == "Stopped" {
		statusClr = th.Muted
	}
	outcome := th.Fg(statusClr, status)
	var rows []string
	if width < ansi.Width("● Flow · ")+ansi.Width(outcome) {
		head := outcome
		if ansi.Width("● ")+ansi.Width(outcome) <= width {
			head = th.Fg(th.Text, "● ") + outcome
		}
		rows = append(rows, ansi.Truncate(head, width, "…"))
	} else {
		elapsed := ""
		if milliseconds, err := strconv.ParseInt(envelopeAttr(e.tag, "duration-ms"), 10, 64); err == nil {
			elapsed = th.Fg(th.Muted, " · "+(time.Duration(max(int64(0), milliseconds))*time.Millisecond).Truncate(time.Second).String())
		}
		detail := th.Fg(th.Text, " · ") + outcome
		baseWidth := ansi.Width("● Flow")
		diagnostic := ""
		if reason, ok := strings.CutPrefix(strings.TrimSpace(e.text()), "Error: "); ok && e.status != "completed" && e.status != "running" {
			reason, _, _ = strings.Cut(reason, "\n")
			if e.status == "failed" || !isRoutineStopReason(reason) {
				if budget := width - baseWidth - ansi.Width(detail) - 3; budget > 0 {
					diagnostic = th.Fg(th.Text, " · "+ansi.Truncate(reason, budget, "…"))
				}
			}
		}
		if baseWidth+ansi.Width(detail)+ansi.Width(diagnostic)+ansi.Width(elapsed) > width {
			elapsed = ""
		}
		detail += elapsed + diagnostic
		title := strings.Join(strings.Fields(envelopeAttr(e.tag, "agent-name")), " ")
		label := th.Fg(th.Text, "● ") + flowLabel(th, title)
		label = ansi.Truncate(label, max(1, width-ansi.Width(detail)), "…")
		rows = append(rows, label+detail)
	}
	if resultRows := e.renderFlowResultLines(ctx, th, width); len(resultRows) > 0 {
		rows = append(rows, "")
		rows = append(rows, resultRows...)
	}
	return rows
}

func (e parsedEnvelope) renderFlowResultLines(ctx tui.RenderContext, th *theme.Theme, width int) []string {
	if e.status != "completed" || envelopeAttr(e.tag, "result-displayed") == "true" {
		return nil
	}
	if width <= 0 {
		width = 80
	}
	gutter := ansi.Truncate(continuationGutter, max(0, width-1), "")
	bodyW := max(1, width-ansi.Width(gutter))
	result := e.text()
	if strings.TrimSpace(result) == "" {
		return []string{gutter + th.Fg(th.Dim, ansi.Truncate("No final result", bodyW, "…"))}
	}
	rendered := xansi.Hardwrap(renderNativeMarkdown(ctx, result, bodyW), bodyW, true)
	if envelopeAttr(e.tag, "result-truncated") == "true" {
		hint := "Recorded excerpt; full result in task details"
		rendered += "\n\n" + th.Fg(th.Dim, xansi.Hardwrap(hint, bodyW, true))
	}
	rendered = strings.TrimRight(rendered, "\n")
	rawLines := strings.Split(rendered, "\n")
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		out = append(out, gutter+line)
	}
	return out
}

func envelopeAttr(tag, name string) string {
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

// AgentEnvelope renders an inbound background-task completion or subagent
// message envelope using San's identity-colored notice layout (e.g.
// "● Run go version · Completed"), supporting Ctrl+O expansion.
type AgentEnvelope struct {
	tui.Node
	content      string
	expanded     bool
	dockedModal  bool
	identities   map[string]AgentDisplay
	colors       map[string]string
	memberColors map[string]int
}

func NewAgentEnvelope(content string, identities map[string]AgentDisplay, colors map[string]string) *AgentEnvelope {
	return &AgentEnvelope{
		content:    content,
		identities: maps.Clone(identities),
		colors:     maps.Clone(colors),
	}
}

func (a *AgentEnvelope) SetExpanded(expanded bool) {
	if a.expanded == expanded {
		return
	}
	a.expanded = expanded
	a.Changed()
}

func (a *AgentEnvelope) SetDockedModalActive(active bool) {
	if a.dockedModal == active {
		return
	}
	a.dockedModal = active
	a.Changed()
}

func (a *AgentEnvelope) SetAgentContext(identities map[string]AgentDisplay, colors map[string]string) {
	a.identities = maps.Clone(identities)
	a.colors = maps.Clone(colors)
	a.Changed()
}

func (a *AgentEnvelope) SetMemberColors(colors map[string]int) {
	a.memberColors = maps.Clone(colors)
	a.Changed()
}

func (a *AgentEnvelope) Render(ctx tui.RenderContext, width int) []string {
	return a.Cache(ctx, width, func(cols int) []string {
		if cols <= 0 {
			cols = 80
		}
		th := ctx.ThemeOrDefault()
		effCols := max(1, cols-1)
		env := parseAgentEnvelope(a.content)

		var rows []string
		switch {
		case env.isScheduler():
			rows = env.renderFlowNoticeLines(ctx, th, effCols)
		case env.kind == envelopeMessage && env.attributed && env.from != "":
			subject := env.subject
			if rest, ok := strings.CutPrefix(subject, "From "); ok {
				_, subject, _ = strings.Cut(rest, ": ")
			} else if strings.HasPrefix(subject, "Message from ") {
				subject = ""
			}
			if subject == "" {
				subject = env.text()
			}
			rows = []string{renderAgentMessageLine(th, "●", "From", env.from, subject, effCols, a.identities, a.colors, a.memberColors)}
		case env.kind == envelopeTask && env.attributed:
			identity, found := a.identities[env.taskID]
			if !found {
				identity, found = a.identities[env.agentID]
			}
			if found {
				name := AgentDisplayName(identity, a.identities)
				description := agentDescription(identity.Name, env.description)
				rows = []string{env.renderTaskNoticeLine(th, effCols, name, description, agentIdentityColor(th, identity, a.colors), true)}
			} else {
				rows = []string{env.renderTaskNoticeLine(th, effCols, env.description, "", backgroundIdentityColor(th, env.taskID), false)}
			}
		case env.kind == envelopeGroup:
			if from, subject, note := env.groupMessageHeading(); from != "" {
				rows = []string{renderMemberLine(th, "●", "From", from, subject, effCols, a.memberColors, note)}
			} else {
				rows = []string{renderAgentNoticeLine(th, env.summary(effCols), effCols, a.memberColors)}
			}
		default:
			rows = []string{renderAgentNoticeLine(th, env.summary(effCols), effCols, a.memberColors)}
		}

		if a.expanded {
			if body := env.expandedBody(); body != "" {
				rows = append(rows, renderNestedBodyLines(th, body, effCols)...)
			}
		}

		if len(rows) == 0 {
			return []string{}
		}
		if !a.expanded && !a.dockedModal && len(rows) > 0 {
			const hint = " (ctrl+o to expand)"
			if ansi.Width(rows[0])+len(hint) <= effCols {
				rows[0] += th.Fg(th.Dim, hint)
			}
		}
		rows = append(rows, "")
		return rows
	})
}
