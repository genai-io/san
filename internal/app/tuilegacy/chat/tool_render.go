package chat

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

var (
	headerStyle = lipgloss.NewStyle().
			BorderStyle(lipgloss.RoundedBorder()).
			BorderForeground(widgets.CurrentTheme.Border).
			Padding(0, 1)

	diffOmissionStyle = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)

	errorStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.Error)
)

// RenderToolResultInline renders a tool result inline (without leading newline).
func RenderToolResultInline(data ToolResultData, mdRenderer *MDRenderer) string {
	toolName := data.ToolName
	if toolName == "" {
		toolName = "Tool"
	}
	data.Content = withoutRecall(data.Content)
	// File-change failures retain their requested-change preview, and Bash
	// failures retain their line-count summary. Every other nested failure can
	// use the shared layout without repeating the call's tool name.
	if data.Nested && data.IsError {
		switch toolName {
		case tool.ToolBash, tool.ToolPowerShell, tool.ToolEdit, tool.ToolWrite, tool.ToolAgent:
		default:
			return renderNestedFailure(data)
		}
	}

	switch toolName {
	case tool.ToolBash, tool.ToolPowerShell:
		if data.Nested {
			return renderBashToolResultInline(data)
		}
		return renderGenericToolResultInline(data)
	case tool.ToolSkill:
		return renderSkillResultInline(data)
	case tool.ToolAgent:
		return renderTaskResultInline(data, mdRenderer)
	case tool.ToolEdit, tool.ToolWrite:
		if data.Nested {
			return renderNestedFileChangeResultInline(data)
		}
		return renderFileChangeResultInline(data)
	case tool.ToolRead:
		if data.Nested {
			return renderNestedReadResultInline(data)
		}
		if !data.IsError && data.Expanded {
			data.Content = visibleReadSource(data.Content)
		}
		return renderGenericToolResultInline(data)
	case tool.ToolAskUserQuestion:
		return renderAskUserResultInline(data)
	}
	if data.Nested {
		return renderNestedGenericToolResultInline(data)
	}
	return renderGenericToolResultInline(data)
}

const (
	// Nested markers share a display column across command, body, and trailer rows.
	nestedBodyPrefix      = "  ┊ "
	nestedBodyBlankPrefix = "  ┊"
	nestedTrailerPrefix   = "  └ "
)

func renderNestedReadResultInline(data ToolResultData) string {
	if data.IsError {
		return renderNestedFailure(data)
	}

	content := strings.TrimSuffix(data.Content, "\n")
	var sb strings.Builder
	if data.Expanded {
		sb.WriteString(renderNestedToolBody(visibleReadSource(content), data.Width))
	}
	sb.WriteString(renderNestedToolTrailer(formatReadResultSummary(content), toolResultStyle))
	return sb.String()
}

// isVisuallyBlankLine reports whether line renders no visible glyphs after
// stripping ANSI escapes and ignoring Unicode whitespace and zero-width
// format characters (e.g. ZWSP/BOM emitted by HTML-to-Markdown converters).
func isVisuallyBlankLine(line string) bool {
	plain := strings.TrimSpace(xansi.Strip(line))
	return plain == "" || xansi.StringWidth(plain) == 0
}

// normalizeDisplayLines cleans multi-line text for expanded/preview display:
// each line applies visibleLine, leading and trailing visually blank lines are
// trimmed, and runs of consecutive blank lines collapse to at most one "".
func normalizeDisplayLines(content string) []string {
	if content == "" {
		return nil
	}
	var out []string
	pendingBlank := false
	for line := range strings.SplitSeq(content, "\n") {
		line = visibleLine(line)
		if isVisuallyBlankLine(line) {
			if len(out) > 0 {
				pendingBlank = true
			}
			continue
		}
		if pendingBlank {
			out = append(out, "")
			pendingBlank = false
		}
		out = append(out, line)
	}
	return out
}

// renderNestedToolBody keeps visible content under the same connector that
// ends at the adjacent terminal summary. Empty content adds no decorative row,
// consecutive blank lines collapse to one, and kept blank lines retain the
// vertical rail so the connector stays continuous.
func renderNestedToolBody(content string, width int) string {
	lines := normalizeDisplayLines(content)
	if len(lines) == 0 {
		return ""
	}

	var sb strings.Builder
	for _, line := range lines {
		if line == "" {
			sb.WriteString(renderNestedToolBodyBlank(width))
			continue
		}
		sb.WriteString(renderNestedToolBodyLine(line, width))
	}
	return sb.String()
}

func renderNestedToolBodyBlank(width int) string {
	prefix := nestedBodyBlankPrefix
	if width > 0 && width < lipgloss.Width(prefix) {
		prefix = xansi.Truncate(prefix, width, "")
	}
	if prefix == "" {
		return "\n"
	}
	return toolResultStyle.Render(prefix) + "\n"
}

// visibleLine drops the progress a tool drew in place and then wrote over —
// git's "Rebasing (1/3)\r…". Left in, the carriage return lands inside the
// gutter and the terminal restarts the row at column 0, connector and all. A
// trailing one is CRLF, not an overwrite.
func visibleLine(line string) string {
	line = strings.TrimSuffix(line, "\r")
	if i := strings.LastIndexByte(line, '\r'); i >= 0 {
		return line[i+1:]
	}
	return line
}

func renderNestedToolBodyLine(line string, width int) string {
	if width <= 0 {
		width = 80
	}
	line = strings.ReplaceAll(visibleLine(line), "\t", "    ")
	wrapWidth := max(1, width-lipgloss.Width(nestedBodyPrefix))
	segments := strings.Split(xansi.Hardwrap(line, wrapWidth, true), "\n")
	// Drop trailing whitespace-only wrapped segments so right-padded lines
	// (e.g. from HTML-to-Markdown or fixed-width tables) do not spill a
	// phantom blank row under the rail.
	for len(segments) > 1 && isVisuallyBlankLine(segments[len(segments)-1]) {
		segments = segments[:len(segments)-1]
	}
	var sb strings.Builder
	for _, segment := range segments {
		sb.WriteString(toolResultStyle.Render(nestedBodyPrefix+segment) + "\n")
	}
	return sb.String()
}

// renderGutteredLine soft-wraps one row to the terminal width so every
// wrapped row keeps its gutter (wrapPrefix). Left to the terminal, a wrapped
// row restarts at column 0 and the connector breaks. Tabs expand to lipgloss's
// tab width up front so the wrap budget matches what Render will draw.
func renderGutteredLine(prefix, wrapPrefix string, style lipgloss.Style, line string, width int) string {
	if width <= 0 {
		width = 80
	}
	line = strings.ReplaceAll(line, "\t", "    ")
	wrapWidth := max(1, width-lipgloss.Width(prefix))

	var sb strings.Builder
	for segment := range strings.SplitSeq(xansi.Hardwrap(line, wrapWidth, true), "\n") {
		sb.WriteString(style.Render(prefix+segment) + "\n")
		prefix = wrapPrefix
	}
	return sb.String()
}

func renderNestedToolTrailer(summary string, style lipgloss.Style) string {
	return style.Render(nestedTrailerPrefix+summary) + "\n"
}

func renderNestedFailure(data ToolResultData) string {
	content := strings.TrimPrefix(data.Content, "Error: ")
	if !data.Expanded {
		content = compactFailureReason(data.Content, data.Width)
	}
	return renderNestedToolBody(content, data.Width) + renderNestedToolTrailer("failed", errorStyle)
}

func compactFailureReason(content string, width int) string {
	if width <= 0 {
		width = 80
	}
	return widgets.TruncateText(firstFailureLine(content), max(1, width-8))
}

func firstFailureLine(content string) string {
	if _, reason, ok := splitBashFailureContent(content); ok {
		content = reason
	}
	line, _, _ := strings.Cut(strings.TrimSpace(content), "\n")
	return visibleLine(line)
}

func renderNestedGenericToolResultInline(data ToolResultData) string {
	if data.IsError {
		return renderNestedFailure(data)
	}

	content := strings.TrimSuffix(data.Content, "\n")
	var sb strings.Builder
	if data.Expanded {
		sb.WriteString(renderNestedToolBody(content, data.Width))
	}
	toolName := data.ToolName
	if toolName == "" {
		toolName = "Tool"
	}
	sb.WriteString(renderNestedToolTrailer(formatToolResultSize(toolName, data.Content), toolResultStyle))
	return sb.String()
}

// Read strips file line endings; remaining CRs represent source characters.
func visibleReadSource(content string) string {
	return strings.ReplaceAll(content, "\r", "␍")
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
	if strings.HasPrefix(content, "file exists but is empty:") {
		return "empty file"
	}
	if strings.HasPrefix(content, "no lines at offset ") {
		return "no lines"
	}
	if strings.HasPrefix(content, "Binary file detected:") {
		return "binary file"
	}
	if strings.HasPrefix(content, "image file:") {
		return "image file"
	}
	return formatLineCount(content)
}

func splitBashFailureContent(content string) (output, reason string, ok bool) {
	if reason, ok := strings.CutPrefix(content, "Error: "); ok {
		return "", reason, true
	}
	const separator = "\nError: "
	index := strings.LastIndex(content, separator)
	if index < 0 {
		return "", "", false
	}
	return content[:index], content[index+len(separator):], true
}

func renderNestedFileChangeResultInline(data ToolResultData) string {
	width := data.Width
	if width <= 0 {
		width = 80
	}

	var sb strings.Builder
	if data.IsError {
		sb.WriteString(renderFileChangeInputPreview(data.ToolInput, data.Content, width))
		data.Width = width
		sb.WriteString(renderNestedFailure(data))
		return sb.String()
	}

	if details, ok := data.Details.(toolresult.FileChangeDetails); ok {
		if !data.CollapseDiff {
			sb.WriteString(renderFileChangeDiff(details, width))
		}
		if !data.statusInHeading {
			sb.WriteString(renderNestedToolTrailer(fileChangeSummary(details), toolResultStyle))
		}
		return sb.String()
	}

	sb.WriteString(renderNestedToolTrailer(extractTrailingParenContent(data.Content, "completed"), toolResultStyle))
	return sb.String()
}

// renderFileChangeInputPreview shows the requested change when the edit did
// not apply. It uses tool input rather than diagnostics so the user can compare
// the intended replacement with the actual-file diagnostic below.
func renderFileChangeInputPreview(input, diagnostic string, width int) string {
	var params struct {
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
		OldText   string `json:"oldText"`
		NewText   string `json:"newText"`
		Edits     []struct {
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
			OldText   string `json:"oldText"`
			NewText   string `json:"newText"`
		} `json:"edits"`
		Content string `json:"content"`
	}
	if json.Unmarshal([]byte(input), &params) != nil {
		return ""
	}
	old, new := params.OldString, params.NewString
	if old == "" && new == "" {
		old, new = params.OldText, params.NewText
	}
	if old == "" && new == "" && len(params.Edits) > 0 {
		index := editIndexFromDiagnostic(diagnostic)
		if index < 0 || index >= len(params.Edits) {
			index = 0
		}
		edit := params.Edits[index]
		old, new = edit.OldString, edit.NewString
		if old == "" && new == "" {
			old, new = edit.OldText, edit.NewText
		}
	}
	if new == "" && params.Content != "" {
		new = params.Content
	}
	previewWidth := width - 2
	if previewWidth <= lipgloss.Width("+ ") {
		return ""
	}
	var sb strings.Builder
	for _, preview := range []struct{ marker, text string }{{"-", old}, {"+", new}} {
		if preview.text == "" {
			continue
		}
		prefix := "  " + preview.marker + " "
		for line := range strings.SplitSeq(preview.text, "\n") {
			sb.WriteString(renderGutteredLine(prefix, prefix, toolResultStyle, line, width))
		}
	}
	return sb.String()
}

func editIndexFromDiagnostic(diagnostic string) int {
	const prefix = "edits["
	start := strings.Index(diagnostic, prefix)
	if start < 0 {
		return -1
	}
	start += len(prefix)
	end := strings.IndexByte(diagnostic[start:], ']')
	if end < 0 {
		return -1
	}
	index, err := strconv.Atoi(diagnostic[start : start+end])
	if err != nil {
		return -1
	}
	return index
}

func extractTrailingParenContent(s, fallback string) string {
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return fallback
	}

	depth := 0
	for i := end; i >= 0; i-- {
		switch s[i] {
		case ')':
			depth++
		case '(':
			depth--
			if depth == 0 {
				candidate := s[i+1 : end]
				if strings.Contains(candidate, " lines") || strings.Contains(candidate, "replacement(s)") {
					return candidate
				}
				return fallback
			}
		}
	}
	return fallback
}

func fileChangeSummary(details toolresult.FileChangeDetails) string {
	addedStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Success)
	if details.IsNewFile {
		lines := formatLineCountValue(details.AddedLines)
		if details.AddedLines > 0 {
			lines = addedStyle.Render("+" + lines)
		}
		return "new file · " + lines
	}
	var counts []string
	if details.AddedLines > 0 {
		counts = append(counts, addedStyle.Render(fmt.Sprintf("+%d", details.AddedLines)))
	}
	if details.RemovedLines > 0 {
		counts = append(counts, errorStyle.Render(fmt.Sprintf("-%d", details.RemovedLines)))
	}
	if len(counts) == 0 {
		return "no changes"
	}
	return strings.Join(counts, " ")
}

func renderFileChangeResultInline(data ToolResultData) string {
	if data.IsError {
		// Same "failed" summary + indented reason as the generic error branch;
		// only the redundant "Error: " prefix is dropped first.
		data.Content = strings.TrimPrefix(data.Content, "Error: ")
		return renderGenericToolResultInline(data)
	}
	details, ok := data.Details.(toolresult.FileChangeDetails)
	if !ok {
		return renderGenericToolResultInline(data)
	}

	summary := fileChangeSummary(details)

	var sb strings.Builder
	sb.WriteString(toolResultStyle.Render(fmt.Sprintf("  %s  %s → %s", toolResultIcon(false), data.ToolName, summary)) + "\n")
	if data.CollapseDiff {
		return sb.String()
	}

	sb.WriteString(renderFileChangeDiff(details, data.Width))
	return sb.String()
}

func renderFileChangeDiff(details toolresult.FileChangeDetails, width int) string {
	if width <= 0 {
		width = 80
	}
	// Scrollback shows every saved diff line; the footer describes the storage cap.
	block, _ := RenderStoredFileDiff(details.UnifiedDiff, width, 0)
	count := details.TruncatedDiffLines
	if count <= 0 {
		return block
	}

	footer := "… " + formatLineCountValue(count) + " omitted from diff preview"
	inset := strings.Repeat(" ", min(2, max(0, width-2)))
	wrapped := xansi.Wrap(footer, width-len(inset), "")
	return block + diffOmissionStyle.Render(inset+strings.ReplaceAll(wrapped, "\n", "\n"+inset)) + "\n"
}

func renderGenericToolResultInline(data ToolResultData) string {
	toolName := data.ToolName
	if toolName == "" {
		toolName = "Tool"
	}
	sizeInfo := formatToolResultSize(toolName, data.Content)
	if data.IsError {
		sizeInfo = "failed"
	}
	icon := toolResultIcon(data.IsError)

	summaryStyle := toolResultStyle
	if data.IsError {
		summaryStyle = errorStyle
	}

	var sb strings.Builder
	sb.WriteString(summaryStyle.Render(fmt.Sprintf("  %s  %s → %s", icon, toolName, sizeInfo)) + "\n")
	content := data.Content
	if data.IsError && !data.Expanded {
		content = compactFailureReason(content, data.Width)
	}
	if data.Expanded || data.IsError {
		for _, line := range normalizeDisplayLines(content) {
			if line == "" {
				sb.WriteString("\n")
				continue
			}
			if data.IsError {
				line = " " + line
			}
			sb.WriteString(toolResultExpandedStyle.Render(line) + "\n")
		}
	}
	return sb.String()
}

// askQuestionTexts reads the tool call's questions without changing the tool
// result sent to the model. The transcript uses them to show answers without
// repeating each question.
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
		questions := make([]string, 0, len(params.Questions))
		for _, q := range params.Questions {
			questions = append(questions, q.Question)
		}
		return questions
	}
	if params.Question == "" {
		params.Question = "Please choose:"
	}
	return []string{params.Question}
}

func renderAskUserCall(input, icon string, width int) string {
	questions := askQuestionTexts(input)
	if len(questions) == 0 {
		questions = []string{"Question"}
	}
	var sb strings.Builder
	for i, question := range questions {
		prefix := "  "
		if i == 0 {
			prefix = questionCallStyle.Render(icon + " ")
		}
		if len(questions) > 1 {
			question = fmt.Sprintf("Q%d: %s", i+1, question)
		}
		sb.WriteString(renderGutteredProse(prefix, "  ", questionCallStyle, question, width))
	}
	return sb.String()
}

func renderAskUserResultInline(data ToolResultData) string {
	if data.IsError {
		return toolResultStyle.Render(fmt.Sprintf("  ✗  %s", data.Content)) + "\n"
	}
	if strings.Contains(data.Content, "User cancelled") {
		return toolResultStyle.Render("  ↳ Cancelled") + "\n"
	}
	if data.Content == "User did not select any option." {
		return toolResultStyle.Render("  ↳ No selection") + "\n"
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
		return toolResultStyle.Render("  ↳ Answered") + "\n"
	}

	var sb strings.Builder
	for _, answer := range answers {
		sb.WriteString(toolResultStyle.Render("  ↳ "+answer) + "\n")
	}
	return sb.String()
}

func renderSkillResultInline(data ToolResultData) string {
	icon := toolResultIcon(data.IsError)

	var sb strings.Builder
	if data.IsError {
		summary := toolResultStyle.Render(fmt.Sprintf("  %s  %s", icon, data.Content))
		sb.WriteString(summary + "\n")
		return sb.String()
	}

	skillName, scriptCount, refCount := parseSkillResultContent(data.Content)
	resources := make([]string, 0, 2)
	if scriptCount > 0 {
		if scriptCount == 1 {
			resources = append(resources, "1 script")
		} else {
			resources = append(resources, fmt.Sprintf("%d scripts", scriptCount))
		}
	}
	if refCount > 0 {
		if refCount == 1 {
			resources = append(resources, "1 ref")
		} else {
			resources = append(resources, fmt.Sprintf("%d refs", refCount))
		}
	}

	result := fmt.Sprintf("%s: %s", skillLoadStatus(data.Content), skillName)
	if len(resources) > 0 {
		result += fmt.Sprintf(" [%s]", strings.Join(resources, ", "))
	}

	summary := toolResultStyle.Render(fmt.Sprintf("  %s  %s", icon, result))
	sb.WriteString(summary + "\n")

	if data.Expanded {
		for _, line := range normalizeDisplayLines(data.Content) {
			if line == "" {
				sb.WriteString("\n")
				continue
			}
			sb.WriteString(toolResultExpandedStyle.Render(line) + "\n")
		}
	}

	return sb.String()
}

func backgroundAgentTaskID(data ToolResultData) string {
	if data.IsError {
		return ""
	}
	if details, ok := data.Details.(toolresult.AgentDetails); ok {
		return details.TaskID
	}
	// Older sessions recorded the receipt as result text.
	if strings.HasPrefix(data.Content, "Agent started in background.\n") {
		return extractField(data.Content, "Task ID: ", "")
	}
	return ""
}

func renderTaskResultInline(data ToolResultData, mdRenderer *MDRenderer) string {
	if taskID := backgroundAgentTaskID(data); taskID != "" {
		if data.statusInHeading {
			return ""
		}
		return renderAgentBackgroundStart(taskID, data.Width)
	}
	if details, ok := data.Details.(toolresult.AgentDetails); ok {
		return renderAgentResultDetails(data, details, mdRenderer)
	}
	// Legacy transcripts stored the display header in the model-facing text.
	var sb strings.Builder
	content := data.Content

	if data.IsError {
		if data.Nested {
			return renderNestedFailure(data)
		}
		return renderGenericToolResultInline(data)
	}

	toolUses := extractIntField(content, "ToolUses: ")
	tokens := extractIntField(content, "Tokens: ")
	if tokens == 0 {
		var input, output int
		if _, err := fmt.Sscanf(extractField(content, "Tokens: ", ""), "in=%d out=%d", &input, &output); err == nil {
			tokens = input + output
		}
	}
	duration := extractField(content, "Duration: ", "")
	resultModel := extractField(content, "Model: ", "\n")
	doneStats := buildDoneStats(toolUses, tokens, duration, resultModel)

	if !data.Expanded {
		body := content
		if strings.HasPrefix(body, "Agent ") || strings.HasPrefix(body, "Agent:") || strings.HasPrefix(body, "ToolUses:") {
			_, body, _ = strings.Cut(body, "\n\n")
			_, body = splitByProcessCount(body, extractIntField(content, "Process: "))
		}
		return renderCompactAgentResponseWithMD(body, data.Width, mdRenderer, data.RenderMarkdown, data.AgentPreviewLines)
	}

	if data.ToolInput != "" {
		w := 80
		if data.Width > 0 {
			w = max(data.Width-4, minWrapWidth)
		} else if mdRenderer != nil {
			w = mdRenderer.width
		}
		sb.WriteString(formatAgentDefinition(parseAgentInput(data.ToolInput), w))
	}

	body := ""
	if _, rest, found := strings.Cut(content, "\n\n"); found {
		body = rest
	}
	processCount := extractIntField(content, "Process: ")
	process, response := splitByProcessCount(body, processCount)

	if process != "" {
		for _, line := range normalizeDisplayLines(process) {
			if line == "" {
				continue
			}
			sb.WriteString(toolResultStyle.Render(fmt.Sprintf("  ⎿  %s", line)) + "\n")
		}
	}

	if response != "" {
		rendered := response
		if data.RenderMarkdown != nil {
			w := data.Width
			if w <= 0 {
				w = 80
			}
			rendered = strings.TrimSpace(data.RenderMarkdown(response, max(w-4-len(agentContentIndent), minWrapWidth)))
		} else if mdRenderer != nil {
			if md, err := mdRenderer.agentBodyRenderer().Render(response); err == nil {
				rendered = strings.TrimSpace(md)
			}
		}
		if lines := normalizeDisplayLines(rendered); len(lines) > 0 {
			sb.WriteString(agentLabelStyle.Render("  ⎿  Response:") + "\n")
			for _, line := range lines {
				if line == "" {
					sb.WriteString("\n")
					continue
				}
				sb.WriteString(toolResultExpandedStyle.Render(agentContentIndent+line) + "\n")
			}
		}
	}

	resultLine := "  ⎿  Done"
	if doneStats != "" {
		resultLine += " (" + doneStats + ")"
	}
	sb.WriteString(toolResultStyle.Render(resultLine) + "\n")
	return sb.String()
}

func renderAgentResultDetails(data ToolResultData, details toolresult.AgentDetails, mdRenderer *MDRenderer) string {
	if !data.Expanded {
		status, reason, style := compactAgentStatus(data, details)
		if details.Stopped || data.IsError {
			if data.statusInHeading {
				return ""
			}
			if reason != "" {
				status += " · " + reason
			}
			return style.Render("  "+compactFailureReason(status, data.Width)) + "\n"
		}
		if data.statusInHeading && data.AgentPreviewLines <= 0 {
			return ""
		}
		if details.Response != nil {
			return renderAgentResponsePreviewWithMD(*details.Response, data.Width, mdRenderer, data.RenderMarkdown, data.AgentPreviewLines)
		}
		return renderCompactAgentResponseWithMD(data.Content, data.Width, mdRenderer, data.RenderMarkdown, data.AgentPreviewLines)
	}
	status, style := "Finished", toolResultStyle
	if data.IsError || details.Stopped {
		status, style = "Failed", errorStyle
		if details.Stopped {
			status, style = "Stopped", toolResultStyle
		}
		if details.Error != "" && !(details.Stopped && widgets.IsRoutineStopReason(details.Error)) {
			status += " · " + compactFailureReason(details.Error, data.Width)
		}
	}
	if stats := buildDoneStats(details.ToolUses, details.InputTokens+details.OutputTokens, toolresult.FormatDuration(details.Duration), details.Model); stats != "" {
		status += " (" + stats + ")"
	}
	var sb strings.Builder
	width := data.Width
	if width <= 0 {
		width = 80
	}
	sb.WriteString(formatAgentDefinition(parseAgentInput(data.ToolInput), width))
	activity := details.Activity
	const maxActivityLines = 30
	if len(activity) > maxActivityLines {
		sb.WriteString(renderNestedToolBody(fmt.Sprintf("(%d earlier tool calls omitted)", len(activity)-maxActivityLines), data.Width))
		activity = activity[len(activity)-maxActivityLines:]
	}
	sb.WriteString(renderNestedToolBody(strings.Join(activity, "\n"), data.Width))
	response := data.Content
	if data.RenderMarkdown != nil {
		response = strings.TrimSpace(data.RenderMarkdown(response, max(width-4-len(agentContentIndent), minWrapWidth)))
	} else if mdRenderer != nil {
		if md, err := mdRenderer.agentBodyRenderer().Render(response); err == nil {
			response = strings.TrimSpace(md)
		}
	}
	sb.WriteString(renderNestedToolBody(response, data.Width))
	if data.Nested {
		sb.WriteString(style.Render(nestedTrailerPrefix + status))
	} else {
		sb.WriteString(style.Render(fmt.Sprintf("  %s  Agent → %s", toolResultIcon(data.IsError && !details.Stopped), status)))
	}
	sb.WriteString("\n")
	return sb.String()
}

func renderAgentBackgroundStart(taskID string, width int) string {
	return renderGutteredLine(nestedTrailerPrefix, "    ", toolResultStyle, "Started in background · "+taskID, width)
}

func renderAgentLocalBody(body string, width int) string {
	if strings.TrimSpace(body) == "" {
		return ""
	}
	if width <= 0 {
		width = 80
	}
	return renderAgentLocalLines(strings.Split(xansi.Hardwrap(body, max(1, width-2), true), "\n"))
}

func renderAgentLocalLines(lines []string) string {
	var sb strings.Builder
	for _, line := range lines {
		sb.WriteString(toolResultStyle.Render("  "+line) + "\n")
	}
	return sb.String()
}

// renderCompactAgentResponse supports saved results without structured prose.
func renderCompactAgentResponse(response string, width int, mdRenderer *MDRenderer, previewLines int) string {
	return renderCompactAgentResponseWithMD(response, width, mdRenderer, nil, previewLines)
}

func renderCompactAgentResponseWithMD(response string, width int, mdRenderer *MDRenderer, renderMarkdown func(string, int) string, previewLines int) string {
	response = strings.TrimSpace(response)
	// Older details do not retain inspection pointers. Only recognize the paired
	// generated suffix when the transcript filename corroborates the agent ID.
	parts := strings.Split(response, "\n\n")
	if len(parts) >= 3 {
		id, hasID := strings.CutPrefix(parts[len(parts)-2], "AgentID: ")
		path, hasPath := strings.CutPrefix(parts[len(parts)-1], "Transcript: ")
		if hasID && hasPath && id != "" && !strings.ContainsAny(id, " /\\\n\r") && !strings.ContainsAny(path, "\n\r") && strings.HasSuffix(path, "/"+id+".jsonl") {
			response = strings.TrimSpace(strings.Join(parts[:len(parts)-2], "\n\n"))
		}
	}
	return renderAgentResponsePreviewWithMD(response, width, mdRenderer, renderMarkdown, previewLines)
}

// renderAgentResponsePreview budgets only rendered worker prose, not metadata.
func renderAgentResponsePreview(response string, width int, mdRenderer *MDRenderer, previewLines int) string {
	return renderAgentResponsePreviewWithMD(response, width, mdRenderer, nil, previewLines)
}

func renderAgentResponsePreviewWithMD(response string, width int, mdRenderer *MDRenderer, renderMarkdown func(string, int) string, previewLines int) string {
	previewLines = min(max(previewLines, 0), setting.MaxAgentPreviewLines)
	if previewLines == 0 {
		return renderAgentLocalBody("Finished", width)
	}
	if strings.TrimSpace(response) == "" {
		return ""
	}
	if width <= 0 {
		width = 80
	}
	if renderMarkdown != nil {
		response = strings.TrimSpace(xansi.Strip(renderMarkdown(response, max(width-4, minWrapWidth))))
	} else {
		if mdRenderer == nil {
			mdRenderer = NewMDRenderer(width)
		}
		response = strings.TrimSpace(xansi.Strip(renderMarkdownContent(mdRenderer, response)))
	}
	guide := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDisabled)
	branch, end := "", ""
	room := width
	if width >= lipgloss.Width(nestedBodyPrefix)+2 {
		branch, end = guide.Render(nestedBodyPrefix), guide.Render(nestedTrailerPrefix)
		room -= lipgloss.Width(nestedBodyPrefix)
	}
	lines := make([]string, 0, previewLines)
	for line := range strings.SplitSeq(xansi.Wrap(response, room, " "), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, strings.TrimRight(line, " "))
	}
	var out strings.Builder
	if omitted := len(lines) - previewLines; omitted > 0 {
		label := widgets.TruncateText(fmt.Sprintf("… (%d)", omitted), room)
		out.WriteString(branch + toolResultStyle.Render(label) + "\n")
		lines = lines[omitted:]
	}
	for i, line := range lines {
		prefix := branch
		if i == len(lines)-1 {
			prefix = end
		}
		out.WriteString(prefix + toolResultStyle.Render(line) + "\n")
	}
	return out.String()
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
	processLines := lines[:processCount]
	rest := lines[processCount]
	return strings.TrimSpace(strings.Join(processLines, "\n")), strings.TrimSpace(rest)
}

func formatAgentDefinition(agent agentInput, width int) string {
	if !agent.Valid {
		return ""
	}

	var sb strings.Builder
	meta := make([]string, 0, 2)
	if agent.Mode != "" {
		meta = append(meta, fmt.Sprintf("mode=%s", agent.Mode))
	}
	if agent.Background {
		meta = append(meta, "background")
	}
	if len(meta) > 0 {
		sb.WriteString(toolResultStyle.Render(fmt.Sprintf("  ⎿  [%s]", strings.Join(meta, ", "))) + "\n")
	}

	if agent.Prompt != "" {
		prompt := agent.Prompt
		if width > 0 {
			wrapWidth := max(1, width-lipgloss.Width(agentContentIndent)-toolResultExpandedStyle.GetHorizontalFrameSize())
			prompt = WrapProse(prompt, wrapWidth)
		}
		if lines := normalizeDisplayLines(prompt); len(lines) > 0 {
			sb.WriteString(agentLabelStyle.Render("  ⎿  Prompt:") + "\n")
			for _, line := range lines {
				if line == "" {
					sb.WriteString("\n")
					continue
				}
				sb.WriteString(toolResultExpandedStyle.Render(agentContentIndent+line) + "\n")
			}
		}
	}

	return sb.String()
}

func buildDoneStats(toolUses, tokens int, duration, model string) string {
	stats := make([]string, 0, 4)
	if toolUses == 1 {
		stats = append(stats, "1 tool use")
	} else if toolUses > 1 {
		stats = append(stats, fmt.Sprintf("%d tool uses", toolUses))
	}
	if tokens > 0 {
		stats = append(stats, widgets.FormatTokenCount(tokens)+" tokens")
	}
	if duration != "" {
		stats = append(stats, duration)
	}
	if model != "" {
		stats = append(stats, model)
	}
	return strings.Join(stats, " · ")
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

	if idx := strings.Index(content, "Available scripts"); idx != -1 {
		section := content[idx:]
		lines := strings.Split(section, "\n")
		for i := 1; i < len(lines); i++ {
			line := lines[i]
			if strings.HasPrefix(line, "  - ") {
				scriptCount++
			} else if line == "" || !strings.HasPrefix(line, " ") {
				break
			}
		}
	}

	if idx := strings.Index(content, "Reference files"); idx != -1 {
		section := content[idx:]
		lines := strings.Split(section, "\n")
		for i := 1; i < len(lines); i++ {
			line := lines[i]
			if strings.HasPrefix(line, "  - ") {
				refCount++
			} else if line == "" || !strings.HasPrefix(line, " ") {
				break
			}
		}
	}

	return skillName, scriptCount, refCount
}

func extractField(content, prefix, defaultVal string) string {
	idx := strings.Index(content, prefix)
	if idx == -1 {
		return defaultVal
	}
	start := idx + len(prefix)
	end := strings.Index(content[start:], "\n")
	if end == -1 {
		return content[start:]
	}
	return content[start : start+end]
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
		return name + ": " + conciseAgentDescription(desc)
	}
	return name
}

// Strip only explicit repeated name prefixes, not overlapping task wording.
func agentDescription(name, desc string) string {
	name, desc = strings.TrimSpace(name), strings.TrimSpace(desc)
	for name != "" && len(desc) >= len(name) && strings.EqualFold(desc[:len(name)], name) {
		rest := strings.TrimSpace(desc[len(name):])
		if rest == "" {
			return ""
		}
		found := false
		for _, sep := range []string{":", "：", "·"} {
			if after, ok := strings.CutPrefix(rest, sep); ok {
				desc, found = strings.TrimSpace(after), true
				break
			}
		}
		if !found {
			break
		}
	}
	return desc
}

// memberPalette tells group members apart: "To @api" and "From @api" share
// @api's colour, so one exchange reads as a thread.
var memberPalette = []widgets.AdaptiveColor{
	{Dark: "#93C5FD", Light: "#1D4ED8"}, // blue
	{Dark: "#F0ABFC", Light: "#A21CAF"}, // magenta
	{Dark: "#5EEAD4", Light: "#0F766E"}, // teal
	{Dark: "#FCD34D", Light: "#B45309"}, // amber
	{Dark: "#C4B5FD", Light: "#6D28D9"}, // violet
	{Dark: "#67E8F9", Light: "#0E7490"}, // cyan; red is reserved for errors
}

// memberColor is the slot the session gave name; a name it has not placed
// yet (a resume before the roster is read) falls back to a hash.
func memberColor(name string, colors map[string]int) widgets.AdaptiveColor {
	if i, ok := colors[name]; ok {
		return memberPalette[i%len(memberPalette)]
	}
	h := fnv.New32a()
	h.Write([]byte(name))
	return memberPalette[h.Sum32()%uint32(len(memberPalette))]
}

// renderMemberLine draws one message to or from a group member as a single
// line, with the icon and @name in the member's colour.
func renderMemberLine(icon, dir, name, subject string, width int, colors map[string]int, notes ...string) string {
	return renderIdentityMessageLine(icon, dir, "@"+name, subject, width, memberColor(name, colors), notes...)
}

func renderIdentityMessageLine(icon, dir, name, subject string, width int, tone widgets.AdaptiveColor, notes ...string) string {
	if width <= 0 {
		width = 80
	}
	color := lipgloss.NewStyle().Foreground(tone)
	leading := color.Render(icon+" ") + toolCallStyle.Render(dir+" ")
	head := leading + color.Bold(true).Render(messagePreview(name))
	subject = messagePreview(subject)
	headWidth := width
	detail := ""
	for _, note := range notes {
		if note == "" {
			continue
		}
		minHead := lipgloss.Width(head)
		var suffix string
		if detail == "" {
			// Keep the primary note even if the name needs shortening.
			suffix = " · " + note
			minHead = min(minHead, lipgloss.Width(leading)+2)
		} else {
			// A qualifier belongs to the same receipt. Drop it before hiding
			// the recipient or leaving only a sliver of the subject.
			suffix = " (" + note + ")"
			if subject != "" {
				minHead += 2 + min(8, lipgloss.Width(subject))
			}
		}
		if headWidth-lipgloss.Width(suffix) < minHead {
			break
		}
		detail += toolResultStyle.Render(suffix)
		headWidth -= lipgloss.Width(suffix)
	}
	room := headWidth - lipgloss.Width(head) - 2 // colon and space
	if subject == "" || room < 2 {
		return widgets.TruncateText(head, headWidth) + detail
	}
	return head + toolCallStyle.Render(": "+widgets.TruncateText(subject, room)) + detail
}

func conciseAgentDescription(desc string) string {
	return strings.Join(strings.Fields(desc), " ")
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

type agentInput struct {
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
		kept[i] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(kept, " ")
}

func extractToolArgs(input string) string {
	var params map[string]any
	if err := json.Unmarshal([]byte(input), &params); err != nil {
		return ""
	}

	if fp, ok := params["file_path"].(string); ok {
		return fp
	}
	if c, ok := params["command"].(string); ok {
		return c
	}
	if p, ok := params["pattern"].(string); ok {
		return p
	}
	if p, ok := params["path"].(string); ok {
		return p
	}
	if u, ok := params["url"].(string); ok {
		return u
	}
	if s, ok := params["skill"].(string); ok {
		return s
	}
	if qs, ok := params["questions"].([]any); ok {
		count := len(qs)
		if count == 1 {
			return "1 question"
		}
		return fmt.Sprintf("%d questions", count)
	}

	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := params[k].(string); ok {
			return s
		}
	}
	return ""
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
	case tool.ToolWebFetch:
		return toolresult.FormatSize(int64(len(content)))
	case "Write", "Edit":
		return extractTrailingParenContent(content, "completed")
	case tool.ToolSendMessage:
		// The first clause is the outcome, e.g. "Sent · reading now".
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

func renderToolLine(label string, width int) string {
	return renderToolLineWithIcon(label, width, "●")
}

func renderToolLineWithIcon(label string, width int, iconText string) string {
	icon := toolIconCell(toolCallStyle, iconText)
	return lipgloss.JoinHorizontal(lipgloss.Top, icon, toolCallStyle.Render(truncateToolLabel(label, width)))
}

func renderAgentToolLine(label string, width int, iconText string, color string) string {
	return renderAgentHeading(label, width, iconText, agentColor(color))
}

func renderAgentHeading(label string, width int, iconText string, color widgets.AdaptiveColor) string {
	style := toolCallStyle.Foreground(color)
	icon := style.Width(widgets.ToolIconWidth).Render(iconText)
	name, desc, hasDesc := strings.Cut(label, ": ")
	text := style.Render(name)
	if hasDesc {
		text += toolResultStyle.Render(": " + desc)
	}
	if width > 0 {
		room := max(1, width-widgets.ToolIconWidth)
		if hasDesc {
			text = WrapProse(text, room)
		} else {
			text = xansi.Hardwrap(text, room, true)
		}
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, icon, text)
}

func agentColor(color string) widgets.AdaptiveColor {
	switch strings.ToLower(strings.TrimSpace(color)) {
	case "blue":
		return widgets.CurrentTheme.Primary
	case "yellow":
		return widgets.CurrentTheme.Warning
	case "gray", "grey":
		return widgets.CurrentTheme.Muted
	case "accent":
		return widgets.CurrentTheme.Accent
	case "ai":
		return widgets.CurrentTheme.AI
	case "green", "":
		return widgets.CurrentTheme.Success
	default:
		if strings.HasPrefix(color, "#") {
			return widgets.AdaptiveColor{Dark: color, Light: color}
		}
		return widgets.CurrentTheme.Success
	}
}

// configuredAgentColor returns the color set for this agent's name in its
// configuration (a name like "blue" or a "#rrggbb" hex), or "" when none is
// set. It is later resolved to a theme color by agentColor.
func configuredAgentColor(agent agentInput, colors map[string]string) string {
	if len(colors) == 0 {
		return ""
	}
	return colors[strings.ToLower(agent.Name)]
}

func truncateToolLabel(label string, width int) string {
	return widgets.TruncateText(label, maxToolLabelWidth(width))
}

func maxToolLabelWidth(width int) int {
	if width <= 0 {
		return 80
	}
	maxWidth := min(width, max(width*80/100, 50))
	return max(1, maxWidth-widgets.ToolIconWidth)
}
