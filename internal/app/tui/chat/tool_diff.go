package chat

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	xansi "github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

const diffTabReplacement = "    "

type diffPalette struct {
	lineNo        theme.Color
	context       theme.Color
	notice        theme.Color
	removedFg     theme.Color
	removedBg     theme.Color
	removedStrong theme.Color
	addedFg       theme.Color
	addedBg       theme.Color
	addedStrong   theme.Color
}

func newDiffPalette(th *theme.Theme) diffPalette {
	return diffPalette{
		lineNo:        textDisabledColor(th),
		context:       th.Dim,
		notice:        th.Muted,
		removedFg:     th.Error,
		removedBg:     adaptiveHex(th, "#2E1D26", "#FFF0F0"),
		removedStrong: adaptiveHex(th, "#5E2A2A", "#FCB5B5"),
		addedFg:       th.Success,
		addedBg:       adaptiveHex(th, "#14291F", "#EEF9F0"),
		addedStrong:   adaptiveHex(th, "#2F5D3E", "#A7F3D0"),
	}
}

type runeSpan struct {
	from, to int
}

// renderFileDiffLines renders parsed unified-diff lines with a dim line-number
// gutter, -/+ markers, full-width row tints, and word-level emphasis on paired
// edits. maxVisible == 0 disables capping.
func renderFileDiffLines(th *theme.Theme, lines []perm.DiffLine, width, maxVisible int) ([]string, int) {
	if len(lines) == 0 {
		return nil, 0
	}
	width = max(width, 2)
	indent := ansi.Truncate("  ", max(0, width-2), "")
	rowWidth := width - ansi.Width(indent)
	gutterWidth := diffGutterWidth(lines)
	emphasis := computeDiffEmphasis(lines)
	pal := newDiffPalette(th)

	noticeStyle := th.Style().Fg(pal.notice).Italic()
	removedStyle := th.Style().Fg(pal.removedFg).Bg(pal.removedBg)
	removedStrong := th.Style().Fg(pal.removedFg).Bg(pal.removedStrong)
	addedStyle := th.Style().Fg(pal.addedFg).Bg(pal.addedBg)
	addedStrong := th.Style().Fg(pal.addedFg).Bg(pal.addedStrong)

	var out []string
	rendered, hunksSeen, hidden := 0, 0, 0
	for i, line := range lines {
		if line.Type == perm.DiffLineNoNewline {
			continue
		}
		if line.Type == perm.DiffLineHunk {
			hunksSeen++
			if hunksSeen > 1 && (maxVisible <= 0 || rendered < maxVisible) {
				out = append(out, indent+noticeStyle.Render("⋯"))
			}
			continue
		}
		if maxVisible > 0 && rendered >= maxVisible {
			hidden++
			continue
		}
		rendered++

		switch line.Type {
		case perm.DiffLineMetadata:
			for seg := range strings.SplitSeq(xansi.Hardwrap(diffDisplayText(line.Content), rowWidth, true), "\n") {
				out = append(out, indent+noticeStyle.Render(seg))
			}
		case perm.DiffLineRemoved:
			prefix := fmt.Sprintf("%*d - ", gutterWidth, line.OldLineNo)
			for _, r := range renderDiffRowLines(prefix, line.Content, emphasis[i], removedStyle, removedStrong, rowWidth) {
				out = append(out, indent+r)
			}
		case perm.DiffLineAdded:
			prefix := fmt.Sprintf("%*d + ", gutterWidth, line.NewLineNo)
			for _, r := range renderDiffRowLines(prefix, line.Content, emphasis[i], addedStyle, addedStrong, rowWidth) {
				out = append(out, indent+r)
			}
		default:
			no := line.NewLineNo
			if no == 0 {
				no = line.OldLineNo
			}
			prefix := ansi.Truncate(fmt.Sprintf("%*d   ", gutterWidth, no), max(0, rowWidth-2), "")
			for j, text := range strings.Split(xansi.Hardwrap(diffDisplayText(line.Content), max(1, rowWidth-len(prefix)), true), "\n") {
				gutter := prefix
				if j > 0 {
					gutter = strings.Repeat(" ", len(prefix))
				}
				out = append(out, indent+th.Fg(pal.lineNo, gutter)+th.Fg(pal.context, text))
			}
		}
	}
	return out, hidden
}

func diffGutterWidth(lines []perm.DiffLine) int {
	maxNo := 0
	for _, line := range lines {
		maxNo = max(maxNo, line.OldLineNo, line.NewLineNo)
	}
	return max(len(strconv.Itoa(maxNo)), 4)
}

func computeDiffEmphasis(lines []perm.DiffLine) map[int]runeSpan {
	emphasis := map[int]runeSpan{}
	i := 0
	for i < len(lines) {
		if lines[i].Type != perm.DiffLineRemoved {
			i++
			continue
		}
		removedStart := i
		for i < len(lines) && lines[i].Type == perm.DiffLineRemoved {
			i++
		}
		removedEnd := i
		if i < len(lines) && lines[i].Type == perm.DiffLineNoNewline {
			i++
		}
		addedStart := i
		for i < len(lines) && lines[i].Type == perm.DiffLineAdded {
			i++
		}
		pairs := min(removedEnd-removedStart, i-addedStart)
		for k := range pairs {
			oldSpan, newSpan, ok := changedSpan(sanitizeDiffSource(lines[removedStart+k].Content), sanitizeDiffSource(lines[addedStart+k].Content))
			if ok {
				emphasis[removedStart+k] = oldSpan
				emphasis[addedStart+k] = newSpan
			}
		}
	}
	return emphasis
}

func changedSpan(oldLine, newLine string) (oldSpan, newSpan runeSpan, ok bool) {
	oldRunes, newRunes := []rune(oldLine), []rune(newLine)
	prefix := 0
	for prefix < len(oldRunes) && prefix < len(newRunes) && oldRunes[prefix] == newRunes[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldRunes)-prefix && suffix < len(newRunes)-prefix &&
		oldRunes[len(oldRunes)-1-suffix] == newRunes[len(newRunes)-1-suffix] {
		suffix++
	}
	longer := max(len(oldRunes), len(newRunes))
	if longer == 0 || (prefix+suffix)*3 < longer {
		return runeSpan{}, runeSpan{}, false
	}
	return runeSpan{from: prefix, to: len(oldRunes) - suffix}, runeSpan{from: prefix, to: len(newRunes) - suffix}, true
}

func renderDiffRowLines(prefix, content string, emphasis runeSpan, base, strong theme.Style, rowWidth int) []string {
	prefix = ansi.Truncate(prefix, max(0, rowWidth-2), "")
	clean := sanitizeDiffSource(content)
	span := runeSpan{}
	if emphasis.to > emphasis.from {
		span = expandSpan(clean, emphasis)
	}
	segments := strings.Split(xansi.Hardwrap(diffDisplayText(clean), max(1, rowWidth-len(prefix)), true), "\n")
	out := make([]string, 0, len(segments))
	offset := 0
	for i, seg := range segments {
		gutter := prefix
		if i > 0 {
			gutter = strings.Repeat(" ", len(prefix))
		}
		var b strings.Builder
		b.WriteString(base.Render(gutter))
		runes := []rune(seg)
		from := max(0, min(len(runes), span.from-offset))
		to := max(0, min(len(runes), span.to-offset))
		if to > from {
			b.WriteString(base.Render(string(runes[:from])))
			b.WriteString(strong.Render(string(runes[from:to])))
			b.WriteString(base.Render(string(runes[to:])))
		} else {
			b.WriteString(base.Render(seg))
		}
		if pad := rowWidth - len(prefix) - ansi.Width(seg); pad > 0 {
			b.WriteString(base.Render(strings.Repeat(" ", pad)))
		}
		out = append(out, b.String())
		offset += len(runes)
	}
	return out
}

func sanitizeDiffSource(s string) string {
	return visibleLine(ansi.Strip(s))
}

func diffDisplayText(s string) string {
	return strings.ReplaceAll(sanitizeDiffSource(s), "\t", diffTabReplacement)
}

func expandSpan(content string, span runeSpan) runeSpan {
	runes := []rune(content)
	expandedAt := func(pos int) int {
		expanded := pos
		for _, r := range runes[:pos] {
			if r == '\t' {
				expanded += len(diffTabReplacement) - 1
			}
		}
		return expanded
	}
	return runeSpan{from: expandedAt(span.from), to: expandedAt(span.to)}
}

func fileChangeSummary(th *theme.Theme, details toolresult.FileChangeDetails) string {
	if details.IsNewFile {
		lines := formatLineCountValue(details.AddedLines)
		if details.AddedLines > 0 {
			lines = th.Fg(th.Success, "+"+lines)
		}
		return "new file · " + lines
	}
	var counts []string
	if details.AddedLines > 0 {
		counts = append(counts, th.Fg(th.Success, fmt.Sprintf("+%d", details.AddedLines)))
	}
	if details.RemovedLines > 0 {
		counts = append(counts, th.Fg(th.Error, fmt.Sprintf("-%d", details.RemovedLines)))
	}
	if len(counts) == 0 {
		return "no changes"
	}
	return strings.Join(counts, " ")
}

func renderNestedFileChangeResultLines(th *theme.Theme, data ToolResultData, width int) []string {
	if width <= 0 {
		width = 80
	}
	if data.IsError {
		var rows []string
		rows = append(rows, renderFileChangeInputPreview(th, data.ToolInput, data.Content, width)...)
		rows = append(rows, renderNestedFailureLines(th, data, width)...)
		return rows
	}
	if details, ok := data.Details.(toolresult.FileChangeDetails); ok {
		var rows []string
		if !data.CollapseDiff {
			diffLines, _ := renderFileDiffLines(th, perm.ParseUnifiedDiff(details.UnifiedDiff), width, 0)
			rows = append(rows, diffLines...)
			if details.TruncatedDiffLines > 0 {
				footer := "… " + formatLineCountValue(details.TruncatedDiffLines) + " omitted from diff preview"
				inset := strings.Repeat(" ", min(2, max(0, width-2)))
				omitStyle := th.Style().Fg(th.Muted).Italic()
				for line := range strings.SplitSeq(xansi.Wrap(footer, max(1, width-len(inset)), ""), "\n") {
					rows = append(rows, omitStyle.Render(inset+line))
				}
			}
		}
		if !data.statusInHeading {
			rows = append(rows, renderNestedTrailerLine(th, fileChangeSummary(th, details), th.Dim))
		}
		return rows
	}
	return []string{renderNestedTrailerLine(th, extractTrailingParenContent(data.Content, "completed"), th.Dim)}
}

func renderFileChangeInputPreview(th *theme.Theme, input, diagnostic string, width int) []string {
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
		return nil
	}
	oldStr, newStr := params.OldString, params.NewString
	if oldStr == "" && newStr == "" {
		oldStr, newStr = params.OldText, params.NewText
	}
	if oldStr == "" && newStr == "" && len(params.Edits) > 0 {
		idx := editIndexFromDiagnostic(diagnostic)
		if idx < 0 || idx >= len(params.Edits) {
			idx = 0
		}
		edit := params.Edits[idx]
		oldStr, newStr = edit.OldString, edit.NewString
		if oldStr == "" && newStr == "" {
			oldStr, newStr = edit.OldText, edit.NewText
		}
	}
	if newStr == "" && params.Content != "" {
		newStr = params.Content
	}
	if width-2 <= ansi.Width("+ ") {
		return nil
	}
	dimStyle := th.Style().Fg(th.Dim)
	var rows []string
	for _, preview := range []struct{ marker, text string }{{"-", oldStr}, {"+", newStr}} {
		if preview.text == "" {
			continue
		}
		prefix := "  " + preview.marker + " "
		for line := range strings.SplitSeq(preview.text, "\n") {
			rows = append(rows, renderGutteredLines(prefix, prefix, dimStyle, visibleLine(line), width)...)
		}
	}
	return rows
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
	idx, err := strconv.Atoi(diagnostic[start : start+end])
	if err != nil {
		return -1
	}
	return idx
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
