package overlay

import (
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// SessionItem describes one saved conversation rendered in the /resume picker.
type SessionItem struct {
	ID         string
	Title      string // custom /name first, then generated title, then last prompt
	Named      bool   // true when explicitly renamed by the user via /name
	Preview    string // optional muted second-line preview (last user prompt)
	Model      string
	Messages   int
	Branches   int
	LastActive time.Time
	Current    bool
	Forked     bool
	Workspace  string
}

// SessionPickerOptions configures the dedicated /resume overlay card.
type SessionPickerOptions struct {
	Workspace string
	OnResume  func(item SessionItem)
	OnFork    func(item SessionItem)
	OnDelete  func(item SessionItem)
	OnCancel  func()
}

// SessionPicker renders a spacious, airy two-line conversation selector for
// /resume with full-width non-truncated metadata, custom /name priority, live
// search across name/prompt/model/ID, fork, and two-step delete confirmation.
type SessionPicker struct {
	tui.Cache
	opts         SessionPickerOptions
	items        []SessionItem
	filtered     []SessionItem
	query        string
	cursor       int
	offset       int
	visibleSlots int
	focused      bool
	status       string
	statusErr    bool
	confirmDelID string
	now          func() time.Time
	rowItemIndex []int // maps body-relative row index -> filtered index (-1 for spacers)
}

func NewSessionPicker(items []SessionItem, opts SessionPickerOptions) *SessionPicker {
	p := &SessionPicker{
		opts:         opts,
		items:        append([]SessionItem(nil), items...),
		visibleSlots: 8,
	}
	p.applyFilter()
	return p
}

func (p *SessionPicker) currentTime() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *SessionPicker) Focused() bool     { return p.focused }
func (p *SessionPicker) SetFocused(f bool) { p.focused = f; p.Invalidate() }

func (p *SessionPicker) Reload(items []SessionItem) {
	selectedID := ""
	if p.cursor >= 0 && p.cursor < len(p.filtered) {
		selectedID = p.filtered[p.cursor].ID
	}
	p.items = append([]SessionItem(nil), items...)
	p.confirmDelID = ""
	p.applyFilter()
	if selectedID != "" {
		for i, it := range p.filtered {
			if it.ID == selectedID {
				p.cursor = i
				break
			}
		}
	}
	p.Invalidate()
}

func (p *SessionPicker) SetStatus(msg string, isErr bool) {
	p.status = msg
	p.statusErr = isErr
	p.Invalidate()
}

func (p *SessionPicker) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(p.query))
	if q == "" {
		p.filtered = append(p.filtered[:0], p.items...)
	} else {
		p.filtered = p.filtered[:0]
		for _, it := range p.items {
			if strings.Contains(strings.ToLower(it.Title), q) ||
				strings.Contains(strings.ToLower(it.Preview), q) ||
				strings.Contains(strings.ToLower(it.Model), q) ||
				strings.Contains(strings.ToLower(it.ID), q) {
				p.filtered = append(p.filtered, it)
			}
		}
	}
	if p.cursor >= len(p.filtered) {
		p.cursor = max(0, len(p.filtered)-1)
	}
	if p.offset > p.cursor {
		p.offset = p.cursor
	}
}

func (p *SessionPicker) move(delta int) {
	if len(p.filtered) == 0 {
		return
	}
	p.confirmDelID = ""
	p.cursor = (p.cursor + delta + len(p.filtered)) % len(p.filtered)
	p.Invalidate()
}

func (p *SessionPicker) HandleKey(e term.KeyEvent) tui.KeyResult {
	switch e.String() {
	case "esc":
		if p.confirmDelID != "" {
			p.confirmDelID = ""
			p.status = ""
			p.statusErr = false
			p.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
		if p.query != "" {
			p.query = ""
			p.applyFilter()
			p.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
		if p.opts.OnCancel != nil {
			p.opts.OnCancel()
		}
		return tui.KeyResult{Handled: true, Render: true}

	case "up", "ctrl+p":
		p.move(-1)
		return tui.KeyResult{Handled: true, Render: true}

	case "down", "ctrl+n":
		p.move(1)
		return tui.KeyResult{Handled: true, Render: true}

	case "pgup":
		p.move(-max(1, p.visibleSlots))
		return tui.KeyResult{Handled: true, Render: true}

	case "pgdown":
		p.move(max(1, p.visibleSlots))
		return tui.KeyResult{Handled: true, Render: true}

	case "enter":
		if p.cursor >= 0 && p.cursor < len(p.filtered) && p.opts.OnResume != nil {
			p.confirmDelID = ""
			p.opts.OnResume(p.filtered[p.cursor])
		}
		return tui.KeyResult{Handled: true, Render: true}

	case "ctrl+f":
		if p.cursor >= 0 && p.cursor < len(p.filtered) && p.opts.OnFork != nil {
			p.confirmDelID = ""
			p.opts.OnFork(p.filtered[p.cursor])
		}
		return tui.KeyResult{Handled: true, Render: true}

	case "ctrl+d":
		if p.cursor >= 0 && p.cursor < len(p.filtered) && p.opts.OnDelete != nil {
			item := p.filtered[p.cursor]
			if p.confirmDelID == item.ID {
				p.confirmDelID = ""
				p.status = ""
				p.statusErr = false
				p.opts.OnDelete(item)
			} else {
				p.confirmDelID = item.ID
				p.status = fmt.Sprintf("Press Ctrl+D again to delete %q (Esc to cancel)", ansi.Truncate(item.Title, 36, "…"))
				p.statusErr = true
				p.Invalidate()
			}
		}
		return tui.KeyResult{Handled: true, Render: true}

	case "backspace":
		p.confirmDelID = ""
		if len(p.query) > 0 {
			runes := []rune(p.query)
			p.query = string(runes[:len(runes)-1])
			p.applyFilter()
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}

	if e.Code == term.KeyRune && e.Mod == 0 {
		p.confirmDelID = ""
		p.query += string(e.Rune)
		p.applyFilter()
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (p *SessionPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		if e.WheelDelta < 0 {
			p.move(-1)
		} else if e.WheelDelta > 0 {
			p.move(1)
		}
		return tui.MouseResult{Handled: true, Render: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		bodyY := e.Y - CardBodyStartY(false, true)
		if bodyY >= 0 && bodyY < len(p.rowItemIndex) {
			idx := p.rowItemIndex[bodyY]
			if idx >= 0 && idx < len(p.filtered) {
				if p.cursor == idx && p.opts.OnResume != nil {
					p.opts.OnResume(p.filtered[idx])
				} else {
					p.cursor = idx
					p.confirmDelID = ""
					p.Invalidate()
				}
				return tui.MouseResult{Handled: true, Render: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func sessionBodyBudget(viewportHeight int) int {
	// SessionPicker uses a spacious 90% viewport overlay; allow up to 26 body
	// rows so 6–8 two-line sessions fit comfortably on standard terminals.
	maxCard := (viewportHeight * 90) / 100
	if viewportHeight <= 0 {
		maxCard = 28
	}
	// frameRows: border(2) + header(1) + rule(1) + search(2) + footerSpacer(1) + footer(1) + rule(1) + hints(1) = 10
	return max(4, min(26, maxCard-10))
}

func sessionEntryHeight(it SessionItem) int {
	if it.Preview != "" {
		return 3 // title + preview + blank breathing row
	}
	return 2 // title + blank breathing row
}

func (p *SessionPicker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return p.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		budget := sessionBodyBudget(ctx.Viewport.Height)

		var body []string
		p.rowItemIndex = p.rowItemIndex[:0]

		if len(p.filtered) == 0 {
			msg := "No saved sessions in this workspace."
			if p.query != "" {
				msg = "No saved sessions match the filter."
			}
			body = append(body, "  "+th.Fg(th.Dim, msg))
			p.rowItemIndex = append(p.rowItemIndex, -1)
		} else {
			// Ensure cursor is visible within [p.offset, end).
			if p.cursor < p.offset {
				p.offset = p.cursor
			}
			for p.offset < p.cursor {
				used := 0
				for i := p.offset; i <= p.cursor; i++ {
					used += sessionEntryHeight(p.filtered[i])
				}
				// Reserve up to 2 rows for scroll indicators when offset > 0.
				avail := budget
				if p.offset > 0 {
					avail--
				}
				if p.cursor < len(p.filtered)-1 {
					avail--
				}
				if used <= max(2, avail) {
					break
				}
				p.offset++
			}

			avail := budget
			showAbove := p.offset > 0
			if showAbove {
				body = append(body, "  "+th.Fg(th.Dim, fmt.Sprintf("↑ %d more above", p.offset)))
				p.rowItemIndex = append(p.rowItemIndex, -1)
				avail--
			}

			shown := 0
			end := p.offset
			for end < len(p.filtered) {
				h := sessionEntryHeight(p.filtered[end])
				// Leave room for "↓ more below" if there are still items after end.
				reserve := 0
				if end < len(p.filtered)-1 {
					reserve = 1
				}
				// Drop the trailing blank row on the very last visible item if it lets one more item fit.
				need := h
				if len(body) > 0 && need+reserve > avail && h-1+reserve <= avail {
					need = h - 1
				}
				if shown > 0 && need+reserve > avail {
					break
				}
				it := p.filtered[end]
				selected := end == p.cursor
				row1, row2 := renderSessionRow(th, it, selected, innerW, p.currentTime())
				body = append(body, row1)
				p.rowItemIndex = append(p.rowItemIndex, end)
				avail--
				if row2 != "" && avail > reserve {
					body = append(body, row2)
					p.rowItemIndex = append(p.rowItemIndex, end)
					avail--
				}
				if avail > reserve && end < len(p.filtered)-1 {
					body = append(body, "")
					p.rowItemIndex = append(p.rowItemIndex, -1)
					avail--
				}
				shown++
				end++
			}
			p.visibleSlots = max(1, shown)

			if end < len(p.filtered) {
				body = append(body, "  "+th.Fg(th.Dim, fmt.Sprintf("↓ %d more below", len(p.filtered)-end)))
				p.rowItemIndex = append(p.rowItemIndex, -1)
			}
		}

		// Clean 1-line detail footer for the selected session.
		var footer []string
		if p.cursor >= 0 && p.cursor < len(p.filtered) {
			it := p.filtered[p.cursor]
			var parts []string
			if it.Model != "" {
				parts = append(parts, it.Model)
			}
			if it.Branches > 1 {
				parts = append(parts, fmt.Sprintf("%d branches", it.Branches))
			}
			shortID := it.ID
			if len(shortID) > 8 {
				shortID = shortID[:8]
			}
			if shortID != "" {
				parts = append(parts, shortID)
			}
			if it.Workspace != "" {
				parts = append(parts, it.Workspace)
			}
			if len(parts) > 0 {
				line := "  " + ansi.Truncate(strings.Join(parts, " · "), max(1, innerW-2), "…")
				footer = []string{th.Fg(th.Dim, line)}
			}
		}

		tagline := fmt.Sprintf("%d conversation", len(p.items))
		if len(p.items) != 1 {
			tagline += "s"
		}
		if p.opts.Workspace != "" {
			tagline = p.opts.Workspace + " · " + tagline
		}
		searchCount := ""
		if p.query != "" {
			searchCount = fmt.Sprintf("(%d/%d)", len(p.filtered), len(p.items))
		}

		footerNeed := len(footer)
		if p.status != "" {
			footerNeed++
		}
		if footerNeed > 0 {
			footerNeed++ // breathing row between body and footer
		}
		return RenderCard(ctx, cols, CardFrame{
			Glyph:         "↺",
			Title:         "Sessions",
			Tagline:       tagline,
			Searchable:    true,
			SearchQuery:   p.query,
			SearchHint:    "Type to filter by name, prompt, or model...",
			SearchCount:   searchCount,
			Focused:       p.focused,
			ShowCursor:    p.focused,
			Body:          body,
			MinBodyHeight: min(14, budget),
			MaxBodyHeight: budget + footerNeed,
			Footer:        footer,
			Status:        p.status,
			StatusErr:     p.statusErr,
			Hints:         "↑/↓ navigate · Enter resume · Ctrl+F fork · Ctrl+D delete · Esc close",
		}).Rows
	})
}

func renderSessionRow(th *theme.Theme, it SessionItem, selected bool, innerW int, now time.Time) (row1, row2 string) {
	// Build flush-right metadata (never truncated).
	metaParts := make([]string, 0, 4)
	if it.Current {
		metaParts = append(metaParts, th.Fg(th.Success, "current"))
	}
	if it.Forked {
		metaParts = append(metaParts, th.Fg(th.Muted, "fork"))
	}
	msgLabel := fmt.Sprintf("%d msgs", it.Messages)
	if it.Messages == 1 {
		msgLabel = "1 msg"
	}
	timeLabel := formatRelativeSessionTime(it.LastActive, now)
	metaClr := th.Dim
	if selected {
		metaClr = th.Muted
	}
	metaParts = append(metaParts, th.Fg(metaClr, msgLabel))
	if timeLabel != "" {
		metaParts = append(metaParts, th.Fg(metaClr, timeLabel))
	}
	sep := th.Fg(th.Dim, " · ")
	metaStr := strings.Join(metaParts, sep)
	metaW := ansi.Width(metaStr)

	prefix := "    "
	if selected {
		prefix = "  " + th.Style().Fg(th.Focus).Bold().Render("▎") + " "
	}
	const prefixW = 4

	// Title gets all remaining width minus a crisp 2-col gap before metadata.
	const minGap = 2
	titleRoom := max(12, innerW-prefixW-metaW-minGap)
	titleText := ansi.Truncate(it.Title, titleRoom, "…")
	titleW := ansi.Width(titleText)

	var styledTitle string
	switch {
	case selected:
		styledTitle = th.Style().Fg(th.TextBright).Bold().Render(titleText)
	case it.Named:
		styledTitle = th.Style().Fg(th.Text).Bold().Render(titleText)
	default:
		styledTitle = th.Fg(th.Text, titleText)
	}

	gap := max(minGap, innerW-prefixW-titleW-metaW)
	row1 = prefix + styledTitle + strings.Repeat(" ", gap) + metaStr
	if ansi.Width(row1) > innerW {
		row1 = ansi.Truncate(row1, innerW, "…")
	}

	if it.Preview != "" {
		prevRoom := max(1, innerW-prefixW)
		prevText := ansi.Truncate(it.Preview, prevRoom, "…")
		prevClr := th.Dim
		if selected {
			prevClr = th.Muted
		}
		row2 = "    " + th.Fg(prevClr, prevText)
	}
	return row1, row2
}

func formatRelativeSessionTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	diff := now.Sub(t)
	if diff < 0 {
		diff = 0
	}
	switch {
	case diff < time.Minute:
		return "just now"
	case diff < time.Hour:
		return fmt.Sprintf("%dm ago", int(diff.Minutes()))
	case diff < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(diff.Hours()))
	case diff < 48*time.Hour:
		return "yesterday"
	case diff < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(diff.Hours()/24))
	default:
		return t.Format("Jan 2")
	}
}
