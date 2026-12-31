package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// TreeFilterMode controls which session tree nodes are visible in TreePanel.
type TreeFilterMode int

const (
	TreeFilterDefault TreeFilterMode = iota
	TreeFilterUser
	TreeFilterLabeled
	TreeFilterAll
)

// TreeDetailSectionKind classifies one structured block in the node inspector.
type TreeDetailSectionKind int

const (
	TreeDetailMeta TreeDetailSectionKind = iota
	TreeDetailThinking
	TreeDetailText
	TreeDetailReminder
	TreeDetailToolCall
	TreeDetailToolResult
	TreeDetailToolError
	TreeDetailSummary
)

// TreeDetailSection is one styled module inside the Space/Ctrl+O node inspector.
type TreeDetailSection struct {
	Kind  TreeDetailSectionKind
	Title string
	Body  string
}

// TreeNodeItem represents a single compacted row in the /tree overlay.
type TreeNodeItem struct {
	Seq            uint64
	Prefix         string // tree connector prefix (e.g. "├─ ", "└─ ", "│  ")
	Kind           string // "root", "user", "ai", "tool", "compact", "branch", "edit"
	Label          string // optional bookmark label
	Preview        string // single-line summary (with system-reminder stripped)
	Meta           string // concise footer metadata (e.g. "10:42 · 2 tool calls")
	Time           string // compact right-aligned HH:MM timestamp
	FullText       string // fallback detail text when LoadDetail returns empty
	OnActiveBranch bool   // true on the path from root to HEAD
	IsHead         bool   // true for the current HEAD node
	HasError       bool   // true when a tool result contains an error
	IsToolCall     bool   // true when an ai node represents tool calls
}

// TreePanelOptions configures the dedicated /tree session branch overlay.
type TreePanelOptions struct {
	BranchCount     int
	BranchCountFunc func() int
	BuildRows       func(mode TreeFilterMode) []TreeNodeItem
	LoadDetail      func(item TreeNodeItem) []TreeDetailSection
	CanSummarize    func(seq uint64) bool
	OnLabel         func(seq uint64, label string) error
	OnFork          func(seq uint64)
	OnExport        func(seq uint64) (string, error)
	OnOpenURL       func(url string)
	OnSwitch        func(seq uint64, summarize bool, focus string)
	OnCancel        func()
}

// TreePanel renders a fixed-height, single-line tree view of the current
// session's branches with clear active-path vs inactive-branch styling, a
// structured Space/Ctrl+O node inspector, Tab filter switching
// (Default / User / Labeled / All), Ctrl+L inline labeling, Ctrl+F node fork,
// and Enter / Ctrl+S branch switching (with optional summary focus).
type TreePanel struct {
	tui.Node
	opts      TreePanelOptions
	mode      TreeFilterMode
	allRows   []TreeNodeItem
	filtered  []TreeNodeItem
	query     []rune
	selected  int
	scrollTop int
	focused   bool

	inDetail       bool
	detailSeq      uint64
	detailTitle    string
	detailSections []TreeDetailSection
	detailScroll   int
	detailAtEnd    bool

	labeling       bool
	labelSeq       uint64
	labelInput     []rune
	summarizing    bool
	summarizeSeq   uint64
	summarizeInput []rune
	statusText     string
	statusErr      bool

	tabSpans   []tabSpan
	tabRowY    int
	firstListY int
	visibleEnd int
	lastRows   []string
}

var treeFilterTabs = []string{"Default", "User", "Labeled", "All"}

func NewTreePanel(opts TreePanelOptions) *TreePanel {
	p := &TreePanel{
		opts: opts,
		mode: TreeFilterDefault,
	}
	p.rebuildRows(true)
	return p
}

func (p *TreePanel) rebuildRows(selectHead bool) {
	var prevSeq uint64
	if !selectHead && p.selected >= 0 && p.selected < len(p.filtered) {
		prevSeq = p.filtered[p.selected].Seq
	}
	if p.opts.BuildRows != nil {
		p.allRows = p.opts.BuildRows(p.mode)
	} else {
		p.allRows = nil
	}
	p.applyFilter(selectHead, prevSeq)
}

func (p *TreePanel) applyFilter(selectHead bool, preferSeq uint64) {
	q := strings.ToLower(strings.TrimSpace(string(p.query)))
	p.filtered = p.filtered[:0]
	for _, item := range p.allRows {
		if q != "" {
			hay := strings.ToLower(fmt.Sprintf("#%d %s %s %s %s", item.Seq, item.Kind, item.Label, item.Preview, item.FullText))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		p.filtered = append(p.filtered, item)
	}

	p.selected = 0
	if preferSeq != 0 {
		for i, item := range p.filtered {
			if item.Seq == preferSeq {
				p.selected = i
				break
			}
		}
	} else if selectHead {
		for i, item := range p.filtered {
			if item.IsHead {
				p.selected = i
				break
			}
		}
	}
	if preferSeq == 0 {
		p.scrollTop = 0
	}
	p.Changed()
}

func (p *TreePanel) ensureVisible(maxRows int) {
	if maxRows < 1 {
		maxRows = 1
	}
	if p.selected < p.scrollTop {
		p.scrollTop = p.selected
	}
	if p.selected >= p.scrollTop+maxRows {
		p.scrollTop = p.selected - maxRows + 1
	}
	maxTop := max(0, len(p.filtered)-maxRows)
	if p.scrollTop > maxTop {
		p.scrollTop = maxTop
	}
	if p.scrollTop < 0 {
		p.scrollTop = 0
	}
}

func (p *TreePanel) clearStatus() {
	p.statusText = ""
	p.statusErr = false
}

func (p *TreePanel) Focused() bool { return p.focused }

func (p *TreePanel) SetFocused(focused bool) {
	p.focused = focused
	p.Changed()
}

func (p *TreePanel) openDetail() {
	if len(p.filtered) == 0 || p.selected < 0 || p.selected >= len(p.filtered) {
		return
	}
	sel := p.filtered[p.selected]
	title := fmt.Sprintf("#%d %s", sel.Seq, sel.Kind)
	if sel.Label != "" {
		title += " [" + sel.Label + "]"
	}
	var sections []TreeDetailSection
	if p.opts.LoadDetail != nil {
		sections = p.opts.LoadDetail(sel)
	}
	if len(sections) == 0 {
		raw := strings.TrimSpace(sel.FullText)
		if raw == "" {
			raw = sel.Preview
		}
		if raw == "" {
			raw = "(empty node)"
		}
		sections = []TreeDetailSection{{Kind: TreeDetailText, Title: sel.Kind, Body: raw}}
	}
	p.clearStatus()
	p.inDetail = true
	p.detailSeq = sel.Seq
	p.detailTitle = title
	p.detailSections = sections
	p.detailScroll = 0
	p.detailAtEnd = false
	p.Changed()
}

func (p *TreePanel) HandlePaste(ev term.PasteEvent) bool {
	if p.inDetail {
		return true
	}
	cleaned := strings.Join(strings.Fields(ev.Text), " ")
	if cleaned == "" {
		return true
	}
	if p.labeling {
		p.labelInput = append(p.labelInput, []rune(cleaned)...)
		p.Changed()
		return true
	}
	if p.summarizing {
		p.summarizeInput = append(p.summarizeInput, []rune(cleaned)...)
		p.Changed()
		return true
	}
	p.clearStatus()
	var prevSeq uint64
	if p.selected >= 0 && p.selected < len(p.filtered) {
		prevSeq = p.filtered[p.selected].Seq
	}
	p.query = append(p.query, []rune(cleaned)...)
	p.applyFilter(false, prevSeq)
	return true
}

func (p *TreePanel) HandleKey(ev term.KeyEvent) bool {
	if p.labeling {
		switch ev.Code {
		case term.KeyEscape:
			p.labeling = false
			p.labelInput = nil
			p.statusText = ""
			p.statusErr = false
			p.Changed()
		case term.KeyEnter:
			label := strings.TrimSpace(string(p.labelInput))
			seq := p.labelSeq
			p.labeling = false
			p.labelInput = nil
			if p.opts.OnLabel != nil {
				if err := p.opts.OnLabel(seq, label); err != nil {
					p.statusText = err.Error()
					p.statusErr = true
				} else {
					if label == "" {
						p.statusText = fmt.Sprintf("Cleared label on #%d", seq)
					} else {
						p.statusText = fmt.Sprintf("Labeled #%d as [%s]", seq, label)
					}
					p.statusErr = false
					p.rebuildRows(false)
				}
			}
			p.Changed()
		case term.KeyBackspace:
			if len(p.labelInput) > 0 {
				p.labelInput = p.labelInput[:len(p.labelInput)-1]
				p.Changed()
			}
		case term.KeyRune:
			if ev.Mod.Has(term.ModCtrl) && (ev.Rune == 'u' || ev.Rune == 'U') {
				p.labelInput = nil
				p.Changed()
			} else if !ev.Mod.Has(term.ModCtrl) && !ev.Mod.Has(term.ModAlt) && ev.Rune >= 32 {
				p.labelInput = append(p.labelInput, ev.Rune)
				p.Changed()
			}
		}
		return true
	}

	if p.summarizing {
		switch ev.Code {
		case term.KeyEscape:
			p.summarizing = false
			p.summarizeInput = nil
			p.statusText = ""
			p.statusErr = false
			p.Changed()
		case term.KeyEnter:
			focus := strings.TrimSpace(string(p.summarizeInput))
			seq := p.summarizeSeq
			p.summarizing = false
			p.summarizeInput = nil
			if p.opts.OnSwitch != nil {
				p.opts.OnSwitch(seq, true, focus)
			}
			p.Changed()
		case term.KeyBackspace:
			if len(p.summarizeInput) > 0 {
				p.summarizeInput = p.summarizeInput[:len(p.summarizeInput)-1]
				p.Changed()
			}
		case term.KeyRune:
			if ev.Mod.Has(term.ModCtrl) && (ev.Rune == 'u' || ev.Rune == 'U') {
				p.summarizeInput = nil
				p.Changed()
			} else if !ev.Mod.Has(term.ModCtrl) && !ev.Mod.Has(term.ModAlt) && ev.Rune >= 32 {
				p.summarizeInput = append(p.summarizeInput, ev.Rune)
				p.Changed()
			}
		}
		return true
	}

	if p.inDetail {
		switch ev.Code {
		case term.KeyEscape, term.KeyBackspace:
			p.inDetail = false
			p.detailScroll = 0
			p.detailAtEnd = false
			p.Changed()
		case term.KeyEnter:
			if p.opts.OnSwitch != nil {
				seq := p.detailSeq
				p.inDetail = false
				p.detailScroll = 0
				p.detailAtEnd = false
				p.Changed()
				p.opts.OnSwitch(seq, false, "")
			}
		case term.KeyUp:
			p.detailAtEnd = false
			p.detailScroll = max(0, p.detailScroll-1)
			p.Changed()
		case term.KeyDown:
			if !p.detailAtEnd {
				p.detailScroll++
			}
			p.Changed()
		case term.KeyHome:
			p.detailAtEnd = false
			p.detailScroll = 0
			p.Changed()
		case term.KeyEnd:
			p.detailAtEnd = true
			p.Changed()
		case term.KeyPgUp:
			p.detailAtEnd = false
			p.detailScroll = max(0, p.detailScroll-12)
			p.Changed()
		case term.KeyPgDown:
			if !p.detailAtEnd {
				p.detailScroll += 12
			}
			p.Changed()
		case term.KeyRune:
			if ev.Rune == ' ' || (ev.Mod.Has(term.ModCtrl) && (ev.Rune == 'o' || ev.Rune == 'O')) {
				p.inDetail = false
				p.detailScroll = 0
				p.detailAtEnd = false
				p.Changed()
			}
		}
		return true
	}

	switch ev.Code {
	case term.KeyEscape:
		if len(p.query) > 0 {
			p.clearStatus()
			p.query = nil
			p.applyFilter(true, 0)
			return true
		}
		if p.opts.OnCancel != nil {
			p.opts.OnCancel()
		}
		return true

	case term.KeyUp:
		if p.selected > 0 {
			p.clearStatus()
			p.selected--
			p.Changed()
		}
		return true

	case term.KeyDown:
		if p.selected < len(p.filtered)-1 {
			p.clearStatus()
			p.selected++
			p.Changed()
		}
		return true

	case term.KeyPgUp:
		p.clearStatus()
		p.selected = max(0, p.selected-8)
		p.Changed()
		return true

	case term.KeyPgDown:
		if len(p.filtered) > 0 {
			p.clearStatus()
			p.selected = min(len(p.filtered)-1, p.selected+8)
			p.Changed()
		}
		return true

	case term.KeyHome:
		if len(p.filtered) > 0 {
			p.clearStatus()
			p.selected = 0
			p.Changed()
		}
		return true

	case term.KeyEnd:
		if len(p.filtered) > 0 {
			p.clearStatus()
			p.selected = len(p.filtered) - 1
			p.Changed()
		}
		return true

	case term.KeyTab:
		p.clearStatus()
		if ev.Mod.Has(term.ModShift) {
			p.mode = (p.mode + TreeFilterMode(len(treeFilterTabs)) - 1) % TreeFilterMode(len(treeFilterTabs))
		} else {
			p.mode = (p.mode + 1) % TreeFilterMode(len(treeFilterTabs))
		}
		p.rebuildRows(false)
		return true

	case term.KeyEnter:
		if len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
			if p.opts.OnSwitch != nil {
				p.opts.OnSwitch(p.filtered[p.selected].Seq, false, "")
			}
		}
		return true

	case term.KeyBackspace:
		if len(p.query) > 0 {
			p.clearStatus()
			var prevSeq uint64
			if p.selected >= 0 && p.selected < len(p.filtered) {
				prevSeq = p.filtered[p.selected].Seq
			}
			p.query = p.query[:len(p.query)-1]
			p.applyFilter(len(p.query) == 0, prevSeq)
		}
		return true

	case term.KeyRune:
		if ev.Mod.Has(term.ModCtrl) {
			switch ev.Rune {
			case 's', 'S':
				if p.opts.OnSwitch != nil && len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
					sel := p.filtered[p.selected]
					if p.opts.CanSummarize != nil && !p.opts.CanSummarize(sel.Seq) {
						if sel.IsHead {
							p.statusText = "Already at HEAD — nothing to summarize"
						} else {
							p.statusText = fmt.Sprintf("Nothing to summarize for #%d — press Enter to switch", sel.Seq)
						}
						p.statusErr = false
						p.Changed()
						return true
					}
					p.summarizing = true
					p.summarizeSeq = sel.Seq
					p.summarizeInput = nil
					p.statusText = ""
					p.statusErr = false
					p.Changed()
				}
				return true
			case 'f', 'F':
				if p.opts.OnFork != nil && len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
					p.opts.OnFork(p.filtered[p.selected].Seq)
				}
				return true
			case 'o', 'O':
				p.openDetail()
				return true
			case 'l', 'L':
				if p.opts.OnLabel != nil && len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
					sel := p.filtered[p.selected]
					p.labeling = true
					p.labelSeq = sel.Seq
					p.labelInput = []rune(sel.Label)
					p.statusText = ""
					p.statusErr = false
					p.Changed()
				}
				return true
			case 'e', 'E':
				if p.opts.OnExport != nil && len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
					sel := p.filtered[p.selected]
					if path, err := p.opts.OnExport(sel.Seq); err != nil {
						p.statusText = err.Error()
						p.statusErr = true
					} else {
						p.statusText = "Exported: " + path
						p.statusErr = false
					}
					p.Changed()
				}
				return true
			case 'u', 'U':
				p.clearStatus()
				p.query = nil
				p.applyFilter(true, 0)
				return true
			}
			return true
		}
		if !ev.Mod.Has(term.ModAlt) && ev.Rune == ' ' && len(p.query) == 0 {
			p.openDetail()
			return true
		}
		if !ev.Mod.Has(term.ModAlt) && ev.Rune >= 32 {
			p.clearStatus()
			p.query = append(p.query, ev.Rune)
			p.applyFilter(false, 0)
			return true
		}
	}
	return true
}

func (p *TreePanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if p.labeling || p.summarizing {
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MouseWheel {
		if p.inDetail {
			if e.WheelDelta < 0 {
				p.detailAtEnd = false
				p.detailScroll = max(0, p.detailScroll+e.WheelDelta)
			} else if !p.detailAtEnd {
				p.detailScroll = max(0, p.detailScroll+e.WheelDelta)
			}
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
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		if p.opts.OnOpenURL != nil && e.Y >= 0 && e.Y < len(p.lastRows) {
			if u := ansi.LinkAt(p.lastRows[e.Y], e.X); u != "" {
				p.opts.OnOpenURL(u)
				return tui.MouseResult{Handled: true}
			}
		}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft && !p.inDetail {
		if e.Y == p.tabRowY {
			for i, sp := range p.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					p.clearStatus()
					p.mode = TreeFilterMode(i)
					p.rebuildRows(false)
					return tui.MouseResult{Handled: true}
				}
			}
		}
		if e.Y >= p.firstListY && p.visibleEnd > p.scrollTop {
			idx := p.scrollTop + (e.Y - p.firstListY)
			if idx >= p.scrollTop && idx < p.visibleEnd && idx < len(p.filtered) {
				if idx == p.selected && p.opts.OnSwitch != nil {
					p.opts.OnSwitch(p.filtered[idx].Seq, false, "")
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

func (p *TreePanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		inner := max(1, cols-cardFrameWidth)

		// Keep the card outer height steady across Default/User/All and Detail
		// views so the overlay never jumps vertically when switching content.
		if p.inDetail {
			budget := CardBodyHeightFor(ctx.Viewport.Height, 96, 83, false, false)
			wrapped := p.renderDetailLines(inner, th)
			maxScroll := max(0, len(wrapped)-budget)
			if p.detailAtEnd {
				p.detailScroll = maxScroll
				p.detailAtEnd = false
			}
			p.detailScroll = max(0, min(p.detailScroll, maxScroll))
			end := min(len(wrapped), p.detailScroll+budget)
			body := make([]string, 0, budget)
			for _, l := range wrapped[p.detailScroll:end] {
				body = append(body, l)
			}
			hints := "↑/↓ scroll · PgUp/PgDn page · Home/End · Space/Esc back"
			if p.opts.OnSwitch != nil {
				hints = "↑/↓ scroll · PgUp/PgDn page · Home/End · Enter switch · Space/Esc back"
			}
			if len(wrapped) > budget {
				hints = fmt.Sprintf("lines %d–%d of %d · %s", p.detailScroll+1, end, len(wrapped), hints)
			}
			rows := RenderCard(ctx, cols, CardFrame{
				Glyph:         "⎇",
				Title:         "Session Tree",
				Breadcrumb:    p.detailTitle,
				Focused:       p.focused,
				Body:          body,
				MinBodyHeight: budget,
				MaxBodyHeight: budget,
				Hints:         hints,
			})
			p.lastRows = rows
			return rows
		}

		_, p.tabSpans = layoutTabStrip(th, treeFilterTabs, int(p.mode), inner)
		p.tabRowY = cardTabRowY

		budget := CardBodyHeightFor(ctx.Viewport.Height, 96, 80, true, true)
		var footer []string
		if budget >= 7 && len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
			footer = p.renderSelectionFooter(p.filtered[p.selected], inner, th, p.statusText != "")
		}
		footerRows := len(footer)
		if p.statusText != "" {
			footerRows++
		}
		listBudget := budget
		if footerRows > 0 {
			listBudget = max(1, budget-footerRows-1)
		}
		p.ensureVisible(listBudget)

		seqWidth := 2
		kindWidth := 4
		for _, item := range p.allRows {
			if w := len(fmt.Sprintf("#%d", item.Seq)); w > seqWidth {
				seqWidth = w
			}
			if w := ansi.Width(item.Kind); w > kindWidth {
				kindWidth = min(w, 7)
			}
		}

		body := make([]string, 0, listBudget)
		if len(p.filtered) == 0 {
			body = append(body, th.Fg(th.Muted, "  No matching tree nodes"))
			p.visibleEnd = 0
		} else {
			end := min(len(p.filtered), p.scrollTop+listBudget)
			p.visibleEnd = end
			for i := p.scrollTop; i < end; i++ {
				body = append(body, p.renderRow(p.filtered[i], i == p.selected, inner, seqWidth, kindWidth, th))
			}
		}
		p.firstListY = CardBodyStartY(true, true)

		count := ""
		if len(p.query) > 0 {
			count = fmt.Sprintf(" (%d/%d)", len(p.filtered), len(p.allRows))
		}
		badge := ""
		if len(p.filtered) > listBudget {
			badge = fmt.Sprintf("%d/%d", p.selected+1, len(p.filtered))
		}
		branchCount := p.opts.BranchCount
		if p.opts.BranchCountFunc != nil {
			branchCount = p.opts.BranchCountFunc()
		}
		labeledCount := 0
		for _, item := range p.allRows {
			if item.Label != "" {
				labeledCount++
			}
		}
		tagline := fmt.Sprintf("%d branch(es) · %d nodes · ● active · ○ other", max(1, branchCount), len(p.allRows))
		if labeledCount > 0 {
			tagline += fmt.Sprintf(" · ⚑ %d", labeledCount)
		}

		searchQuery := string(p.query)
		searchHint := "Filter by text, tool, #seq, or label..."
		inspectHint := "Space inspect"
		if len(p.query) > 0 {
			inspectHint = "Ctrl+O inspect"
		}
		hintParts := []string{
			"Enter switch",
			inspectHint,
			"Ctrl+S summarize",
			"Ctrl+L label",
		}
		if p.opts.OnFork != nil {
			hintParts = append(hintParts, "Ctrl+F fork")
		}
		if p.opts.OnExport != nil {
			hintParts = append(hintParts, "Ctrl+E export")
		}
		hintParts = append(hintParts, "Tab filter", "Esc close")
		hints := strings.Join(hintParts, " · ")
		if p.labeling {
			searchQuery = string(p.labelInput)
			searchHint = fmt.Sprintf("Label #%d (Enter to save, empty to clear)...", p.labelSeq)
			count = ""
			badge = fmt.Sprintf("label #%d", p.labelSeq)
			hints = "Type label · Enter save · Ctrl+U clear · Esc cancel"
		} else if p.summarizing {
			searchQuery = string(p.summarizeInput)
			searchHint = fmt.Sprintf("Optional focus for summary to #%d (Enter to switch)...", p.summarizeSeq)
			count = ""
			badge = fmt.Sprintf("summarize #%d", p.summarizeSeq)
			hints = "Optional focus · Enter summarize & switch · Ctrl+U clear · Esc cancel"
		}

		rows := RenderCard(ctx, cols, CardFrame{
			Glyph:         "⎇",
			Title:         "Session Tree",
			Tagline:       tagline,
			Tabs:          treeFilterTabs,
			ActiveTab:     int(p.mode),
			Searchable:    true,
			SearchQuery:   searchQuery,
			SearchHint:    searchHint,
			SearchCount:   count,
			SearchBadge:   badge,
			Focused:       p.focused,
			ShowCursor:    p.focused,
			Body:          body,
			MinBodyHeight: budget,
			MaxBodyHeight: budget,
			Footer:        footer,
			Status:        p.statusText,
			StatusErr:     p.statusErr,
			Hints:         hints,
		})
		p.lastRows = rows
		return rows
	})
}

func (p *TreePanel) renderSelectionFooter(item TreeNodeItem, width int, th *theme.Theme, compact bool) []string {
	var metaParts []string
	metaParts = append(metaParts, fmt.Sprintf("#%d", item.Seq))
	metaParts = append(metaParts, item.Kind)
	if item.Label != "" {
		metaParts = append(metaParts, "⚑ "+item.Label)
	}
	if item.Meta != "" {
		metaParts = append(metaParts, item.Meta)
	}
	switch {
	case item.IsHead:
		metaParts = append(metaParts, "HEAD")
	case item.OnActiveBranch:
		metaParts = append(metaParts, "active branch")
	default:
		metaParts = append(metaParts, "other branch")
	}
	if !item.IsHead {
		if item.Kind == "user" {
			metaParts = append(metaParts, "Enter edits prompt")
		} else {
			metaParts = append(metaParts, "Enter switches here")
		}
	}

	barColor := th.Border
	switch {
	case item.HasError:
		barColor = th.Error
	case item.IsHead:
		barColor = th.Focus
	case item.Kind == "user":
		barColor = th.Accent
	case item.OnActiveBranch:
		barColor = th.Success
	}
	gutter := th.Fg(barColor, "▎ ")
	textBudget := max(1, width-4)

	metaLine := "  " + gutter + th.Fg(th.Muted, ansi.Truncate(strings.Join(metaParts, " · "), textBudget, "…"))
	if compact {
		return []string{metaLine}
	}

	preview := strings.TrimSpace(item.Preview)
	if preview == "" {
		preview = strings.TrimSpace(strings.Join(strings.Fields(item.FullText), " "))
	}
	if preview == "" {
		preview = "(empty node)"
	}
	previewStyle := th.Style().Fg(th.Text)
	if item.HasError {
		previewStyle = th.Style().Fg(th.Error)
	} else if item.Kind == "user" || item.IsHead {
		previewStyle = th.Style().Fg(th.TextBright)
	}
	previewLine := "  " + gutter + previewStyle.Render(ansi.Truncate(preview, textBudget, "…"))
	return []string{metaLine, previewLine}
}

func (p *TreePanel) renderDetailLines(inner int, th *theme.Theme) []string {
	bodyW := max(1, inner-4)
	var out []string
	for idx, sec := range p.detailSections {
		if idx > 0 {
			out = append(out, "")
		}
		var icon string
		var hdrStyle, bodyStyle theme.Style
		var railColor theme.Color
		switch sec.Kind {
		case TreeDetailMeta:
			icon = "◈"
			hdrStyle = th.Style().Fg(th.Focus).Bold()
			bodyStyle = th.Style().Fg(th.Muted)
			railColor = th.Focus
		case TreeDetailThinking:
			icon = "◇"
			hdrStyle = th.Style().Fg(th.Muted).Bold()
			bodyStyle = th.Style().Fg(th.Muted)
			railColor = th.Border
		case TreeDetailReminder:
			icon = "⚡"
			hdrStyle = th.Style().Fg(th.Warning).Bold()
			bodyStyle = th.Style().Fg(th.Muted)
			railColor = th.Warning
		case TreeDetailToolCall:
			icon = "⚙"
			hdrStyle = th.Style().Fg(th.Focus).Bold()
			bodyStyle = th.Style().Fg(th.Text)
			railColor = th.Focus
		case TreeDetailToolResult:
			icon = "↩"
			hdrStyle = th.Style().Fg(th.Success).Bold()
			bodyStyle = th.Style().Fg(th.Text)
			railColor = th.Success
		case TreeDetailToolError:
			icon = "✕"
			hdrStyle = th.Style().Fg(th.Error).Bold()
			bodyStyle = th.Style().Fg(th.Error)
			railColor = th.Error
		case TreeDetailSummary:
			icon = "⎇"
			hdrStyle = th.Style().Fg(th.Success).Bold()
			bodyStyle = th.Style().Fg(th.Text)
			railColor = th.Success
		default:
			icon = "▸"
			hdrStyle = th.Style().Fg(th.TextBright).Bold()
			bodyStyle = th.Style().Fg(th.Text)
			railColor = th.Accent
		}

		rail := "  " + th.Fg(railColor, "│") + " "
		if sec.Title != "" {
			hdr := ansi.Truncate(icon+" "+sec.Title, max(1, inner-1), "…")
			out = append(out, " "+hdrStyle.Render(hdr))
		}
		normalized := strings.ReplaceAll(strings.ReplaceAll(sec.Body, "\r\n", "\n"), "\r", "\n")
		trimmed := strings.TrimRight(normalized, "\n")
		if strings.TrimSpace(trimmed) == "" {
			out = append(out, rail+th.Fg(th.Dim, "(empty)"))
			continue
		}
		rawLines := strings.Split(trimmed, "\n")
		for _, rl := range rawLines {
			clean := ansi.Strip(rl)
			if clean == "" {
				out = append(out, rail)
				continue
			}
			for _, wl := range wrapStyled(clean, bodyW, func(s string) string {
				return bodyStyle.Render(s)
			}) {
				out = append(out, rail+wl)
			}
		}
	}
	return out
}

func treeRoleStyle(item TreeNodeItem, th *theme.Theme) (glyph string, style theme.Style) {
	active := item.IsHead || item.OnActiveBranch
	switch item.Kind {
	case "user":
		glyph = "❯"
		if active {
			return glyph, th.Style().Fg(th.Accent).Bold()
		}
	case "ai":
		if item.IsToolCall {
			glyph = "⚙"
			if active {
				return glyph, th.Style().Fg(th.Focus)
			}
		} else {
			glyph = "✦"
			if active {
				return glyph, th.Style().Fg(th.TextBright)
			}
		}
	case "tool":
		glyph = "↩"
		if item.HasError {
			return "✕", th.Style().Fg(th.Error).Bold()
		}
		if active {
			return glyph, th.Style().Fg(th.Muted)
		}
	case "compact":
		glyph = "⊘"
		if active {
			return glyph, th.Style().Fg(th.Warning)
		}
	case "branch":
		glyph = "⎇"
		if active {
			return glyph, th.Style().Fg(th.Success)
		}
	case "edit":
		glyph = "✎"
		if active {
			return glyph, th.Style().Fg(th.Warning)
		}
	case "root":
		glyph = "◎"
		if active {
			return glyph, th.Style().Fg(th.Muted)
		}
	default:
		glyph = "·"
	}
	return glyph, th.Style().Fg(th.Dim)
}

func splitToolSegments(s string) []string {
	parts := strings.Split(s, ", ")
	if len(parts) <= 1 {
		return parts
	}
	out := []string{parts[0]}
	for _, p := range parts[1:] {
		if isToolSegment(p) {
			out = append(out, p)
		} else {
			out[len(out)-1] += ", " + p
		}
	}
	return out
}

func isToolSegment(seg string) bool {
	if seg == "" {
		return false
	}
	if idx := strings.Index(seg, " · "); idx > 0 && !strings.Contains(seg[:idx], " ") {
		return true
	}
	r := seg[0]
	return r >= 'A' && r <= 'Z'
}

func splitToolSegment(seg string) (name, rest string, ok bool) {
	if idx := strings.Index(seg, " · "); idx > 0 && !strings.Contains(seg[:idx], " ") {
		server := seg[:idx]
		after := seg[idx+len(" · "):]
		if toolName, arg, hasArg := strings.Cut(after, " "); hasArg {
			return server + " · " + toolName, " " + arg, true
		}
		return seg, "", false
	}
	if head, tail, found := strings.Cut(seg, " "); found && head != "" {
		return head, " " + tail, true
	}
	return seg, "", false
}

func appendErrSpans(spans []surfaceSpan, text string, baseStyle, errStyle theme.Style) []surfaceSpan {
	const tag = " [err]"
	for text != "" {
		idx := strings.Index(text, tag)
		if idx < 0 {
			spans = append(spans, surfaceSpan{text: text, style: baseStyle})
			break
		}
		if idx > 0 {
			spans = append(spans, surfaceSpan{text: text[:idx], style: baseStyle})
		}
		spans = append(spans, surfaceSpan{text: tag, style: errStyle})
		text = text[idx+len(tag):]
	}
	return spans
}

func appendPreviewSpans(spans []surfaceSpan, item TreeNodeItem, trunc string, baseStyle theme.Style, th *theme.Theme) []surfaceSpan {
	if strings.HasPrefix(trunc, "[thinking]") {
		rest := strings.TrimPrefix(trunc, "[thinking]")
		spans = append(spans, surfaceSpan{text: "[thinking]", style: th.Style().Fg(th.Muted).Italic()})
		if rest != "" {
			spans = append(spans, surfaceSpan{text: rest, style: th.Style().Fg(th.Muted)})
		}
		return spans
	}
	if item.Kind == "tool" || item.IsToolCall {
		toolNameStyle := th.Style().Fg(th.TextBright)
		argStyle := th.Style().Fg(th.Muted)
		errStyle := th.Style().Fg(th.Error).Bold()
		if !item.IsHead && !item.OnActiveBranch {
			toolNameStyle = th.Style().Fg(th.Dim)
			argStyle = th.Style().Fg(th.Dim)
		} else if item.IsHead {
			toolNameStyle = th.Style().Fg(th.TextBright).Bold()
			argStyle = th.Style().Fg(th.Text)
		}
		for idx, seg := range splitToolSegments(trunc) {
			if idx > 0 {
				spans = append(spans, surfaceSpan{text: ", ", style: th.Style().Fg(th.Dim)})
			}
			if head, tail, ok := splitToolSegment(seg); ok {
				spans = append(spans, surfaceSpan{text: head, style: toolNameStyle})
				spans = appendErrSpans(spans, tail, argStyle, errStyle)
			} else {
				spans = appendErrSpans(spans, seg, toolNameStyle, errStyle)
			}
		}
		return spans
	}
	return append(spans, surfaceSpan{text: trunc, style: baseStyle})
}

func clipPreview(preview string, avail int, hasErr bool) string {
	if ansi.Width(preview) <= avail {
		return preview
	}
	const errTag = " [err]"
	if hasErr && strings.Contains(preview, errTag) && avail > len(errTag)+4 {
		base := strings.TrimSuffix(preview, errTag)
		return ansi.Truncate(base, avail-len(errTag), "…") + errTag
	}
	return ansi.Truncate(preview, avail, "…")
}

func (p *TreePanel) renderRow(item TreeNodeItem, selected bool, width, seqWidth, kindWidth int, th *theme.Theme) string {
	var markerChar string
	var markerStyle, treeStyle, seqStyle, textStyle theme.Style
	switch {
	case item.IsHead:
		markerChar = "◆"
		markerStyle = th.Style().Fg(th.Focus).Bold()
		treeStyle = th.Style().Fg(th.Muted)
		seqStyle = th.Style().Fg(th.Focus).Bold()
		textStyle = th.Style().Fg(th.TextBright).Bold()
	case item.OnActiveBranch:
		markerChar = "●"
		markerStyle = th.Style().Fg(th.Success)
		treeStyle = th.Style().Fg(th.Muted)
		seqStyle = th.Style().Fg(th.Dim)
		switch item.Kind {
		case "user":
			textStyle = th.Style().Fg(th.TextBright)
		case "tool":
			textStyle = th.Style().Fg(th.Muted)
		default:
			textStyle = th.Style().Fg(th.Text)
		}
	default:
		markerChar = "○"
		markerStyle = th.Style().Fg(th.Dim)
		treeStyle = th.Style().Fg(th.Dim)
		seqStyle = th.Style().Fg(th.Dim)
		textStyle = th.Style().Fg(th.Dim)
	}

	lead := "  "
	leadStyle := th.Style().Fg(th.Focus).Bold()
	if selected {
		lead = "▸ "
	}

	seqText := fmt.Sprintf("%-*s", seqWidth, fmt.Sprintf("#%d", item.Seq))
	roleGlyph, roleStyle := treeRoleStyle(item, th)
	kindClipped := ansi.Truncate(item.Kind, kindWidth, "…")
	kindPad := strings.Repeat(" ", max(0, kindWidth-ansi.Width(kindClipped)))
	kindText := roleGlyph + " " + kindClipped + kindPad

	spans := []surfaceSpan{
		{text: lead, style: leadStyle},
	}
	if item.Prefix != "" {
		spans = append(spans, surfaceSpan{text: item.Prefix, style: treeStyle})
	}
	spans = append(spans,
		surfaceSpan{text: markerChar + " ", style: markerStyle},
		surfaceSpan{text: seqText + " ", style: seqStyle},
		surfaceSpan{text: kindText, style: roleStyle},
	)
	if item.Label != "" {
		labelStyle := th.Style().Fg(th.Warning).Bold()
		if !item.IsHead && !item.OnActiveBranch {
			labelStyle = th.Style().Fg(th.Dim)
		}
		maxLabelW := min(24, max(6, width/3))
		clippedLabel := ansi.Truncate(item.Label, maxLabelW, "…")
		spans = append(spans, surfaceSpan{text: "  ⚑ " + clippedLabel, style: labelStyle})
	}

	rightText := ""
	rightStyle := th.Style().Fg(th.Dim)
	if item.IsHead {
		rightText = " ◆ HEAD"
		rightStyle = th.Style().Fg(th.Focus).Bold()
	} else if item.Time != "" {
		rightText = " " + item.Time
	}
	rightWidth := ansi.Width(rightText)

	used := 0
	for _, sp := range spans {
		used += ansi.Width(sp.text)
	}
	if !item.IsHead && rightWidth > 0 && width-used-rightWidth < 20 {
		rightText = ""
		rightWidth = 0
	}

	previewSep := "  "
	if item.Label != "" {
		previewSep = " · "
	}
	avail := width - used - rightWidth - ansi.Width(previewSep) - 1
	if avail > 2 && item.Preview != "" {
		trunc := clipPreview(item.Preview, avail, item.HasError)
		sepStyle := th.Style()
		if item.Label != "" {
			sepStyle = th.Style().Fg(th.Dim)
		}
		spans = append(spans, surfaceSpan{text: previewSep, style: sepStyle})
		spans = appendPreviewSpans(spans, item, trunc, textStyle, th)
		used += ansi.Width(previewSep) + ansi.Width(trunc)
	}
	if rightText != "" && width-used-1 >= rightWidth {
		if pad := width - used - rightWidth - 1; pad > 0 {
			spans = append(spans, surfaceSpan{text: strings.Repeat(" ", pad), style: th.Style()})
		}
		spans = append(spans,
			surfaceSpan{text: rightText, style: rightStyle},
			surfaceSpan{text: " ", style: th.Style()},
		)
	}

	if selected {
		return renderSurfaceRow(th, width, spans...)
	}

	var b strings.Builder
	for _, sp := range spans {
		b.WriteString(sp.style.Render(sp.text))
	}
	line := ansi.Truncate(b.String(), width, "…")
	if pad := width - ansi.Width(line); pad > 0 {
		line += strings.Repeat(" ", pad)
	}
	return line
}
