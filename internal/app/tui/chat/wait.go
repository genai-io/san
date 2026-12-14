package chat

import (
	"fmt"
	"time"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// WaitIndicator renders San's iconic calm breathing star (widgets.LiveStar)
// with the foreground status label ("On it", "Waiting for model", "Compacting…")
// and live elapsed time right above the composer's top separator.
type WaitIndicator struct {
	tui.Cache
	active    bool
	label     string
	startedAt time.Time
	frame     int
}

func NewWaitIndicator() *WaitIndicator { return &WaitIndicator{} }

func (w *WaitIndicator) Active() bool { return w.active }

func (w *WaitIndicator) Start(label string) {
	if !w.active {
		w.startedAt = time.Now()
		w.frame = 0
	}
	w.active = true
	w.label = label
	w.Invalidate()
}

func (w *WaitIndicator) SetLabel(label string) {
	if w.label == label {
		return
	}
	w.label = label
	w.Invalidate()
}

func (w *WaitIndicator) Stop() {
	if !w.active {
		return
	}
	w.active = false
	w.label = ""
	w.startedAt = time.Time{}
	w.Invalidate()
}

func (w *WaitIndicator) Tick() {
	if !w.active {
		return
	}
	w.frame++
	w.Invalidate()
}

func (w *WaitIndicator) Render(ctx tui.RenderContext, width int) tui.Lines {
	return w.Cache.Render(ctx, width, func(cols int) []string {
		if !w.active {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)

		label := w.label
		if label == "" {
			if !w.startedAt.IsZero() && time.Since(w.startedAt) >= 4*time.Second {
				label = "Waiting for model"
			} else {
				label = "On it"
			}
		}
		if !w.startedAt.IsZero() {
			if elapsed := time.Since(w.startedAt); elapsed >= time.Second {
				label += fmt.Sprintf(" · %.0fs", elapsed.Seconds())
			}
		}
		row := widgets.LiveStar(w.frame) + " " + th.Fg(th.Muted, label)
		return []string{ansi.Truncate(row, max(1, cols-1), "…")}
	})
}
