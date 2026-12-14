package chat

import (
	"fmt"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// TrackerItem is a single task/to-do row rendered in the dock Tracker.
type TrackerItem struct {
	Label   string
	Running bool
	Done    bool
}

// Tracker renders active tasks and agent to-dos above the composer.
// Renders zero lines when empty so the Dock naturally collapses.
type Tracker struct {
	tui.Cache
	items []TrackerItem
	frame int
}

func NewTracker() *Tracker { return &Tracker{} }

func (t *Tracker) SetItems(items []TrackerItem) {
	t.items = items
	t.Invalidate()
}

func (t *Tracker) HasItems() bool { return len(t.items) > 0 }

func (t *Tracker) Tick() {
	if len(t.items) == 0 {
		return
	}
	t.frame++
	t.Invalidate()
}

func (t *Tracker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return t.Cache.Render(ctx, width, func(cols int) []string {
		if len(t.items) == 0 {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)
		limit := min(len(t.items), 5)
		out := make([]string, 0, limit+1)
		for _, it := range t.items[:limit] {
			var icon string
			var label string
			switch {
			case it.Done:
				icon = th.Fg(th.Success, "●")
				label = th.Fg(th.Dim, it.Label)
			case it.Running:
				icon = widgets.LiveTaskDot(t.frame)
				label = th.Fg(th.Text, it.Label)
			default:
				icon = th.Fg(th.Dim, "○")
				label = th.Fg(th.Muted, it.Label)
			}
			out = append(out, ansi.Truncate("  "+icon+" "+label, cols, "…"))
		}
		if len(t.items) > limit {
			out = append(out, th.Fg(th.Dim, fmt.Sprintf("  … +%d more tasks (/tasks)", len(t.items)-limit)))
		}
		return out
	})
}
