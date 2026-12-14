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
	now       func() time.Time
}

func NewWaitIndicator() *WaitIndicator { return &WaitIndicator{} }

func (w *WaitIndicator) currentTime() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *WaitIndicator) Active() bool { return w.active }

func (w *WaitIndicator) Start(label string) {
	if !w.active {
		w.startedAt = w.currentTime()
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

// TickClock refreshes the sub-second elapsed timer without speeding up the
// breathing star frame.
func (w *WaitIndicator) TickClock() {
	if !w.active {
		return
	}
	w.Invalidate()
}

func (w *WaitIndicator) Render(ctx tui.RenderContext, width int) tui.Lines {
	return w.Cache.Render(ctx, width, func(cols int) []string {
		if !w.active {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)

		now := w.currentTime()
		var elapsed time.Duration
		if !w.startedAt.IsZero() {
			elapsed = now.Sub(w.startedAt)
		}

		label := w.label
		if label == "" {
			if !w.startedAt.IsZero() && elapsed >= 4*time.Second {
				label = "Waiting for model"
			} else {
				label = "On it"
			}
		}
		if formatted := formatWaitElapsed(elapsed); formatted != "" {
			label += " · " + formatted
		}
		row := widgets.LiveStar(w.frame) + " " + th.Fg(th.Muted, label)
		return []string{ansi.Truncate(row, max(1, cols-1), "…")}
	})
}

func formatWaitElapsed(d time.Duration) string {
	if d < 10*time.Millisecond {
		return ""
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		tenths := int(d / (100 * time.Millisecond))
		return fmt.Sprintf("%d.%ds", tenths/10, tenths%10)
	}
	minutes := int(d / time.Minute)
	seconds := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm %ds", minutes, seconds)
}
