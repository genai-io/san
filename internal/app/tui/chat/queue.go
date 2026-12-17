package chat

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// QueuePreview renders pending user prompts queued while a turn is streaming.
//
// In its calm default state (selectIdx < 0), it renders as a single compact
// prompt row anchored above Tasks/Wait (so Tasks never jumps vertically when
// prompts are queued or drained). Its position above the composer conveys
// queued status without a separate label or background fill. When the user
// presses ↑ to navigate the queue (selectIdx >= 0), it expands cleanly to show
// selectable queued prompts.
type QueuePreview struct {
	tui.Node
	items     []string
	selectIdx int
}

func NewQueuePreview() *QueuePreview { return &QueuePreview{selectIdx: -1} }

func (q *QueuePreview) Visible() bool { return len(q.items) > 0 }

func (q *QueuePreview) SetItems(prompts []string) {
	cleaned := make([]string, len(prompts))
	for i, p := range prompts {
		cleaned[i] = sanitizeQueueSnippet(p)
	}
	q.items = cleaned
	if q.selectIdx >= len(cleaned) {
		q.selectIdx = -1
	}
	q.Changed()
}

func (q *QueuePreview) SetSelectIdx(idx int) {
	if idx < -1 || idx >= len(q.items) {
		idx = -1
	}
	if q.selectIdx == idx {
		return
	}
	q.selectIdx = idx
	q.Changed()
}

func sanitizeQueueSnippet(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ").Replace(s)
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func (q *QueuePreview) Render(ctx tui.RenderContext, width int) []string {
	return q.Cache(ctx, width, func(cols int) []string {
		if len(q.items) == 0 {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		if q.selectIdx >= 0 && q.selectIdx < len(q.items) {
			return q.renderExpanded(th, cols)
		}
		maxRows := 3
		if ctx.Viewport.Height > 0 && ctx.Viewport.Height <= 18 {
			maxRows = 1
		}
		return q.renderCompactRows(th, cols, maxRows)
	})
}

func (q *QueuePreview) renderCompactRows(th *theme.Theme, cols, maxRows int) []string {
	avail := max(1, cols-1)
	visible := min(len(q.items), max(1, maxRows))
	extra := len(q.items) - visible

	var hintCandidates []string
	if extra > 0 {
		more := fmt.Sprintf("+%d more queued", extra)
		hintCandidates = []string{
			more + " · ↑ edit · Ctrl+U clear",
			more + " · ↑ edit",
			more,
		}
	} else {
		hintCandidates = []string{
			"↑ edit · Ctrl+U clear",
			"↑ edit",
		}
	}

	const (
		minPrompt = 12
		minGap    = 2
	)
	prefix := th.Style().Fg(th.Warning).Bold().Render(userPromptGlyph)
	prefixW := ansi.Width(userPromptGlyph)
	if avail <= prefixW {
		out := make([]string, visible)
		for i := range visible {
			out[i] = ansi.Truncate(prefix, avail, "")
		}
		return out
	}

	hintText := ""
	for _, cand := range hintCandidates {
		if prefixW+minPrompt+minGap+ansi.Width(cand) <= avail {
			hintText = cand
			break
		}
	}
	hintW := ansi.Width(hintText)

	rows := make([]string, visible)
	for i := range visible {
		isLast := i == visible-1
		promptRoom := avail - prefixW
		if isLast && hintW > 0 {
			promptRoom -= minGap + hintW
		}
		promptRoom = max(1, promptRoom)

		snippet := ansi.Truncate(q.items[i], promptRoom, "…")
		var b strings.Builder
		b.WriteString(prefix)
		b.WriteString(th.Fg(th.Muted, snippet))
		if isLast && hintW > 0 {
			gap := max(minGap, avail-prefixW-ansi.Width(snippet)-hintW)
			b.WriteString(strings.Repeat(" ", gap))
			b.WriteString(th.Fg(th.Dim, hintText))
		}
		rows[i] = b.String()
	}
	return rows
}

func (q *QueuePreview) renderExpanded(th *theme.Theme, cols int) []string {
	avail := max(1, cols-1)
	const maxVisible = 4
	start := 0
	if q.selectIdx >= maxVisible {
		start = q.selectIdx - maxVisible + 1
	}
	end := min(len(q.items), start+maxVisible)

	rows := make([]string, 0, end-start+1)

	header := th.Style().Fg(th.Warning).Bold().Render(userPromptGlyph) +
		th.Fg(th.Dim, "↑/↓ select · Enter edit · Ctrl+U clear")
	rows = append(rows, ansi.Truncate(header, avail, "…"))

	for i := start; i < end; i++ {
		num := fmt.Sprintf("%d. ", i+1)
		textRoom := max(1, avail-2-len(num))
		snippet := ansi.Truncate(q.items[i], textRoom, "…")
		if i == q.selectIdx {
			row := th.Style().Fg(th.Warning).Bold().Render("▎") + " " +
				th.Fg(th.Muted, num) +
				th.Style().Fg(th.TextBright).Bold().Render(snippet)
			rows = append(rows, row)
		} else {
			rows = append(rows, "  "+th.Fg(th.Dim, num)+th.Fg(th.Muted, snippet))
		}
	}
	return rows
}
