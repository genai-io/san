package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// CardFrame describes the shared visual frame rendered around every floating
// San card overlay: header lockup, tab strip, SurfaceBg search box, detail
// footer, and hint bar.
type CardFrame struct {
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
	SearchBadge   string // optional flush-right filter indicator (e.g. "◆ named")
	Focused       bool
	ShowCursor    bool
	Body          []string
	MinBodyHeight int      // optional minimum body rows to keep tab heights steady without giant blank gaps
	MaxBodyHeight int      // optional taller body budget for spacious cards (e.g. /resume at 90% viewport)
	Footer        []string // 0..2 lines pinned at bottom of body (description / status)
	Status        string
	StatusErr     bool
	Toast         string // transient bottom-bar feedback replacing Hints while active
	ToastErr      bool
	ToastWarn     bool
	Compact       bool // omit the top breathing row below the header rule for tight popovers
	Hints         string
}

// tabSpan records the clickable X range [StartX, EndX) of a rendered tab pill
// in overlay-local coordinates (accounting for border + horizontal padding).
type tabSpan struct {
	StartX int
	EndX   int
}

const (
	cardPadX       = 2
	cardFrameWidth = 2 + 2*cardPadX // left/right border (2) + horizontal padding
)

// activeTabTextColor returns a high-contrast foreground color guaranteed legible
// against th.Focus in both Dark and Light appearances.
func activeTabTextColor(th *theme.Theme) theme.Color {
	if th != nil && th.Appearance == theme.AppearanceLight {
		return theme.Hex("#FFFFFF")
	}
	return theme.Hex("#111418")
}

// CardTabRowY returns the overlay-local Y coordinate of the tab strip row when
// a card has multiple tabs and no active breadcrumb.
const cardTabRowY = 3 // top border (0) + header (1) + blank (2) + tab row (3)

// CardBodyStartY returns the overlay-local Y coordinate of the first body row
// inside RenderCard so mouse hit-testing stays exact across every card variant.
func CardBodyStartY(hasTabs, hasSearch bool) int {
	y := 2 // top border (0) + header (1)
	if hasTabs {
		y += 2 // blank + tab row
	}
	y++ // header rule
	if hasSearch {
		y += 2 // search input + spacer
	} else {
		y++ // calm top breathing row below header rule
	}
	return y
}

// CardBodyHeightFor returns the safe body row count inside a rounded card
// overlay sized to maxHeightPct of viewportHeight, capped at maxBodyRows.
func CardBodyHeightFor(viewportHeight, maxHeightPct, maxBodyRows int, hasTabs, hasSearch bool) int {
	maxCard := (viewportHeight * maxHeightPct) / 100
	if viewportHeight <= 0 {
		maxCard = 24
	} else {
		maxCard = min(maxCard, max(1, viewportHeight-2))
	}
	frameRows := 7 // top/bottom border (2) + header (1) + header rule (1) + top breathing (1) + footer rule (1) + hints (1)
	if hasTabs {
		frameRows += 2
	}
	if hasSearch {
		frameRows++ // search bar + spacer is 2 rows vs 1 top breathing row
	}
	return max(1, min(maxBodyRows, maxCard-frameRows))
}

// CardBodyHeight returns the safe body row count inside a rounded card overlay
// (85% viewport max height) so the bottom border ╰───╯ is never clipped.
func CardBodyHeight(viewportHeight int, hasTabs, hasSearch bool) int {
	return CardBodyHeightFor(viewportHeight, 85, 18, hasTabs, hasSearch)
}

// layoutTabStrip renders tabs inside innerW and returns the rendered row along
// with each tab's overlay-local X hit span.
func layoutTabStrip(th *theme.Theme, tabs []string, active int, innerW int) (string, []tabSpan) {
	activePill := th.Style().Fg(activeTabTextColor(th)).Bg(th.Focus).Bold()
	idleTab := th.Style().Fg(th.Muted).Bold()
	pad := "  "
	gap := "  "
	totalW := 0
	for i, name := range tabs {
		if i > 0 {
			totalW += len(gap)
		}
		totalW += ansi.Width(name) + 2*len(pad)
	}
	if totalW > innerW {
		pad = " "
		gap = " "
	}
	parts := make([]string, len(tabs))
	spans := make([]tabSpan, len(tabs))
	curX := 1 + cardPadX // border (1) + left padding
	for i, name := range tabs {
		if i > 0 {
			curX += len(gap)
		}
		label := pad + strings.ToUpper(name) + pad
		w := ansi.Width(label)
		spans[i] = tabSpan{StartX: curX, EndX: curX + w}
		curX += w
		if i == active {
			parts[i] = activePill.Render(label)
		} else {
			parts[i] = idleTab.Render(label)
		}
	}
	return ansi.Truncate(strings.Join(parts, gap), innerW, "…"), spans
}

// RenderCard frames CardFrame inside a crisp, calm rounded border card
// matching San's PanelPopup aesthetic: neutral outer border, faint interior
// hairlines, high-contrast active pill, generous horizontal padding, and zero
// clipping.
func RenderCard(ctx tui.RenderContext, width int, frame CardFrame) []string {
	th := ctx.ThemeOrDefault()
	innerW := max(1, width-cardFrameWidth)
	ruleStyle := th.Style().Fg(th.Border)
	if th.Appearance == theme.AppearanceDark {
		ruleStyle = ruleStyle.Faint()
	}
	rule := ruleStyle.Render(strings.Repeat("─", innerW))

	var rows []string

	// 1. Header lockup or sub-view breadcrumb.
	left := ""
	if frame.Glyph != "" {
		left += th.Fg(th.Focus, frame.Glyph+" ")
	}
	left += th.Style().Fg(th.TextBright).Bold().Render(frame.Title)
	if frame.Breadcrumb != "" {
		left += th.Fg(th.Muted, "  ›  ") + th.Style().Fg(th.Text).Bold().Render(frame.Breadcrumb)
	} else if frame.Tagline != "" {
		left += th.Style().Fg(th.Muted).Italic().Render("   " + frame.Tagline)
	}
	rows = append(rows, ansi.Truncate(left, innerW, "…"))

	// 2. Optional tab strip (hidden when inside a breadcrumb sub-view).
	if len(frame.Tabs) > 1 && frame.Breadcrumb == "" {
		rows = append(rows, "")
		tabRow, _ := layoutTabStrip(th, frame.Tabs, frame.ActiveTab, innerW)
		rows = append(rows, tabRow)
	}

	rows = append(rows, rule)

	// 3. Optional SurfaceBg search input with hardware IME cursor, or a calm
	// top breathing row so non-searchable cards never crowd the header rule.
	showSearch := frame.Searchable && frame.Breadcrumb == ""
	if showSearch {
		ph := frame.SearchHint
		if ph == "" {
			ph = "Type to filter…"
		}
		badge := strings.TrimSpace(frame.SearchBadge)
		badgeW := ansi.Width(badge)
		badgeReserve := 0
		if badgeW > 0 && innerW >= badgeW+8 {
			badgeReserve = badgeW + 2
		} else {
			badge = ""
			badgeW = 0
		}
		var spans []surfaceSpan
		spans = append(spans, surfaceSpan{text: " ", style: th.Style()})
		leftW := 1
		if frame.SearchQuery == "" {
			if frame.Focused && frame.ShowCursor {
				spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
				leftW++
			}
			phText := ansi.Truncate(ph, max(1, innerW-leftW-badgeReserve-1), "…")
			spans = append(spans, surfaceSpan{text: phText, style: th.Style().Fg(th.Muted)})
			leftW += ansi.Width(phText)
		} else {
			countW := ansi.Width(frame.SearchCount)
			queryBudget := max(1, innerW-3-countW-badgeReserve)
			q := clipInputTail(frame.SearchQuery, queryBudget)
			spans = append(spans, surfaceSpan{text: q, style: th.Style().Fg(th.TextBright)})
			leftW += ansi.Width(q)
			if frame.Focused && frame.ShowCursor {
				spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
				leftW++
			}
			if frame.SearchCount != "" {
				spans = append(spans, surfaceSpan{text: frame.SearchCount, style: th.Style().Fg(th.Muted)})
				leftW += countW
			}
		}
		if badge != "" {
			gap := max(1, innerW-leftW-badgeW-1)
			spans = append(spans,
				surfaceSpan{text: strings.Repeat(" ", gap), style: th.Style()},
				surfaceSpan{text: badge, style: th.Style().Fg(th.Accent)},
			)
		}
		rows = append(rows, renderSurfaceRow(th, innerW, spans...))
		rows = append(rows, "")
	} else if !frame.Compact {
		rows = append(rows, "")
	}

	// 4. Body + pinned footer/status inside exact height budget.
	footer := make([]string, 0, len(frame.Footer)+1)
	footer = append(footer, frame.Footer...)
	if frame.Status != "" {
		clr := th.Success
		if frame.StatusErr {
			clr = th.Error
		}
		footer = append(footer, "  "+th.Fg(clr, ansi.Truncate(frame.Status, max(1, innerW-2), "…")))
	}

	budget := CardBodyHeight(ctx.Viewport.Height, len(frame.Tabs) > 1 && frame.Breadcrumb == "", frame.Searchable && frame.Breadcrumb == "")
	if frame.MaxBodyHeight > budget {
		budget = frame.MaxBodyHeight
	}
	footerNeed := len(footer)
	if footerNeed > 0 {
		footerNeed++ // breathing row between body and footer
	}
	bodyBudget := max(1, budget-footerNeed)
	body := frame.Body
	if len(body) > bodyBudget {
		body = body[:bodyBudget]
	}
	rows = append(rows, body...)
	targetBody := len(body)
	if frame.MinBodyHeight > targetBody {
		targetBody = min(frame.MinBodyHeight, bodyBudget)
	}
	for i := len(body); i < targetBody; i++ {
		rows = append(rows, "")
	}
	if len(footer) > 0 {
		rows = append(rows, "")
	}
	rows = append(rows, footer...)

	// 5. Bottom hairline + transient toast or scannable key hints (bold key caps, muted labels).
	rows = append(rows, rule)
	if frame.Toast != "" {
		icon, clr := "✓ ", th.Success
		switch {
		case frame.ToastErr:
			icon, clr = "✗ ", th.Error
		case frame.ToastWarn:
			icon, clr = "! ", th.Warning
		}
		msg := ansi.Truncate(frame.Toast, max(1, innerW-ansi.Width(icon)), "…")
		rows = append(rows, th.Style().Fg(clr).Bold().Render(icon)+th.Fg(clr, msg))
	} else {
		hints := frame.Hints
		if hints == "" {
			hints = "↑/↓ navigate · Enter select · Esc close"
		}
		rows = append(rows, renderCardHints(th, hints, innerW))
	}

	// Keep outer frame quiet (th.Border) so the active tab pill and focused row
	// own the accent color rather than competing with a loud full-perimeter frame.
	box := tui.Box(cardLines(rows)).Border(tui.BorderRounded).Pad(cardPadX, 0)
	return box.Render(ctx, width)
}

func renderCardHints(th *theme.Theme, hints string, maxW int) string {
	clipped := ansi.Truncate(hints, maxW, "…")
	parts := strings.Split(clipped, " · ")
	styled := make([]string, len(parts))
	for i, part := range parts {
		if key, desc, ok := strings.Cut(part, " "); ok && desc != "" {
			styled[i] = th.Style().Fg(th.Text).Bold().Render(key) + " " + th.Fg(th.Muted, desc)
		} else {
			styled[i] = th.Style().Fg(th.Text).Bold().Render(part)
		}
	}
	return strings.Join(styled, th.Fg(th.Dim, " · "))
}

func formatFilterCount(filtered, total int) string {
	return fmt.Sprintf(" (%d/%d)", filtered, total)
}

type cardLines []string

func (l cardLines) Render(_ tui.RenderContext, _ int) []string {
	return l
}
