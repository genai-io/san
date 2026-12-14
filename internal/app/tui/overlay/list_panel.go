package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// ListRow represents one row inside a generic bordered ListPanel.
type ListRow struct {
	ID          string
	Name        string
	Meta        string // right/secondary column (scope badge, model, status, count)
	Description string // 2-line detail footer when selected
	DetailBody  string // optional full scrollable detail shown on Enter when DetailOnEnter is set
	Enabled     bool
	Warning     bool
	Error       bool
	Selected    bool // radio mark style when UseRadio is true
}

// ListPanelOptions configures a bordered, searchable San list overlay.
type ListPanelOptions struct {
	Glyph             string
	Title             string
	Tagline           string
	SearchHint        string
	EmptyMessage      string
	Hints             string
	Searchable        bool
	ShowStatusDot     bool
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
	p.applyFilter()
	return p
}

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
	q := strings.ToLower(strings.TrimSpace(string(p.query)))
	if q == "" {
		p.filtered = p.allRows
	} else {
		out := make([]ListRow, 0, len(p.allRows))
		for _, r := range p.allRows {
			hay := strings.ToLower(r.Name + " " + r.Meta + " " + r.Description)
			if strings.Contains(hay, q) {
				out = append(out, r)
			}
		}
		p.filtered = out
	}
	if p.selected >= len(p.filtered) {
		p.selected = max(0, len(p.filtered)-1)
	}
	p.scrollTop = 0
	p.Invalidate()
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

		budget := CardBodyHeight(ctx.Viewport.Height, false, p.opts.Searchable)
		var footer []string
		if p.selected >= 0 && p.selected < len(p.filtered) {
			if desc := strings.TrimSpace(p.filtered[p.selected].Description); desc != "" {
				wrapped := ansi.Wrap(th.Fg(th.Muted, desc), max(1, innerW-2))
				if len(wrapped) > 2 {
					wrapped = wrapped[:2]
					wrapped[1] = ansi.Truncate(wrapped[1], max(1, innerW-3), "…")
				}
				for _, dl := range wrapped {
					footer = append(footer, "  "+dl)
				}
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
		baseY := 3 // border (0) + header (1) + rule (2)
		if p.opts.Searchable {
			baseY += 2 // search row + spacer
		}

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
			nameColW = min(nameColW, max(16, innerW-20))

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
				if p.opts.RadioSelect {
					if r.Selected {
						dot = th.Fg(th.Focus, "●") + "  "
					} else {
						dot = th.Fg(th.Dim, "○") + "  "
					}
				} else if p.opts.ShowStatusDot {
					dot = dotForState(r.Enabled, r.Warning, r.Error, th) + "  "
				}

				name := ansi.PadRight(ansi.Truncate(r.Name, nameColW, "…"), nameColW)
				meta := ""
				if r.Meta != "" {
					meta = "  " + th.Fg(th.Dim, r.Meta)
				}
				var row string
				if isSel {
					row = th.Style().Fg(th.Focus).Bold().Render("▸ ") + dot + th.Style().Fg(th.TextBright).Bold().Render(name) + meta
				} else {
					row = "  " + dot + th.Fg(th.Text, name) + meta
				}
				body = append(body, ansi.Truncate(row, innerW, "…"))
			}
			if end < len(p.filtered) {
				body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
			}
		}

		return RenderCard(ctx, cols, CardFrame{
			Glyph:         p.opts.Glyph,
			Title:         p.opts.Title,
			Tagline:       p.opts.Tagline,
			Searchable:    p.opts.Searchable,
			SearchQuery:   string(p.query),
			SearchHint:    p.opts.SearchHint,
			SearchCount:   formatFilterCount(len(p.filtered), len(p.allRows)),
			Focused:       p.focused,
			ShowCursor:    true,
			Body:          body,
			MinBodyHeight: min(max(4, len(p.allRows)), budget-len(footer)),
			Footer:        footer,
			Status:        p.statusText,
			StatusErr:     p.statusErr,
			Hints:         p.opts.Hints,
		}).Rows
	})
}
