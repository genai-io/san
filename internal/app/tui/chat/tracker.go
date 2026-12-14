package chat

import (
	"strings"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/tui-go"
)

// Tracker renders San's canonical Bubble Tea task & background-worker footer
// (≣ Tasks, Plan/Background workers grouping, live breathing dot, agent
// identity colors, live worker activity & elapsed time, and /tasks history)
// above the composer. Renders zero lines when idle so the Dock collapses.
type Tracker struct {
	tui.Cache
	params   oldchat.TrackerListParams
	frame    int
	hasLines bool
}

func NewTracker() *Tracker { return &Tracker{} }

// SetParams updates the live tracker state from Host and invalidates cache.
func (t *Tracker) SetParams(params oldchat.TrackerListParams) {
	t.params = params
	t.Invalidate()
}

func (t *Tracker) HasItems() bool { return t.hasLines || len(t.params.Items) > 0 }

func (t *Tracker) Tick() {
	if len(t.params.Items) == 0 {
		return
	}
	t.frame++
	t.Invalidate()
}

func (t *Tracker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return t.Cache.Render(ctx, width, func(cols int) []string {
		if len(t.params.Items) == 0 {
			t.hasLines = false
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)

		p := t.params
		p.Width = cols
		p.Frame = t.frame
		rendered, _ := oldchat.RenderTrackerList(p)
		rendered = strings.TrimRight(rendered, "\n")
		if rendered == "" {
			t.hasLines = false
			return []string{}
		}
		t.hasLines = true
		return strings.Split(rendered, "\n")
	})
}
