package chat

import (
	"strings"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/tui-go"
)

// QueuePreview renders pending user prompts queued while a turn is streaming,
// using San's exact dim "❭" shadow-prompt formatting via oldchat.RenderQueuePreview.
type QueuePreview struct {
	tui.Cache
	items []oldchat.QueuePreviewItem
}

func NewQueuePreview() *QueuePreview { return &QueuePreview{} }

func (q *QueuePreview) Visible() bool { return len(q.items) > 0 }

func (q *QueuePreview) SetItems(prompts []string) {
	items := make([]oldchat.QueuePreviewItem, len(prompts))
	for i, p := range prompts {
		items[i] = oldchat.QueuePreviewItem{Content: p}
	}
	q.items = items
	q.Invalidate()
}

func (q *QueuePreview) Render(ctx tui.RenderContext, width int) tui.Lines {
	return q.Cache.Render(ctx, width, func(cols int) []string {
		if len(q.items) == 0 {
			return []string{}
		}
		syncWidgetsTheme(ctx.ThemeOrDefault())
		rendered := strings.TrimRight(oldchat.RenderQueuePreview(q.items, -1, cols), "\n")
		if rendered == "" {
			return []string{}
		}
		return strings.Split(rendered, "\n")
	})
}
