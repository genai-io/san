package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/sdk-go/pkg/agent/toolscript"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

const maxCollapsedScriptOutput = 2

func parseToolScriptCode(input string) string {
	var params struct {
		Code string `json:"code"`
	}
	if json.Unmarshal([]byte(input), &params) != nil {
		return ""
	}
	clean := ansi.Strip(normalizeNewlines(params.Code))
	clean = strings.ReplaceAll(clean, "\t", "    ")
	return strings.TrimSpace(clean)
}

func sanitizeScriptSingleLine(s string) string {
	s = ansi.Strip(normalizeNewlines(s))
	s = strings.ReplaceAll(s, "\t", "    ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(visibleLine(s))
}

func bgEscapePrefix(th *theme.Theme, bg theme.Color) string {
	const sentinel = "\x00"
	rendered := th.Style().Bg(bg).Render(sentinel)
	prefix, _, ok := strings.Cut(rendered, sentinel)
	if !ok {
		return ""
	}
	return prefix
}

func applySurfaceBg(styled, bgPrefix string) string {
	if bgPrefix == "" {
		return styled
	}
	replaced := strings.ReplaceAll(styled, "\x1b[0m", "\x1b[0m"+bgPrefix)
	replaced = strings.ReplaceAll(replaced, "\x1b[m", "\x1b[m"+bgPrefix)
	return bgPrefix + replaced + "\x1b[0m"
}

// renderToolScriptCard renders ToolScript as a sandboxed tool orchestrator,
// visually distinct from Bash shell cards:
//   - collapsed (default): open-canvas header + quiet │ / └ rail foregrounding
//     orchestrated child tools (✓/✗/◐) and the distilled return output, without
//     raw JS code clutter
//   - expanded (Ctrl+E / click): full syntax-highlighted JS sandbox block plus
//     per-call timing/error trace and full output
func (t *ToolCall) renderToolScriptCard(th *theme.Theme, cols int) []string {
	if cols <= 0 {
		cols = 80
	}
	code := parseToolScriptCode(t.call.Input)

	cmdBg := th.SurfaceBg
	railClr := th.Border
	switch t.status {
	case ToolError:
		cmdBg = errorSurfaceBg(th)
		railClr = th.Error
	case ToolAwaitingApproval:
		railClr = th.Warning
	}

	var rr *toolscript.RunResult
	var rawContent string
	if t.resultData != nil {
		rawContent = withoutRecall(t.resultData.Content)
		rr, _ = t.resultData.Details.(*toolscript.RunResult)
	}

	leftMargin := min(2, max(0, cols-2))
	rightMargin := min(2, max(0, cols-leftMargin-3))
	effectiveOutW := max(1, cols-rightMargin)
	const outIndentW = 4 // "  │ " / "  └ "
	outRoom := max(1, effectiveOutW-outIndentW)
	contPrefix := strings.Repeat(" ", leftMargin)

	outRows, omittedOutLabel := t.toolScriptOutputRows(rawContent, outRoom)
	allowExpandHint := !t.dockedModal && t.status != ToolAwaitingApproval
	t.foldable = t.expanded || code != "" || omittedOutLabel != "" || (rr != nil && len(rr.Calls) > 0) || (t.status == ToolError && strings.TrimSpace(rawContent) != "")
	t.headerRows = 1

	showHeaderHint := !t.expanded && allowExpandHint && t.foldable && omittedOutLabel == "" && t.status != ToolRunning
	rows := []string{
		t.renderToolScriptHeader(th, rr, rawContent, effectiveOutW, showHeaderHint),
	}

	if t.decision != nil {
		for _, dl := range renderDecisionLines(th, t.decision, t.expanded || t.status == ToolError, effectiveOutW) {
			rows = append(rows, ansi.Truncate(dl, effectiveOutW, ""))
		}
	}

	if t.expanded {
		scriptSrc := code
		if scriptSrc == "" {
			scriptSrc = "// (empty script)"
		}
		rows = append(rows, renderToolScriptCodeBlock(th, scriptSrc, cmdBg, leftMargin, rightMargin, cols)...)
	}

	var railItems []string
	switch t.status {
	case ToolRunning:
		railItems = append(railItems, renderToolScriptLiveLines(th, t.progress, outRoom)...)
	case ToolAwaitingApproval:
		// Header already communicates approval state; expanded view shows the script above.
	default:
		if rr != nil && len(rr.Calls) > 0 {
			if t.expanded {
				railItems = append(railItems, renderToolScriptCallsExpanded(th, rr.Calls, outRoom)...)
			} else if summaryLine := renderToolScriptCallsSummary(th, rr.Calls, outRoom); summaryLine != "" {
				railItems = append(railItems, summaryLine)
			}
		}
		outClr := th.Muted
		if t.status == ToolError {
			outClr = th.Error
		}
		for _, ol := range outRows {
			railItems = append(railItems, th.Fg(outClr, ol))
		}
		if omittedOutLabel != "" {
			hint := omittedOutLabel
			if allowExpandHint {
				const suffix = " · ctrl+e to expand"
				if ansi.Width(hint)+ansi.Width(suffix) <= outRoom {
					hint += suffix
				}
			}
			railItems = append(railItems, th.Style().Fg(th.Dim).Italic().Render(ansi.Truncate(hint, outRoom, "…")))
		}
	}

	closed := t.status == ToolDone || t.status == ToolError
	for i, item := range railItems {
		marker := "│ "
		if closed && i == len(railItems)-1 {
			marker = "└ "
		}
		line := contPrefix + th.Fg(railClr, marker) + item
		rows = append(rows, ansi.Truncate(line, effectiveOutW, ""))
	}
	return rows
}

func (t *ToolCall) renderToolScriptHeader(th *theme.Theme, rr *toolscript.RunResult, rawContent string, maxW int, showExpandHint bool) string {
	var dot string
	switch t.status {
	case ToolRunning:
		dot = LiveDot(th, t.frame) + " "
	case ToolError:
		dot = th.Fg(th.Error, "● ")
	case ToolAwaitingApproval:
		dot = th.Fg(th.Warning, "● ")
	default:
		dot = th.Fg(th.Dim, "● ")
	}

	sep := th.Fg(th.Dim, " · ")
	tagClr := th.Accent
	if t.status == ToolError {
		tagClr = th.Dim
	}

	parts := []string{
		dot + th.Style().Fg(th.Text).Bold().Render("ToolScript"),
		th.Fg(tagClr, "js sandbox"),
	}

	switch t.status {
	case ToolRunning:
		if !t.startedAt.IsZero() && !t.dockedModal {
			if el := formatElapsedTime(t.startedAt); el != "" {
				parts = append(parts, th.Fg(th.Dim, el))
			}
		}
		if t.progress != nil {
			if counter := sanitizeScriptSingleLine(t.progress.Counter); counter != "" {
				parts = append(parts, th.Fg(th.Dim, counter))
			}
		}
	case ToolAwaitingApproval:
		parts = append(parts, th.Fg(th.Warning, "waiting for approval"))
	case ToolError:
		parts = append(parts, th.Fg(th.Error, "failed"))
		if rr != nil {
			if len(rr.Calls) > 0 {
				parts = append(parts, th.Fg(th.Dim, formatCallCount(len(rr.Calls))))
			}
			if el := formatScriptDuration(rr.Elapsed); el != "" {
				parts = append(parts, th.Fg(th.Dim, el))
			}
		}
	default:
		if rr != nil {
			parts = append(parts, th.Fg(th.Dim, formatCallCount(len(rr.Calls))))
			if el := formatScriptDuration(rr.Elapsed); el != "" {
				parts = append(parts, th.Fg(th.Dim, el))
			}
		} else if trimmed := strings.TrimSpace(rawContent); trimmed != "" && trimmed != "(no output)" {
			parts = append(parts, th.Fg(th.Dim, formatLineCount(trimmed)))
		} else {
			parts = append(parts, th.Fg(th.Dim, "done"))
		}
	}

	header := strings.Join(parts, sep)
	if showExpandHint {
		const hintText = "ctrl+e for script"
		if ansi.Width(header)+3+ansi.Width(hintText) <= maxW {
			header += sep + th.Style().Fg(th.Dim).Italic().Render(hintText)
		}
	}
	return ansi.Truncate(header, maxW, "…")
}

func renderToolScriptCodeBlock(th *theme.Theme, code string, bg theme.Color, leftMargin, rightMargin, cols int) []string {
	blockW := max(1, cols-leftMargin-rightMargin)
	innerPad := 1
	if blockW < 4 {
		innerPad = 0
	}
	cmdRoom := max(1, blockW-2*innerPad)

	highlighted := HighlightCodeBlock("js", code, th)
	bgPrefix := bgEscapePrefix(th, bg)
	var codeLines []string
	for _, hl := range highlighted {
		if ansi.Strip(hl) == "" {
			codeLines = append(codeLines, "")
			continue
		}
		codeLines = append(codeLines, ansi.Wrap(hl, cmdRoom)...)
	}
	if len(codeLines) == 0 {
		codeLines = []string{""}
	}

	type blockRow struct {
		text  string
		width int
	}
	lineCount := strings.Count(code, "\n") + 1
	headerText := fmt.Sprintf("// js · %d lines", lineCount)
	if lineCount == 1 {
		headerText = "// js · 1 line"
	}
	headerText = ansi.Truncate(headerText, cmdRoom, "…")
	blockRows := make([]blockRow, 0, 1+len(codeLines))
	blockRows = append(blockRows, blockRow{
		text:  th.Style().Fg(th.Dim).Bg(bg).Italic().Render(headerText),
		width: ansi.Width(headerText),
	})
	for _, cl := range codeLines {
		plainW := ansi.Width(cl)
		if plainW > cmdRoom {
			cl = ansi.Truncate(cl, cmdRoom, "…")
			plainW = ansi.Width(cl)
		}
		blockRows = append(blockRows, blockRow{
			text:  applySurfaceBg(cl, bgPrefix),
			width: plainW,
		})
	}

	indent := strings.Repeat(" ", leftMargin)
	bgSpace := th.Style().Bg(bg)
	padLeft := ""
	if innerPad > 0 {
		padLeft = bgSpace.Render(strings.Repeat(" ", innerPad))
	}
	rows := make([]string, 0, len(blockRows))
	for _, br := range blockRows {
		trailPad := max(0, blockW-innerPad-br.width)
		row := indent + padLeft + br.text
		if trailPad > 0 {
			row += bgSpace.Render(strings.Repeat(" ", trailPad))
		}
		rows = append(rows, ansi.Truncate(row, cols, ""))
	}
	return rows
}

func renderToolScriptCallsSummary(th *theme.Theme, calls []toolscript.CallSummary, outRoom int) string {
	type callGroupKey struct {
		label  string
		failed bool
	}
	type callGroup struct {
		callGroupKey
		count int
	}
	index := make(map[callGroupKey]int, len(calls))
	var groups []callGroup
	for _, c := range calls {
		label := sanitizeScriptSingleLine(ToolDisplayName(c.Name))
		if label == "" {
			label = "tool"
		}
		key := callGroupKey{
			label:  label,
			failed: c.Error != "",
		}
		if idx, ok := index[key]; ok {
			groups[idx].count++
		} else {
			index[key] = len(groups)
			groups = append(groups, callGroup{callGroupKey: key, count: 1})
		}
	}

	sep := th.Fg(th.Dim, " · ")
	const sepW = 3
	var rendered []string
	usedW := 0
	for i, g := range groups {
		var seg string
		if g.failed {
			seg = th.Fg(th.Error, "✗ ") + th.Fg(th.Error, g.label)
		} else {
			seg = th.Fg(th.Success, "✓ ") + th.Fg(th.Muted, g.label)
		}
		if g.count > 1 {
			seg += th.Fg(th.Dim, fmt.Sprintf(" ×%d", g.count))
		}
		segW := ansi.Width(seg)
		addW := segW
		if len(rendered) > 0 {
			addW += sepW
		}
		remaining := len(groups) - i - 1
		reserveW := 0
		if remaining > 0 {
			reserveW = sepW + ansi.Width(fmt.Sprintf("+%d more", remaining))
		}
		if len(rendered) > 0 && usedW+addW+reserveW > outRoom {
			more := fmt.Sprintf("+%d more", len(groups)-i)
			rendered = append(rendered, th.Fg(th.Dim, more))
			break
		}
		rendered = append(rendered, seg)
		usedW += addW
	}
	return ansi.Truncate(strings.Join(rendered, sep), outRoom, "…")
}

func renderToolScriptCallsExpanded(th *theme.Theme, calls []toolscript.CallSummary, outRoom int) []string {
	sep := th.Fg(th.Dim, " · ")
	rows := make([]string, 0, len(calls))
	for _, c := range calls {
		label := sanitizeScriptSingleLine(ToolDisplayName(c.Name))
		if label == "" {
			label = "tool"
		}
		var line string
		if c.Error != "" {
			line = th.Fg(th.Error, "✗ ") + th.Fg(th.Error, label)
		} else {
			line = th.Fg(th.Success, "✓ ") + th.Fg(th.Text, label)
		}
		if c.DurationMs > 0 {
			line += sep + th.Fg(th.Dim, formatScriptDuration(time.Duration(c.DurationMs)*time.Millisecond))
		}
		if c.Error != "" {
			errLine, _, _ := strings.Cut(strings.TrimSpace(normalizeNewlines(c.Error)), "\n")
			if errLine = sanitizeScriptSingleLine(errLine); errLine != "" {
				line += sep + th.Fg(th.Error, errLine)
			}
		}
		rows = append(rows, ansi.Truncate(line, outRoom, "…"))
	}
	return rows
}

func renderToolScriptLiveLines(th *theme.Theme, progress *ToolProgress, outRoom int) []string {
	var rows []string
	if progress != nil && strings.TrimSpace(progress.Tail) != "" {
		for line := range strings.SplitSeq(normalizeNewlines(progress.Tail), "\n") {
			clean := visibleLine(line)
			if clean == "" {
				continue
			}
			var styled string
			switch {
			case strings.HasPrefix(clean, "✓ "):
				styled = th.Fg(th.Success, "✓ ") + th.Fg(th.Muted, strings.TrimPrefix(clean, "✓ "))
			case strings.HasPrefix(clean, "✗ "):
				styled = th.Fg(th.Error, "✗ ") + th.Fg(th.Error, strings.TrimPrefix(clean, "✗ "))
			case strings.HasPrefix(clean, "◐ "):
				styled = th.Fg(th.Accent, "◐ ") + th.Fg(th.Text, strings.TrimPrefix(clean, "◐ "))
			default:
				styled = th.Fg(th.Muted, clean)
			}
			rows = append(rows, ansi.Truncate(styled, outRoom, "…"))
		}
	}
	if len(rows) == 0 {
		rows = append(rows, ansi.Truncate(th.Style().Fg(th.Dim).Italic().Render("running in sandbox…"), outRoom, "…"))
	}
	return rows
}

func formatCallCount(n int) string {
	if n == 1 {
		return "1 call"
	}
	return fmt.Sprintf("%d calls", n)
}

func formatScriptDuration(d time.Duration) string {
	if d >= time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	if d > 0 {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return ""
}

func (t *ToolCall) toolScriptOutputRows(rawContent string, outRoom int) (rows []string, omittedLabel string) {
	if t.status == ToolRunning || t.status == ToolAwaitingApproval {
		return nil, ""
	}
	if t.status == ToolError {
		if !t.expanded {
			reason := strings.ReplaceAll(firstFailureLine(rawContent), "\t", "    ")
			if reason != "" {
				return []string{ansi.Truncate(reason, outRoom, "…")}, ""
			}
			return nil, ""
		}
		for _, line := range normalizeDisplayLines(rawContent) {
			clean := strings.ReplaceAll(visibleLine(line), "\t", "    ")
			for _, w := range ansi.Wrap(clean, outRoom) {
				rows = append(rows, w)
			}
		}
		return rows, ""
	}
	trimmed := strings.TrimSpace(rawContent)
	if trimmed == "" || trimmed == "(no output)" {
		return nil, ""
	}
	var all []string
	for _, line := range normalizeDisplayLines(trimmed) {
		clean := strings.ReplaceAll(visibleLine(line), "\t", "    ")
		if t.expanded {
			all = append(all, ansi.Wrap(clean, outRoom)...)
		} else {
			all = append(all, ansi.Truncate(clean, outRoom, "…"))
		}
	}
	if !t.expanded && len(all) > maxCollapsedScriptOutput {
		omitted := len(all) - maxCollapsedScriptOutput
		if omitted == 1 {
			omittedLabel = "… +1 output line"
		} else {
			omittedLabel = fmt.Sprintf("… +%d output lines", omitted)
		}
		return all[:maxCollapsedScriptOutput], omittedLabel
	}
	return all, ""
}
