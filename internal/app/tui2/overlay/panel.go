package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
	"github.com/genai-io/tui-go/widget"
)

// PanelChrome describes the shared visual frame rendered around every floating
// San overlay panel so all panels share one cohesive rounded-card boundary,
// header lockup, tab strip, SurfaceBg search box, detail footer, and hint bar.
type PanelChrome struct {
	Glyph         string
	Title         string
	Tagline       string
	Breadcrumb    string // non-empty replaces tagline/tabs with "Title › Breadcrumb"
	Tabs          []string
	ActiveTab     int
	Searchable    bool
	SearchQuery   string
	SearchHint    string
	SearchCount   string // e.g. "(3/12)"
	Focused       bool
	ShowCursor    bool
	Body          []string
	MinBodyHeight int      // optional minimum body rows to keep tab heights steady without giant blank gaps
	Footer        []string // 0..2 lines pinned at bottom of body (description / status)
	Status        string
	StatusErr     bool
	Hints         string
}

// PanelBodyBudget returns the safe body row count inside a rounded card overlay
// (85% viewport max height) so the bottom border ╰───╯ is never clipped.
func PanelBodyBudget(viewportHeight int, hasTabs, hasSearch bool) int {
	maxCard := max(10, (viewportHeight*85)/100-2)
	chromeRows := 6 // top/bottom border (2) + header (1) + header rule (1) + footer rule (1) + hints (1)
	if hasTabs {
		chromeRows += 2
	}
	if hasSearch {
		chromeRows += 2
	}
	return max(3, min(16, maxCard-chromeRows))
}

// RenderPanelCard frames PanelChrome inside a crisp rounded border box matching
// San's PanelPopup aesthetic and guaranteeing zero clipping.
func RenderPanelCard(ctx tui.RenderContext, width int, c PanelChrome) tui.Lines {
	th := ctx.ThemeOrDefault()
	innerW := max(1, width-4)
	rule := th.Fg(th.Border, strings.Repeat("─", innerW))

	var rows []string

	// 1. Header lockup or sub-view breadcrumb.
	left := ""
	if c.Glyph != "" {
		left += th.Fg(th.Focus, c.Glyph+" ")
	}
	left += th.Style().Fg(th.TextBright).Bold().Render(c.Title)
	if c.Breadcrumb != "" {
		left += th.Fg(th.Muted, "  ›  ") + th.Style().Fg(th.Text).Bold().Render(c.Breadcrumb)
	} else if c.Tagline != "" {
		left += th.Style().Fg(th.Muted).Italic().Render("   " + c.Tagline)
	}
	rows = append(rows, ansi.Truncate(left, innerW, "…"))

	// 2. Optional tab strip (hidden when inside a breadcrumb sub-view).
	if len(c.Tabs) > 1 && c.Breadcrumb == "" {
		rows = append(rows, "")
		activePill := th.Style().Fg(th.SelectionFg).Bg(th.Focus).Bold()
		idleTab := th.Style().Fg(th.Muted).Bold()
		pad := "  "
		gap := "  "
		totalW := 0
		for i, name := range c.Tabs {
			if i > 0 {
				totalW += len(gap)
			}
			totalW += ansi.Width(name) + 2*len(pad)
		}
		if totalW > innerW {
			pad = " "
			gap = " "
		}
		parts := make([]string, len(c.Tabs))
		for i, name := range c.Tabs {
			label := pad + strings.ToUpper(name) + pad
			if i == c.ActiveTab {
				parts[i] = activePill.Render(label)
			} else {
				parts[i] = idleTab.Render(label)
			}
		}
		rows = append(rows, ansi.Truncate(strings.Join(parts, gap), innerW, "…"))
	}

	rows = append(rows, rule)

	// 3. Optional SurfaceBg search input with hardware IME cursor.
	if c.Searchable && c.Breadcrumb == "" {
		ph := c.SearchHint
		if ph == "" {
			ph = "Type to filter…"
		}
		var searchText string
		if c.SearchQuery == "" {
			if c.Focused && c.ShowCursor {
				searchText = " " + ansi.CursorMarker + ansi.SoftCursor(" ") + th.Fg(th.Muted, ph)
			} else {
				searchText = " " + th.Fg(th.Muted, ph)
			}
		} else {
			if c.Focused && c.ShowCursor {
				searchText = " " + th.Fg(th.TextBright, c.SearchQuery) + ansi.CursorMarker + ansi.SoftCursor(" ") + th.Fg(th.Muted, c.SearchCount)
			} else {
				searchText = " " + th.Fg(th.TextBright, c.SearchQuery) + th.Fg(th.Muted, c.SearchCount)
			}
		}
		rows = append(rows, th.Style().Bg(th.SurfaceBg).Render(ansi.PadRight(searchText, innerW)))
		rows = append(rows, "")
	}

	// 4. Body + pinned footer/status inside exact height budget.
	footer := make([]string, 0, len(c.Footer)+1)
	footer = append(footer, c.Footer...)
	if c.Status != "" {
		clr := th.Success
		if c.StatusErr {
			clr = th.Error
		}
		footer = append(footer, "  "+th.Fg(clr, ansi.Truncate(c.Status, max(1, innerW-2), "…")))
	}

	budget := PanelBodyBudget(ctx.Viewport.Height, len(c.Tabs) > 1 && c.Breadcrumb == "", c.Searchable && c.Breadcrumb == "")
	bodyBudget := max(1, budget-len(footer))
	body := c.Body
	if len(body) > bodyBudget {
		body = body[:bodyBudget]
	}
	rows = append(rows, body...)
	targetBody := len(body)
	if c.MinBodyHeight > targetBody {
		targetBody = min(c.MinBodyHeight, bodyBudget)
	}
	for i := len(body); i < targetBody; i++ {
		rows = append(rows, "")
	}
	if len(footer) > 0 && targetBody == len(body) {
		rows = append(rows, "")
	}
	rows = append(rows, footer...)

	// 5. Bottom rule + dim key hints.
	rows = append(rows, rule)
	hints := c.Hints
	if hints == "" {
		hints = "↑/↓ navigate · Enter select · Esc close"
	}
	rows = append(rows, th.Fg(th.Muted, ansi.Truncate(hints, innerW, "…")))

	box := widget.NewBox(cardLines(rows), widget.BoxOptions{
		Border: widget.BorderRounded,
		PadX:   1,
	})
	box.SetFocused(c.Focused)
	return box.Render(ctx, width)
}

func formatFilterCount(filtered, total int) string {
	return fmt.Sprintf(" (%d/%d)", filtered, total)
}

type cardLines []string

func (l cardLines) Render(_ tui.RenderContext, width int) tui.Lines {
	return tui.Lines{Rows: l, Width: width}
}

func dotForState(enabled, warning, errored bool, th *theme.Theme) string {
	switch {
	case errored:
		return th.Fg(th.Error, "✗")
	case warning:
		return th.Fg(th.Warning, "◐")
	case enabled:
		return th.Fg(th.Success, "●")
	default:
		return th.Fg(th.Dim, "○")
	}
}
