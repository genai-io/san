package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// ListRow represents one row inside a generic bordered ListPanel.
type ListRow struct {
	ID          string
	Name        string
	Meta        string // right/secondary column (scope badge, model, status, count)
	StateLabel  string // optional semantic state text right-aligned (colored via Enabled/Warning/Error)
	Description string // inline preview (when enabled) and 2-line detail footer when selected
	Hint        string // optional secondary hint line in footer when selected (e.g. skill argument hint)
	DetailBody  string // optional full scrollable detail shown on Enter when DetailOnEnter is set
	Tab         int    // tab index when ListPanelOptions.Tabs is set
	Enabled     bool
	Warning     bool
	Error       bool
	Selected    bool // radio mark style when RadioSelect is true
}

// ListPanelOptions configures a bordered, searchable San list overlay.
type ListPanelOptions struct {
	Glyph             string
	Title             string
	Tagline           string
	Tabs              []string // optional tab strip (filters rows by ListRow.Tab)
	SearchHint        string
	EmptyMessage      string
	Hints             string
	Searchable        bool
	ShowStatusDot     bool
	ShowInlineDesc    bool // show muted description inline between Name and right-aligned Meta/StateLabel
	RadioSelect       bool
	OpenDetailOnEnter bool                          // Enter opens a scrollable detail sub-view inside the same card
	OnAction          func(row ListRow, key string) // key is "enter", "space", or shortcut action name
	// Shortcuts maps a rune to an action name. When Searchable is true,
	// shortcuts require Ctrl (e.g. Ctrl+D, Ctrl+F, Ctrl+X) so plain typing
	// never triggers accidental deletions or stops while searching.
	Shortcuts map[rune]string
	// ConfirmActions lists action names (e.g. "delete": "delete") that require
	// pressing the shortcut twice on the same row before executing.
	ConfirmActions map[string]string
	OnCancel       func()
}

// ListPanel is the shared bordered, searchable, paginated overlay used across
// /skills, /agents, /tools, /persona, /mcp, /plugin, /search, /resume, /tasks,
// /memory, /group, and /loop.
type ListPanel struct {
	tui.Node
	opts      ListPanelOptions
	allRows   []ListRow
	filtered  []ListRow
	activeTab int
	query     []rune
	selected  int
	scrollTop int
	focused   bool

	// Two-step confirmation for destructive hotkeys (e.g. Ctrl+D delete).
	confirmAction string
	confirmRowID  string

	// Optional detail sub-view (e.g. inspecting task output or memory note).
	inDetail     bool
	detailTitle  string
	detailLines  []string
	detailScroll int

	// Cached mouse hit geometry from last render.
	tabSpans   []tabSpan
	tabRowY    int
	firstListY int
	visibleEnd int

	statusText string
	statusErr  bool
}

func NewListPanel(rows []ListRow, opts ListPanelOptions) *ListPanel {
	p := &ListPanel{
		opts:    opts,
		allRows: rows,
	}
	if len(opts.Tabs) > 1 {
		// Start on the first tab that actually holds rows so e.g. /skills
		// opens straight to User when no project-local skills exist.
		for t := range opts.Tabs {
			if p.tabRowCount(t) > 0 {
				p.activeTab = t
				break
			}
		}
	}
	p.applyFilter()
	return p
}

func (p *ListPanel) tabRowCount(tab int) int {
	n := 0
	for _, r := range p.allRows {
		if r.Tab == tab {
			n++
		}
	}
	return n
}

// ActiveTab returns the currently selected tab index.
func (p *ListPanel) ActiveTab() int { return p.activeTab }

// Reload replaces the row list in place while preserving selection and search query.
func (p *ListPanel) Reload(rows []ListRow) {
	prevID := ""
	if p.selected >= 0 && p.selected < len(p.filtered) {
		prevID = p.filtered[p.selected].ID
	}
	p.clearConfirm()
	p.allRows = rows
	p.applyFilter()
	if prevID != "" {
		for i, r := range p.filtered {
			if r.ID == prevID {
				p.selected = i
				break
			}
		}
	}
	p.Changed()
}

func (p *ListPanel) SetStatus(text string, isErr bool) {
	p.statusText = text
	p.statusErr = isErr
	p.Changed()
}

func (p *ListPanel) clearConfirm() {
	if p.confirmAction != "" {
		p.confirmAction = ""
		p.confirmRowID = ""
		p.statusText = ""
		p.statusErr = false
	}
}

func (p *ListPanel) clearStatus() {
	p.clearConfirm()
	p.statusText = ""
	p.statusErr = false
}

func (p *ListPanel) Focused() bool     { return p.focused }
func (p *ListPanel) SetFocused(f bool) { p.focused = f; p.Changed() }

func (p *ListPanel) applyFilter() {
	hasTabs := len(p.opts.Tabs) > 1
	q := strings.ToLower(strings.TrimSpace(string(p.query)))
	out := make([]ListRow, 0, len(p.allRows))
	for _, r := range p.allRows {
		if hasTabs && r.Tab != p.activeTab {
			continue
		}
		if q != "" {
			hay := strings.ToLower(r.Name + " " + r.Meta + " " + r.StateLabel + " " + r.Description)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, r)
	}
	p.filtered = out
	if p.selected >= len(p.filtered) {
		p.selected = max(0, len(p.filtered)-1)
	}
	p.scrollTop = 0
	p.Changed()
}

func (p *ListPanel) switchTab(idx int) {
	if len(p.opts.Tabs) <= 1 || idx < 0 || idx >= len(p.opts.Tabs) || idx == p.activeTab {
		return
	}
	p.clearStatus()
	p.activeTab = idx
	p.selected = 0
	p.scrollTop = 0
	p.applyFilter()
}

func (p *ListPanel) HandlePaste(ev term.PasteEvent) bool {
	if !p.opts.Searchable || p.inDetail {
		return true
	}
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(ev.Text))
	if clean != "" {
		p.clearStatus()
		p.query = append(p.query, []rune(clean)...)
		p.applyFilter()
	}
	return true
}

func (p *ListPanel) activateSelected() {
	if p.selected < 0 || p.selected >= len(p.filtered) {
		return
	}
	p.clearConfirm()
	row := p.filtered[p.selected]
	if p.opts.OpenDetailOnEnter && strings.TrimSpace(row.DetailBody) != "" {
		p.inDetail = true
		p.detailTitle = row.Name
		p.detailLines = strings.Split(strings.TrimRight(row.DetailBody, "\n"), "\n")
		p.detailScroll = 0
		p.Changed()
		return
	}
	if p.opts.OnAction != nil {
		p.opts.OnAction(row, "enter")
	}
}

func (p *ListPanel) triggerShortcut(r rune, action string) {
	if p.selected < 0 || p.selected >= len(p.filtered) || p.opts.OnAction == nil {
		return
	}
	row := p.filtered[p.selected]
	if verb, needsConfirm := p.opts.ConfirmActions[action]; needsConfirm {
		if p.confirmAction == action && p.confirmRowID == row.ID {
			p.clearConfirm()
			p.opts.OnAction(row, action)
			return
		}
		p.confirmAction = action
		p.confirmRowID = row.ID
		keyLabel := string(r)
		if p.opts.Searchable {
			keyLabel = "Ctrl+" + strings.ToUpper(string(r))
		}
		p.SetStatus(fmt.Sprintf("Press %s again to %s %q (Esc to cancel)", keyLabel, verb, ansi.Truncate(row.Name, 32, "…")), true)
		return
	}
	p.clearConfirm()
	p.opts.OnAction(row, action)
}

func (p *ListPanel) HandleKey(k term.KeyEvent) bool {
	if p.inDetail {
		switch k.Code {
		case term.KeyEscape, term.KeyBackspace:
			p.inDetail = false
			p.detailScroll = 0
			p.Changed()
		case term.KeyUp:
			p.detailScroll = max(0, p.detailScroll-1)
			p.Changed()
		case term.KeyDown:
			if p.detailScroll+1 < len(p.detailLines) {
				p.detailScroll++
				p.Changed()
			}
		case term.KeyPgUp:
			p.detailScroll = max(0, p.detailScroll-8)
			p.Changed()
		case term.KeyPgDown:
			p.detailScroll = min(max(0, len(p.detailLines)-1), p.detailScroll+8)
			p.Changed()
		}
		return true
	}

	switch k.Code {
	case term.KeyEscape:
		if p.confirmAction != "" {
			p.clearConfirm()
			p.Changed()
			return true
		}
		if p.opts.Searchable && len(p.query) > 0 {
			p.query = p.query[:0]
			p.applyFilter()
			return true
		}
		if p.opts.OnCancel != nil {
			p.opts.OnCancel()
		}
		return true
	case term.KeyTab:
		if len(p.opts.Tabs) > 1 {
			if k.Mod.Has(term.ModShift) {
				p.switchTab((p.activeTab - 1 + len(p.opts.Tabs)) % len(p.opts.Tabs))
			} else {
				p.switchTab((p.activeTab + 1) % len(p.opts.Tabs))
			}
		}
		return true
	case term.KeyLeft:
		if len(p.opts.Tabs) > 1 && len(p.query) == 0 {
			p.switchTab((p.activeTab - 1 + len(p.opts.Tabs)) % len(p.opts.Tabs))
		}
		return true
	case term.KeyRight:
		if len(p.opts.Tabs) > 1 && len(p.query) == 0 {
			p.switchTab((p.activeTab + 1) % len(p.opts.Tabs))
		}
		return true
	case term.KeyUp:
		p.clearStatus()
		if len(p.filtered) > 0 {
			p.selected = (p.selected - 1 + len(p.filtered)) % len(p.filtered)
			p.Changed()
		}
		return true
	case term.KeyDown:
		p.clearStatus()
		if len(p.filtered) > 0 {
			p.selected = (p.selected + 1) % len(p.filtered)
			p.Changed()
		}
		return true
	case term.KeyEnter:
		p.activateSelected()
		return true
	case term.KeyBackspace:
		p.clearStatus()
		if p.opts.Searchable && len(p.query) > 0 {
			p.query = p.query[:len(p.query)-1]
			p.applyFilter()
		}
		return true
	case term.KeyRune:
		// Ctrl+<key> invokes configured shortcuts safely without colliding with search typing.
		if k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			if p.opts.Shortcuts != nil {
				if action, ok := p.opts.Shortcuts[k.Rune]; ok {
					p.triggerShortcut(k.Rune, action)
					return true
				}
			}
			return true
		}
		if k.Mod.Has(term.ModAlt) {
			return true
		}
		if k.Rune == ' ' && (!p.opts.Searchable || len(p.query) == 0) {
			p.clearConfirm()
			if p.selected >= 0 && p.selected < len(p.filtered) && p.opts.OnAction != nil {
				p.opts.OnAction(p.filtered[p.selected], "space")
			}
			return true
		}
		// Plain-letter shortcuts only apply on non-searchable panels; searchable panels
		// always route plain letters into the search input so typing never deletes/stops.
		if !p.opts.Searchable && p.opts.Shortcuts != nil {
			if action, ok := p.opts.Shortcuts[k.Rune]; ok {
				p.triggerShortcut(k.Rune, action)
				return true
			}
		}
		if p.opts.Searchable {
			p.clearStatus()
			p.query = append(p.query, k.Rune)
			p.applyFilter()
		}
		return true
	}
	return true
}

func (p *ListPanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		if p.inDetail {
			p.detailScroll = max(0, min(max(0, len(p.detailLines)-1), p.detailScroll+e.WheelDelta))
			p.Changed()
			return tui.MouseResult{Handled: true}
		}
		if len(p.filtered) > 0 {
			p.clearStatus()
			if e.WheelDelta < 0 {
				p.selected = max(0, p.selected-1)
			} else {
				p.selected = min(len(p.filtered)-1, p.selected+1)
			}
			p.Changed()
		}
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft && !p.inDetail {
		if len(p.opts.Tabs) > 1 && e.Y == p.tabRowY {
			for i, sp := range p.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					p.switchTab(i)
					return tui.MouseResult{Handled: true}
				}
			}
		}
		if e.Y >= p.firstListY && p.visibleEnd > p.scrollTop {
			idx := p.scrollTop + (e.Y - p.firstListY)
			if idx >= p.scrollTop && idx < p.visibleEnd && idx < len(p.filtered) {
				if p.selected == idx {
					p.activateSelected()
				} else {
					p.clearStatus()
					p.selected = idx
					p.Changed()
				}
				return tui.MouseResult{Handled: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *ListPanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)

		if p.inDetail {
			budget := CardBodyHeight(ctx.Viewport.Height, false, false)
			var wrapped []string
			for _, l := range p.detailLines {
				wrapped = append(wrapped, wrapStyled(l, max(1, innerW-2), func(s string) string {
					return th.Fg(th.Text, s)
				})...)
			}
			if p.detailScroll > max(0, len(wrapped)-1) {
				p.detailScroll = max(0, len(wrapped)-1)
			}
			end := min(len(wrapped), p.detailScroll+budget)
			var body []string
			for _, l := range wrapped[p.detailScroll:end] {
				body = append(body, "  "+l)
			}
			hints := "↑/↓ scroll · PgUp/PgDn page · Esc back"
			if len(wrapped) > budget {
				hints = fmt.Sprintf("lines %d–%d of %d · ↑/↓ scroll · PgUp/PgDn page · Esc back", p.detailScroll+1, end, len(wrapped))
			}
			return RenderCard(ctx, cols, CardFrame{
				Glyph:      p.opts.Glyph,
				Title:      p.opts.Title,
				Breadcrumb: p.detailTitle,
				Focused:    p.focused,
				Body:       body,
				Hints:      hints,
			})
		}

		hasTabs := len(p.opts.Tabs) > 1
		if hasTabs {
			_, p.tabSpans = layoutTabStrip(th, p.opts.Tabs, p.activeTab, innerW)
			p.tabRowY = cardTabRowY
		} else {
			p.tabSpans = nil
			p.tabRowY = -1
		}

		budget := CardBodyHeight(ctx.Viewport.Height, hasTabs, p.opts.Searchable)

		// Reserve stable footer and list heights from allRows/options (independent
		// of the selected item, active tab, filter query, scroll position, or
		// transient status) so the overlay card never jumps vertically.
		hasAnyDesc := false
		hasAnyHint := false
		for _, r := range p.allRows {
			if strings.TrimSpace(r.Description) != "" {
				hasAnyDesc = true
			}
			if strings.TrimSpace(r.Hint) != "" {
				hasAnyHint = true
			}
			if hasAnyDesc && hasAnyHint {
				break
			}
		}
		descSlots := 0
		if hasAnyDesc {
			descSlots = 2
			if budget <= 8 {
				descSlots = 1
			}
		}
		hasStatusSlot := hasAnyHint || p.opts.ShowStatusDot || len(p.opts.ConfirmActions) > 0 || len(p.opts.Shortcuts) > 0 || p.statusText != ""
		footerSlots := descSlots
		if hasStatusSlot {
			footerSlots++
		}

		footer := make([]string, 0, footerSlots)
		var sel ListRow
		hasSel := p.selected >= 0 && p.selected < len(p.filtered)
		if hasSel {
			sel = p.filtered[p.selected]
		}
		if descSlots > 0 {
			var wrapped []string
			if hasSel {
				if desc := strings.TrimSpace(sel.Description); desc != "" {
					wrapped = wrapStyled(desc, max(1, innerW-2), func(s string) string {
						return th.Fg(th.Muted, s)
					})
					if len(wrapped) > descSlots {
						wrapped = wrapped[:descSlots]
						wrapped[descSlots-1] = ansi.Truncate(wrapped[descSlots-1], max(1, innerW-3), "…")
					}
				}
			}
			for i := 0; i < descSlots; i++ {
				if i < len(wrapped) {
					footer = append(footer, "  "+wrapped[i])
				} else {
					footer = append(footer, "")
				}
			}
		}
		if hasStatusSlot {
			switch {
			case p.statusText != "":
				clr := th.Success
				if p.statusErr {
					clr = th.Error
				}
				footer = append(footer, "  "+th.Fg(clr, ansi.Truncate(p.statusText, max(1, innerW-2), "…")))
			case hasSel && strings.TrimSpace(sel.Hint) != "":
				footer = append(footer, "  "+th.Fg(th.Dim, ansi.Truncate("hint: "+strings.TrimSpace(sel.Hint), max(1, innerW-2), "…")))
			default:
				footer = append(footer, "")
			}
		}

		maxTabRows := len(p.allRows)
		if hasTabs {
			maxTabRows = 0
			for t := range p.opts.Tabs {
				if c := p.tabRowCount(t); c > maxTabRows {
					maxTabRows = c
				}
			}
		}
		footerReserve := footerSlots
		if footerSlots > 0 {
			footerReserve++ // blank separator row RenderCard places before Footer
		}
		listAreaH := min(max(5, maxTabRows), max(2, budget-footerReserve))

		// Record exact row Y where the first visible item starts for mouse hit-testing.
		baseY := CardBodyStartY(hasTabs, p.opts.Searchable)

		var body []string
		if len(p.filtered) == 0 {
			empty := p.opts.EmptyMessage
			if empty == "" {
				empty = "No matching items"
			}
			body = append(body, "  "+th.Fg(th.Muted, empty))
			p.firstListY = baseY
			p.visibleEnd = 0
		} else {
			nameColW := 18
			for _, r := range p.filtered {
				if nw := ansi.Width(r.Name); nw > nameColW {
					nameColW = nw
				}
			}
			nameCap := max(16, innerW-22)
			if p.opts.ShowInlineDesc {
				nameCap = min(28, max(16, innerW/3))
			}
			nameColW = min(nameColW, nameCap)

			var end int
			if len(p.filtered) <= listAreaH {
				p.scrollTop = 0
				end = len(p.filtered)
			} else {
				if p.selected < p.scrollTop {
					p.scrollTop = p.selected
				}
				visibleFor := func(top int) int {
					avail := listAreaH
					if top > 0 {
						avail--
					}
					if top+avail < len(p.filtered) {
						avail--
					}
					return max(1, avail)
				}
				for {
					avail := visibleFor(p.scrollTop)
					if p.selected < p.scrollTop+avail || p.scrollTop >= len(p.filtered)-1 {
						break
					}
					p.scrollTop++
				}
				for p.scrollTop > 0 {
					prevAvail := visibleFor(p.scrollTop - 1)
					if p.scrollTop-1+prevAvail >= len(p.filtered) && p.selected < p.scrollTop-1+prevAvail {
						p.scrollTop--
					} else {
						break
					}
				}
				end = min(len(p.filtered), p.scrollTop+visibleFor(p.scrollTop))
			}

			p.firstListY = baseY
			if p.scrollTop > 0 {
				body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
				p.firstListY++
			}
			p.visibleEnd = end
			for i := p.scrollTop; i < end; i++ {
				r := p.filtered[i]
				isSel := i == p.selected

				var dotText string
				var dotStyle theme.Style
				dotW := 0
				if p.opts.RadioSelect {
					if r.Selected {
						dotText, dotStyle = "●", th.Style().Fg(th.Focus)
					} else {
						dotText, dotStyle = "○", th.Style().Fg(th.Dim)
					}
					dotW = 3
				} else if p.opts.ShowStatusDot {
					dotText, dotStyle = statusDotParts(r.Enabled, r.Warning, r.Error, th)
					dotW = 3
				}

				rightW := 0
				if r.Meta != "" && r.StateLabel != "" {
					rightW = ansi.Width(r.Meta) + 2 + ansi.Width(r.StateLabel)
				} else if r.StateLabel != "" {
					rightW = ansi.Width(r.StateLabel)
				} else if r.Meta != "" {
					rightW = ansi.Width(r.Meta)
				}

				name := ansi.PadRight(ansi.Truncate(r.Name, nameColW, "…"), nameColW)
				leftW := 2 + dotW + nameColW
				descText := ""
				if p.opts.ShowInlineDesc && strings.TrimSpace(r.Description) != "" {
					descRoom := innerW - leftW - rightW - 5
					if rightW == 0 {
						descRoom = innerW - leftW - 3
					}
					if descRoom >= 12 {
						cleanDesc := strings.Join(strings.Fields(r.Description), " ")
						descText = ansi.Truncate(cleanDesc, descRoom, "…")
						leftW += 2 + ansi.Width(descText)
					}
				}

				if isSel {
					spans := []surfaceSpan{
						{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
						{text: " ", style: th.Style()},
					}
					if dotW > 0 {
						spans = append(spans, surfaceSpan{text: dotText, style: dotStyle}, surfaceSpan{text: "  ", style: th.Style()})
					}
					spans = append(spans, surfaceSpan{text: name, style: th.Style().Fg(th.TextBright).Bold()})
					if descText != "" {
						spans = append(spans, surfaceSpan{text: "  ", style: th.Style()}, surfaceSpan{text: descText, style: th.Style().Fg(th.Muted)})
					}
					if rightW > 0 {
						gap := max(2, innerW-1-leftW-rightW)
						spans = append(spans, surfaceSpan{text: strings.Repeat(" ", gap), style: th.Style()})
						if r.Meta != "" {
							spans = append(spans, surfaceSpan{text: r.Meta, style: th.Style().Fg(th.Dim)})
							if r.StateLabel != "" {
								spans = append(spans, surfaceSpan{text: "  ", style: th.Style()})
							}
						}
						if r.StateLabel != "" {
							spans = append(spans, surfaceSpan{text: r.StateLabel, style: rowStateStyle(r, th)})
						}
					}
					body = append(body, renderSurfaceRow(th, innerW, spans...))
					continue
				}

				dot := ""
				if dotW > 0 {
					dot = dotStyle.Render(dotText) + "  "
				}
				left := "  " + dot + th.Fg(th.Text, name)
				if descText != "" {
					left += "  " + th.Fg(th.Muted, descText)
				}
				right := ""
				if r.Meta != "" && r.StateLabel != "" {
					right = th.Fg(th.Dim, r.Meta) + "  " + renderRowStateLabel(r, th)
				} else if r.StateLabel != "" {
					right = renderRowStateLabel(r, th)
				} else if r.Meta != "" {
					right = th.Fg(th.Dim, r.Meta)
				}

				var row string
				if right == "" {
					row = left
				} else if leftW+2+rightW < innerW {
					row = left + strings.Repeat(" ", innerW-1-leftW-rightW) + right
				} else {
					row = left + "  " + right
				}
				body = append(body, ansi.Truncate(row, innerW, "…"))
			}
			if end < len(p.filtered) {
				body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
			}
		}
		for len(body) < listAreaH {
			body = append(body, "")
		}

		tabTotal := len(p.allRows)
		if hasTabs {
			tabTotal = p.tabRowCount(p.activeTab)
		}

		return RenderCard(ctx, cols, CardFrame{
			Glyph:         p.opts.Glyph,
			Title:         p.opts.Title,
			Tagline:       p.opts.Tagline,
			Tabs:          p.opts.Tabs,
			ActiveTab:     p.activeTab,
			Searchable:    p.opts.Searchable,
			SearchQuery:   string(p.query),
			SearchHint:    p.opts.SearchHint,
			SearchCount:   formatFilterCount(len(p.filtered), tabTotal),
			Focused:       p.focused,
			ShowCursor:    true,
			Body:          body,
			MinBodyHeight: listAreaH,
			Footer:        footer,
			Hints:         p.opts.Hints,
		})
	})
}

func statusDotParts(enabled, warning, errored bool, th *theme.Theme) (string, theme.Style) {
	switch {
	case errored:
		return "✗", th.Style().Fg(th.Error)
	case warning:
		return "◐", th.Style().Fg(th.Warning)
	case enabled:
		return "●", th.Style().Fg(th.Success)
	default:
		return "○", th.Style().Fg(th.Dim)
	}
}

func rowStateStyle(r ListRow, th *theme.Theme) theme.Style {
	switch {
	case r.Error:
		return th.Style().Fg(th.Error)
	case r.Warning:
		return th.Style().Fg(th.Warning)
	case r.Enabled:
		return th.Style().Fg(th.Success)
	default:
		return th.Style().Fg(th.Dim)
	}
}

func renderRowStateLabel(r ListRow, th *theme.Theme) string {
	return rowStateStyle(r, th).Render(r.StateLabel)
}
