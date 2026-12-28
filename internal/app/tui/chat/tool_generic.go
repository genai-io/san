package chat

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

func renderNestedFailureLines(th *theme.Theme, data ToolResultData, width int) []string {
	content := strings.TrimPrefix(data.Content, "Error: ")
	if !data.Expanded {
		content = compactFailureReason(data.Content, width)
	}
	rows := renderNestedBodyLines(th, content, width)
	rows = append(rows, renderNestedTrailerLine(th, "failed", th.Error))
	return rows
}

func renderNestedGenericResultLines(th *theme.Theme, data ToolResultData, width int) []string {
	if data.IsError {
		return renderNestedFailureLines(th, data, width)
	}
	content := strings.TrimSuffix(data.Content, "\n")
	var rows []string
	if data.Expanded {
		if data.ToolName == tool.ToolRead {
			content = strings.ReplaceAll(content, "\r", "␍")
		}
		rows = append(rows, renderNestedBodyLines(th, content, width)...)
	}
	name := data.ToolName
	if name == "" {
		name = "Tool"
	}
	rows = append(rows, renderNestedTrailerLine(th, formatToolResultSize(name, data.Content), th.Dim))
	return rows
}

func renderSkillResultLines(th *theme.Theme, data ToolResultData, width int) []string {
	icon := "⎿"
	dimStyle := th.Style().Fg(th.Dim)
	if data.IsError {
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
	skillName, scriptCount, refCount := parseSkillResultContent(data.Content)
	resources := make([]string, 0, 2)
	if scriptCount == 1 {
		resources = append(resources, "1 script")
	} else if scriptCount > 1 {
		resources = append(resources, fmt.Sprintf("%d scripts", scriptCount))
	}
	if refCount == 1 {
		resources = append(resources, "1 ref")
	} else if refCount > 1 {
		resources = append(resources, fmt.Sprintf("%d refs", refCount))
	}
	result := fmt.Sprintf("%s: %s", skillLoadStatus(data.Content), skillName)
	if len(resources) > 0 {
		result += fmt.Sprintf(" [%s]", strings.Join(resources, ", "))
	}
	rows := []string{th.Fg(th.Dim, fmt.Sprintf("  %s  %s", icon, result))}
	if data.Expanded {
		for _, line := range normalizeDisplayLines(data.Content) {
			if line == "" {
				rows = append(rows, "")
			} else {
				rows = append(rows, renderGutteredLines("    ", "    ", dimStyle, line, width)...)
			}
		}
	}
	return rows
}

func parseSkillResultContent(content string) (skillName string, scriptCount, refCount int) {
	skillName = "skill"
	prefix := `<skill-invocation name="`
	if strings.HasPrefix(content, reusedSkillPrefix) {
		prefix = reusedSkillPrefix
	}
	if rest, ok := strings.CutPrefix(content, prefix); ok {
		if name, _, ok := strings.Cut(rest, `"`); ok && name != "" {
			skillName = name
		}
	}
	if prefix == reusedSkillPrefix {
		return skillName, 0, 0
	}
	countSection := func(heading string) int {
		idx := strings.Index(content, heading)
		if idx == -1 {
			return 0
		}
		n := 0
		lines := strings.Split(content[idx:], "\n")
		for i := 1; i < len(lines); i++ {
			if strings.HasPrefix(lines[i], "  - ") {
				n++
			} else if lines[i] == "" || !strings.HasPrefix(lines[i], " ") {
				break
			}
		}
		return n
	}
	return skillName, countSection("Available scripts"), countSection("Reference files")
}

func formatExpandedParamValue(v any) (string, bool) {
	switch val := v.(type) {
	case nil:
		return "", false
	case string:
		return val, true
	case bool:
		return strconv.FormatBool(val), true
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64), true
	case []any:
		if len(val) == 0 {
			return "[]", true
		}
		parts := make([]string, 0, len(val))
		allStrings := true
		for _, item := range val {
			s, ok := item.(string)
			if !ok || strings.ContainsAny(s, "\n\r") {
				allStrings = false
				break
			}
			parts = append(parts, s)
		}
		if allStrings {
			return strings.Join(parts, ", "), true
		}
		raw, err := json.Marshal(val)
		if err != nil {
			return "", false
		}
		return string(raw), true
	default:
		raw, err := json.Marshal(val)
		if err != nil {
			return "", false
		}
		return string(raw), true
	}
}

func renderExpandedToolInputLines(th *theme.Theme, rawInput string, width int) []string {
	var params map[string]any
	if err := json.Unmarshal([]byte(rawInput), &params); err != nil {
		return nil
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	const indent = "    "
	style := th.Style().Fg(th.Dim)
	var rows []string
	for _, k := range keys {
		s, ok := formatExpandedParamValue(params[k])
		if !ok {
			continue
		}
		cleanKey := sanitizeSingleLine(k)
		if cleanKey == "" {
			continue
		}
		cleanVal := sanitizeMultiline(s)
		prefix := indent + cleanKey + ": "
		if strings.ContainsAny(cleanVal, "\n\r") || len(cleanVal) > 80 || (width > 0 && ansi.Width(prefix) >= width) {
			rows = append(rows, renderGutteredLines(indent, indent, style, cleanKey+":", width)...)
			for _, line := range normalizeDisplayLines(cleanVal) {
				if line == "" {
					rows = append(rows, "")
					continue
				}
				rows = append(rows, renderGutteredLines(indent, indent, style, line, width)...)
			}
		} else {
			cont := strings.Repeat(" ", ansi.Width(prefix))
			rows = append(rows, renderGutteredLines(prefix, cont, style, cleanVal, width)...)
		}
	}
	return rows
}

func (t *ToolCall) renderGenericCall(th *theme.Theme, width int) []string {
	hasResult := t.resultData != nil
	t.foldable = t.expanded || hasResult || strings.TrimSpace(t.call.Input) != ""
	var result ToolResultData
	if hasResult {
		result = *t.resultData
		result.Expanded = t.expanded
		result.Decision = t.decision
		result.ToolInput = t.call.Input
		result.Content = withoutRecall(result.Content)
	}

	if hasResult && !t.expanded {
		if rows, ok := settledToolHeading(th, t.call, result, width); ok {
			if t.call.Name != tool.ToolEdit && t.call.Name != tool.ToolWrite {
				rows = append(rows, renderDecisionLines(th, result.Decision, false, width)...)
				return rows
			}
			result.statusInHeading = true
			rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
			rows = append(rows, renderNestedFileChangeResultLines(th, result, width)...)
			return rows
		}
	}

	var rows []string
	if t.expanded {
		rows = append(rows, renderToolLine(th, ToolDisplayName(t.call.Name), width, t.callIcon(th)))
		rows = append(rows, renderExpandedToolInputLines(th, t.call.Input, width)...)
	} else {
		icon := t.callIcon(th)
		detail := t.runningDetail(th)
		rowWidth := width
		if rowWidth > 0 {
			detail = ansi.Truncate(detail, max(0, rowWidth-ansi.Width("● "+t.call.Name)), "")
			rowWidth = max(1, rowWidth-ansi.Width(detail))
		}
		if hasCompactReceipt(t.call.Name) {
			rows = append(rows, renderCompactToolRow(th, compactToolLabel(t.call), detail, width, icon))
		} else {
			args, ok := formatDeskToolArgs(t.call.Name, t.call.Input)
			if !ok {
				args = extractToolArgs(t.call.Input)
				if t.call.Name == tool.ToolRead && args != "" {
					args += formatReadRange(t.call.Input)
				}
			}
			args = strings.NewReplacer("\n", "␊", "\r", "␍", "\t", "␉").Replace(ansi.Strip(args))
			rows = append(rows, renderToolLine(th, fmt.Sprintf("%s(%s)", ToolDisplayName(t.call.Name), args), rowWidth, icon)+detail)
		}
	}

	if !hasResult {
		return rows
	}

	rows = append(rows, renderDecisionLines(th, result.Decision, true, width)...)
	switch t.call.Name {
	case tool.ToolEdit, tool.ToolWrite:
		rows = append(rows, renderNestedFileChangeResultLines(th, result, width)...)
	case tool.ToolSkill:
		rows = append(rows, renderSkillResultLines(th, result, width)...)
	default:
		rows = append(rows, renderNestedGenericResultLines(th, result, width)...)
	}
	return rows
}
