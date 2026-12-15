package chat

import (
	"strings"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// Tracker renders San's canonical Bubble Tea task & background-worker footer
// (≣ Tasks, Plan/Background workers grouping, live breathing dot, agent
// identity colors, live worker activity & elapsed time, and /tasks history)
// above the composer. Renders zero lines when idle so the Dock collapses.
type Tracker struct {
	tui.Cache
	params          oldchat.TrackerListParams
	frame           int
	visible         bool
	composerHistory string
	inlineStatus    func(th *theme.Theme, maxW int) string
}

func NewTracker() *Tracker { return &Tracker{} }

// SetInlineStatus attaches a provider for a flush-right status badge rendered on
// the "≣ Tasks" header row (used to fold explicit WaitIndicator phases like
// "✦ Drafting command… · 1.5s" into the task header without extra stacked rows).
func (t *Tracker) SetInlineStatus(fn func(th *theme.Theme, maxW int) string) {
	t.inlineStatus = fn
	t.Invalidate()
}

// SetParams updates the live tracker state from Host and invalidates cache.
func (t *Tracker) SetParams(params oldchat.TrackerListParams) {
	t.params = params
	t.visible = oldchat.TrackerHasVisibleRows(params)
	if !t.visible && len(params.Items) > 0 {
		_, t.composerHistory = oldchat.RenderTrackerList(params)
	} else {
		t.composerHistory = ""
	}
	t.Invalidate()
}

// Visible reports whether the tracker currently has visible rows to render.
func (t *Tracker) Visible() bool { return t.visible }

// ComposerHistory returns the collapsed task history summary (e.g. "1 failed")
// that should appear right-aligned above the composer when no tracker rows are shown.
func (t *Tracker) ComposerHistory() string { return t.composerHistory }

func (t *Tracker) Tick() {
	if !t.visible {
		return
	}
	t.frame++
	t.Invalidate()
}

func (t *Tracker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return t.Cache.Render(ctx, width, func(cols int) []string {
		if !t.visible {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)

		inset := 0
		if cols >= 32 {
			inset = 1
		}
		rightEdge := max(1, cols-1-inset)

		p := t.params
		// Pass cols-1 when cols>=34 so RenderTrackerList keeps its symmetric
		// 1-col left margin and fits cleanly within rightEdge (cols-2).
		p.Width = cols
		if cols >= 34 {
			p.Width = rightEdge
		}
		p.Frame = t.frame
		rendered, _ := oldchat.RenderTrackerList(p)
		rendered = strings.TrimRight(rendered, "\n")
		if rendered == "" {
			t.visible = false
			return []string{}
		}
		rows := strings.Split(rendered, "\n")
		if len(rows) > 0 && t.inlineStatus != nil {
			row0W := ansi.Width(rows[0])
			avail := rightEdge - row0W - 3
			if avail >= 10 {
				if badge := t.inlineStatus(th, avail); badge != "" {
					pad := max(2, rightEdge-row0W-ansi.Width(badge))
					rows[0] = rows[0] + strings.Repeat(" ", pad) + badge
				}
			}
		}
		// On short terminals keep the tracker visible without starving the transcript.
		if ctx.Viewport.Height > 0 && ctx.Viewport.Height < 16 {
			maxRows := max(2, ctx.Viewport.Height/4)
			if len(rows) > maxRows {
				rows = rows[:maxRows]
			}
		}
		return rows
	})
}
