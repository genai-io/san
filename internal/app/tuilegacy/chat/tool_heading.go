package chat

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"charm.land/lipgloss/v2"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

// settledToolHeading folds compact results into their call header. Judged
// calls keep separate results except for successful Skill receipts.
func settledToolHeading(tc core.ToolCall, data ToolResultData, width int) (row string, ok bool) {
	if data.Expanded || data.Decision != nil && (tc.Name != tool.ToolSkill || data.IsError) {
		return "", false
	}
	switch tc.Name {
	case tool.ToolBash, tool.ToolPowerShell, tool.ToolAgent, tool.ToolSendMessage, tool.ToolAskUserQuestion:
		return "", false
	case tool.ToolEdit, tool.ToolWrite:
		details, ok := data.Details.(toolresult.FileChangeDetails)
		if !ok || data.IsError {
			return "", false
		}
		label := compactToolLabel(tc)
		detail := optionalToolDetail(label, fileChangeSummary(details), width)
		return renderCompactToolHeading(label, detail, width), true
	}

	if data.IsError {
		return renderSettledToolFailure(tc, withoutRecall(data.Content), width), true
	}
	var summary string
	switch tc.Name {
	case tool.ToolRead:
		label := compactToolLabel(tc)
		detail := optionalToolDetail(label, formatReadResultSummary(withoutRecall(data.Content)), width)
		return renderCompactToolHeading(label, detail, width), true
	case tool.ToolWebSearch:
		summary = webSearchSummary(data.Content)
	case tool.ToolWebFetch:
		summary = formatToolResultSize(tc.Name, withoutRecall(data.Content))
	case tool.ToolSkill:
		summary = skillLoadStatus(data.Content)
	}
	if summary == "" {
		return "", false
	}
	detail := compactOutcome(tc.Name, summary, width)
	label := compactToolLabel(tc)
	if width > 0 && width-widgets.ToolIconWidth-lipgloss.Width(detail) <= lipgloss.Width(tc.Name)+1 {
		label = widgets.ToolDisplayName(tc.Name) // Keep the name intact rather than eliding an absent target.
	}
	return renderCompactToolHeading(label, detail, width), true
}

func renderSettledToolFailure(tc core.ToolCall, content string, width int) string {
	if width <= 0 {
		width = 80
	}
	label := compactToolLabel(tc)
	content = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(xansi.Strip(content)), "Error: "))
	if !strings.Contains(content, "\n") {
		// Add a diagnostic inline only when the entire heading still fits.
		if detail, note := toolStatusDetail(label, "Failed", diagnosticLine(content), errorStyle, width); detail != "" && note == "" {
			return renderCompactToolHeading(label, detail, width)
		}
	}
	var row string
	if detail, _ := toolStatusDetail(tc.Name, "Failed", "", errorStyle, width); detail != "" {
		row = renderCompactToolHeading(label, detail, width)
	} else {
		row = renderCompactToolHeading(label, "", width) + errorStyle.Render(widgets.TruncateText("  Failed", width)) + "\n"
	}
	return row + renderDiagnosticPreview(content, width)
}

// Budget terminal rows rather than source lines so one long diagnostic cannot
// fill the conversation. The transcript's expanded entry retains the original.
func renderDiagnosticPreview(content string, width int) string {
	lines := normalizeDisplayLines(content)
	if len(lines) == 0 {
		return ""
	}
	const maxRows = 3
	prefix := nestedBodyPrefix
	blankPrefix := nestedBodyBlankPrefix
	if width <= lipgloss.Width(prefix) {
		prefix = ""
		blankPrefix = ""
	}
	room := max(1, width-lipgloss.Width(prefix))
	var out strings.Builder
	rows := 0
	for _, line := range lines {
		if line == "" {
			if blankPrefix == "" {
				continue
			}
			// Avoid spending the final preview row on a blank rail right before
			// the truncation marker (normalizeDisplayLines guarantees more lines follow).
			if rows >= maxRows-1 {
				out.WriteString(toolResultStyle.Render(prefix+widgets.TruncateText("… more diagnostics", room)) + "\n")
				return out.String()
			}
			out.WriteString(toolResultStyle.Render(blankPrefix) + "\n")
			rows++
			continue
		}
		segments := strings.Split(xansi.Wrap(diagnosticLine(line), room, ""), "\n")
		for len(segments) > 1 && isVisuallyBlankLine(segments[len(segments)-1]) {
			segments = segments[:len(segments)-1]
		}
		for _, segment := range segments {
			if rows == maxRows {
				out.WriteString(toolResultStyle.Render(prefix+widgets.TruncateText("… more diagnostics", room)) + "\n")
				return out.String()
			}
			out.WriteString(toolResultStyle.Render(prefix+segment) + "\n")
			rows++
		}
	}
	return out.String()
}

func diagnosticLine(line string) string {
	return strings.ReplaceAll(visibleLine(line), "\t", "    ")
}

// Web and Skill calls show their target and outcome on one row; expanding one
// shows its full input instead.
func hasCompactReceipt(name string) bool {
	switch name {
	case tool.ToolWebSearch, tool.ToolWebFetch, tool.ToolSkill:
		return true
	}
	return false
}

const reusedSkillPrefix = `<skill-already-loaded name="`

func skillLoadStatus(content string) string {
	if strings.HasPrefix(content, reusedSkillPrefix) {
		return "Already loaded"
	}
	return "Loaded"
}

// CompactToolLabel formats a tool call as "<DisplayName> <key-arg>" for
// single-line summaries (chat rows, session tree, etc.).
func CompactToolLabel(name, rawInput string) string {
	return compactToolLabel(core.ToolCall{Name: name, Input: rawInput})
}

func compactToolLabel(tc core.ToolCall) string {
	if args := extractToolArgs(tc.Input); args != "" {
		if tc.Name == tool.ToolWebFetch {
			args = strings.TrimPrefix(strings.TrimPrefix(args, "https://"), "http://")
		} else if tc.Name == tool.ToolRead {
			args += formatReadRange(tc.Input)
		}
		args = strings.NewReplacer("\n", "␊", "\r", "␍", "\t", "␉").Replace(xansi.Strip(args))
		return widgets.ToolDisplayName(tc.Name) + " " + args
	}
	return widgets.ToolDisplayName(tc.Name)
}

func formatReadRange(input string) string {
	var params struct {
		Offset *float64 `json:"offset"`
		Limit  *float64 `json:"limit"`
	}
	if json.Unmarshal([]byte(input), &params) != nil {
		return ""
	}
	offset := 0
	if params.Offset != nil {
		if *params.Offset > math.MaxInt32 {
			return ""
		}
		if *params.Offset > 0 {
			offset = int(*params.Offset)
		}
	}
	if params.Limit == nil {
		if offset <= 0 {
			return ""
		}
		return fmt.Sprintf(":%d+", offset)
	}
	if *params.Limit <= 0 || *params.Limit > math.MaxInt32 {
		return ""
	}
	limit := int(*params.Limit)
	if limit <= 0 {
		return ""
	}
	start := max(1, offset)
	if limit == 1 {
		return fmt.Sprintf(":%d", start)
	}
	return fmt.Sprintf(":%d-%d", start, int64(start)+int64(limit)-1)
}

func renderCompactToolHeading(label, detail string, width int) string {
	return renderCompactToolRow(label, detail, width, "●")
}

func renderCompactToolRow(label, detail string, width int, icon string) string {
	if width > 0 && width <= widgets.ToolIconWidth {
		return xansi.Truncate(toolIconCell(toolCallStyle, icon), width, "") + "\n"
	}
	if width > 0 {
		label = widgets.TruncateText(label, max(1, width-widgets.ToolIconWidth-lipgloss.Width(detail)))
	}
	return toolIconCell(toolCallStyle, icon) + toolCallStyle.Render(label) + detail + "\n"
}

func compactOutcome(name, outcome string, width int) string {
	detail, _ := toolStatusDetail(name, outcome, "", toolResultStyle, width)
	return detail
}

func optionalToolDetail(label, summary string, width int) string {
	detail := " · " + summary
	if width > 0 && lipgloss.Width("● "+label+detail) > width {
		return ""
	}
	return toolResultStyle.Render(detail)
}

// Reserve room for identity and status before trying to fit the diagnostic.
// On narrower terminals move the reason below the heading instead of losing it.
func toolStatusDetail(name, status, reason string, style lipgloss.Style, width int) (detail, note string) {
	prefix := " · "
	minimum := lipgloss.Width("● " + name)
	if width > 0 && minimum+lipgloss.Width(prefix+status) > width {
		return "", ""
	}
	if reason != "" {
		if width <= 0 || minimum+lipgloss.Width(prefix+status+": "+reason) <= width {
			return toolResultStyle.Render(prefix) + style.Render(status) + toolResultStyle.Render(": "+reason), ""
		}
		note = widgets.TruncateText(reason, max(1, width-2))
	}
	return toolResultStyle.Render(prefix) + style.Render(status), note
}

func toolHeadingWidth(width int, detail string) int {
	if width > 0 {
		return max(1, width-lipgloss.Width(detail))
	}
	return width
}

func compactAgentStatus(data ToolResultData, details toolresult.AgentDetails) (status, reason string, style lipgloss.Style) {
	style = toolResultStyle
	switch {
	case details.Stopped:
		status = "Stopped"
	case data.IsError:
		status, style = "Failed", errorStyle
	default:
		return "Finished", "", style
	}
	reason = details.Error
	if reason == "" {
		reason = withoutRecall(data.Content)
	}
	if details.Stopped && widgets.IsRoutineStopReason(reason) {
		reason = ""
	}
	return status, reason, style
}

// toolIconCell renders a tool row's icon column. Rows in the default tool
// style get the receding toolIconStyle; rows tinted for a reason (failure,
// identity) keep their tint on the icon.
func toolIconCell(style lipgloss.Style, icon string) string {
	if style.GetForeground() == toolCallStyle.GetForeground() {
		style = toolIconStyle
	}
	return style.Width(widgets.ToolIconWidth).Render(icon)
}
