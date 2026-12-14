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
// /tree, /memory, /history, /group, /loop, and /flow.
type ListPanel struct {
	tui.Cache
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
	p.Invalidate()
}

func (p *ListPanel) SetStatus(text string, isErr bool) {
	p.statusText = text
	p.statusErr = isErr
	p.Invalidate()
}

func (p *ListPanel) clearConfirm() {
	if p.confirmAction != "" {
		p.confirmAction = ""
		p.confirmRowID = ""
		p.statusText = ""
		p.statusErr = false
	}
}

func (p *ListPanel) Focused() bool     { return p.focused }
func (p *ListPanel) SetFocused(f bool) { p.focused = f; p.Invalidate() }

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
	p.Invalidate()
}

func (p *ListPanel) switchTab(idx int) {
	if len(p.opts.Tabs) <= 1 || idx < 0 || idx >= len(p.opts.Tabs) || idx == p.activeTab {
		return
	}
	p.clearConfirm()
	p.activeTab = idx
	p.selected = 0
	p.scrollTop = 0
	p.applyFilter()
}

func (p *ListPanel) HandlePaste(ev term.PasteEvent) tui.KeyResult {
	if !p.opts.Searchable || p.inDetail {
		return tui.KeyResult{Handled: true}
	}
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(ev.Text))
	if clean != "" {
		p.clearConfirm()
		p.query = append(p.query, []rune(clean)...)
		p.applyFilter()
	}
	return tui.KeyResult{Handled: true, Render: true}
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
		p.Invalidate()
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

func (p *ListPanel) HandleKey(k term.KeyEvent) tui.KeyResult {
	if p.inDetail {
		switch k.Code {
		case term.KeyEscape, term.KeyBackspace:
			p.inDetail = false
			p.detailScroll = 0
			p.Invalidate()
		case term.KeyUp:
			p.detailScroll = max(0, p.detailScroll-1)
			p.Invalidate()
		case term.KeyDown:
			if p.detailScroll+1 < len(p.detailLines) {
				p.detailScroll++
				p.Invalidate()
			}
		case term.KeyPgUp:
			p.detailScroll = max(0, p.detailScroll-8)
			p.Invalidate()
		case term.KeyPgDown:
			p.detailScroll = min(max(0, len(p.detailLines)-1), p.detailScroll+8)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}

	switch k.Code {
	case term.KeyEscape:
		if p.confirmAction != "" {
			p.clearConfirm()
			p.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
		if p.opts.Searchable && len(p.query) > 0 {
			p.query = p.query[:0]
			p.applyFilter()
			return tui.KeyResult{Handled: true, Render: true}
		}
		if p.opts.OnCancel != nil {
			p.opts.OnCancel()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyTab:
		if len(p.opts.Tabs) > 1 {
			if k.Mod.Has(term.ModShift) {
				p.switchTab((p.activeTab - 1 + len(p.opts.Tabs)) % len(p.opts.Tabs))
			} else {
				p.switchTab((p.activeTab + 1) % len(p.opts.Tabs))
			}
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyLeft:
		if len(p.opts.Tabs) > 1 && len(p.query) == 0 {
			p.switchTab((p.activeTab - 1 + len(p.opts.Tabs)) % len(p.opts.Tabs))
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRight:
		if len(p.opts.Tabs) > 1 && len(p.query) == 0 {
			p.switchTab((p.activeTab + 1) % len(p.opts.Tabs))
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		p.clearConfirm()
		if len(p.filtered) > 0 {
			p.selected = (p.selected - 1 + len(p.filtered)) % len(p.filtered)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		p.clearConfirm()
		if len(p.filtered) > 0 {
			p.selected = (p.selected + 1) % len(p.filtered)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		p.activateSelected()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyBackspace:
		p.clearConfirm()
		if p.opts.Searchable && len(p.query) > 0 {
			p.query = p.query[:len(p.query)-1]
			p.applyFilter()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		// Ctrl+<key> invokes configured shortcuts safely without colliding with search typing.
		if k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			if p.opts.Shortcuts != nil {
				if action, ok := p.opts.Shortcuts[k.Rune]; ok {
					p.triggerShortcut(k.Rune, action)
					return tui.KeyResult{Handled: true, Render: true}
				}
			}
			return tui.KeyResult{Handled: true}
		}
		if k.Mod.Has(term.ModAlt) {
			return tui.KeyResult{Handled: true}
		}
		if k.Rune == ' ' && (!p.opts.Searchable || len(p.query) == 0) {
			p.clearConfirm()
			if p.selected >= 0 && p.selected < len(p.filtered) && p.opts.OnAction != nil {
				p.opts.OnAction(p.filtered[p.selected], "space")
			}
			return tui.KeyResult{Handled: true, Render: true}
		}
		// Plain-letter shortcuts only apply on non-searchable panels; searchable panels
		// always route plain letters into the search input so typing never deletes/stops.
		if !p.opts.Searchable && p.opts.Shortcuts != nil {
			if action, ok := p.opts.Shortcuts[k.Rune]; ok {
				p.triggerShortcut(k.Rune, action)
				return tui.KeyResult{Handled: true, Render: true}
			}
		}
		if p.opts.Searchable {
			p.clearConfirm()
			p.query = append(p.query, k.Rune)
			p.applyFilter()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (p *ListPanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		if p.inDetail {
			p.detailScroll = max(0, min(max(0, len(p.detailLines)-1), p.detailScroll+e.WheelDelta))
			p.Invalidate()
			return tui.MouseResult{Handled: true, Render: true}
		}
		if len(p.filtered) > 0 {
			p.clearConfirm()
			if e.WheelDelta < 0 {
				p.selected = max(0, p.selected-1)
			} else {
				p.selected = min(len(p.filtered)-1, p.selected+1)
			}
			p.Invalidate()
		}
		return tui.MouseResult{Handled: true, Render: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft && !p.inDetail {
		if len(p.opts.Tabs) > 1 && e.Y == p.tabRowY {
			for i, sp := range p.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					p.switchTab(i)
					return tui.MouseResult{Handled: true, Render: true}
				}
			}
		}
		if e.Y >= p.firstListY && p.visibleEnd > p.scrollTop {
			idx := p.scrollTop + (e.Y - p.firstListY)
			if idx >= p.scrollTop && idx < p.visibleEnd && idx < len(p.filtered) {
				if p.selected == idx {
					p.activateSelected()
				} else {
					p.clearConfirm()
					p.selected = idx
					p.Invalidate()
				}
				return tui.MouseResult{Handled: true, Render: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *ListPanel) Render(ctx tui.RenderContext, width int) tui.Lines {
	return p.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)

		if p.inDetail {
			budget := CardBodyHeight(ctx.Viewport.Height, false, false)
			var body []string
			end := min(len(p.detailLines), p.detailScroll+budget)
			for _, l := range p.detailLines[p.detailScroll:end] {
				body = append(body, "  "+th.Fg(th.Text, ansi.Truncate(l, max(1, innerW-2), "…")))
			}
			return RenderCard(ctx, cols, CardFrame{
				Glyph:      p.opts.Glyph,
				Title:      p.opts.Title,
				Breadcrumb: p.detailTitle,
				Focused:    p.focused,
				Body:       body,
				Hints:      "↑/↓ scroll · PgUp/PgDn page · Esc back",
			}).Rows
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
		var footer []string
		if p.selected >= 0 && p.selected < len(p.filtered) {
			sel := p.filtered[p.selected]
			if desc := strings.TrimSpace(sel.Description); desc != "" {
				wrapped := ansi.Wrap(th.Fg(th.Muted, desc), max(1, innerW-2))
				if len(wrapped) > 2 {
					wrapped = wrapped[:2]
					wrapped[1] = ansi.Truncate(wrapped[1], max(1, innerW-3), "…")
				}
				for _, dl := range wrapped {
					footer = append(footer, "  "+dl)
				}
			}
			if hint := strings.TrimSpace(sel.Hint); hint != "" {
				footer = append(footer, "  "+th.Fg(th.Dim, ansi.Truncate("hint: "+hint, max(1, innerW-2), "…")))
			}
		}

		listLimit := max(2, budget-len(footer)-2)
		if p.selected < p.scrollTop {
			p.scrollTop = p.selected
		}
		if p.selected >= p.scrollTop+listLimit {
			p.scrollTop = p.selected - listLimit + 1
		}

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

			end := min(len(p.filtered), p.scrollTop+listLimit)
			p.firstListY = baseY
			if p.scrollTop > 0 {
				body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
				p.firstListY++
			}
			p.visibleEnd = end
			for i := p.scrollTop; i < end; i++ {
				r := p.filtered[i]
				isSel := i == p.selected

				dot := ""
				dotW := 0
				if p.opts.RadioSelect {
					if r.Selected {
						dot = th.Fg(th.Focus, "●") + "  "
					} else {
						dot = th.Fg(th.Dim, "○") + "  "
					}
					dotW = 3
				} else if p.opts.ShowStatusDot {
					dot = dotForState(r.Enabled, r.Warning, r.Error, th) + "  "
					dotW = 3
				}

				// Compose right-aligned column: optional dim Meta + optional semantic StateLabel.
				right := ""
				rightW := 0
				if r.Meta != "" && r.StateLabel != "" {
					right = th.Fg(th.Dim, r.Meta) + "  " + renderRowStateLabel(r, th)
					rightW = ansi.Width(r.Meta) + 2 + ansi.Width(r.StateLabel)
				} else if r.StateLabel != "" {
					right = renderRowStateLabel(r, th)
					rightW = ansi.Width(r.StateLabel)
				} else if r.Meta != "" {
					right = th.Fg(th.Dim, r.Meta)
					rightW = ansi.Width(r.Meta)
				}

				name := ansi.PadRight(ansi.Truncate(r.Name, nameColW, "…"), nameColW)
				var left string
				if isSel {
					left = th.Style().Fg(th.Focus).Bold().Render("▸ ") + dot + th.Style().Fg(th.TextBright).Bold().Render(name)
				} else {
					left = "  " + dot + th.Fg(th.Text, name)
				}
				leftW := 2 + dotW + nameColW

				// Inline muted description when enabled and space permits without crowding right column.
				if p.opts.ShowInlineDesc && strings.TrimSpace(r.Description) != "" {
					descRoom := innerW - leftW - rightW - 4
					if rightW == 0 {
						descRoom = innerW - leftW - 2
					}
					if descRoom >= 12 {
						cleanDesc := strings.Join(strings.Fields(r.Description), " ")
						trunc := ansi.Truncate(cleanDesc, descRoom, "…")
						left += "  " + th.Fg(th.Muted, trunc)
						leftW += 2 + ansi.Width(trunc)
					}
				}

				var row string
				if right == "" {
					row = left
				} else if leftW+2+rightW <= innerW {
					row = left + strings.Repeat(" ", innerW-leftW-rightW) + right
				} else {
					row = left + "  " + right
				}
				body = append(body, ansi.Truncate(row, innerW, "…"))
			}
			if end < len(p.filtered) {
				body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
			}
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
			MinBodyHeight: min(max(5, tabTotal), budget-len(footer)),
			Footer:        footer,
			Status:        p.statusText,
			StatusErr:     p.statusErr,
			Hints:         p.opts.Hints,
		}).Rows
	})
}

func renderRowStateLabel(r ListRow, th *theme.Theme) string {
	switch {
	case r.Error:
		return th.Fg(th.Error, r.StateLabel)
	case r.Warning:
		return th.Fg(th.Warning, r.StateLabel)
	case r.Enabled:
		return th.Fg(th.Success, r.StateLabel)
	default:
		return th.Fg(th.Dim, r.StateLabel)
	}
}
