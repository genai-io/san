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
	// maxCollapsedCommandLines keeps tall heredoc / inline scripts bounded in
	// collapsed view while Ctrl+E reveals the entire script.
	maxCollapsedCommandLines = 3
)

// renderShellCard renders Bash / Zsh / PowerShell executions cleanly on San's
// open canvas:
//   - col-0 unified ● timeline dot (breathing while running, dim when settled,
//     warning on approval, error on failure) anchored on row 0 of the command block
//   - full-width syntax-highlighted command block with symmetric 2-col outer
//     margins (col 2..cols-3) and symmetric 1-col inner padding, holding
//     # description, command lines, folded-line count, and inline duration/exit badge
//   - classic quiet │ / └ rail on the transparent canvas at col 2 for output
func (t *ToolCall) renderShellCard(th *theme.Theme, cols int) []string {
	if cols <= 0 {
		cols = 80
	}
	command, description := parseShellInput(t.call.Input)
	if strings.TrimSpace(command) == "" {
		command = "(no command)"
	}

	cmdBg := th.SurfaceBg
	dotClr := th.Dim
	railClr := th.Border
	switch t.status {
	case ToolError:
		cmdBg = errorSurfaceBg(th)
		dotClr = th.Error
		railClr = th.Error
	case ToolAwaitingApproval:
		dotClr = th.Warning
		railClr = th.Warning
	}

	var details toolresult.BashDetails
	var hasDetails bool
	var rawContent string
	if t.resultData != nil {
		rawContent = withoutRecall(t.resultData.Content)
		details, hasDetails = t.resultData.Details.(toolresult.BashDetails)
	}

	// Echo the background task's identity color on the launch ● dot only so
	// launch and completion ("● <desc> · Completed") pair cleanly without
	// splashing bright accent color across the command card.
	if t.status == ToolDone && details.TaskID != "" {
		if hex := BackgroundIdentityHex(th, details.TaskID); hex != "" {
			dotClr = theme.Hex(hex)
		}
	}

	badgeText, badgeClr := t.shellBadge(th, details, rawContent)

	// Symmetric 2-col outer margins: "● " / "  " on the left, 2 cols breathing on
	// the right (reduced gracefully on very narrow terminals).
	leftMargin := min(2, max(0, cols-2))
	rightMargin := min(2, max(0, cols-leftMargin-3))
	blockW := max(1, cols-leftMargin-rightMargin)
	innerPad := 1
	if blockW < 4 {
		innerPad = 0
	}
	cmdRoom := max(1, blockW-2*innerPad)

	effectiveOutW := max(1, cols-rightMargin)
	const outIndentW = 4 // "  │ " / "  └ "
	outRoom := max(1, effectiveOutW-outIndentW)

	isPowerShell := t.call.Name == tool.ToolPowerShell
	allCmdLines := wrapShellSpanLines(tokenizeShellCommand(command, isPowerShell), cmdRoom)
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

	// Build all rows that belong inside the unified command block:
	// optional "# description", visible syntax-highlighted command lines,
	// optional "… +N command lines", and fallback critical badge if the last
	// line was too wide for inline placement.
	type blockRow struct {
		text  string
		width int
	}
	var blockRows []blockRow

	if description != "" && (len(allCmdLines) > 1 || t.expanded) && !commandStartsWithSameComment(command, description) {
		descLine := "# " + ansi.Truncate(description, max(1, cmdRoom-2), "…")
		blockRows = append(blockRows, blockRow{
			text:  th.Style().Fg(th.Dim).Bg(cmdBg).Italic().Render(descLine),
			width: ansi.Width(descLine),
		})
	}

	badgePlaced := false
	inlineSep := th.Style().Fg(th.Dim).Bg(cmdBg).Render(" · ")
	const inlineSepW = 3
	for i, spans := range cmdLines {
		isLast := i == len(cmdLines)-1 && omittedCmdLabel == ""
		styled, w := renderShellSpans(spans, th, cmdBg)
		if isLast && badgeText != "" {
			bw := ansi.Width(badgeText)
			if w+inlineSepW+bw <= cmdRoom {
				styled += inlineSep + th.Style().Fg(badgeClr).Bg(cmdBg).Render(badgeText)
				w += inlineSepW + bw
				badgePlaced = true
			}
		}
		blockRows = append(blockRows, blockRow{text: styled, width: w})
	}

	outRows, omittedOutLabel, outTruncated := t.shellOutputRows(rawContent, details, hasDetails, outRoom)
	allowExpandHint := !t.dockedModal && t.status != ToolAwaitingApproval
	hasHiddenDesc := description != "" && len(allCmdLines) == 1 && !commandStartsWithSameComment(command, description)
	hasHiddenErr := t.status == ToolError &&
		fullShellErrorReason(rawContent, details) != "" &&
		!shellBadgeCoversReason(compactShellErrorBadge(rawContent, details), fullShellErrorReason(rawContent, details))
	t.foldable = t.expanded ||
		len(allCmdLines) > maxCollapsedCommandLines ||
		omittedOutLabel != "" ||
		outTruncated ||
		details.TaskID != "" ||
		hasHiddenDesc ||
		hasHiddenErr

	if omittedCmdLabel != "" {
		if omittedOutLabel == "" {
			cmdHintRoom := cmdRoom
			if badgeText != "" {
				cmdHintRoom -= inlineSepW + ansi.Width(badgeText)
			}
			omittedCmdLabel = appendExpandHint(omittedCmdLabel, cmdHintRoom, allowExpandHint)
		}
		styled := th.Style().Fg(th.Dim).Bg(cmdBg).Italic().Render(omittedCmdLabel)
		w := ansi.Width(omittedCmdLabel)
		if badgeText != "" {
			bw := ansi.Width(badgeText)
			if w+inlineSepW+bw <= cmdRoom {
				styled += inlineSep + th.Style().Fg(badgeClr).Bg(cmdBg).Render(badgeText)
				w += inlineSepW + bw
				badgePlaced = true
			}
		}
		blockRows = append(blockRows, blockRow{text: styled, width: w})
	}

	// Never silently drop status or elapsed duration badges when a long command
	// filled the full width of the last row.
	if !badgePlaced && badgeText != "" {
		bText := ansi.Truncate(badgeText, cmdRoom, "…")
		blockRows = append(blockRows, blockRow{
			text:  th.Style().Fg(badgeClr).Bg(cmdBg).Render(bText),
			width: ansi.Width(bText),
		})
	}

	var rows []string
	dotPrefix := ""
	contPrefix := strings.Repeat(" ", leftMargin)
	if leftMargin > 0 {
		var rawDot string
		if t.status == ToolRunning {
			rawDot = LiveDot(th, t.frame) + " "
		} else {
			rawDot = th.Fg(dotClr, "● ")
		}
		dotPrefix = ansi.Truncate(rawDot, leftMargin, "")
	}
	bgSpace := th.Style().Bg(cmdBg)
	padLeftStr := ""
	if innerPad > 0 {
		padLeftStr = bgSpace.Render(strings.Repeat(" ", innerPad))
	}
	t.headerRows = max(1, len(blockRows))
	for i, br := range blockRows {
		prefix := contPrefix
		if i == 0 {
			prefix = dotPrefix
		}
		content := br.text
		contentW := br.width
		if contentW > cmdRoom {
			content = ansi.Truncate(content, cmdRoom, "")
			contentW = ansi.Width(content)
		}
		trailPad := max(0, blockW-innerPad-contentW)
		row := prefix + padLeftStr + content
		if trailPad > 0 {
			row += bgSpace.Render(strings.Repeat(" ", trailPad))
		}
		rows = append(rows, ansi.Truncate(row, cols, ""))
	}

	// Build output rows on the clean transparent canvas with San's classic │ / └ rail
	// aligned cleanly at col 2 beneath the left edge of the command block.
	var renderedOut []string
	if omittedOutLabel != "" {
		omittedOutLabel = appendExpandHint(omittedOutLabel, outRoom, allowExpandHint)
		renderedOut = append(renderedOut, th.Style().Fg(th.Dim).Italic().Render(omittedOutLabel))
	}
	for _, ol := range outRows {
		outClr := th.Muted
		if t.status == ToolDone && t.expanded && ol == "no output" && strings.TrimSpace(rawContent) == "" {
			outClr = th.Dim
		}
		renderedOut = append(renderedOut, th.Fg(outClr, ol))
	}

	closed := t.status == ToolDone || t.status == ToolError
	for i, item := range renderedOut {
		marker := "│ "
		if closed && i == len(renderedOut)-1 {
			marker = "└ "
		}
		line := contPrefix + th.Fg(railClr, marker) + item
		rows = append(rows, ansi.Truncate(line, effectiveOutW, ""))
	}

	if t.decision != nil {
		verdict := "approved"
		clr := th.Muted
		if !t.decision.Approved {
			verdict = "escalated"
			clr = th.Warning
		}
		note := "autopilot · " + verdict
		if r := messagePreview(t.decision.Reason); r != "" {
			note += " · " + r
		}
		row := "  " + th.Fg(th.Dim, "↳  ") + th.Fg(clr, note)
		rows = append(rows, ansi.Truncate(row, max(1, cols), "…"))
	}
	return rows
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

func (t *ToolCall) shellOutputRows(rawContent string, details toolresult.BashDetails, hasDetails bool, room int) (lines []string, omitted string, truncated bool) {
	// Background task launch stays 1 line unless expanded.
	if details.TaskID != "" && !t.expanded {
		return nil, "", false
	}

	var output string
	var totalLines int
	var tailTruncated bool

	switch t.status {
	case ToolRunning, ToolAwaitingApproval:
		if t.progress == nil {
			return nil, "", false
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

	output = strings.TrimSuffix(normalizeCRLF(output), "\n")
	var extraError string
	if t.status == ToolError && t.expanded {
		if reason := fullShellErrorReason(rawContent, details); reason != "" {
			if !shellBadgeCoversReason(compactShellErrorBadge(rawContent, details), reason) {
				extraError = reason
			}
		}
	}
	if (output == "" && extraError == "") || (t.status == ToolDone && hasDetails && details.LineCount == 0 && !t.expanded) {
		if t.status == ToolRunning && t.progress != nil {
			if counter := sanitizeShellLine(strings.TrimSpace(t.progress.Counter)); counter != "" {
				return []string{counter}, "", false
			}
		}
		if t.resultData != nil && t.status == ToolDone && t.expanded && details.TaskID == "" {
			return []string{"no output"}, "", false
		}
		return nil, "", false
	}
	if !t.expanded && t.status != ToolError && t.bashPreviewLines == 0 {
		allLines := strings.Count(output, "\n") + 1
		if totalLines > allLines {
			allLines = totalLines
		}
		if allLines == 1 {
			return nil, "1 line", true
		}
		return nil, fmt.Sprintf("%d lines", allLines), true
	}

	if t.expanded {
		var out []string
		if output != "" {
			out = wrapShellOutput(output, room)
		}
		if extraError != "" {
			out = append(out, wrapShellOutput(normalizeCRLF(extraError), room)...)
		}
		return out, "", false
	}

	limit := t.bashPreviewLines
	if t.status == ToolError {
		limit = setting.MaxBashPreviewLines
	}
	if limit <= 0 {
		return nil, "", false
	}

	preview := toolresult.LastLines(output, limit)
	preview = strings.TrimSuffix(normalizeCRLF(preview), "\n")
	if preview == "" {
		return nil, "", false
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
		return wrapShellOutput(preview, room), omitted, omitted != ""
	}

	out := make([]string, 0, len(rawPreviewLines))
	for _, line := range rawPreviewLines {
		clean := sanitizeShellLine(line)
		if ansi.Width(clean) > room {
			truncated = true
		}
		out = append(out, ansi.Truncate(clean, room, "…"))
	}
	return out, omitted, truncated || omitted != ""
}

const expandHintSuffix = " (ctrl+o to expand)"

func appendExpandHint(label string, maxW int, allowHint bool) string {
	if !allowHint || label == "" {
		return label
	}
	if ansi.Width(label+expandHintSuffix) <= maxW {
		return label + expandHintSuffix
	}
	return label
}

func normalizeCRLF(s string) string {
	if !strings.Contains(s, "\r\n") {
		return s
	}
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func parseShellInput(raw string) (command, description string) {
	var params struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		return "", ""
	}
	desc := sanitizeShellLine(strings.NewReplacer("\r", " ", "\n", " ").Replace(params.Description))
	return normalizeNewlines(params.Command), strings.Join(strings.Fields(desc), " ")
}

func commandStartsWithSameComment(command, description string) bool {
	first, _, _ := strings.Cut(strings.TrimSpace(command), "\n")
	first = strings.TrimSpace(first)
	if !strings.HasPrefix(first, "#") {
		return false
	}
	return strings.TrimSpace(strings.TrimPrefix(first, "#")) == strings.TrimSpace(description)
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
	// Keep the final carriage-return overwrite when a command emits progress updates;
	// trailing CR without replacement leaves the preceding text visible.
	s = strings.TrimRight(s, "\r")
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
	trimmed := strings.TrimSuffix(normalizeCRLF(content), "\n")
	errMsg = strings.TrimSuffix(normalizeCRLF(errMsg), "\n")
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

func fullShellErrorReason(content string, details toolresult.BashDetails) string {
	reason := strings.TrimSpace(details.Error)
	if reason == "" {
		trimmed := strings.TrimSuffix(normalizeCRLF(content), "\n")
		if idx := strings.LastIndex(trimmed, "\nError: "); idx >= 0 {
			reason = strings.TrimSpace(trimmed[idx+len("\nError: "):])
		} else if after, ok := strings.CutPrefix(trimmed, "Error: "); ok {
			reason = strings.TrimSpace(after)
		}
	}
	return reason
}

func shellBadgeCoversReason(badge, reason string) bool {
	if strings.ContainsAny(reason, "\r\n") {
		return false
	}
	clean := strings.TrimSpace(sanitizeShellLine(reason))
	if badge == clean {
		return true
	}
	if code, ok := strings.CutPrefix(clean, "exit code "); ok && badge == "exit "+strings.TrimSpace(code) {
		return true
	}
	if code, ok := strings.CutPrefix(clean, "exit status "); ok && badge == "exit "+strings.TrimSpace(code) {
		return true
	}
	return false
}

func compactShellErrorBadge(content string, details toolresult.BashDetails) string {
	reason := fullShellErrorReason(content, details)
	reason, _, _ = strings.Cut(normalizeNewlines(reason), "\n")
	reason = strings.TrimSpace(sanitizeShellLine(reason))
	if reason == "" {
		return "failed"
	}
	if code, ok := strings.CutPrefix(reason, "exit code "); ok {
		return "exit " + strings.TrimSpace(code)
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
