package chat

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	xansi "github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

const (
	minWrapWidth          = 40
	agentContentIndent    = "    "
	maxAgentActivityLines = 8
)

// ── Peer & Agent messaging ──────────────────────────────────────────────────

type peerCallInput struct {
	action, name, to, subject, body string
}

func parsePeerCall(tc core.ToolCall) peerCallInput {
	if tc.Name != tool.ToolPeer {
		return peerCallInput{}
	}
	var p struct {
		Action  string `json:"action"`
		Name    string `json:"name"`
		To      string `json:"to"`
		Subject string `json:"subject"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(tc.Input), &p) != nil {
		return peerCallInput{}
	}
	return peerCallInput{
		action:  strings.ToLower(strings.TrimSpace(p.Action)),
		name:    strings.TrimPrefix(strings.TrimSpace(p.Name), "@"),
		to:      strings.TrimPrefix(strings.TrimSpace(p.To), "@"),
		subject: strings.TrimSpace(p.Subject),
		body:    p.Message,
	}
}

func (t *ToolCall) renderPeerCall(th *theme.Theme, p peerCallInput, width int) []string {
	hasResult := t.resultData != nil
	var result ToolResultData
	if hasResult {
		result = *t.resultData
		result.Expanded = t.expanded
		result.Decision = t.decision
		result.ToolInput = t.call.Input
		result.Content = withoutRecall(result.Content)
	}
	switch p.action {
	case "list":
		summary := ""
		if hasResult && !result.IsError && !t.expanded && result.Decision == nil {
			for line := range strings.SplitSeq(result.Content, "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "Peers: none online") {
					summary = "none online"
					break
				}
				if rest, ok := strings.CutPrefix(line, "Peers ("); ok {
					if count, _, ok := strings.Cut(rest, ")"); ok {
						summary = count
						break
					}
				}
				if rest, ok := strings.CutPrefix(line, "Idle >30m ("); ok {
					if count, _, ok := strings.Cut(rest, ")"); ok {
						summary = count + " idle"
					}
				}
			}
		}
		icon := t.callIcon(th)
		detail := ""
		if summary != "" {
			detail = optionalToolDetail(th, "Peers", summary, width)
		}
		head := renderCompactToolRow(th, "Peers", detail, width, icon)
		t.foldable = t.expanded || hasResult
		rows := []string{head}
		if summary != "" {
			return rows
		}
		if hasResult {
			rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
			rows = append(rows, renderNestedGenericResultLines(th, result, width)...)
		}
		return rows
	case "inspect":
		if p.name == "" {
			return t.renderGenericCall(th, width)
		}
		var notes []string
		if hasResult && !result.IsError && !t.expanded && result.Decision == nil {
			for line := range strings.SplitSeq(result.Content, "\n") {
				if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Status: "); ok && v != "" {
					notes = []string{v}
					break
				}
			}
		}
		icon := t.callIcon(th)
		head := renderMemberLine(th, icon, "Inspect", p.name, "", width, t.memberColors, notes...)
		t.foldable = t.expanded || hasResult
		rows := []string{head}
		if len(notes) > 0 {
			return rows
		}
		if hasResult {
			rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
			rows = append(rows, renderNestedGenericResultLines(th, result, width)...)
		}
		return rows
	case "send":
		if p.to != "" {
			msg := sendMessageInput{to: p.to, subject: p.subject, body: p.body, member: !strings.EqualFold(p.to, "desk")}
			t.foldable = t.expanded || msg.body != "" || hasResult
			return t.renderSendMessageCall(th, msg, width)
		}
	}
	return t.renderGenericCall(th, width)
}

type sendMessageInput struct {
	to, subject, body string
	member            bool
}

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
	case "Queued · Desk is online":
		return "Queued", "Desk online"
	case "Queued · Desk is offline":
		return "Queued", "Desk offline"
	}
	if strings.HasPrefix(result.Content, "Queued · Desk is online") {
		return "Queued", "Desk online"
	}
	return "", ""
}

func (t *ToolCall) renderSendMessageCall(th *theme.Theme, msg sendMessageInput, width int) []string {
	hasResult := t.resultData != nil
	var result ToolResultData
	if hasResult {
		result = *t.resultData
		result.Expanded = t.expanded
		result.Decision = t.decision
		result.ToolInput = t.call.Input
		result.Content = withoutRecall(result.Content)
	}
	status, timing := sendMessageReceipt(result)
	var notes []string
	if hasResult && !t.expanded && result.Decision == nil && status != "" {
		notes = []string{status, timing}
	}
	icon := t.callIcon(th)
	var head string
	if msg.member {
		head = renderMemberLine(th, icon, "To", msg.to, msg.subject, width, t.memberColors, notes...)
	} else {
		head = renderAgentMessageLine(th, icon, "To", msg.to, msg.subject, width, t.agentIdentities, t.agentColors, t.memberColors, notes...)
	}
	rows := []string{head}
	if len(notes) > 0 {
		return rows
	}
	if !hasResult && t.status == ToolAwaitingApproval {
		rows = append(rows, renderAgentLocalBodyLines(th, "Waiting for approval", width)...)
	}
	if t.expanded {
		if msg.subject != "" {
			rows = append(rows, renderNestedBodyLines(th, "Subject: "+msg.subject, width)...)
		}
		rows = append(rows, renderNestedBodyLines(th, msg.body, width)...)
	}
	if hasResult {
		rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
		rows = append(rows, renderNestedGenericResultLines(th, result, width)...)
	}
	return rows
}

// ── AskUserQuestion ─────────────────────────────────────────────────────────

func askQuestionTexts(input string) []string {
	var params struct {
		Question  string `json:"question"`
		Questions []struct {
			Question string `json:"question"`
		} `json:"questions"`
	}
	if json.Unmarshal([]byte(input), &params) != nil {
		return nil
	}
	if len(params.Questions) > 0 {
		qs := make([]string, 0, len(params.Questions))
		for _, q := range params.Questions {
			qs = append(qs, q.Question)
		}
		return qs
	}
	if params.Question == "" {
		params.Question = "Please choose:"
	}
	return []string{params.Question}
}

func (t *ToolCall) renderAskUserCall(th *theme.Theme, width int) []string {
	icon := t.callIcon(th)
	questions := askQuestionTexts(t.call.Input)
	if len(questions) == 0 {
		questions = []string{"Question"}
	}
	qStyle := th.Style().Fg(th.TextBright).Bold()
	var rows []string
	for i, q := range questions {
		prefix := "  "
		if i == 0 {
			if strings.Contains(icon, "\x1b[") {
				prefix = icon + " "
			} else {
				prefix = qStyle.Render(icon + " ")
			}
		}
		if len(questions) > 1 {
			q = fmt.Sprintf("Q%d: %s", i+1, q)
		}
		rows = append(rows, renderGutteredProseLines(prefix, "  ", qStyle, q, width)...)
	}
	if t.resultData != nil {
		result := *t.resultData
		result.ToolInput = t.call.Input
		result.Decision = t.decision
		result.Content = withoutRecall(result.Content)
		rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
		rows = append(rows, renderAskUserResultLines(th, result, width)...)
	}
	return rows
}

func renderAskUserResultLines(th *theme.Theme, data ToolResultData, width int) []string {
	if data.IsError {
		dimStyle := th.Style().Fg(th.Dim)
		lines := normalizeDisplayLines(data.Content)
		if len(lines) == 0 {
			return []string{th.Fg(th.Dim, "  ✗  failed")}
		}
		var out []string
		for i, line := range lines {
			if line == "" {
				out = append(out, "")
				continue
			}
			prefix := "     "
			if i == 0 {
				prefix = "  ✗  "
			}
			out = append(out, renderGutteredLines(prefix, "     ", dimStyle, line, width)...)
		}
		return out
	}
	if strings.Contains(data.Content, "User cancelled") {
		return []string{th.Fg(th.Dim, "  ↳ Cancelled")}
	}
	if data.Content == "User did not select any option." {
		return []string{th.Fg(th.Dim, "  ↳ No selection")}
	}
	questions := askQuestionTexts(data.ToolInput)
	var answers []string
	for line := range strings.SplitSeq(data.Content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "User responses:" {
			continue
		}
		for i, question := range questions {
			if answer, ok := strings.CutPrefix(line, question+" → "); ok {
				line = answer
				if len(questions) > 1 {
					line = fmt.Sprintf("Q%d: %s", i+1, answer)
				}
				break
			}
		}
		answers = append(answers, line)
	}
	if len(answers) == 0 {
		return []string{th.Fg(th.Dim, "  ↳ Answered")}
	}
	out := make([]string, 0, len(answers))
	for _, ans := range answers {
		out = append(out, th.Fg(th.Dim, "  ↳ "+ans))
	}
	return out
}

// ── Subagent ToolCall ───────────────────────────────────────────────────────

type agentInput struct {
	Action      string `json:"action"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
	Mode        string `json:"mode"`
	Background  bool   `json:"run_in_background"`
	Valid       bool   `json:"-"`
}

func parseAgentInput(input string) agentInput {
	var agent agentInput
	if err := json.Unmarshal([]byte(input), &agent); err != nil {
		return agentInput{}
	}
	agent.Valid = true
	if agent.Name == "" {
		agent.Name = displayAgentName("", agent.Mode)
	}
	return agent
}

func displayAgentName(agentName, mode string) string {
	if strings.TrimSpace(agentName) == "" {
		switch strings.ToLower(strings.TrimSpace(mode)) {
		case "explore":
			return "Explorer"
		case "edit":
			return "Editor"
		}
		return "Agent"
	}
	return shortAgentName(agentName)
}

func shortAgentName(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool {
		return r == '-' || r == '_' || r == ' '
	})
	kept := make([]string, 0, 2)
	for _, word := range words {
		word = strings.ToLower(strings.TrimSpace(word))
		if word == "" || word == "current" || word == "change" || word == "changes" {
			continue
		}
		kept = append(kept, word)
		if len(kept) == 2 {
			break
		}
	}
	if len(kept) == 0 {
		return "Agent"
	}
	for i, word := range kept {
		runes := []rune(word)
		runes[0] = unicode.ToUpper(runes[0])
		kept[i] = string(runes)
	}
	return strings.Join(kept, " ")
}

func formatAgentLabel(agent agentInput) string {
	if !agent.Valid {
		return "Agent"
	}
	name := strings.TrimSpace(agent.Name)
	if name == "" {
		name = "Agent"
	}
	desc := agent.Description
	if desc == "" {
		desc = agent.Prompt
	}
	desc = agentDescription(name, desc)
	if desc != "" {
		return name + ": " + strings.Join(strings.Fields(desc), " ")
	}
	return name
}

func backgroundAgentTaskID(data ToolResultData) string {
	if data.IsError {
		return ""
	}
	if details, ok := data.Details.(toolresult.AgentDetails); ok {
		return details.TaskID
	}
	if strings.HasPrefix(data.Content, "Agent started in background.\n") {
		return extractField(data.Content, "Agent: ", "")
	}
	return ""
}

func compactAgentStatus(th *theme.Theme, data ToolResultData, details toolresult.AgentDetails) (status, reason string, clr theme.Color) {
	clr = th.Dim
	switch {
	case details.Stopped:
		status = "Stopped"
	case data.IsError:
		status, clr = "Failed", th.Error
	default:
		return "Finished", "", clr
	}
	reason = details.Error
	if reason == "" {
		reason = withoutRecall(data.Content)
	}
	if details.Stopped && isRoutineStopReason(reason) {
		reason = ""
	}
	return status, reason, clr
}

func renderAgentHeadingLines(th *theme.Theme, label string, width int, icon string, clr theme.Color) []string {
	iconCell := icon
	if !strings.Contains(icon, "\x1b[") {
		iconCell = th.Fg(clr, icon)
	}
	if w := ansi.Width(iconCell); w < toolIconWidth {
		iconCell += strings.Repeat(" ", toolIconWidth-w)
	}
	name, desc, hasDesc := strings.Cut(label, ": ")
	var bodyLines []string
	if width > 0 {
		room := max(1, width-toolIconWidth)
		if hasDesc {
			plain := name + ": " + desc
			wrapped := WrapProse(plain, room)
			for i, line := range wrapped {
				if i == 0 {
					if n, d, ok := strings.Cut(line, ": "); ok {
						bodyLines = append(bodyLines, th.Fg(clr, n)+th.Fg(th.Dim, ": "+d))
						continue
					}
					bodyLines = append(bodyLines, th.Fg(clr, line))
				} else {
					bodyLines = append(bodyLines, th.Fg(th.Dim, line))
				}
			}
		} else {
			for line := range strings.SplitSeq(xansi.Hardwrap(name, room, true), "\n") {
				bodyLines = append(bodyLines, th.Fg(clr, line))
			}
		}
	} else {
		line := th.Fg(clr, name)
		if hasDesc {
			line += th.Fg(th.Dim, ": "+desc)
		}
		bodyLines = []string{line}
	}
	out := make([]string, 0, len(bodyLines))
	for i, line := range bodyLines {
		prefix := "  "
		if i == 0 {
			prefix = iconCell
		}
		out = append(out, prefix+line)
	}
	return out
}

func (t *ToolCall) renderAgentCall(ctx tui.RenderContext, th *theme.Theme, width int) []string {
	hasResult := t.resultData != nil
	var result ToolResultData
	if hasResult {
		result = *t.resultData
		result.Expanded = t.expanded
		result.Decision = t.decision
		result.ToolInput = t.call.Input
		result.AgentPreviewLines = t.agentPreviewLines
		result.Content = withoutRecall(result.Content)
	}

	agent := parseAgentInput(t.call.Input)
	action := strings.ToLower(strings.TrimSpace(agent.Action))
	target := strings.TrimSpace(agent.Name)
	switch action {
	case "kill":
		return t.renderAgentKillCall(th, target, hasResult, result, width)
	case "inspect":
		return t.renderAgentInspectCall(th, target, hasResult, result, width)
	case "list":
		return t.renderAgentListCall(th, hasResult, result, width)
	case "continue":
		msg := sendMessageInput{
			to:      target,
			subject: strings.TrimSpace(agent.Description),
			body:    agent.Prompt,
		}
		t.foldable = t.expanded || msg.body != "" || hasResult
		return t.renderSendMessageCall(th, msg, width)
	}
	heading := agent
	clr := agentColor(th, t.agentColors[strings.ToLower(agent.Name)])
	identity, identified := t.agentIdentities[t.call.ID]
	if identified {
		heading.Description = agentDescription(identity.Name, heading.Description)
		if agent.Description != "" {
			heading.Prompt = ""
		} else {
			heading.Prompt = agentDescription(identity.Name, heading.Prompt)
		}
		heading.Name = AgentDisplayName(identity, t.agentIdentities)
		clr = agentIdentityColor(th, identity, t.agentColors)
	}

	taskID := ""
	if hasResult && t.call.Name == tool.ToolSubagent {
		taskID = backgroundAgentTaskID(result)
		if taskID != "" && !identified {
			clr = backgroundIdentityColor(th, taskID)
		}
	}

	label := formatAgentLabel(heading)
	rowWidth := width
	detail := ""
	resultNote := ""
	if taskID != "" {
		if !result.IsError && !t.expanded && result.Decision == nil {
			name, _, _ := strings.Cut(label, ": ")
			detail = compactOutcome(th, name, "Background", width)
			result.statusInHeading = detail != ""
		}
	} else if details, ok := result.Details.(toolresult.AgentDetails); hasResult && ok && details.TaskID == "" &&
		!t.expanded && result.Decision == nil {
		name, _, _ := strings.Cut(label, ": ")
		status, reason, statusClr := compactAgentStatus(th, result, details)
		detail, resultNote = toolStatusDetail(th, name, status, compactFailureReason(reason, rowWidth), statusClr, rowWidth)
		result.statusInHeading = detail != ""
	} else if !hasResult && t.status == ToolRunning && !t.dockedModal {
		detail = t.runningDetail(th)
		if rowWidth > 0 && ansi.Width(detail) > max(0, rowWidth-ansi.Width("● Agent")) {
			detail = ""
		}
	}
	rowWidth = toolHeadingWidth(rowWidth, detail)
	if hasResult && !t.expanded && rowWidth > 0 {
		label = TruncateText(label, max(1, rowWidth-toolIconWidth))
	}

	icon := "●"
	if !hasResult && t.status == ToolRunning && !t.dockedModal {
		if identified {
			dotClr := clr
			if t.frame%6 < 2 {
				dotClr = th.Dim
			}
			icon = th.Fg(dotClr, "●")
		} else {
			icon = LiveDot(th, t.frame)
		}
	}
	rows := renderAgentHeadingLines(th, label, rowWidth, icon, clr)
	if detail != "" && len(rows) > 0 {
		rows[0] += detail
	}
	t.headerRows = max(1, len(rows))
	t.foldable = t.expanded || hasResult || len(t.activity) > 0 || agent.Prompt != ""

	if t.expanded && !hasResult {
		rows = append(rows, formatAgentDefinitionLines(th, agent, width)...)
	}

	if hasResult {
		rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
		if resultNote != "" {
			rows = append(rows, renderAgentLocalBodyLines(th, resultNote, width)...)
		}
		rows = append(rows, renderAgentResultLines(ctx, th, result, width)...)
	} else {
		if t.status == ToolAwaitingApproval {
			rows = append(rows, renderAgentLocalBodyLines(th, "Waiting for approval", width)...)
		} else if t.status == ToolRunning {
			rows = append(rows, renderAgentActivityLines(th, t.activity, t.expanded, width, t.agentPreviewLines)...)
		}
	}
	return rows
}

func renderAgentResultLines(ctx tui.RenderContext, th *theme.Theme, data ToolResultData, width int) []string {
	if width <= 0 {
		width = 80
	}
	if taskID := backgroundAgentTaskID(data); taskID != "" {
		if data.statusInHeading {
			return nil
		}
		return renderGutteredLines(nestedTrailerPrefix, "    ", th.Style().Fg(th.Dim), "Started in background · "+taskID, width)
	}
	if details, ok := data.Details.(toolresult.AgentDetails); ok {
		return renderAgentDetailsLines(ctx, th, data, details, width)
	}
	if data.IsError {
		return renderNestedFailureLines(th, data, width)
	}

	content := data.Content
	toolUses := extractIntField(content, "ToolUses: ")
	tokens := extractIntField(content, "Tokens: ")
	if tokens == 0 {
		var inTok, outTok int
		if _, err := fmt.Sscanf(extractField(content, "Tokens: ", ""), "in=%d out=%d", &inTok, &outTok); err == nil {
			tokens = inTok + outTok
		}
	}
	doneStats := buildDoneStats(toolUses, tokens, extractField(content, "Duration: ", ""), extractField(content, "Model: ", "\n"))
	if !data.Expanded {
		body := content
		if strings.HasPrefix(body, "Agent ") || strings.HasPrefix(body, "Agent:") || strings.HasPrefix(body, "ToolUses:") {
			_, body, _ = strings.Cut(body, "\n\n")
			_, body = splitByProcessCount(body, extractIntField(content, "Process: "))
		}
		return renderCompactAgentResponseLines(ctx, th, body, width, data.AgentPreviewLines)
	}

	var rows []string
	if data.ToolInput != "" {
		rows = append(rows, formatAgentDefinitionLines(th, parseAgentInput(data.ToolInput), max(width-4, minWrapWidth))...)
	}
	body := ""
	if _, rest, found := strings.Cut(content, "\n\n"); found {
		body = rest
	}
	proc, resp := splitByProcessCount(body, extractIntField(content, "Process: "))
	if proc != "" {
		for _, line := range normalizeDisplayLines(proc) {
			if line != "" {
				rows = append(rows, th.Fg(th.Dim, "  ⎿  "+line))
			}
		}
	}
	if resp != "" {
		rendered := strings.TrimSpace(renderNativeMarkdown(ctx, resp, max(width-4-len(agentContentIndent), minWrapWidth)))
		if lines := normalizeDisplayLines(rendered); len(lines) > 0 {
			rows = append(rows, th.Fg(th.Success, "  ⎿  Response:"))
			for _, line := range lines {
				if line == "" {
					rows = append(rows, "")
				} else {
					rows = append(rows, th.Fg(th.Dim, "    "+agentContentIndent+line))
				}
			}
		}
	}
	resultLine := "  ⎿  Done"
	if doneStats != "" {
		resultLine += " (" + doneStats + ")"
	}
	rows = append(rows, th.Fg(th.Dim, resultLine))
	return rows
}

func renderAgentDetailsLines(ctx tui.RenderContext, th *theme.Theme, data ToolResultData, details toolresult.AgentDetails, width int) []string {
	if !data.Expanded {
		status, reason, clr := compactAgentStatus(th, data, details)
		if details.Stopped || data.IsError {
			if data.statusInHeading {
				return nil
			}
			if reason != "" {
				status += " · " + reason
			}
			return []string{th.Fg(clr, "  "+compactFailureReason(status, width))}
		}
		if data.statusInHeading && data.AgentPreviewLines <= 0 {
			return nil
		}
		if details.Response != nil {
			return renderAgentResponsePreviewLines(ctx, th, *details.Response, width, data.AgentPreviewLines)
		}
		return renderCompactAgentResponseLines(ctx, th, data.Content, width, data.AgentPreviewLines)
	}

	status, statusClr := "Finished", th.Dim
	if data.IsError || details.Stopped {
		status, statusClr = "Failed", th.Error
		if details.Stopped {
			status, statusClr = "Stopped", th.Dim
		}
		if details.Error != "" && !(details.Stopped && isRoutineStopReason(details.Error)) {
			status += " · " + compactFailureReason(details.Error, width)
		}
	}
	if stats := buildDoneStats(details.ToolUses, details.InputTokens+details.OutputTokens, toolresult.FormatDuration(details.Duration), details.Model); stats != "" {
		status += " (" + stats + ")"
	}
	var rows []string
	rows = append(rows, formatAgentDefinitionLines(th, parseAgentInput(data.ToolInput), width)...)
	activity := details.Activity
	const maxActivity = 30
	if len(activity) > maxActivity {
		rows = append(rows, renderNestedBodyLines(th, fmt.Sprintf("(%d earlier tool calls omitted)", len(activity)-maxActivity), width)...)
		activity = activity[len(activity)-maxActivity:]
	}
	rows = append(rows, renderNestedBodyLines(th, strings.Join(activity, "\n"), width)...)
	resp := strings.TrimSpace(renderNativeMarkdown(ctx, data.Content, max(width-4-len(agentContentIndent), minWrapWidth)))
	rows = append(rows, renderNestedBodyLines(th, resp, width)...)
	rows = append(rows, renderNestedTrailerLine(th, status, statusClr))
	return rows
}

func (t *ToolCall) renderAgentInspectCall(th *theme.Theme, target string, hasResult bool, result ToolResultData, width int) []string {
	var notes []string
	if hasResult && !result.IsError && !t.expanded && result.Decision == nil {
		if status := extractField(result.Content, "Status: ", ""); status != "" {
			notes = []string{status}
		}
	}
	icon := t.callIcon(th)
	head := renderAgentMessageLine(th, icon, "Inspect", target, "", width, t.agentIdentities, t.agentColors, t.memberColors, notes...)
	t.foldable = t.expanded || hasResult
	rows := []string{head}
	if len(notes) > 0 {
		return rows
	}
	if hasResult {
		rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
		rows = append(rows, renderNestedGenericResultLines(th, result, width)...)
	}
	return rows
}

func (t *ToolCall) renderAgentListCall(th *theme.Theme, hasResult bool, result ToolResultData, width int) []string {
	var note string
	if hasResult && !result.IsError && !t.expanded && result.Decision == nil {
		if strings.HasPrefix(strings.TrimSpace(result.Content), "No agents") {
			note = "0 agents"
		} else {
			lines := strings.Split(strings.TrimSpace(result.Content), "\n")
			if len(lines) == 1 {
				note = "1 agent"
			} else {
				note = fmt.Sprintf("%d agents", len(lines))
			}
		}
	}
	icon := t.callIcon(th)
	detail := ""
	if note != "" {
		detail = optionalToolDetail(th, "Agents", note, width)
	}
	head := renderCompactToolRow(th, "Agents", detail, width, icon)
	t.foldable = t.expanded || hasResult
	rows := []string{head}
	if note != "" {
		return rows
	}
	if hasResult {
		rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
		rows = append(rows, renderNestedGenericResultLines(th, result, width)...)
	}
	return rows
}

func (t *ToolCall) renderAgentKillCall(th *theme.Theme, agentName string, hasResult bool, result ToolResultData, width int) []string {
	var notes []string
	if hasResult && !result.IsError && !t.expanded && result.Decision == nil {
		notes = []string{"Killed"}
	}
	icon := t.callIcon(th)
	head := renderAgentMessageLine(th, icon, "Kill", agentName, "", width, t.agentIdentities, t.agentColors, t.memberColors, notes...)
	t.foldable = t.expanded || hasResult
	rows := []string{head}
	if len(notes) > 0 {
		return rows
	}
	if !hasResult && t.status == ToolAwaitingApproval {
		rows = append(rows, renderAgentLocalBodyLines(th, "Waiting for approval", width)...)
	}
	if hasResult {
		rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
		rows = append(rows, renderNestedGenericResultLines(th, result, width)...)
	}
	return rows
}

func renderCompactAgentResponseLines(ctx tui.RenderContext, th *theme.Theme, response string, width, previewLines int) []string {
	response = strings.TrimSpace(response)
	parts := strings.Split(response, "\n\n")
	for len(parts) >= 2 {
		last := parts[len(parts)-1]
		if strings.HasPrefix(last, "Transcript: ") || strings.HasPrefix(last, "Agent: ") || strings.HasPrefix(last, "AgentID: ") {
			parts = parts[:len(parts)-1]
			continue
		}
		break
	}
	response = strings.TrimSpace(strings.Join(parts, "\n\n"))
	return renderAgentResponsePreviewLines(ctx, th, response, width, previewLines)
}

func renderAgentResponsePreviewLines(ctx tui.RenderContext, th *theme.Theme, response string, width, previewLines int) []string {
	previewLines = min(max(previewLines, 0), setting.MaxAgentPreviewLines)
	if previewLines == 0 {
		return renderAgentLocalBodyLines(th, "Finished", width)
	}
	if strings.TrimSpace(response) == "" {
		return nil
	}
	if width <= 0 {
		width = 80
	}
	plain := strings.TrimSpace(ansi.Strip(renderNativeMarkdown(ctx, response, max(width-4, minWrapWidth))))
	guideClr := textDisabledColor(th)
	branch, end := "", ""
	room := width
	if width >= ansi.Width(nestedBodyPrefix)+2 {
		branch = th.Fg(guideClr, nestedBodyPrefix)
		end = th.Fg(guideClr, nestedTrailerPrefix)
		room -= ansi.Width(nestedBodyPrefix)
	}
	lines := make([]string, 0, previewLines)
	for line := range strings.SplitSeq(xansi.Wrap(plain, room, " "), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, strings.TrimRight(line, " "))
	}
	var out []string
	if omitted := len(lines) - previewLines; omitted > 0 {
		label := TruncateText(fmt.Sprintf("… (%d)", omitted), room)
		out = append(out, branch+th.Fg(th.Dim, label))
		lines = lines[omitted:]
	}
	for i, line := range lines {
		prefix := branch
		if i == len(lines)-1 {
			prefix = end
		}
		out = append(out, prefix+th.Fg(th.Dim, line))
	}
	return out
}

func renderAgentLocalBodyLines(th *theme.Theme, body string, width int) []string {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	if width <= 0 {
		width = 80
	}
	raw := strings.Split(xansi.Hardwrap(body, max(1, width-2), true), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		out = append(out, th.Fg(th.Dim, "  "+line))
	}
	return out
}

func renderAgentActivityLines(th *theme.Theme, activity []string, expanded bool, width, previewLines int) []string {
	if expanded {
		if len(activity) == 0 {
			return nil
		}
		visible := activity
		if len(visible) > maxAgentActivityLines {
			visible = visible[len(visible)-maxAgentActivityLines:]
		}
		rows := []string{th.Fg(th.Dim, "  ⎿  Recent activity")}
		if omitted := len(activity) - len(visible); omitted > 0 {
			rows = append(rows, th.Fg(th.Dim, fmt.Sprintf("  ⎿  … %d retained entries omitted", omitted)))
		}
		dimStyle := th.Style().Fg(th.Dim)
		for _, p := range visible {
			for i, line := range normalizeDisplayLines(p) {
				if line == "" {
					continue
				}
				prefix := "     "
				if i == 0 {
					prefix = "  ⎿  "
				}
				rows = append(rows, renderGutteredLines(prefix, "     ", dimStyle, line, width)...)
			}
		}
		return rows
	}
	previewLines = min(max(previewLines, 0), setting.MaxAgentPreviewLines)
	if previewLines == 0 {
		return nil
	}
	if width <= 0 {
		width = 80
	}
	lineBudget := max(1, activityRowBudget(width)-2)
	if previewLines == 1 {
		line := messagePreview(agentStatusLine(activity))
		return []string{th.Fg(th.Dim, "  "+truncateActivityText(line, lineBudget))}
	}
	var lines []string
	for _, entry := range activity {
		if strings.TrimSpace(entry) == "" || activityMetadataKey(entry) != "" {
			continue
		}
		text := messagePreview(agentStatusLine([]string{entry}))
		if text == "" {
			continue
		}
		lines = append(lines, truncateActivityText(text, lineBudget))
	}
	if len(lines) == 0 {
		lines = []string{"Starting..."}
	}
	if len(lines) > previewLines {
		lines = lines[len(lines)-previewLines:]
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, th.Fg(th.Dim, "  "+line))
	}
	return out
}

func activityMetadataKey(line string) string {
	for _, prefix := range []string{"Model: ", "Mode: ", "Usage: ", "Omitted: "} {
		if strings.HasPrefix(line, prefix) {
			return prefix
		}
	}
	return ""
}

func agentStatusLine(activity []string) string {
	for _, a := range slices.Backward(activity) {
		line := strings.TrimSpace(ansi.Strip(a))
		if line == "" || activityMetadataKey(line) != "" {
			continue
		}
		head, _, _ := strings.Cut(line, "\n")
		if fields := strings.Fields(head); len(fields) == 2 && (fields[1] == "line" || fields[1] == "lines") {
			if _, err := strconv.ParseFloat(strings.TrimRight(fields[0], "kKmM"), 64); err == nil {
				return "Working..."
			}
		}
		return line
	}
	return "Starting..."
}

func formatAgentDefinitionLines(th *theme.Theme, agent agentInput, width int) []string {
	if !agent.Valid {
		return nil
	}
	var rows []string
	meta := make([]string, 0, 2)
	if agent.Mode != "" {
		meta = append(meta, "mode="+agent.Mode)
	}
	if agent.Background {
		meta = append(meta, "background")
	}
	if len(meta) > 0 {
		rows = append(rows, th.Fg(th.Dim, fmt.Sprintf("  ⎿  [%s]", strings.Join(meta, ", "))))
	}
	if agent.Prompt != "" {
		wrapW := max(1, width-len(agentContentIndent)-4)
		promptLines := WrapProse(agent.Prompt, wrapW)
		if lines := normalizeDisplayLines(strings.Join(promptLines, "\n")); len(lines) > 0 {
			rows = append(rows, th.Fg(th.Success, "  ⎿  Prompt:"))
			for _, line := range lines {
				if line == "" {
					rows = append(rows, "")
				} else {
					rows = append(rows, th.Fg(th.Dim, "    "+agentContentIndent+line))
				}
			}
		}
	}
	return rows
}

func buildDoneStats(toolUses, tokens int, duration, model string) string {
	stats := make([]string, 0, 4)
	if toolUses == 1 {
		stats = append(stats, "1 tool use")
	} else if toolUses > 1 {
		stats = append(stats, fmt.Sprintf("%d tool uses", toolUses))
	}
	if tokens > 0 {
		stats = append(stats, FormatTokenCount(tokens)+" tokens")
	}
	if duration != "" {
		stats = append(stats, duration)
	}
	if model != "" {
		stats = append(stats, model)
	}
	return strings.Join(stats, " · ")
}

func splitByProcessCount(body string, processCount int) (process, response string) {
	if body == "" {
		return "", ""
	}
	if processCount <= 0 {
		return "", strings.TrimSpace(body)
	}
	lines := strings.SplitN(body, "\n", processCount+1)
	if len(lines) <= processCount {
		return strings.TrimSpace(strings.Join(lines, "\n")), ""
	}
	return strings.TrimSpace(strings.Join(lines[:processCount], "\n")), strings.TrimSpace(lines[processCount])
}

func extractField(content, prefix, defaultVal string) string {
	idx := strings.Index(content, prefix)
	if idx == -1 {
		return defaultVal
	}
	start := idx + len(prefix)
	if end := strings.Index(content[start:], "\n"); end >= 0 {
		return content[start : start+end]
	}
	return content[start:]
}

func extractIntField(content, prefix string) int {
	val := extractField(content, prefix, "")
	if val == "" {
		return 0
	}
	end := 0
	for end < len(val) && val[end] >= '0' && val[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	n, _ := strconv.Atoi(val[:end])
	return n
}
