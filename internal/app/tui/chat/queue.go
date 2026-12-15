package chat

import (
	"fmt"
	"strings"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// QueuePreview renders pending user prompts queued while a turn is streaming,
// using San's exact dim "❭" shadow-prompt formatting via oldchat.RenderQueuePreview,
// supporting in-place selection highlighting and compact overflow on short terminals.
type QueuePreview struct {
	tui.Cache
	items     []oldchat.QueuePreviewItem
	selectIdx int
}

func NewQueuePreview() *QueuePreview { return &QueuePreview{selectIdx: -1} }

func (q *QueuePreview) Visible() bool { return len(q.items) > 0 }

func (q *QueuePreview) SetItems(prompts []string) {
	items := make([]oldchat.QueuePreviewItem, len(prompts))
	for i, p := range prompts {
		items[i] = oldchat.QueuePreviewItem{Content: p}
	}
	q.items = items
	if q.selectIdx >= len(items) {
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

func (q *QueuePreview) Render(ctx tui.RenderContext, width int) tui.Lines {
	return q.Cache.Render(ctx, width, func(cols int) []string {
		if len(q.items) == 0 {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)
		// On short viewports collapse multi-item queues to the head + "+N more"
		// (matching tuilegacy/view.go:686-695).
		items := q.items
		selectIdx := q.selectIdx
		overflow := 0
		if ctx.Viewport.Height > 0 && ctx.Viewport.Height < 22 && len(items) > 1 && selectIdx < 1 {
			overflow = len(items) - 1
			items = items[:1]
		}
		rendered := strings.TrimRight(oldchat.RenderQueuePreview(items, selectIdx, cols), "\n")
		if rendered == "" {
			return []string{}
		}
		rows := strings.Split(rendered, "\n")
		if overflow > 0 {
			more := fmt.Sprintf("+%d more queued (Ctrl+U clear)", overflow)
			more = ansi.Truncate(more, max(1, cols-3), "…")
			rows = append(rows, "  "+th.Fg(th.Dim, more))
		}
		return rows
	})
}
