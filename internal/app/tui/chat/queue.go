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
// SurfaceBg pill anchored above Tasks/Wait (so Tasks never jumps vertically
// when prompts are queued or drained). When the user presses ↑ to navigate the
// queue (selectIdx >= 0), it expands cleanly to show selectable queued prompts.
type QueuePreview struct {
	tui.Cache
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
	q.Invalidate()
}

func (q *QueuePreview) SetSelectIdx(idx int) {
	if idx < -1 || idx >= len(q.items) {
		idx = -1
	}
	if q.selectIdx == idx {
		return
	}
	q.selectIdx = idx
	q.Invalidate()
}

func sanitizeQueueSnippet(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ").Replace(s)
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func (q *QueuePreview) Render(ctx tui.RenderContext, width int) tui.Lines {
	return q.Cache.Render(ctx, width, func(cols int) []string {
		if len(q.items) == 0 {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		if q.selectIdx >= 0 && q.selectIdx < len(q.items) {
			return q.renderExpanded(th, cols)
		}
		return []string{q.renderCompactPill(th, cols)}
	})
}

func (q *QueuePreview) renderCompactPill(th *theme.Theme, cols int) string {
	gutter := ""
	pillW := max(1, cols-1)
	if cols >= 32 {
		// Symmetric 1-col inset on both left and right inside the cols-1 rules,
		// matching ≣ Tasks and StatusBar on one vertical Swiss grid.
		gutter = " "
		pillW = max(1, cols-3)
	}
	bg := th.SurfaceBg
	bgStyle := th.Style().Bg(bg)

	// Build responsive right-aligned hint: drop secondary hints on narrow widths
	// while preserving "+N more queued" whenever multiple prompts are waiting.
	extra := len(q.items) - 1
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
		padL      = 1
		padR      = 1
		minPrompt = 12
		minGap    = 2
	)
	prefixW := ansi.Width("↳ Queued · ")
	hintText := ""
	for _, cand := range hintCandidates {
		if padL+prefixW+minPrompt+minGap+ansi.Width(cand)+padR <= pillW {
			hintText = cand
			break
		}
	}

	hintW := ansi.Width(hintText)
	promptRoom := pillW - padL - prefixW - padR
	if hintW > 0 {
		promptRoom -= minGap + hintW
	}
	if promptRoom < 4 {
		// Ultra-narrow terminal fallback without the "Queued · " label.
		prefixW = ansi.Width("↳ ")
		promptRoom = max(1, pillW-padL-prefixW-padR)
		snippet := ansi.Truncate(q.items[0], promptRoom, "…")
		used := padL + prefixW + ansi.Width(snippet)
		return gutter +
			bgStyle.Render(" ") +
			th.Style().Fg(th.Accent).Bg(bg).Render("↳ ") +
			th.Style().Fg(th.Text).Bg(bg).Render(snippet) +
			bgStyle.Render(strings.Repeat(" ", max(0, pillW-used)))
	}

	snippet := ansi.Truncate(q.items[0], promptRoom, "…")
	snippetW := ansi.Width(snippet)
	used := padL + prefixW + snippetW + hintW + padR
	gap := max(minGap, pillW-used+minGap)
	if hintW == 0 {
		gap = max(0, pillW-padL-prefixW-snippetW)
	}

	var b strings.Builder
	b.WriteString(gutter)
	b.WriteString(bgStyle.Render(" "))
	b.WriteString(th.Style().Fg(th.Accent).Bg(bg).Render("↳ "))
	b.WriteString(th.Style().Fg(th.Muted).Bg(bg).Bold().Render("Queued"))
	b.WriteString(th.Style().Fg(th.Dim).Bg(bg).Render(" · "))
	b.WriteString(th.Style().Fg(th.Text).Bg(bg).Render(snippet))
	if hintW > 0 {
		b.WriteString(bgStyle.Render(strings.Repeat(" ", max(minGap, pillW-padL-prefixW-snippetW-hintW-padR))))
		b.WriteString(th.Style().Fg(th.Dim).Bg(bg).Render(hintText))
		b.WriteString(bgStyle.Render(" "))
	} else if gap > 0 {
		b.WriteString(bgStyle.Render(strings.Repeat(" ", gap)))
	}
	return b.String()
}

func (q *QueuePreview) renderExpanded(th *theme.Theme, cols int) []string {
	gutter := ""
	innerW := max(1, cols-1)
	if cols >= 32 {
		gutter = " "
		innerW = max(1, cols-3)
	}
	const maxVisible = 4
	start := 0
	if q.selectIdx >= maxVisible {
		start = q.selectIdx - maxVisible + 1
	}
	end := min(len(q.items), start+maxVisible)

	bg := th.SurfaceBg
	bgStyle := th.Style().Bg(bg)
	rows := make([]string, 0, end-start+1)

	header := gutter + th.Fg(th.Accent, "↳ ") + th.Style().Fg(th.Muted).Bold().Render("Queued") +
		th.Fg(th.Dim, " · ↑/↓ select · Enter edit · Ctrl+U clear")
	rows = append(rows, ansi.Truncate(header, max(1, cols-2), "…"))

	for i := start; i < end; i++ {
		num := fmt.Sprintf("%d. ", i+1)
		textRoom := max(1, innerW-3-len(num)-1)
		snippet := ansi.Truncate(q.items[i], textRoom, "…")
		if i == q.selectIdx {
			used := 3 + len(num) + ansi.Width(snippet)
			row := gutter +
				bgStyle.Render(" ") +
				th.Style().Fg(th.Focus).Bg(bg).Bold().Render("▎") +
				bgStyle.Render(" ") +
				th.Style().Fg(th.Muted).Bg(bg).Render(num) +
				th.Style().Fg(th.TextBright).Bg(bg).Bold().Render(snippet) +
				bgStyle.Render(strings.Repeat(" ", max(0, innerW-used)))
			rows = append(rows, row)
		} else {
			rows = append(rows, gutter+"   "+th.Fg(th.Dim, num)+th.Fg(th.Muted, snippet))
		}
	}
	return rows
}
