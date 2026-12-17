package chat

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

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
	return strings.Join(strings.Fields(s), " ")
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

func fitQueueHint(extra, maxW int) string {
	candidates := []string{"↑ edit · Ctrl+U clear", "↑ edit"}
	if extra > 0 {
		more := fmt.Sprintf("+%d more queued", extra)
		candidates = []string{
			more + " · ↑ edit · Ctrl+U clear",
			more + " · ↑ edit",
			more,
		}
	}
	for _, c := range candidates {
		if ansi.Width(c) <= maxW {
			return c
		}
	}
	return ""
}

func (q *QueuePreview) renderCompactRows(th *theme.Theme, cols, maxRows int) []string {
	avail := max(1, cols-1)
	visible := min(len(q.items), max(1, maxRows))
	prefix := th.Style().Fg(th.Warning).Bold().Render(userPromptGlyph)
	bodyW := avail - ansi.Width(userPromptGlyph)
	if bodyW <= 0 {
		rows := make([]string, visible)
		cell := ansi.Truncate(prefix, avail, "")
		for i := range visible {
			rows[i] = cell
		}
		return rows
	}

	const (
		minPrompt = 12
		minGap    = 2
	)
	hint := fitQueueHint(len(q.items)-visible, bodyW-minPrompt-minGap)
	hintW := ansi.Width(hint)

	rows := make([]string, visible)
	for i := range visible {
		if i == visible-1 && hintW > 0 {
			snippet := ansi.Truncate(q.items[i], bodyW-minGap-hintW, "…")
			gap := bodyW - ansi.Width(snippet) - hintW
			rows[i] = prefix + th.Fg(th.Muted, snippet) + strings.Repeat(" ", gap) + th.Fg(th.Dim, hint)
			continue
		}
		rows[i] = prefix + th.Fg(th.Muted, ansi.Truncate(q.items[i], bodyW, "…"))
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
