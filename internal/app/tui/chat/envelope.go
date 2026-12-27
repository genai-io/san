package chat

import (
	"fmt"
	"html"
	"maps"
	"strconv"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

type envelopeKind string

const (
	envelopeShellResult envelopeKind = "<shell-result"
	envelopeAgentResult envelopeKind = "<agent-result"
	envelopeMessage     envelopeKind = "<agent-message"
	envelopeBatch       envelopeKind = "<agent-messages"
	envelopeGroup       envelopeKind = "<group-message"
	envelopeDesk        envelopeKind = "<desk-message"
)

// IsEnvelope reports whether content is a session-injected XML envelope.
func IsEnvelope(content string) bool {
	return envelopeKindOf(strings.TrimSpace(content)) != ""
}

type parsedEnvelope struct {
	kind                                                                  envelopeKind
	content, tag, body                                                    string
	attributed                                                            bool
	taskID, agentID, name, from, status, description, subject, outputFile string
}

func envelopeKindOf(content string) envelopeKind {
	for _, kind := range []envelopeKind{envelopeAgentResult, envelopeShellResult, envelopeBatch, envelopeMessage, envelopeGroup, envelopeDesk} {
		if strings.HasPrefix(content, string(kind)) {
			return kind
		}
	}
	return ""
}

func parseEnvelope(content string) parsedEnvelope {
	s := strings.TrimSpace(content)
	tag, body, _ := strings.Cut(s, ">")
	kind := envelopeKindOf(s)
	return parsedEnvelope{
		kind: kind, content: s, tag: tag, body: body,
		attributed:  kind != "" && strings.HasPrefix(tag, string(kind)+" "),
		taskID:      envelopeAttr(tag, "task-id"),
		agentID:     envelopeAttr(tag, "agent-id"),
		name:        envelopeAttr(tag, "name"),
		from:        envelopeAttr(tag, "from"),
		status:      envelopeAttr(tag, "status"),
		description: envelopeAttr(tag, "description"),
		subject:     envelopeAttr(tag, "subject"),
		outputFile:  envelopeAttr(tag, "output-file"),
	}
}

func (e parsedEnvelope) closingTag() string {
	if e.kind == "" {
		return ""
	}
	return "</" + strings.TrimPrefix(string(e.kind), "<") + ">"
}

func (e parsedEnvelope) text() string {
	body := e.body
	if closing := e.closingTag(); closing != "" {
		if end := strings.Index(body, closing); end >= 0 {
			return html.UnescapeString(strings.TrimSpace(body[:end]))
		}
	}
	if end := strings.LastIndex(body, "</"); end >= 0 {
		body = body[:end]
	}
	return html.UnescapeString(strings.TrimSpace(body))
}

func (e parsedEnvelope) trailingReminders() string {
	closing := e.closingTag()
	if closing == "" {
		return ""
	}
	_, rest, ok := strings.Cut(e.body, closing)
	if !ok {
		return ""
	}
	return strings.TrimSpace(rest)
}

func (e parsedEnvelope) expandedBody() string {
	body := strings.TrimSpace(e.text())
	var parts []string
	if e.kind == envelopeAgentResult && e.name != "" {
		parts = append(parts, "Agent: "+e.name)
	} else if e.taskID != "" {
		parts = append(parts, "Task ID: "+e.taskID)
	}
	if body != "" {
		parts = append(parts, body)
	}
	if e.shouldShowOutputFile(body) {
		parts = append(parts, "Output file: "+ShortenPath(e.outputFile))
	}
	if rem := e.trailingReminders(); rem != "" {
		parts = append(parts, rem)
	}
	return strings.Join(parts, "\n\n")
}

func (e parsedEnvelope) shouldShowOutputFile(body string) bool {
	if e.outputFile == "" {
		return false
	}
	if body == "" || envelopeAttr(e.tag, "result-truncated") == "true" {
		return true
	}
	if (e.kind == envelopeAgentResult || e.agentID != "") && strings.HasPrefix(body, "Error: ") && !strings.Contains(body, "Partial output:") {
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
	case envelopeDesk:
		label := "From Desk"
		if envelopeAttr(e.tag, "kind") == "broadcast" {
			label = "Broadcast from Desk"
		}
		if e.subject != "" {
			return label + ": " + sanitizeSingleLine(e.subject)
		}
		return label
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
	case envelopeShellResult, envelopeAgentResult:
		status := strings.Join(strings.Fields(e.status), " ")
		description := strings.Join(strings.Fields(e.description), " ")
		if description == "" && e.name != "" {
			description = strings.Join(strings.Fields(e.name), " ")
		}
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

func (e parsedEnvelope) renderTaskMessageLine(th *theme.Theme, width int, name, description string, clr theme.Color, tintName bool) string {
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

func (e parsedEnvelope) renderDeskMessageLine(th *theme.Theme, width int) string {
	if width <= 0 {
		width = 80
	}
	isBroadcast := envelopeAttr(e.tag, "kind") == "broadcast"
	requireReply := envelopeAttr(e.tag, "reply") == "report"
	isDeskAI := envelopeAttr(e.tag, "origin") == "desk-ai"
	preview := sanitizeSingleLine(e.subject)
	if preview == "" {
		first, _, _ := strings.Cut(e.text(), "\n")
		preview = sanitizeSingleLine(first)
	}

	var head string
	if isBroadcast {
		bcastColor := adaptiveHex(th, "#F59E0B", "#B45309")
		badge := "broadcast"
		if requireReply {
			badge = "broadcast · reply"
		}
		if isDeskAI {
			badge = "AI · " + badge
		}
		head = th.Fg(bcastColor, "⊞") + " " + th.Fg(bcastColor, "["+badge+"]")
		if preview != "" {
			head += th.Fg(th.Dim, " · ") + th.Fg(th.Text, preview)
		}
	} else if isDeskAI {
		head = th.Fg(th.Focus, "⊞") + " " + th.Fg(th.Dim, "[AI]")
		if preview != "" {
			head += th.Fg(th.Dim, " · ") + th.Fg(th.Text, preview)
		}
	} else {
		head = th.Fg(th.Focus, "⊞")
		if preview != "" {
			head += " " + th.Fg(th.Text, preview)
		} else {
			head += " " + th.Style().Fg(th.TextBright).Bold().Render("Desk")
		}
	}
	return ansi.Truncate(head, max(1, width), "…")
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

// Envelope renders an XML-wrapped message delivered into a session as a
// compact, expandable (click or Ctrl+O / Ctrl+E) card. Supported envelope types:
//   - <agent-result>: background subagent completion (e.g. "● reviewer · Completed")
//   - <shell-result>: background shell completion (e.g. "● Run tests · Completed")
//   - <agent-message> / <agent-messages>: subagent mail (e.g. "● From reviewer: Found a bug")
//   - <group-message>: horizontal Group peer message (e.g. "● From @api: schema ready")
//   - <desk-message>: Desk directive or broadcast (e.g. "⊞ deploy", "⊞ [AI] · deploy", "⊞ [broadcast] · freeze")
type Envelope struct {
	tui.Node
	content      string
	expanded     bool
	dockedModal  bool
	identities   map[string]AgentDisplay
	colors       map[string]string
	memberColors map[string]int
}

func NewEnvelope(content string, identities map[string]AgentDisplay, colors map[string]string) *Envelope {
	return &Envelope{
		content:    content,
		identities: maps.Clone(identities),
		colors:     maps.Clone(colors),
	}
}

func (a *Envelope) SetExpanded(expanded bool) {
	if a.expanded == expanded {
		return
	}
	a.expanded = expanded
	a.Changed()
}

func (a *Envelope) HandleClick(e tui.MouseEvent) bool {
	if e.Y != 0 || parseEnvelope(a.content).expandedBody() == "" {
		return false
	}
	a.SetExpanded(!a.expanded)
	return true
}

func (a *Envelope) SetDockedModalActive(active bool) {
	if a.dockedModal == active {
		return
	}
	a.dockedModal = active
	a.Changed()
}

func (a *Envelope) SetAgentContext(identities map[string]AgentDisplay, colors map[string]string) {
	a.identities = maps.Clone(identities)
	a.colors = maps.Clone(colors)
	a.Changed()
}

func (a *Envelope) SetMemberColors(colors map[string]int) {
	a.memberColors = maps.Clone(colors)
	a.Changed()
}

func (a *Envelope) Render(ctx tui.RenderContext, width int) []string {
	return a.Cache(ctx, width, func(cols int) []string {
		if cols <= 0 {
			cols = 80
		}
		th := ctx.ThemeOrDefault()
		effCols := max(1, cols-1)
		env := parseEnvelope(a.content)

		var rows []string
		switch {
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
		case env.kind == envelopeAgentResult && env.attributed:
			identity, found := a.identities[strings.ToLower(env.name)]
			if !found {
				identity, found = a.identities[env.name]
			}
			if !found && env.taskID != "" {
				identity, found = a.identities[env.taskID]
			}
			if !found && env.agentID != "" {
				identity, found = a.identities[env.agentID]
			}
			if found {
				name := AgentDisplayName(identity, a.identities)
				description := agentDescription(identity.Name, env.description)
				rows = []string{env.renderTaskMessageLine(th, effCols, name, description, agentIdentityColor(th, identity, a.colors), true)}
			} else {
				label := env.name
				desc := env.description
				if label == "" {
					label = env.description
					desc = ""
				}
				rows = []string{env.renderTaskMessageLine(th, effCols, label, desc, backgroundIdentityColor(th, label), true)}
			}
		case env.kind == envelopeShellResult && env.attributed:
			identity, found := a.identities[env.taskID]
			if !found {
				identity, found = a.identities[env.agentID]
			}
			if found {
				name := AgentDisplayName(identity, a.identities)
				description := agentDescription(identity.Name, env.description)
				rows = []string{env.renderTaskMessageLine(th, effCols, name, description, agentIdentityColor(th, identity, a.colors), true)}
			} else {
				rows = []string{env.renderTaskMessageLine(th, effCols, env.description, "", backgroundIdentityColor(th, env.taskID), false)}
			}
		case env.kind == envelopeDesk:
			rows = []string{env.renderDeskMessageLine(th, effCols)}
		case env.kind == envelopeGroup:
			if from, subject, note := env.groupMessageHeading(); from != "" {
				rows = []string{renderMemberLine(th, "●", "From", from, subject, effCols, a.memberColors, note)}
			} else {
				rows = []string{renderAgentAnnotationLine(th, env.summary(effCols), effCols, a.memberColors)}
			}
		default:
			rows = []string{renderAgentAnnotationLine(th, env.summary(effCols), effCols, a.memberColors)}
		}

		expandable := env.expandedBody() != ""
		if env.kind == envelopeDesk && env.subject == "" && env.trailingReminders() == "" {
			body := env.text()
			if !strings.Contains(body, "\n") && ansi.Width(body) <= effCols-12 {
				expandable = false
			}
		}

		if a.expanded && expandable {
			if body := env.expandedBody(); body != "" {
				rows = append(rows, renderNestedBodyLines(th, body, effCols)...)
			}
		}

		if len(rows) == 0 {
			return []string{}
		}
		if !a.expanded && expandable && !a.dockedModal && len(rows) > 0 {
			const hint = " (ctrl+o to expand)"
			if ansi.Width(rows[0])+len(hint) <= effCols {
				rows[0] += th.Fg(th.Dim, hint)
			}
		}
		rows = append(rows, "")
		return rows
	})
}
