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
	CreatedAt  time.Time
	LastActive time.Time
	Current    bool
	Forked     bool
	Workspace  string
}

// SessionTurnPreview is one human-readable user or assistant excerpt shown in
// the right-hand Master-Detail preview pane of /resume.
type SessionTurnPreview struct {
	Role      string // "user" or "assistant"
	Text      string
	ToolCount int
}

// SessionPreview holds the lazily loaded conversation excerpt for one session.
type SessionPreview struct {
	Turns   []SessionTurnPreview
	Omitted int // number of middle turns skipped between opening and recent turns
	Err     string
}

// SessionPickerOptions configures the dedicated /resume overlay card.
type SessionPickerOptions struct {
	Workspace   string
	NamedOnly   bool
	OnResume    func(item SessionItem)
	OnFork      func(item SessionItem)
	OnDelete    func(item SessionItem)
	OnRename    func(item SessionItem, newName string) error
	LoadPreview func(id string, onReady func(SessionPreview))
	OnCancel    func()
}

// SessionPicker renders a near-fullscreen Master-Detail conversation browser
// for /resume: scannable session list with custom /name priority and cohesive
// SurfaceBg selection on the left, live conversation excerpt preview on the
// right (gracefully collapsing to a spacious single column on narrow
// terminals), plus live search, Tab named-only filter, Ctrl+R in-place rename,
// Ctrl+F fork, and two-step Ctrl+D permanent delete confirmation.
type SessionPicker struct {
	tui.Cache
	opts         SessionPickerOptions
	items        []SessionItem
	filtered     []SessionItem
	namedOnly    bool
	query        string
	cursor       int
	offset       int
	visibleSlots int
	focused      bool
	status       string
	statusErr    bool
	confirmDelID string

	renaming    bool
	renameID    string
	renameInput string

	previews map[string]*SessionPreview
	loading  map[string]bool

	now          func() time.Time
	rowItemIndex []int // maps body-relative row index -> filtered index (-1 for spacers/indicators)
	lastLeftEndX int   // overlay-local X boundary of left list column in split mode (0 when single-column)
}

func NewSessionPicker(items []SessionItem, opts SessionPickerOptions) *SessionPicker {
	p := &SessionPicker{
		opts:         opts,
		items:        append([]SessionItem(nil), items...),
		namedOnly:    opts.NamedOnly,
		visibleSlots: 8,
		previews:     make(map[string]*SessionPreview),
		loading:      make(map[string]bool),
	}
	p.applyFilter()
	p.ensureSelectedPreview()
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

// SetPreview caches a loaded conversation preview and refreshes the right pane.
func (p *SessionPicker) SetPreview(id string, prev SessionPreview) {
	delete(p.loading, id)
	cp := prev
	p.previews[id] = &cp
	p.Invalidate()
}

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
	p.ensureSelectedPreview()
	p.Invalidate()
}

func (p *SessionPicker) SetStatus(msg string, isErr bool) {
	p.status = msg
	p.statusErr = isErr
	p.Invalidate()
}

func (p *SessionPicker) ensureSelectedPreview() {
	if p.opts.LoadPreview == nil || p.cursor < 0 || p.cursor >= len(p.filtered) {
		return
	}
	id := p.filtered[p.cursor].ID
	if id == "" || p.previews[id] != nil || p.loading[id] {
		return
	}
	p.loading[id] = true
	p.opts.LoadPreview(id, func(prev SessionPreview) {
		p.SetPreview(id, prev)
	})
}

func (p *SessionPicker) namedCount() int {
	n := 0
	for _, it := range p.items {
		if it.Named {
			n++
		}
	}
	return n
}

func (p *SessionPicker) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(p.query))
	p.filtered = p.filtered[:0]
	for _, it := range p.items {
		if p.namedOnly && !it.Named {
			continue
		}
		if q == "" ||
			strings.Contains(strings.ToLower(it.Title), q) ||
			strings.Contains(strings.ToLower(it.Preview), q) ||
			strings.Contains(strings.ToLower(it.Model), q) ||
			strings.Contains(strings.ToLower(it.ID), q) {
			p.filtered = append(p.filtered, it)
		}
	}
	if p.cursor >= len(p.filtered) {
		p.cursor = max(0, len(p.filtered)-1)
	}
	if p.offset > p.cursor {
		p.offset = p.cursor
	}
}

func (p *SessionPicker) clearConfirm() bool {
	if p.confirmDelID == "" {
		return false
	}
	p.confirmDelID = ""
	p.status = ""
	p.statusErr = false
	return true
}

func (p *SessionPicker) move(delta int) {
	if len(p.filtered) == 0 {
		return
	}
	p.clearConfirm()
	p.cursor = (p.cursor + delta + len(p.filtered)) % len(p.filtered)
	p.ensureSelectedPreview()
	p.Invalidate()
}

func (p *SessionPicker) handleRenameKey(e term.KeyEvent) tui.KeyResult {
	switch e.String() {
	case "esc":
		p.renaming = false
		p.renameID = ""
		p.renameInput = ""
		p.status = ""
		p.statusErr = false
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case "enter":
		name := strings.TrimSpace(p.renameInput)
		var target SessionItem
		found := false
		for _, it := range p.filtered {
			if it.ID == p.renameID {
				target = it
				found = true
				break
			}
		}
		p.renaming = false
		p.renameID = ""
		p.renameInput = ""
		if found && p.opts.OnRename != nil {
			if err := p.opts.OnRename(target, name); err != nil {
				p.SetStatus(fmt.Sprintf("Rename failed: %v", err), true)
			} else if name == "" {
				p.SetStatus("Cleared custom session name", false)
			} else {
				p.SetStatus(fmt.Sprintf("Renamed to %q", name), false)
			}
		}
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case "backspace":
		if len(p.renameInput) > 0 {
			r := []rune(p.renameInput)
			p.renameInput = string(r[:len(r)-1])
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case "ctrl+u":
		p.renameInput = ""
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	}
	if e.Code == term.KeyRune && e.Mod == 0 {
		p.renameInput += string(e.Rune)
		p.Invalidate()
	}
	return tui.KeyResult{Handled: true}
}

func (p *SessionPicker) HandleKey(e term.KeyEvent) tui.KeyResult {
	if p.renaming {
		return p.handleRenameKey(e)
	}
	switch e.String() {
	case "esc":
		if p.confirmDelID != "" {
			p.clearConfirm()
			p.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
		if p.query != "" {
			p.query = ""
			p.applyFilter()
			p.ensureSelectedPreview()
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
			p.clearConfirm()
			p.opts.OnResume(p.filtered[p.cursor])
		}
		return tui.KeyResult{Handled: true, Render: true}

	case "tab":
		selectedID := ""
		if p.cursor >= 0 && p.cursor < len(p.filtered) {
			selectedID = p.filtered[p.cursor].ID
		}
		p.confirmDelID = ""
		p.status = ""
		p.statusErr = false
		p.namedOnly = !p.namedOnly
		p.cursor = 0
		p.offset = 0
		p.applyFilter()
		if selectedID != "" {
			for i, it := range p.filtered {
				if it.ID == selectedID {
					p.cursor = i
					break
				}
			}
		}
		p.ensureSelectedPreview()
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}

	case "ctrl+r":
		if p.cursor >= 0 && p.cursor < len(p.filtered) && p.opts.OnRename != nil {
			it := p.filtered[p.cursor]
			p.confirmDelID = ""
			p.renaming = true
			p.renameID = it.ID
			if it.Named {
				p.renameInput = it.Title
			} else {
				p.renameInput = ""
			}
			p.status = ""
			p.statusErr = false
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}

	case "ctrl+f":
		if p.cursor >= 0 && p.cursor < len(p.filtered) && p.opts.OnFork != nil {
			p.clearConfirm()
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
				p.status = fmt.Sprintf("Delete %q permanently?  Ctrl+D confirm · Esc cancel", ansi.Truncate(item.Title, 40, "…"))
				p.statusErr = true
				p.Invalidate()
			}
		}
		return tui.KeyResult{Handled: true, Render: true}

	case "backspace":
		cleared := p.clearConfirm()
		if len(p.query) > 0 {
			runes := []rune(p.query)
			p.query = string(runes[:len(runes)-1])
			p.applyFilter()
			p.ensureSelectedPreview()
			p.Invalidate()
		} else if cleared {
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}

	if e.Code == term.KeyRune && e.Mod == 0 {
		p.clearConfirm()
		p.query += string(e.Rune)
		p.applyFilter()
		p.ensureSelectedPreview()
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (p *SessionPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if p.renaming {
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MouseWheel {
		if e.WheelDelta < 0 {
			p.move(-1)
		} else if e.WheelDelta > 0 {
			p.move(1)
		}
		return tui.MouseResult{Handled: true, Render: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		if p.lastLeftEndX > 0 && e.X >= p.lastLeftEndX {
			return tui.MouseResult{Handled: true}
		}
		bodyY := e.Y - CardBodyStartY(false, true)
		if bodyY >= 0 && bodyY < len(p.rowItemIndex) {
			idx := p.rowItemIndex[bodyY]
			if idx >= 0 && idx < len(p.filtered) {
				if p.cursor == idx && p.opts.OnResume != nil {
					p.opts.OnResume(p.filtered[idx])
				} else {
					p.cursor = idx
					p.clearConfirm()
					p.ensureSelectedPreview()
					p.Invalidate()
				}
				return tui.MouseResult{Handled: true, Render: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func sessionBodyBudget(viewportHeight int, split bool) int {
	// Near-fullscreen 96% viewport card without an artificial row ceiling so
	// large monitors show generous conversation lists and rich previews.
	maxCard := (viewportHeight * 96) / 100
	if viewportHeight <= 0 {
		maxCard = 30
	}
	// frameRows: border(2) + header(1) + rule(1) + search(2) + rule(1) + hints(1) = 8
	// Single-column adds footerSpacer(1) + footer(1) = 10.
	frameRows := 8
	if !split {
		frameRows = 10
	}
	return max(6, maxCard-frameRows)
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
		now := p.currentTime()
		split := innerW >= 88
		budget := sessionBodyBudget(ctx.Viewport.Height, split)

		// Reserve space for status banner inside footer when active.
		listBudget := budget
		if p.status != "" && split {
			listBudget = max(4, budget-2)
		}

		leftW := innerW
		rightW := 0
		const splitDivW = 5 // "  │  "
		if split {
			leftW = max(36, (innerW*44)/100)
			rightW = max(36, innerW-leftW-splitDivW)
			leftW = innerW - rightW - splitDivW
			p.lastLeftEndX = 1 + cardPadX + leftW
		} else {
			p.lastLeftEndX = 0
		}

		// In split Master-Detail mode, message count lives in the right detail pane,
		// so the left list stays ultra-clean with only relative time (and current/fork tags).
		leftRows := p.renderListColumn(th, leftW, listBudget, now, !split)

		var body []string
		var footer []string
		if split {
			var rightRows []string
			if p.cursor >= 0 && p.cursor < len(p.filtered) {
				rightRows = p.renderPreviewColumn(th, p.filtered[p.cursor], rightW, listBudget)
			}
			divStyle := th.Style().Fg(th.Border)
			if th.Appearance == theme.AppearanceDark {
				divStyle = divStyle.Faint()
			}
			divider := "  " + divStyle.Render("│") + "  "
			totalRows := max(len(leftRows), len(rightRows))
			if totalRows < listBudget {
				totalRows = listBudget
			}
			body = make([]string, totalRows)
			for i := range totalRows {
				l := ""
				if i < len(leftRows) {
					l = leftRows[i]
				}
				r := ""
				if i < len(rightRows) {
					r = rightRows[i]
				}
				lw := ansi.Width(l)
				if lw > leftW {
					l = ansi.Truncate(l, leftW, "…")
					lw = ansi.Width(l)
				}
				body[i] = l + strings.Repeat(" ", max(0, leftW-lw)) + divider + r
			}
		} else {
			body = leftRows
			if p.cursor >= 0 && p.cursor < len(p.filtered) {
				if line := formatCompactFooter(p.filtered[p.cursor], p.opts.Workspace, innerW); line != "" {
					footer = []string{th.Fg(th.Dim, line)}
				}
			}
		}

		scopeTotal := len(p.items)
		tagline := fmt.Sprintf("%d session", len(p.items))
		if len(p.items) != 1 {
			tagline += "s"
		}
		if p.namedOnly {
			scopeTotal = p.namedCount()
			tagline = fmt.Sprintf("%d named", scopeTotal)
		}
		if p.opts.Workspace != "" {
			tagline = p.opts.Workspace + " · " + tagline
		}

		searchQuery := p.query
		searchHint := "Search sessions..."
		searchCount := ""
		searchBadge := ""
		tabHint := "Tab named"
		if p.namedOnly {
			tabHint = "Tab all"
		}
		hints := "↑/↓ move · Enter resume · " + tabHint + " · Ctrl+R rename · Ctrl+F fork · Ctrl+D delete · Esc close"
		if p.renaming {
			searchQuery = p.renameInput
			searchHint = "Enter new session name (leave empty to clear)..."
			searchCount = " [rename]"
			hints = "Type new name · Enter save · Ctrl+U clear · Esc cancel"
		} else {
			if p.namedOnly {
				searchBadge = "◆ named"
			}
			if p.query != "" {
				searchCount = fmt.Sprintf(" (%d/%d)", len(p.filtered), scopeTotal)
			}
		}

		footerNeed := len(footer)
		if p.status != "" {
			footerNeed++
		}
		if footerNeed > 0 {
			footerNeed++
		}
		return RenderCard(ctx, cols, CardFrame{
			Glyph:         "↺",
			Title:         "Sessions",
			Tagline:       tagline,
			Searchable:    true,
			SearchQuery:   searchQuery,
			SearchHint:    searchHint,
			SearchCount:   searchCount,
			SearchBadge:   searchBadge,
			Focused:       p.focused,
			ShowCursor:    p.focused,
			Body:          body,
			MinBodyHeight: min(listBudget, budget),
			MaxBodyHeight: len(body) + footerNeed,
			Footer:        footer,
			Status:        p.status,
			StatusErr:     p.statusErr,
			Hints:         hints,
		}).Rows
	})
}

func (p *SessionPicker) renderListColumn(th *theme.Theme, colW, budget int, now time.Time, showMsgCount bool) []string {
	var rows []string
	p.rowItemIndex = p.rowItemIndex[:0]

	if len(p.filtered) == 0 {
		msg := "No saved sessions in this workspace."
		if p.query != "" {
			msg = "No saved sessions match the filter."
		} else if p.namedOnly {
			msg = "No named sessions yet. Press Tab for all, or use /name."
		}
		for _, line := range wrapStyled(msg, max(1, colW-2), func(s string) string { return th.Fg(th.Dim, s) }) {
			rows = append(rows, "  "+line)
			p.rowItemIndex = append(p.rowItemIndex, -1)
		}
		return rows
	}

	// Ensure cursor is within the visible window starting at p.offset.
	if p.cursor < p.offset {
		p.offset = p.cursor
	}
	for p.offset < p.cursor {
		used := 0
		for i := p.offset; i <= p.cursor; i++ {
			used += sessionEntryHeight(p.filtered[i])
		}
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
	if p.offset > 0 {
		rows = append(rows, "   "+th.Fg(th.Dim, fmt.Sprintf("↑ %d more", p.offset)))
		p.rowItemIndex = append(p.rowItemIndex, -1)
		avail--
	}

	shown := 0
	end := p.offset
	for end < len(p.filtered) {
		it := p.filtered[end]
		h := sessionEntryHeight(it)
		reserve := 0
		if end < len(p.filtered)-1 {
			reserve = 1
		}
		need := h
		if shown > 0 && need+reserve > avail && (h-1)+reserve <= avail {
			need = h - 1
		}
		if shown > 0 && need+reserve > avail {
			break
		}
		selected := end == p.cursor
		row1, row2 := renderSessionRow(th, it, selected, colW, now, showMsgCount)
		rows = append(rows, row1)
		p.rowItemIndex = append(p.rowItemIndex, end)
		avail--
		if row2 != "" && avail > reserve {
			rows = append(rows, row2)
			p.rowItemIndex = append(p.rowItemIndex, end)
			avail--
		}
		if avail > reserve && end < len(p.filtered)-1 {
			rows = append(rows, "")
			p.rowItemIndex = append(p.rowItemIndex, -1)
			avail--
		}
		shown++
		end++
	}
	p.visibleSlots = max(1, shown)

	if end < len(p.filtered) {
		rows = append(rows, "   "+th.Fg(th.Dim, fmt.Sprintf("↓ %d more", len(p.filtered)-end)))
		p.rowItemIndex = append(p.rowItemIndex, -1)
	}
	return rows
}

func (p *SessionPicker) renderPreviewColumn(th *theme.Theme, it SessionItem, colW, budget int) []string {
	var out []string
	contentW := max(1, colW)

	// 1. Full wrapped session title (accent ◆ for custom-named sessions), capped at 2 lines
	// so the live conversation excerpt receives generous vertical space.
	titleWrapW := contentW
	if it.Named {
		titleWrapW = max(1, contentW-2)
	}
	rawTitleLines := wrapProse(it.Title, titleWrapW)
	const maxTitleLines = 2
	if len(rawTitleLines) > maxTitleLines {
		rawTitleLines = rawTitleLines[:maxTitleLines]
		rawTitleLines[maxTitleLines-1] = ansi.Truncate(rawTitleLines[maxTitleLines-1], max(1, titleWrapW-1), "") + "…"
	}
	titleStyle := th.Style().Fg(th.TextBright).Bold()
	for i, line := range rawTitleLines {
		styled := titleStyle.Render(line)
		if it.Named {
			if i == 0 {
				out = append(out, th.Fg(th.Accent, "◆ ")+styled)
			} else {
				out = append(out, "  "+styled)
			}
		} else {
			out = append(out, styled)
		}
	}

	// 2. Zero-redundancy metadata: omit repeated "named" (◆ shows it), relative time
	// (left column shows it), and workspace path when identical to the card header.
	var primary []string
	if it.Current {
		primary = append(primary, th.Fg(th.Success, "current"))
	}
	if it.Forked {
		primary = append(primary, th.Fg(th.Muted, "fork"))
	}
	msgLabel := fmt.Sprintf("%d msgs", it.Messages)
	if it.Messages == 1 {
		msgLabel = "1 msg"
	}
	primary = append(primary, th.Fg(th.Muted, msgLabel))
	if !it.LastActive.IsZero() {
		primary = append(primary, th.Fg(th.Muted, it.LastActive.Format("01-02 15:04")))
	}

	var secondary []string
	if it.Model != "" {
		secondary = append(secondary, it.Model)
	}
	if it.Branches > 1 {
		secondary = append(secondary, fmt.Sprintf("%d branches", it.Branches))
	}
	shortID := it.ID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	if shortID != "" {
		secondary = append(secondary, shortID)
	}
	if it.Workspace != "" && it.Workspace != p.opts.Workspace {
		secondary = append(secondary, it.Workspace)
	}

	sep := th.Fg(th.Dim, " · ")
	primaryLine := strings.Join(primary, sep)
	secondaryLine := ""
	if len(secondary) > 0 {
		secondaryLine = th.Fg(th.Dim, strings.Join(secondary, " · "))
	}
	if secondaryLine != "" && ansi.Width(primaryLine)+3+ansi.Width(secondaryLine) <= contentW {
		out = append(out, primaryLine+sep+secondaryLine)
	} else {
		out = append(out, ansi.Truncate(primaryLine, contentW, "…"))
		if secondaryLine != "" {
			out = append(out, ansi.Truncate(secondaryLine, contentW, "…"))
		}
	}

	// 3. Subtle hairline + calm breathing row before the conversation excerpt.
	ruleStyle := th.Style().Fg(th.Border)
	if th.Appearance == theme.AppearanceDark {
		ruleStyle = ruleStyle.Faint()
	}
	out = append(out, ruleStyle.Render(strings.Repeat("─", contentW)))
	if len(out) < budget {
		out = append(out, "")
	}

	// 4. Live conversation excerpt (opening + recent turns).
	prev := p.previews[it.ID]
	if prev == nil {
		if p.loading[it.ID] {
			out = append(out, th.Fg(th.Dim, "Loading preview…"))
		} else if it.Preview != "" {
			out = append(out, wrapStyled(it.Preview, contentW, func(line string) string {
				return th.Fg(th.Muted, line)
			})...)
		}
		return clipPreviewRows(out, budget)
	}
	if prev.Err != "" {
		out = append(out, th.Fg(th.Warning, ansi.Truncate(prev.Err, contentW, "…")))
		return clipPreviewRows(out, budget)
	}
	if len(prev.Turns) == 0 {
		out = append(out, th.Fg(th.Dim, "No messages recorded yet."))
		return clipPreviewRows(out, budget)
	}

	turnW := max(1, contentW-2)
	for i, turn := range prev.Turns {
		if len(out) >= budget {
			break
		}
		if i == 1 && prev.Omitted > 0 {
			out = append(out, "  "+th.Fg(th.Dim, fmt.Sprintf("⋮  %d earlier turns", prev.Omitted)))
			if len(out) < budget {
				out = append(out, "")
			}
			if len(out) >= budget {
				break
			}
		}
		var prefix string
		var styleFn func(string) string
		if turn.Role == "user" {
			prefix = th.Fg(th.Accent, "❭ ")
			styleFn = func(line string) string { return th.Fg(th.Text, line) }
		} else {
			prefix = th.Fg(th.Dim, "● ")
			styleFn = func(line string) string { return th.Fg(th.Muted, line) }
		}
		text := turn.Text
		toolSuffix := ""
		if text == "" && turn.ToolCount > 0 {
			if turn.ToolCount == 1 {
				text = "1 tool call"
			} else {
				text = fmt.Sprintf("%d tool calls", turn.ToolCount)
			}
			styleFn = func(line string) string { return th.Style().Fg(th.Dim).Italic().Render(line) }
		} else if turn.ToolCount > 0 {
			if turn.ToolCount == 1 {
				toolSuffix = " · 1 tool"
			} else {
				toolSuffix = fmt.Sprintf(" · %d tools", turn.ToolCount)
			}
		}
		wrapped := wrapStyled(text, turnW, styleFn)
		const maxLines = 4
		if len(wrapped) > maxLines {
			wrapped = wrapped[:maxLines]
			wrapped[maxLines-1] = ansi.Truncate(wrapped[maxLines-1], max(1, turnW-1), "") + th.Fg(th.Dim, "…")
		}
		if toolSuffix != "" && len(wrapped) > 0 {
			last := wrapped[len(wrapped)-1]
			if ansi.Width(last)+ansi.Width(toolSuffix) <= turnW {
				wrapped[len(wrapped)-1] = last + th.Fg(th.Dim, toolSuffix)
			}
		}
		for li, wl := range wrapped {
			if len(out) >= budget {
				break
			}
			if li == 0 {
				out = append(out, prefix+wl)
			} else {
				out = append(out, "  "+wl)
			}
		}
		if i < len(prev.Turns)-1 && len(out) < budget {
			out = append(out, "")
		}
	}
	return clipPreviewRows(out, budget)
}

func clipPreviewRows(rows []string, budget int) []string {
	if len(rows) > budget {
		return rows[:budget]
	}
	return rows
}

func formatCompactFooter(it SessionItem, headerWorkspace string, innerW int) string {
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
	if it.Workspace != "" && it.Workspace != headerWorkspace {
		parts = append(parts, it.Workspace)
	}
	if len(parts) == 0 {
		return ""
	}
	return "   " + ansi.Truncate(strings.Join(parts, " · "), max(1, innerW-3), "…")
}

func renderSessionRow(th *theme.Theme, it SessionItem, selected bool, innerW int, now time.Time, showMsgCount bool) (row1, row2 string) {
	// Build flush-right metadata spans (never truncated).
	type metaItem struct {
		text  string
		color theme.Color
	}
	metaClr := th.Dim
	if selected {
		metaClr = th.Muted
	}
	var items []metaItem
	if it.Current {
		items = append(items, metaItem{text: "current", color: th.Success})
	}
	if it.Forked {
		items = append(items, metaItem{text: "fork", color: th.Muted})
	}
	if showMsgCount {
		msgLabel := fmt.Sprintf("%d msgs", it.Messages)
		if it.Messages == 1 {
			msgLabel = "1 msg"
		}
		items = append(items, metaItem{text: msgLabel, color: metaClr})
	}
	if timeLabel := formatRelativeSessionTime(it.LastActive, now); timeLabel != "" {
		items = append(items, metaItem{text: timeLabel, color: metaClr})
	}
	metaW := 0
	for i, m := range items {
		if i > 0 {
			metaW += 3 // " · "
		}
		metaW += ansi.Width(m.text)
	}

	const (
		prefixW = 3 // " ▎ " or "   "
		padR    = 1 // crisp 1-col right margin inside SurfaceBg highlight / before divider
		minGap  = 2
	)
	nameMarkW := 0
	if it.Named {
		nameMarkW = 2 // "◆ "
	}
	titleRoom := max(10, innerW-prefixW-nameMarkW-metaW-minGap-padR)
	titleText := ansi.Truncate(it.Title, titleRoom, "…")
	titleW := ansi.Width(titleText)
	gap := max(minGap, innerW-prefixW-nameMarkW-titleW-metaW-padR)

	if selected {
		spans := make([]surfaceSpan, 0, 8+len(items)*2)
		spans = append(spans,
			surfaceSpan{text: " ", style: th.Style()},
			surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
			surfaceSpan{text: " ", style: th.Style()},
		)
		if it.Named {
			spans = append(spans, surfaceSpan{text: "◆ ", style: th.Style().Fg(th.Accent)})
		}
		spans = append(spans,
			surfaceSpan{text: titleText, style: th.Style().Fg(th.TextBright).Bold()},
			surfaceSpan{text: strings.Repeat(" ", gap), style: th.Style()},
		)
		for i, m := range items {
			if i > 0 {
				spans = append(spans, surfaceSpan{text: " · ", style: th.Style().Fg(th.Dim)})
			}
			spans = append(spans, surfaceSpan{text: m.text, style: th.Style().Fg(m.color)})
		}
		row1 = renderSurfaceRow(th, innerW, spans...)

		if it.Preview != "" {
			prevRoom := max(1, innerW-prefixW-padR)
			prevText := ansi.Truncate(it.Preview, prevRoom, "…")
			row2 = renderSurfaceRow(th, innerW,
				surfaceSpan{text: " ", style: th.Style()},
				surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus)},
				surfaceSpan{text: " ", style: th.Style()},
				surfaceSpan{text: prevText, style: th.Style().Fg(th.Muted)},
			)
		}
		return row1, row2
	}

	var metaParts []string
	for _, m := range items {
		metaParts = append(metaParts, th.Fg(m.color, m.text))
	}
	metaStr := strings.Join(metaParts, th.Fg(th.Dim, " · "))

	nameMark := ""
	if it.Named {
		nameMark = th.Fg(th.Accent, "◆ ")
	}
	styledTitle := th.Fg(th.Text, titleText)
	if it.Named {
		styledTitle = th.Style().Fg(th.Text).Bold().Render(titleText)
	}
	row1 = "   " + nameMark + styledTitle + strings.Repeat(" ", gap) + metaStr + " "
	if ansi.Width(row1) > innerW {
		row1 = ansi.Truncate(row1, innerW, "…")
	}
	if it.Preview != "" {
		prevRoom := max(1, innerW-prefixW-padR)
		prevText := ansi.Truncate(it.Preview, prevRoom, "…")
		row2 = "   " + th.Fg(th.Dim, prevText)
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
