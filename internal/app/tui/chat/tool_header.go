package chat

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	xansi "github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// ToolDisplayName formats MCP tool names ("mcp__server__tool") as
// "server · tool", returning all other tool names unchanged.
func ToolDisplayName(name string) string {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return name
	}
	server, toolName, ok := strings.Cut(rest, "__")
	if !ok || server == "" || toolName == "" {
		return name
	}
	return server + " · " + toolName
}

func compactToolLabel(tc core.ToolCall) string {
	if tc.Name == tool.ToolToolScript {
		return ToolDisplayName(tc.Name)
	}
	if tc.Name == tool.ToolToolSearch {
		if args := formatToolSearchArgs(tc.Input); args != "" {
			return ToolDisplayName(tc.Name) + " " + args
		}
		return ToolDisplayName(tc.Name)
	}
	if deskArgs, ok := formatDeskToolArgs(tc.Name, tc.Input); ok {
		deskArgs = sanitizeSingleLine(deskArgs)
		if deskArgs == "" {
			return ToolDisplayName(tc.Name)
		}
		return ToolDisplayName(tc.Name) + " " + deskArgs
	}
	if args := extractToolArgs(tc.Input); args != "" {
		if tc.Name == tool.ToolWebFetch {
			args = strings.TrimPrefix(strings.TrimPrefix(args, "https://"), "http://")
		} else if tc.Name == tool.ToolRead {
			args += formatReadRange(tc.Input)
		}
		args = strings.NewReplacer("\n", "␊", "\r", "␍", "\t", "␉").Replace(ansi.Strip(args))
		return ToolDisplayName(tc.Name) + " " + args
	}
	return ToolDisplayName(tc.Name)
}

func formatDeskToolArgs(name, input string) (string, bool) {
	if !strings.HasPrefix(name, "Session") {
		return "", false
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(input), &params); err != nil {
		return "", false
	}
	str := func(k string) string {
		if v, ok := params[k].(string); ok {
			return sanitizeSingleLine(v)
		}
		return ""
	}
	strList := func(k string) []string {
		raw, ok := params[k].([]any)
		if !ok {
			return nil
		}
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				if clean := sanitizeSingleLine(s); clean != "" {
					out = append(out, clean)
				}
			}
		}
		return out
	}
	oneLine := func(s string, maxW int) string {
		clean := sanitizeSingleLine(s)
		if ansi.Width(clean) <= maxW {
			return clean
		}
		return ansi.Truncate(clean, maxW, "…")
	}
	switch name {
	case "SessionInspect":
		if n := str("name"); n != "" {
			return n, true
		}
		return "all", true
	case "SessionSend":
		targets := strList("to")
		dest := strings.Join(targets, ", ")
		if dest == "" {
			dest = "all"
		}
		if report, _ := params["report"].(bool); report {
			dest += " [report]"
		}
		if preview := oneLine(str("message"), 34); preview != "" {
			return "→ " + dest + " · " + preview, true
		}
		return "→ " + dest, true
	case "SessionControl":
		act := strings.ToLower(str("action"))
		memberList := strings.Join(strList("names"), ", ")
		switch act {
		case "update":
			var changes []string
			if nn := str("new_name"); nn != "" {
				changes = append(changes, "→ "+nn)
			}
			if m := str("mode"); m != "" {
				changes = append(changes, "mode="+m)
			}
			if mdl := str("model"); mdl != "" {
				changes = append(changes, "model="+mdl)
			}
			if th := str("thinking"); th != "" {
				changes = append(changes, "think="+th)
			}
			if r := str("role"); r != "" {
				changes = append(changes, oneLine(r, 24))
			}
			if len(changes) > 0 {
				if memberList == "" {
					return strings.Join(changes, ", "), true
				}
				return memberList + " · " + strings.Join(changes, ", "), true
			}
			return strings.TrimSpace("update " + memberList), true
		case "group":
			g := str("group")
			if g != "" && memberList != "" {
				return "group " + g + " ← " + memberList, true
			}
			return strings.TrimSpace("group " + g + " " + memberList), true
		case "ungroup":
			return strings.TrimSpace("ungroup " + memberList), true
		case "stop", "abort", "interrupt":
			return strings.TrimSpace("stop " + memberList), true
		case "remove":
			return strings.TrimSpace("remove " + memberList), true
		}
		return act, true
	case "SessionHandoff":
		act := strings.ToLower(str("action"))
		switch act {
		case "add":
			src, dst := strings.Join(strList("after"), ", "), str("to")
			if on := str("on"); on != "" && on != "ok" {
				src += " [" + on + "]"
			}
			if src != "" || dst != "" {
				return strings.TrimSpace(src) + " → " + dst, true
			}
		case "cancel":
			if id := str("id"); id != "" {
				return "cancel " + id, true
			}
		}
		return act, true
	default:
		return "", false
	}
}

func formatToolSearchName(name string) string {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return name
	}
	server, toolName, ok := strings.Cut(rest, "__")
	if !ok || server == "" || toolName == "" {
		return name
	}
	return server + "/" + toolName
}

func formatToolSearchArgs(input string) string {
	var params map[string]any
	if err := json.Unmarshal([]byte(input), &params); err != nil || params == nil {
		return ""
	}
	var selected []string
	if rawSel, ok := params["select"].([]any); ok {
		for _, item := range rawSel {
			if s, ok := item.(string); ok {
				if clean := sanitizeSingleLine(s); clean != "" {
					selected = append(selected, formatToolSearchName(clean))
				}
			}
		}
	}
	query := ""
	if q, ok := params["query"].(string); ok {
		query = sanitizeSingleLine(q)
	}
	server := ""
	if s, ok := params["server"].(string); ok {
		server = sanitizeSingleLine(s)
	}
	limit := 0
	if l, ok := params["limit"].(float64); ok && l > 0 && l <= math.MaxInt32 {
		limit = int(l)
	}

	var primary string
	if len(selected) > 0 {
		primary = strings.Join(selected, ", ")
	} else if query != "" {
		primary = query
	}

	var qualifiers []string
	if server != "" {
		qualifiers = append(qualifiers, "server: "+server)
	}
	if limit > 0 {
		qualifiers = append(qualifiers, fmt.Sprintf("limit: %d", limit))
	}

	if primary != "" {
		if len(qualifiers) > 0 {
			return primary + " (" + strings.Join(qualifiers, ", ") + ")"
		}
		return primary
	}
	if len(qualifiers) > 0 {
		return strings.Join(qualifiers, ", ")
	}
	return "all"
}

func toolSearchHasSelect(input string) bool {
	var params map[string]any
	if json.Unmarshal([]byte(input), &params) != nil || params == nil {
		return false
	}
	rawSel, ok := params["select"].([]any)
	if !ok {
		return false
	}
	for _, item := range rawSel {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func toolSearchSummary(input, content string) string {
	var payload struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Loaded   []string `json:"loaded"`
		NotFound []string `json:"not_found"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(content)), &payload); err != nil {
		return ""
	}
	if payload.Tools == nil && payload.Loaded == nil && payload.NotFound == nil {
		return ""
	}
	missingSuffix := ""
	if n := len(payload.NotFound); n > 0 {
		missingSuffix = fmt.Sprintf(" (%d not found)", n)
	}
	if len(payload.Tools) == 0 {
		if n := len(payload.NotFound); n > 0 {
			if n == 1 {
				return "Not found"
			}
			return fmt.Sprintf("%d not found", n)
		}
		return "No matches"
	}
	isSelect := toolSearchHasSelect(input)
	if n := len(payload.Loaded); n > 0 {
		if n == 1 && len(payload.NotFound) == 0 {
			if isSelect {
				return "Loaded"
			}
			if name := sanitizeSingleLine(formatToolSearchName(payload.Loaded[0])); name != "" {
				return "Loaded " + name
			}
			return "Loaded 1 tool"
		}
		if n == 1 {
			return "Loaded 1 tool" + missingSuffix
		}
		return fmt.Sprintf("Loaded %d tools%s", n, missingSuffix)
	}
	if n := len(payload.Tools); n == 1 {
		if !isSelect && len(payload.NotFound) == 0 {
			if name := sanitizeSingleLine(formatToolSearchName(payload.Tools[0].Name)); name != "" {
				return "Found " + name
			}
		}
		return "1 tool" + missingSuffix
	}
	return fmt.Sprintf("%d tools%s", len(payload.Tools), missingSuffix)
}

func extractToolArgs(input string) string {
	var params map[string]any
	if err := json.Unmarshal([]byte(input), &params); err != nil {
		return ""
	}
	for _, key := range []string{"file_path", "command", "pattern", "path", "url", "skill", "query"} {
		if v, ok := params[key].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	if qs, ok := params["questions"].([]any); ok {
		if len(qs) == 1 {
			return "1 question"
		}
		return fmt.Sprintf("%d questions", len(qs))
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := params[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	for _, k := range keys {
		if list, ok := params[k].([]any); ok && len(list) > 0 {
			var parts []string
			for _, item := range list {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, ", ")
			}
		}
	}
	return ""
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

func hasCompactReceipt(name string) bool {
	switch name {
	case tool.ToolWebSearch, tool.ToolWebFetch, tool.ToolSkill, tool.ToolToolSearch:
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

func webSearchSummary(content string) string {
	first, _, _ := strings.Cut(content, "\n")
	if strings.HasPrefix(first, "No results found for: ") {
		return "No results"
	}
	header, _, ok := strings.Cut(first, " for: ")
	if !ok {
		return ""
	}
	header, ok = strings.CutPrefix(header, "Found ")
	if !ok {
		return ""
	}
	count, unit, _ := strings.Cut(header, " ")
	if n, err := strconv.Atoi(count); err == nil && (n == 1 && unit == "result" || n > 1 && unit == "results") {
		return header
	}
	return ""
}

func formatReadResultSummary(content string) string {
	count := 0
	for line := range strings.SplitSeq(content, "\n") {
		prefix, _, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if _, err := strconv.Atoi(strings.TrimSpace(prefix)); err == nil {
			count++
		}
	}
	if count > 0 {
		return formatLineCountValue(count)
	}
	switch {
	case strings.HasPrefix(content, "file exists but is empty:"):
		return "empty file"
	case strings.HasPrefix(content, "no lines at offset "):
		return "no lines"
	case strings.HasPrefix(content, "Binary file detected:"):
		return "binary file"
	case strings.HasPrefix(content, "image file:"):
		return "image file"
	default:
		return formatLineCount(content)
	}
}

func formatToolResultSize(toolName, content string) string {
	switch toolName {
	case tool.ToolRead:
		return formatReadResultSummary(content)
	case tool.ToolWebSearch:
		if summary := webSearchSummary(content); summary != "" {
			return summary
		}
		return formatLineCount(content)
	case tool.ToolToolSearch:
		if summary := toolSearchSummary("", content); summary != "" {
			return summary
		}
		return formatLineCount(content)
	case tool.ToolWebFetch:
		return toolresult.FormatSize(int64(len(content)))
	case tool.ToolWrite, tool.ToolEdit:
		return extractTrailingParenContent(content, "completed")
	case tool.ToolPeer:
		first, _, _ := strings.Cut(strings.TrimSpace(content), "\n")
		first, _, _ = strings.Cut(first, "; ")
		return strings.TrimSuffix(first, ".")
	default:
		return formatLineCount(content)
	}
}

func formatLineCount(content string) string {
	trimmed := strings.TrimSuffix(content, "\n")
	if trimmed == "" {
		return "no output"
	}
	return formatLineCountValue(strings.Count(trimmed, "\n") + 1)
}

func formatLineCountValue(lineCount int) string {
	if lineCount == 1 {
		return "1 line"
	}
	return fmt.Sprintf("%d lines", lineCount)
}

func toolIconCell(th *theme.Theme, icon string, clr theme.Color, defaultTint bool) string {
	if defaultTint {
		clr = th.Dim
	}
	rendered := icon
	if !strings.Contains(icon, "\x1b[") {
		rendered = th.Fg(clr, icon)
	}
	w := ansi.Width(rendered)
	if w < toolIconWidth {
		rendered += strings.Repeat(" ", toolIconWidth-w)
	}
	return rendered
}

func maxToolLabelWidth(width int) int {
	if width <= 0 {
		return 80
	}
	return max(1, activityRowBudget(width)-toolIconWidth)
}

func renderToolLine(th *theme.Theme, label string, width int, icon string) string {
	return toolIconCell(th, icon, th.Text, true) + th.Fg(th.Text, truncateActivityText(label, maxToolLabelWidth(width)))
}

func renderCompactToolRow(th *theme.Theme, label, detail string, width int, icon string) string {
	if width > 0 && width <= toolIconWidth {
		return ansi.Truncate(toolIconCell(th, icon, th.Text, true), width, "")
	}
	if width > 0 {
		label = TruncateText(label, max(1, width-toolIconWidth-ansi.Width(detail)))
	}
	return toolIconCell(th, icon, th.Text, true) + th.Fg(th.Text, label) + detail
}

func optionalToolDetail(th *theme.Theme, label, summary string, width int) string {
	detail := " · " + summary
	if width > 0 && ansi.Width("● "+label+detail) > width {
		return ""
	}
	return th.Fg(th.Dim, detail)
}

func compactOutcome(th *theme.Theme, name, outcome string, width int) string {
	detail, _ := toolStatusDetail(th, name, outcome, "", th.Dim, width)
	return detail
}

func toolStatusDetail(th *theme.Theme, name, status, reason string, statusClr theme.Color, width int) (detail, note string) {
	prefix := " · "
	minimum := ansi.Width("● " + name)
	if width > 0 && minimum+ansi.Width(prefix+status) > width {
		return "", ""
	}
	if reason != "" {
		if width <= 0 || minimum+ansi.Width(prefix+status+": "+reason) <= width {
			return th.Fg(th.Dim, prefix) + th.Fg(statusClr, status) + th.Fg(th.Dim, ": "+reason), ""
		}
		note = TruncateText(reason, max(1, width-2))
	}
	return th.Fg(th.Dim, prefix) + th.Fg(statusClr, status), note
}

func toolHeadingWidth(width int, detail string) int {
	if width > 0 {
		return max(1, width-ansi.Width(detail))
	}
	return width
}

func settledToolHeading(th *theme.Theme, tc core.ToolCall, data ToolResultData, width int) (rows []string, ok bool) {
	if data.Expanded || data.Decision != nil && (tc.Name != tool.ToolSkill || data.IsError) {
		return nil, false
	}
	switch tc.Name {
	case tool.ToolBash, tool.ToolPowerShell, tool.ToolSubagent, tool.ToolPeer, tool.ToolAskUserQuestion, tool.ToolGenerateImage:
		return nil, false
	case tool.ToolEdit, tool.ToolWrite:
		details, ok := data.Details.(toolresult.FileChangeDetails)
		if !ok || data.IsError {
			return nil, false
		}
		label := compactToolLabel(tc)
		detail := optionalToolDetail(th, label, fileChangeSummary(th, details), width)
		return []string{renderCompactToolRow(th, label, detail, width, "●")}, true
	}

	if data.IsError {
		return renderSettledToolFailure(th, tc, withoutRecall(data.Content), width), true
	}
	var summary string
	switch tc.Name {
	case tool.ToolRead:
		label := compactToolLabel(tc)
		detail := optionalToolDetail(th, label, formatReadResultSummary(withoutRecall(data.Content)), width)
		return []string{renderCompactToolRow(th, label, detail, width, "●")}, true
	case tool.ToolWebSearch:
		summary = webSearchSummary(data.Content)
	case tool.ToolWebFetch:
		summary = formatToolResultSize(tc.Name, withoutRecall(data.Content))
	case tool.ToolSkill:
		summary = skillLoadStatus(data.Content)
	case tool.ToolToolSearch:
		summary = toolSearchSummary(tc.Input, withoutRecall(data.Content))
	}
	if summary == "" {
		return nil, false
	}
	detail := compactOutcome(th, tc.Name, summary, width)
	label := compactToolLabel(tc)
	if width > 0 && width-toolIconWidth-ansi.Width(detail) <= ansi.Width(tc.Name)+1 {
		label = ToolDisplayName(tc.Name)
	}
	return []string{renderCompactToolRow(th, label, detail, width, "●")}, true
}

func renderSettledToolFailure(th *theme.Theme, tc core.ToolCall, content string, width int) []string {
	if width <= 0 {
		width = 80
	}
	label := compactToolLabel(tc)
	content = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ansi.Strip(content)), "Error: "))
	if !strings.Contains(content, "\n") {
		if detail, note := toolStatusDetail(th, label, "Failed", diagnosticLine(content), th.Error, width); detail != "" && note == "" {
			return []string{renderCompactToolRow(th, label, detail, width, "●")}
		}
	}
	var rows []string
	if detail, _ := toolStatusDetail(th, tc.Name, "Failed", "", th.Error, width); detail != "" {
		rows = append(rows, renderCompactToolRow(th, label, detail, width, "●"))
	} else {
		rows = append(rows, renderCompactToolRow(th, label, "", width, "●"), th.Fg(th.Error, TruncateText("  Failed", width)))
	}
	rows = append(rows, renderDiagnosticPreview(th, content, width)...)
	return rows
}

func renderDiagnosticPreview(th *theme.Theme, content string, width int) []string {
	lines := normalizeDisplayLines(content)
	if len(lines) == 0 {
		return nil
	}
	const maxRows = 3
	prefix := nestedBodyPrefix
	blankPrefix := nestedBodyBlankPrefix
	if width <= ansi.Width(prefix) {
		prefix = ""
		blankPrefix = ""
	}
	room := max(1, width-ansi.Width(prefix))
	var out []string
	rows := 0
	for _, line := range lines {
		if line == "" {
			if blankPrefix == "" {
				continue
			}
			if rows >= maxRows-1 {
				out = append(out, th.Fg(th.Dim, prefix+TruncateText("… more diagnostics", room)))
				return out
			}
			out = append(out, th.Fg(th.Dim, blankPrefix))
			rows++
			continue
		}
		segments := strings.Split(xansi.Wrap(diagnosticLine(line), room, ""), "\n")
		for len(segments) > 1 && isVisuallyBlankLine(segments[len(segments)-1]) {
			segments = segments[:len(segments)-1]
		}
		for _, seg := range segments {
			if rows == maxRows {
				out = append(out, th.Fg(th.Dim, prefix+TruncateText("… more diagnostics", room)))
				return out
			}
			out = append(out, th.Fg(th.Dim, prefix+seg))
			rows++
		}
	}
	return out
}

func diagnosticLine(line string) string {
	return strings.ReplaceAll(visibleLine(line), "\t", "    ")
}

func splitFailureContent(content string) (output, reason string, ok bool) {
	if reason, ok := strings.CutPrefix(content, "Error: "); ok {
		return "", reason, true
	}
	const separator = "\nError: "
	idx := strings.LastIndex(content, separator)
	if idx < 0 {
		return "", "", false
	}
	return content[:idx], content[idx+len(separator):], true
}

func firstFailureLine(content string) string {
	if _, reason, ok := splitFailureContent(content); ok {
		content = reason
	}
	line, _, _ := strings.Cut(strings.TrimSpace(content), "\n")
	return visibleLine(line)
}

func compactFailureReason(content string, width int) string {
	if width <= 0 {
		width = 80
	}
	return TruncateText(firstFailureLine(content), max(1, width-8))
}

func renderDecisionLines(th *theme.Theme, v *core.JudgeDecision, showReason bool, width int) []string {
	if v == nil {
		return nil
	}
	note := "escalated"
	if v.Approved {
		note = "approved"
	}
	if v.Reason != "" && (showReason || !v.Approved) {
		note += " · " + v.Reason
	}
	return renderAutopilotLines(th, note, !v.Approved, width)
}
