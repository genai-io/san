package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

const (
	// shellCardMaxWidth caps card width on ultrawide terminals so short commands
	// do not stretch empty slabs or push duration/exit badges far from the text.
	shellCardMaxWidth = 108
	// maxCollapsedCommandLines keeps tall heredoc / inline scripts bounded in
	// collapsed view while Ctrl+E reveals the entire script.
	maxCollapsedCommandLines = 3
)

// renderShellCard renders Bash / Zsh / PowerShell executions as a unified
// terminal surface card: col-0 accent bar (aligned with ● / ❭ / ✦), col-2
// prompt glyph ($ or >), col-4 command & output text sharing one subtle
// surface background, and a right-aligned duration or exit badge.
func (t *ToolCall) renderShellCard(th *theme.Theme, cols int) []string {
	cardW := min(max(1, cols-1), shellCardMaxWidth)
	command, description := parseShellInput(t.call.Input)
	if strings.TrimSpace(command) == "" {
		command = "(no command)"
	}

	prompt := "$ "
	if t.call.Name == tool.ToolPowerShell {
		prompt = "> "
	}

	bg := th.SurfaceBg
	barClr := shellAccentColor(th)
	promptClr := th.Dim
	switch t.status {
	case ToolError:
		bg = errorSurfaceBg(th)
		barClr = th.Error
		promptClr = th.Error
	case ToolAwaitingApproval:
		barClr = th.Warning
		promptClr = th.Warning
	case ToolRunning:
		barClr = shellRunningBarColor(th, t.frame)
		promptClr = th.Focus
	}

	var details toolresult.BashDetails
	var hasDetails bool
	var rawContent string
	if t.resultData != nil {
		rawContent = t.resultData.Content
		details, hasDetails = t.resultData.Details.(toolresult.BashDetails)
	}

	badgeText, badgeClr := t.shellBadge(th, details, rawContent)

	// Content area inside the card:
	//   col 0: "▎" (1)
	//   col 1: " " (1)
	//   col 2..3: "$ " or "  " (2)
	//   col 4..cardW-2: text (cmdRoom)
	//   col cardW-1: " " (1 right breathing cell)
	const leftChrome = 4 // "▎ $ "
	const rightPad = 1
	cmdRoom := max(1, cardW-leftChrome-rightPad)

	allCmdLines := wrapShellCommand(command, cmdRoom)
	cmdLines := allCmdLines
	omittedCmdLabel := ""
	if !t.expanded && len(allCmdLines) > maxCollapsedCommandLines {
		cmdLines = allCmdLines[:maxCollapsedCommandLines]
		omitted := len(allCmdLines) - maxCollapsedCommandLines
		if omitted == 1 {
			omittedCmdLabel = "… +1 command line"
		} else {
			omittedCmdLabel = fmt.Sprintf("… +%d command lines", omitted)
		}
	}

	var rows []string

	// Surface description quietly only for multi-line scripts or expanded view;
	// short single-line commands stay clean and self-explanatory.
	if description != "" && (len(allCmdLines) > 1 || t.expanded) {
		descText := ansi.Truncate(description, max(1, cmdRoom), "…")
		hash := th.Style().Fg(th.Dim).Bg(bg).Render("# ")
		descAnsi := th.Style().Fg(th.Dim).Bg(bg).Italic().Render(descText)
		rows = append(rows, renderSurfaceRow(th, bg, barClr, hash+descAnsi, 2+ansi.Width(descText), "", 0, cardW))
	}

	// Render command lines; place the right-aligned badge on the last visible
	// command row (or the folded-command row) when it fits with >= 2 cols gap.
	badgePlaced := false
	for i, cl := range cmdLines {
		isFirst := i == 0
		isLast := i == len(cmdLines)-1 && omittedCmdLabel == ""

		var rightAnsi string
		rightW := 0
		if isLast && badgeText != "" {
			bw := ansi.Width(badgeText)
			if ansi.Width(cl)+2+bw <= cmdRoom {
				rightAnsi = th.Style().Fg(badgeClr).Bg(bg).Render(badgeText)
				rightW = bw
				badgePlaced = true
			}
		}

		prefix := th.Style().Fg(promptClr).Bg(bg).Render("  ")
		if isFirst {
			prefix = th.Style().Fg(promptClr).Bg(bg).Render(prompt)
		}
		textAnsi := th.Style().Fg(th.TextBright).Bg(bg).Render(cl)
		rows = append(rows, renderSurfaceRow(th, bg, barClr, prefix+textAnsi, 2+ansi.Width(cl), rightAnsi, rightW, cardW))
	}

	indent := th.Style().Bg(bg).Render("  ")
	if omittedCmdLabel != "" {
		var rightAnsi string
		rightW := 0
		if badgeText != "" {
			bw := ansi.Width(badgeText)
			if ansi.Width(omittedCmdLabel)+2+bw <= cmdRoom {
				rightAnsi = th.Style().Fg(badgeClr).Bg(bg).Render(badgeText)
				rightW = bw
				badgePlaced = true
			}
		}
		omittedAnsi := th.Style().Fg(th.Dim).Bg(bg).Italic().Render(omittedCmdLabel)
		rows = append(rows, renderSurfaceRow(th, bg, barClr, indent+omittedAnsi, 2+ansi.Width(omittedCmdLabel), rightAnsi, rightW, cardW))
	}

	// Build output lines (if any).
	outRows, omittedOutLabel := t.shellOutputRows(rawContent, details, hasDetails, cmdRoom)

	// Multi-line command headers with output get a whisper-quiet hairline divider.
	hasMultiRowHeader := len(rows) > 1
	hasOutput := len(outRows) > 0 || omittedOutLabel != ""
	if hasMultiRowHeader && hasOutput && cardW >= 8 {
		ruleLen := max(1, cardW-3)
		rule := th.Style().Fg(th.Border).Bg(bg).Render(strings.Repeat("─", ruleLen))
		rows = append(rows, renderSurfaceRow(th, bg, barClr, rule, ruleLen, "", 0, cardW))
	}

	if omittedOutLabel != "" {
		omitted := th.Style().Fg(th.Dim).Bg(bg).Italic().Render(omittedOutLabel)
		rows = append(rows, renderSurfaceRow(th, bg, barClr, indent+omitted, 2+ansi.Width(omittedOutLabel), "", 0, cardW))
	}
	for _, ol := range outRows {
		outClr := th.Muted
		if t.status == ToolDone && t.expanded && ol == "no output" && strings.TrimSpace(rawContent) == "" {
			outClr = th.Dim
		}
		lineAnsi := th.Style().Fg(outClr).Bg(bg).Render(ol)
		rows = append(rows, renderSurfaceRow(th, bg, barClr, indent+lineAnsi, 2+ansi.Width(ol), "", 0, cardW))
	}

	// Never silently drop critical status badges (error, approval, background)
	// when a long command filled the full width of the command row.
	if !badgePlaced && badgeText != "" && (t.status == ToolError || t.status == ToolAwaitingApproval || details.TaskID != "") {
		bText := ansi.Truncate(badgeText, cmdRoom, "…")
		badgeAnsi := th.Style().Fg(badgeClr).Bg(bg).Render(bText)
		rows = append(rows, renderSurfaceRow(th, bg, barClr, indent+badgeAnsi, 2+ansi.Width(bText), "", 0, cardW))
	}

	return rows
}

func renderSurfaceRow(th *theme.Theme, bg, barClr theme.Color, leftAnsi string, leftW int, rightAnsi string, rightW int, cardW int) string {
	// Layout: "▎" (1) + " " (1) + left (leftW) + pad + right (rightW) + " " (1) = cardW
	bar := th.Style().Fg(barClr).Bg(bg).Render("▎")
	if cardW <= 2 {
		return bar
	}
	lead := th.Style().Bg(bg).Render(" ")
	innerBudget := cardW - 2 // after "▎ "
	padCount := innerBudget - leftW - rightW - 1
	if padCount < 0 {
		padCount = 0
	}
	trailCount := 1
	if leftW+rightW >= innerBudget {
		trailCount = 0
	}
	var sb strings.Builder
	sb.WriteString(bar)
	sb.WriteString(lead)
	sb.WriteString(leftAnsi)
	if padCount > 0 {
		sb.WriteString(th.Style().Bg(bg).Render(strings.Repeat(" ", padCount)))
	}
	if rightW > 0 {
		sb.WriteString(rightAnsi)
	}
	if trailCount > 0 {
		sb.WriteString(th.Style().Bg(bg).Render(" "))
	}
	return sb.String()
}

// shellRunningBarColor breathes smoothly across 6 frames, matching the calm
// cadence of LiveStar and LiveDot.
func shellRunningBarColor(th *theme.Theme, frame int) theme.Color {
	rest := shellAccentColor(th)
	switch frame % 6 {
	case 1, 5:
		return th.Muted
	case 2, 3:
		return th.Focus
	case 4:
		return th.Muted
	default:
		return rest
	}
}

func (t *ToolCall) shellBadge(th *theme.Theme, details toolresult.BashDetails, rawContent string) (string, theme.Color) {
	switch t.status {
	case ToolAwaitingApproval:
		return "approval", th.Warning
	case ToolRunning:
		if !t.startedAt.IsZero() {
			return formatWaitElapsed(t.currentTime().Sub(t.startedAt)), th.Dim
		}
		return "", th.Dim
	case ToolError:
		reason := compactShellErrorBadge(rawContent, details)
		if dur := formatWaitElapsed(t.elapsed); dur != "" {
			return reason + " · " + dur, th.Error
		}
		return reason, th.Error
	default: // ToolDone
		if details.TaskID != "" {
			return "bg · " + details.TaskID, th.Dim
		}
		return formatWaitElapsed(t.elapsed), th.Dim
	}
}

func (t *ToolCall) shellOutputRows(rawContent string, details toolresult.BashDetails, hasDetails bool, room int) (lines []string, omitted string) {
	// Background task launch stays 1 line unless expanded.
	if details.TaskID != "" && !t.expanded {
		return nil, ""
	}

	var output string
	var totalLines int
	var tailTruncated bool

	switch t.status {
	case ToolRunning, ToolAwaitingApproval:
		if t.progress == nil || t.progress.Tail == "" {
			return nil, ""
		}
		output = t.progress.Tail
		totalLines = t.progress.LineCount
		tailTruncated = t.progress.TailTruncated
	case ToolError:
		output = stripShellErrorFooter(rawContent, details.Error)
		if !t.expanded && hasDetails && details.Tail != "" {
			output = stripShellErrorFooter(details.Tail, details.Error)
		}
		totalLines = details.LineCount
		tailTruncated = details.TailTruncated
	default: // ToolDone
		output = rawContent
		if !t.expanded && hasDetails && details.Tail != "" {
			output = details.Tail
		}
		totalLines = details.LineCount
		tailTruncated = details.TailTruncated
	}

	output = strings.TrimSuffix(normalizeNewlines(output), "\n")
	if output == "" || (hasDetails && details.LineCount == 0 && !t.expanded) {
		if t.status == ToolDone && t.expanded {
			return []string{"no output"}, ""
		}
		return nil, ""
	}

	if t.expanded {
		return wrapShellOutput(output, room), ""
	}

	limit := t.bashPreviewLines
	if t.status == ToolError {
		limit = setting.MaxBashPreviewLines
	}
	if limit <= 0 {
		return nil, ""
	}

	preview := toolresult.LastLines(output, limit)
	preview = strings.TrimSuffix(normalizeNewlines(preview), "\n")
	if preview == "" {
		return nil, ""
	}

	rawPreviewLines := strings.Split(preview, "\n")
	shown := len(rawPreviewLines)
	allLines := strings.Count(output, "\n") + 1
	if totalLines < allLines {
		totalLines = allLines
	}
	if omittedCount := totalLines - shown; omittedCount > 0 {
		if omittedCount == 1 {
			omitted = "… +1 line"
		} else {
			omitted = fmt.Sprintf("… +%d lines", omittedCount)
		}
	} else if tailTruncated {
		omitted = "…"
	}

	if t.status == ToolError {
		return wrapShellOutput(preview, room), omitted
	}

	out := make([]string, 0, len(rawPreviewLines))
	for _, line := range rawPreviewLines {
		clean := sanitizeShellLine(line)
		out = append(out, ansi.Truncate(clean, room, "…"))
	}
	return out, omitted
}

func parseShellInput(raw string) (command, description string) {
	var params struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		return "", ""
	}
	return normalizeNewlines(params.Command), strings.Join(strings.Fields(params.Description), " ")
}

func wrapShellCommand(command string, room int) []string {
	room = max(1, room)
	rawLines := strings.Split(strings.TrimSuffix(command, "\n"), "\n")
	var out []string
	for _, raw := range rawLines {
		clean := strings.ReplaceAll(raw, "\t", "    ")
		wrapped := ansi.Wrap(clean, room)
		if len(wrapped) == 0 {
			out = append(out, "")
			continue
		}
		out = append(out, wrapped...)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func wrapShellOutput(output string, room int) []string {
	room = max(1, room)
	rawLines := strings.Split(output, "\n")
	var out []string
	for _, raw := range rawLines {
		clean := sanitizeShellLine(raw)
		if clean == "" {
			out = append(out, "")
			continue
		}
		out = append(out, ansi.Wrap(clean, room)...)
	}
	return out
}

func sanitizeShellLine(s string) string {
	s = ansi.Strip(s)
	// Keep the final carriage-return overwrite when a command emits progress updates.
	if idx := strings.LastIndexByte(s, '\r'); idx >= 0 {
		s = s[idx+1:]
	}
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func stripShellErrorFooter(content, errMsg string) string {
	trimmed := strings.TrimSuffix(normalizeNewlines(content), "\n")
	if errMsg != "" {
		if trimmed == "Error: "+errMsg {
			return ""
		}
		if before, ok := strings.CutSuffix(trimmed, "\nError: "+errMsg); ok {
			return before
		}
		return trimmed
	}
	if idx := strings.LastIndex(trimmed, "\nError: "); idx >= 0 {
		return trimmed[:idx]
	}
	if strings.HasPrefix(trimmed, "Error: ") && !strings.Contains(trimmed, "\n") {
		return ""
	}
	return trimmed
}

func compactShellErrorBadge(content string, details toolresult.BashDetails) string {
	reason := strings.TrimSpace(details.Error)
	if reason == "" {
		trimmed := strings.TrimSuffix(normalizeNewlines(content), "\n")
		if idx := strings.LastIndex(trimmed, "\nError: "); idx >= 0 {
			reason = strings.TrimSpace(trimmed[idx+len("\nError: "):])
		} else if after, ok := strings.CutPrefix(trimmed, "Error: "); ok {
			reason = strings.TrimSpace(after)
		}
	}
	if reason == "" {
		return "failed"
	}
	if code, ok := strings.CutPrefix(reason, "exit status "); ok {
		return "exit " + strings.TrimSpace(code)
	}
	if after, ok := strings.CutPrefix(reason, "command timed out after "); ok {
		dur, _, _ := strings.Cut(after, " — ")
		return "timed out " + strings.TrimSpace(dur)
	}
	return ansi.Truncate(reason, 28, "…")
}
