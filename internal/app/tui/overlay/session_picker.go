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
	OnResume    func(item SessionItem)
	OnFork      func(item SessionItem)
	OnDelete    func(item SessionItem)
	OnRename    func(item SessionItem, newName string) error
	LoadPreview func(id string, onReady func(SessionPreview))
	OnCancel    func()
}

// SessionPicker renders a near-fullscreen Master-Detail conversation browser
// for /resume: time-grouped list with custom /name priority and blank breathing
// rows on the left, live conversation excerpt preview on the right (gracefully
// collapsing to a spacious single column on narrow terminals), plus live search,
// Ctrl+R in-place rename, Ctrl+F fork, and two-step Ctrl+D delete confirmation.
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

	renaming    bool
	renameID    string
	renameInput string

	previews map[string]*SessionPreview
	loading  map[string]bool

	now          func() time.Time
	rowItemIndex []int // maps body-relative row index -> filtered index (-1 for headers/spacers)
}

func NewSessionPicker(items []SessionItem, opts SessionPickerOptions) *SessionPicker {
	p := &SessionPicker{
		opts:         opts,
		items:        append([]SessionItem(nil), items...),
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
			p.confirmDelID = ""
			p.status = ""
			p.statusErr = false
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
			p.confirmDelID = ""
			p.opts.OnResume(p.filtered[p.cursor])
		}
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
				p.status = fmt.Sprintf("Press Ctrl+D again to delete %q (Esc to cancel)", ansi.Truncate(item.Title, 40, "…"))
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
			p.ensureSelectedPreview()
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}

	if e.Code == term.KeyRune && e.Mod == 0 {
		p.confirmDelID = ""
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
		bodyY := e.Y - CardBodyStartY(false, true)
		if bodyY >= 0 && bodyY < len(p.rowItemIndex) {
			idx := p.rowItemIndex[bodyY]
			if idx >= 0 && idx < len(p.filtered) {
				if p.cursor == idx && p.opts.OnResume != nil {
					p.opts.OnResume(p.filtered[idx])
				} else {
					p.cursor = idx
					p.confirmDelID = ""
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
	// Near-fullscreen 92% viewport card without an artificial row ceiling so
	// large monitors show generous conversation lists and rich previews.
	maxCard := (viewportHeight * 92) / 100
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

func sessionTimeBucket(t, now time.Time) string {
	if t.IsZero() {
		return "OLDER"
	}
	loc := now.Location()
	tn := now.In(loc)
	tt := t.In(loc)
	todayStart := time.Date(tn.Year(), tn.Month(), tn.Day(), 0, 0, 0, 0, loc)
	if !tt.Before(todayStart) {
		return "TODAY"
	}
	if !tt.Before(todayStart.AddDate(0, 0, -1)) {
		return "YESTERDAY"
	}
	if !tt.Before(todayStart.AddDate(0, 0, -7)) {
		return "THIS WEEK"
	}
	return "OLDER"
}

func (p *SessionPicker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return p.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		now := p.currentTime()
		split := innerW >= 104
		budget := sessionBodyBudget(ctx.Viewport.Height, split)

		// Reserve space for status banner inside footer when active.
		listBudget := budget
		if p.status != "" && split {
			listBudget = max(4, budget-2)
		}

		leftW := innerW
		rightW := 0
		if split {
			leftW = max(48, (innerW*54)/100)
			rightW = max(32, innerW-leftW-3) // 3 cols for " │ "
			leftW = innerW - rightW - 3
		}

		leftRows := p.renderListColumn(th, leftW, listBudget, now)

		var body []string
		var footer []string
		if split {
			var rightRows []string
			if p.cursor >= 0 && p.cursor < len(p.filtered) {
				rightRows = p.renderPreviewColumn(th, p.filtered[p.cursor], rightW, listBudget, now)
			}
			divStyle := th.Style().Fg(th.Border)
			if th.Appearance == theme.AppearanceDark {
				divStyle = divStyle.Faint()
			}
			divider := " " + divStyle.Render("│") + " "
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
				if line := formatCompactFooter(p.filtered[p.cursor], innerW); line != "" {
					footer = []string{th.Fg(th.Dim, line)}
				}
			}
		}

		tagline := fmt.Sprintf("%d conversation", len(p.items))
		if len(p.items) != 1 {
			tagline += "s"
		}
		if p.opts.Workspace != "" {
			tagline = p.opts.Workspace + " · " + tagline
		}

		searchQuery := p.query
		searchHint := "Type to filter by name, prompt, or model..."
		searchCount := ""
		hints := "↑/↓ navigate · Enter resume · Ctrl+R rename · Ctrl+F fork · Ctrl+D delete · Esc close"
		if p.renaming {
			searchQuery = p.renameInput
			searchHint = "Enter new session name (leave empty to clear)..."
			searchCount = " [rename]"
			hints = "Type new name · Enter save · Ctrl+U clear · Esc cancel"
		} else if p.query != "" {
			searchCount = fmt.Sprintf("(%d/%d)", len(p.filtered), len(p.items))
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

func (p *SessionPicker) renderListColumn(th *theme.Theme, colW, budget int, now time.Time) []string {
	var rows []string
	p.rowItemIndex = p.rowItemIndex[:0]

	if len(p.filtered) == 0 {
		msg := "No saved sessions in this workspace."
		if p.query != "" {
			msg = "No saved sessions match the filter."
		}
		rows = append(rows, "  "+th.Fg(th.Dim, msg))
		p.rowItemIndex = append(p.rowItemIndex, -1)
		return rows
	}

	// Ensure cursor is within the visible window starting at p.offset.
	if p.cursor < p.offset {
		p.offset = p.cursor
	}
	for p.offset < p.cursor {
		used := 0
		lastBucket := ""
		for i := p.offset; i <= p.cursor; i++ {
			b := sessionTimeBucket(p.filtered[i].LastActive, now)
			if b != lastBucket {
				used++
				lastBucket = b
			}
			used += sessionEntryHeight(p.filtered[i])
		}
		avail := budget
		if p.offset > 0 {
			avail--
		}
		if p.cursor < len(p.filtered)-1 {
			avail--
		}
		if used <= max(3, avail) {
			break
		}
		p.offset++
	}

	avail := budget
	if p.offset > 0 {
		rows = append(rows, "  "+th.Fg(th.Dim, fmt.Sprintf("↑ %d more above", p.offset)))
		p.rowItemIndex = append(p.rowItemIndex, -1)
		avail--
	}

	shown := 0
	end := p.offset
	lastBucket := ""
	for end < len(p.filtered) {
		it := p.filtered[end]
		bucket := sessionTimeBucket(it.LastActive, now)
		headerCost := 0
		if bucket != lastBucket {
			headerCost = 1
		}
		h := sessionEntryHeight(it)
		reserve := 0
		if end < len(p.filtered)-1 {
			reserve = 1
		}
		need := headerCost + h
		if shown > 0 && need+reserve > avail && headerCost+(h-1)+reserve <= avail {
			need = headerCost + h - 1
		}
		if shown > 0 && need+reserve > avail {
			break
		}
		if headerCost > 0 {
			rows = append(rows, "  "+th.Style().Fg(th.Dim).Bold().Render(bucket))
			p.rowItemIndex = append(p.rowItemIndex, -1)
			avail--
			lastBucket = bucket
		}
		selected := end == p.cursor
		row1, row2 := renderSessionRow(th, it, selected, colW, now)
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
		rows = append(rows, "  "+th.Fg(th.Dim, fmt.Sprintf("↓ %d more below", len(p.filtered)-end)))
		p.rowItemIndex = append(p.rowItemIndex, -1)
	}
	return rows
}

func (p *SessionPicker) renderPreviewColumn(th *theme.Theme, it SessionItem, colW, budget int, now time.Time) []string {
	var out []string
	contentW := max(1, colW-2)

	// 1. Full wrapped session title (never truncated to a single line).
	titleText := it.Title
	if it.Named {
		titleText = "◆ " + titleText
	}
	titleLines := wrapStyled(titleText, contentW, func(line string) string {
		return th.Style().Fg(th.TextBright).Bold().Render(line)
	})
	if len(titleLines) > 3 {
		titleLines = titleLines[:3]
	}
	for _, tl := range titleLines {
		out = append(out, " "+tl)
	}

	// 2. Clean metadata cluster: status badges, time, messages, model, branches, short ID.
	var meta1 []string
	if it.Current {
		meta1 = append(meta1, th.Fg(th.Success, "current"))
	}
	if it.Named {
		meta1 = append(meta1, th.Fg(th.Accent, "named"))
	}
	if it.Forked {
		meta1 = append(meta1, th.Fg(th.Muted, "fork"))
	}
	msgLabel := fmt.Sprintf("%d msgs", it.Messages)
	if it.Messages == 1 {
		msgLabel = "1 msg"
	}
	meta1 = append(meta1, th.Fg(th.Muted, msgLabel))
	if !it.LastActive.IsZero() {
		meta1 = append(meta1, th.Fg(th.Muted, formatRelativeSessionTime(it.LastActive, now)+" ("+it.LastActive.Format("01-02 15:04")+")"))
	}
	out = append(out, " "+ansi.Truncate(strings.Join(meta1, th.Fg(th.Dim, " · ")), contentW, "…"))

	var meta2 []string
	if it.Model != "" {
		meta2 = append(meta2, it.Model)
	}
	if it.Branches > 1 {
		meta2 = append(meta2, fmt.Sprintf("%d branches", it.Branches))
	}
	shortID := it.ID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	if shortID != "" {
		meta2 = append(meta2, shortID)
	}
	if it.Workspace != "" {
		meta2 = append(meta2, it.Workspace)
	}
	if len(meta2) > 0 {
		out = append(out, " "+th.Fg(th.Dim, ansi.Truncate(strings.Join(meta2, " · "), contentW, "…")))
	}

	// 3. Subtle divider before conversation excerpt.
	ruleStyle := th.Style().Fg(th.Border)
	if th.Appearance == theme.AppearanceDark {
		ruleStyle = ruleStyle.Faint()
	}
	out = append(out, " "+ruleStyle.Render(strings.Repeat("─", contentW)))

	// 4. Live conversation excerpt (opening + recent turns).
	prev := p.previews[it.ID]
	if prev == nil {
		if p.loading[it.ID] {
			out = append(out, " "+th.Fg(th.Dim, "Loading conversation preview…"))
		} else if it.Preview != "" {
			for _, wl := range wrapStyled(it.Preview, contentW, func(line string) string {
				return th.Fg(th.Muted, line)
			}) {
				out = append(out, " "+wl)
			}
		}
		return clipPreviewRows(out, budget)
	}
	if prev.Err != "" {
		out = append(out, " "+th.Fg(th.Warning, ansi.Truncate(prev.Err, contentW, "…")))
		return clipPreviewRows(out, budget)
	}
	if len(prev.Turns) == 0 {
		out = append(out, " "+th.Fg(th.Dim, "No messages recorded yet."))
		return clipPreviewRows(out, budget)
	}

	turnW := max(1, contentW-2)
	for i, turn := range prev.Turns {
		if len(out) >= budget {
			break
		}
		if i == 1 && prev.Omitted > 0 {
			out = append(out, "   "+th.Fg(th.Dim, fmt.Sprintf("⋮  %d earlier turns", prev.Omitted)))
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
		if text == "" && turn.ToolCount > 0 {
			text = fmt.Sprintf("[%d tool calls]", turn.ToolCount)
			if turn.ToolCount == 1 {
				text = "[1 tool call]"
			}
		} else if turn.ToolCount > 0 {
			text += fmt.Sprintf("  [%d tools]", turn.ToolCount)
		}
		wrapped := wrapStyled(text, turnW, styleFn)
		maxLines := 3
		if len(wrapped) > maxLines {
			wrapped = wrapped[:maxLines]
			wrapped[maxLines-1] = ansi.Truncate(wrapped[maxLines-1], max(1, turnW-1), "") + th.Fg(th.Dim, "…")
		}
		for li, wl := range wrapped {
			if len(out) >= budget {
				break
			}
			if li == 0 {
				out = append(out, " "+prefix+wl)
			} else {
				out = append(out, "   "+wl)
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

func formatCompactFooter(it SessionItem, innerW int) string {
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
	if len(parts) == 0 {
		return ""
	}
	return "  " + ansi.Truncate(strings.Join(parts, " · "), max(1, innerW-2), "…")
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

	nameMark := ""
	nameMarkW := 0
	if it.Named {
		nameMark = th.Fg(th.Accent, "◆ ")
		nameMarkW = 2
	}

	// Title gets all remaining width minus a crisp 2-col gap before metadata.
	const minGap = 2
	titleRoom := max(10, innerW-prefixW-nameMarkW-metaW-minGap)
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

	gap := max(minGap, innerW-prefixW-nameMarkW-titleW-metaW)
	row1 = prefix + nameMark + styledTitle + strings.Repeat(" ", gap) + metaStr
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
