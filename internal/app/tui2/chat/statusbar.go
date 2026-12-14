package chat

import (
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/theme"
	"github.com/genai-io/tui-go/widget"
)

// StatusSnapshot holds the immutable metrics displayed in the bottom StatusBar.
type StatusSnapshot struct {
	OperationMode setting.OperationMode
	TUIMode       tui.Mode
	ModelName     string
	Thinking      string
	ContextTokens int
	ContextWindow int
	Cost          llm.CostTotal
	StatusHint    string
	ShowBar       bool
}

// StatusBar renders San's responsive priority-dropping bottom status strip.
type StatusBar struct {
	bar  *widget.StatusBar
	snap StatusSnapshot
}

func NewStatusBar() *StatusBar {
	return &StatusBar{bar: widget.NewStatusBar()}
}

func (s *StatusBar) Update(snap StatusSnapshot) {
	s.snap = snap
	s.rebuild()
}

func (s *StatusBar) Invalidate() { s.bar.Invalidate() }

func (s *StatusBar) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.bar.Render(ctx, width)
}

func (s *StatusBar) rebuild() {
	snap := s.snap
	s.bar.SetLeft(func(th *theme.Theme) string {
		mode := formatOperationMode(snap.OperationMode, th)
		if snap.StatusHint != "" {
			if mode != "" {
				return mode + "  " + th.Fg(th.Warning, snap.StatusHint)
			}
			return "  " + th.Fg(th.Warning, snap.StatusHint)
		}
		if mode != "" {
			return mode
		}
		return "  " + th.Fg(th.Muted, "default mode (shift+tab to cycle · / for commands)")
	})

	var segs []widget.StatusSegment
	if snap.ModelName != "" {
		label := snap.ModelName
		if snap.Thinking != "" && snap.Thinking != "off" && snap.Thinking != "none" {
			label += " (" + snap.Thinking + ")"
		}
		segs = append(segs, widget.StatusSegment{
			Priority: 1,
			Text:     func(th *theme.Theme) string { return th.Fg(th.Muted, label) },
		})
	}
	segs = append(segs, widget.StatusSegment{
		Priority: 2,
		Text: func(th *theme.Theme) string {
			return th.Fg(th.Muted, formatContextRatio(snap.ContextTokens, snap.ContextWindow))
		},
	})
	if snap.ShowBar && snap.ContextWindow > 0 {
		segs = append(segs, widget.StatusSegment{
			Priority: 3,
			Text: func(th *theme.Theme) string {
				return renderContextBar(snap.ContextTokens, snap.ContextWindow, th)
			},
		})
	}
	if !snap.Cost.IsZero() {
		var parts []string
		for _, m := range snap.Cost.Amounts() {
			sym := "$"
			if m.Currency == llm.CurrencyCNY {
				sym = "¥"
			}
			if m.Amount >= 0.01 {
				parts = append(parts, fmt.Sprintf("%s%.2f", sym, m.Amount))
			} else {
				parts = append(parts, fmt.Sprintf("%s%.4f", sym, m.Amount))
			}
		}
		costText := strings.Join(parts, " + ")
		segs = append(segs, widget.StatusSegment{
			Priority: 4,
			Text:     func(th *theme.Theme) string { return th.Fg(th.Dim, costText) },
		})
	}
	modeTag := "fullscreen"
	if snap.TUIMode == tui.ModeInline {
		modeTag = "inline"
	}
	segs = append(segs, widget.StatusSegment{
		Priority: 5,
		Text:     func(th *theme.Theme) string { return th.Fg(th.Dim, modeTag) },
	})

	s.bar.SetSegments(segs...)
}

func formatOperationMode(mode setting.OperationMode, th *theme.Theme) string {
	switch mode {
	case setting.ModeAutoAccept:
		return "  " + th.Fg(th.Success, "⏵⏵ accept edits")
	case setting.ModeAutoPilot:
		return "  " + th.Fg(th.Warning, "⏵⏵ autopilot")
	case setting.ModeBypassPermissions:
		return "  " + th.Fg(yoloColor(th), "⏵⏵ YOLO")
	default:
		return ""
	}
}

func formatContextRatio(used, limit int) string {
	if limit <= 0 {
		return formatTokens(used) + "/--"
	}
	return formatTokens(used) + "/" + formatTokens(limit)
}

func formatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func renderContextBar(used, limit int, th *theme.Theme) string {
	pct := float64(used) / float64(limit) * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	const cells = 10
	filled := min(cells, int(pct/100*cells+0.5))
	bar := "[" + strings.Repeat("█", filled) + strings.Repeat("░", cells-filled) + fmt.Sprintf("] %d%%", int(pct+0.5))
	clr := th.Success
	switch {
	case pct >= 90:
		clr = th.Error
	case pct > 50:
		clr = th.Warning
	}
	return th.Fg(clr, bar)
}
