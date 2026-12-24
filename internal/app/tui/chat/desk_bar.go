package chat

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

const (
	DeskTargetDesk       = desk.DeskName
	DeskTargetDeskToggle = "+desk-toggle"
	DeskTargetOverflow   = "+more"
	DeskTargetOffline    = "+offline"
	DeskTargetAttention  = "+attention"
)

type DeskBarMember struct {
	Name        string
	Group       string
	State       desk.State
	LastOutcome desk.Outcome
	Online      bool
	Unread      bool
	SortAt      time.Time
}

type DeskBarState struct {
	ActiveTarget     string
	SelectedMember   string
	DeskUnread       bool
	DeskStreaming    bool
	AttentionCount   int
	BgApprovalMember string
	BgApprovalCount  int
	Members          []DeskBarMember
}

type deskBarHit struct {
	target     string
	start, end int
}

type DeskBar struct {
	tui.Node
	state     DeskBarState
	frame     int
	onSelect  func(target string)
	onContext func(target string)
	hits      []deskBarHit
	overflow  []DeskBarMember
}

var _ tui.MouseHandler = (*DeskBar)(nil)

func NewDeskBar(onSelect func(target string)) *DeskBar {
	return &DeskBar{
		state:    DeskBarState{ActiveTarget: DeskTargetDesk},
		onSelect: onSelect,
	}
}

func (b *DeskBar) SetContextHandler(onContext func(target string)) {
	b.onContext = onContext
}

func (b *DeskBar) Update(state DeskBarState) {
	if state.ActiveTarget == "" {
		state.ActiveTarget = DeskTargetDesk
	}
	if state.ActiveTarget == b.state.ActiveTarget &&
		state.SelectedMember == b.state.SelectedMember &&
		state.DeskUnread == b.state.DeskUnread &&
		state.DeskStreaming == b.state.DeskStreaming &&
		state.AttentionCount == b.state.AttentionCount &&
		state.BgApprovalMember == b.state.BgApprovalMember &&
		state.BgApprovalCount == b.state.BgApprovalCount &&
		slices.Equal(state.Members, b.state.Members) {
		return
	}
	state.Members = slices.Clone(state.Members)
	b.state = state
	b.Changed()
}

func (b *DeskBar) AdvanceFrame() {
	b.frame++
	b.Changed()
}

func (b *DeskBar) OverflowMembers() []DeskBarMember {
	return slices.Clone(b.overflow)
}

func (b *DeskBar) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type != term.MousePress || e.Y != 0 {
		return tui.MouseResult{}
	}
	if e.Button == term.MouseRight {
		if b.onContext == nil {
			return tui.MouseResult{}
		}
		for _, hit := range b.hits {
			if e.X >= hit.start && e.X < hit.end {
				if hit.target != DeskTargetDesk && hit.target != DeskTargetDeskToggle && hit.target != DeskTargetOverflow && hit.target != DeskTargetOffline && hit.target != DeskTargetAttention {
					b.onContext(hit.target)
					return tui.MouseResult{Handled: true}
				}
			}
		}
		return tui.MouseResult{}
	}
	if e.Button != term.MouseLeft {
		return tui.MouseResult{}
	}
	for _, hit := range b.hits {
		if e.X >= hit.start && e.X < hit.end {
			if b.onSelect != nil {
				b.onSelect(hit.target)
			}
			return tui.MouseResult{Handled: true}
		}
	}
	return tui.MouseResult{}
}

type deskBarEntry struct {
	group   string
	members []DeskBarMember
}

func (b *DeskBar) Render(ctx tui.RenderContext, width int) []string {
	if width <= 0 {
		b.hits = b.hits[:0]
		b.overflow = b.overflow[:0]
		return []string{"", ""}
	}
	return b.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		state := b.state
		frame := b.frame

		rightInset := 2
		if cols < 32 {
			rightInset = 0
		}
		var line strings.Builder
		b.hits = b.hits[:0]
		b.overflow = b.overflow[:0]

		x := 0
		write := func(s string) {
			line.WriteString(s)
			x += ansi.Width(s)
		}

		deskText, deskClickTarget := renderSingleDeskTab(th, state, frame)
		deskStart := x
		write(deskText)
		b.hits = append(b.hits, deskBarHit{target: deskClickTarget, start: deskStart, end: x})
		activeStart, activeEnd := -1, -1
		if state.ActiveTarget == "" || state.ActiveTarget == DeskTargetDesk {
			activeStart, activeEnd = deskStart, x
		}

		entries := orderDeskBarEntries(state.Members)
		if len(entries) == 0 {
			hint := "  " + th.Fg(th.Dim, "no sessions yet · open san in any terminal")
			if x+ansi.Width(hint) < cols-rightInset {
				write(hint)
			}
			return b.finalizeRender(line.String(), th, cols, activeStart, activeEnd)
		}

		// Keep the top bar focused on active (online) sessions; only show an
		// offline session tab if the user explicitly navigated into it.
		var visibleEntries []deskBarEntry
		var hiddenOffline []DeskBarMember
		hasOnline := false
		for _, entry := range entries {
			if entryHasOnline(entry) {
				hasOnline = true
				visibleEntries = append(visibleEntries, entry)
				continue
			}
			for _, m := range entry.members {
				if m.Name == state.ActiveTarget {
					visibleEntries = append(visibleEntries, deskBarEntry{members: []DeskBarMember{m}})
				} else {
					hiddenOffline = append(hiddenOffline, m)
				}
			}
		}

		rightMeta, rightClickable := renderDeskBarRightMeta(th, state, frame)
		rightMetaW := ansi.Width(rightMeta)
		rightReserve := 0
		if rightMetaW > 0 && cols >= 68 {
			rightReserve = rightMetaW + 3
		}

		maxX := cols - rightInset - rightReserve
		sep := th.Fg(th.Border, "  │  ")
		sepW := ansi.Width(sep)
		overflowReserve := ansi.Width(fmt.Sprintf("   ○ +%d", len(state.Members)))

		var folded []DeskBarMember
		shownAny := false
		sepWritten := false
		prevOnline := true
		for i, entry := range visibleEntries {
			entryOnline := entryHasOnline(entry)
			gap := ""
			if !sepWritten {
				gap = sep
			} else if prevOnline && !entryOnline {
				gap = sep
			} else {
				gap = "   "
			}
			hasMore := i < len(visibleEntries)-1
			reserve := 0
			if hasMore || len(folded) > 0 {
				reserve = overflowReserve
			}

			segText, segHits := renderDeskBarEntry(th, entry, state.ActiveTarget, state.SelectedMember, frame)
			if segText == "" {
				continue
			}
			segW := ansi.Width(gap) + ansi.Width(segText)
			if x+segW+reserve > maxX {
				folded = append(folded, entry.members...)
				continue
			}
			write(gap)
			sepWritten = true
			baseX := x
			write(segText)
			for _, h := range segHits {
				hs, he := baseX+h.start, baseX+h.end
				b.hits = append(b.hits, deskBarHit{target: h.target, start: hs, end: he})
				if h.target == state.ActiveTarget {
					activeStart, activeEnd = hs, he
				}
			}
			shownAny = true
			prevOnline = entryOnline
		}

		if len(folded) > 0 {
			b.overflow = append(folded, hiddenOffline...)
			pill := th.Fg(th.Muted, fmt.Sprintf("○ +%d", len(folded)))
			pillW := ansi.Width(pill)
			var prefix string
			switch {
			case shownAny:
				prefix = "   "
			case x+sepW+pillW <= maxX:
				prefix = sep
			case x+1+pillW <= maxX:
				prefix = " "
			}
			if prefix != "" && x+ansi.Width(prefix)+pillW <= maxX {
				write(prefix)
				start := x
				write(pill)
				b.hits = append(b.hits, deskBarHit{target: DeskTargetOverflow, start: start, end: x})
			}
		} else if len(hiddenOffline) > 0 {
			b.overflow = hiddenOffline
			label := fmt.Sprintf("◌ +%d", len(hiddenOffline))
			if !hasOnline {
				label = fmt.Sprintf("◌ +%d offline", len(hiddenOffline))
			}
			pill := th.Fg(th.Dim, label)
			pillW := ansi.Width(pill)
			var prefix string
			switch {
			case x+sepW+pillW <= maxX:
				prefix = sep
			case shownAny && x+3+pillW <= maxX:
				prefix = "   "
			case x+1+pillW <= maxX:
				prefix = " "
			}
			if prefix != "" && x+ansi.Width(prefix)+pillW <= maxX {
				write(prefix)
				start := x
				write(pill)
				b.hits = append(b.hits, deskBarHit{target: DeskTargetOffline, start: start, end: x})
			}
		}

		if rightReserve > 0 {
			targetStart := cols - rightInset - rightMetaW
			if pad := targetStart - x; pad >= 2 {
				line.WriteString(strings.Repeat(" ", pad))
				x += pad
				start := x
				line.WriteString(rightMeta)
				x += rightMetaW
				if rightClickable {
					b.hits = append(b.hits, deskBarHit{target: DeskTargetAttention, start: start, end: x})
				}
			}
		}

		return b.finalizeRender(line.String(), th, cols, activeStart, activeEnd)
	})
}

func (b *DeskBar) finalizeRender(row string, th *theme.Theme, cols, activeStart, activeEnd int) []string {
	if ansi.Width(row) > cols {
		row = ansi.Truncate(row, cols, "")
	}
	clipped := b.hits[:0]
	for _, h := range b.hits {
		if h.start >= cols {
			continue
		}
		if h.end > cols {
			h.end = cols
		}
		if h.end > h.start {
			clipped = append(clipped, h)
		}
	}
	b.hits = clipped
	return []string{row, renderDeskHairline(th, cols, activeStart, activeEnd)}
}

func deskOnlineColor(th *theme.Theme) theme.Color {
	return adaptiveHex(th, "#34D399", "#059669")
}

func sanitizeSingleLine(s string) string {
	stripped := ansi.Strip(s)
	var b strings.Builder
	b.Grow(len(stripped))
	for _, r := range stripped {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func sanitizeMultiline(s string) string {
	stripped := ansi.Strip(s)
	var b strings.Builder
	b.Grow(len(stripped))
	for _, r := range stripped {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func renderDeskBarRightMeta(th *theme.Theme, state DeskBarState, _ int) (string, bool) {
	amber := adaptiveHex(th, "#FBBF24", "#B45309")
	if state.BgApprovalCount > 0 {
		if state.BgApprovalCount == 1 && state.BgApprovalMember != "" {
			return th.Fg(amber, fmt.Sprintf("◉ %s approval", sanitizeSingleLine(state.BgApprovalMember))), true
		}
		return th.Fg(amber, fmt.Sprintf("◉ %d approvals", state.BgApprovalCount)), true
	}
	approvals := 0
	for _, m := range state.Members {
		if m.Online && m.State == desk.Approval {
			approvals++
		}
	}
	if approvals > 0 {
		return th.Fg(amber, fmt.Sprintf("◉ %d awaiting approval", approvals)), true
	}
	if state.AttentionCount > 0 {
		return th.Fg(amber, fmt.Sprintf("◉ %d pending", state.AttentionCount)), true
	}
	return th.Fg(th.Dim, "Tab ⇄ · Alt+M"), false
}

func renderDeskHairline(th *theme.Theme, width, activeStart, activeEnd int) string {
	if width <= 0 {
		return ""
	}
	if activeStart < 0 || activeEnd <= activeStart || activeStart >= width {
		return th.Fg(th.Border, strings.Repeat("─", width))
	}
	if activeEnd > width {
		activeEnd = width
	}
	var b strings.Builder
	if activeStart > 0 {
		b.WriteString(th.Fg(th.Border, strings.Repeat("─", activeStart)))
	}
	b.WriteString(th.Fg(th.Focus, strings.Repeat("━", activeEnd-activeStart)))
	if activeEnd < width {
		b.WriteString(th.Fg(th.Border, strings.Repeat("─", width-activeEnd)))
	}
	return b.String()
}

func renderSingleDeskTab(th *theme.Theme, state DeskBarState, frame int) (string, string) {
	active := state.ActiveTarget == "" || state.ActiveTarget == DeskTargetDesk
	glyphColor := th.Muted
	if state.DeskStreaming {
		blueSeq := [6]theme.Color{
			adaptiveHex(th, "#2B6CB0", "#3B82F6"),
			adaptiveHex(th, "#2B6CB0", "#3B82F6"),
			adaptiveHex(th, "#60A5FA", "#2563EB"),
			adaptiveHex(th, "#93C5FD", "#1D4ED8"),
			adaptiveHex(th, "#93C5FD", "#1D4ED8"),
			adaptiveHex(th, "#60A5FA", "#2563EB"),
		}
		glyphColor = breathColor(frame, blueSeq)
	} else if active {
		glyphColor = th.Focus
	}
	label := "Desk"
	if active {
		label = th.Style().Fg(th.TextBright).Bold().Render(label)
	} else {
		label = th.Fg(th.Muted, label)
	}
	dot := ""
	if state.DeskUnread {
		dot = " " + th.Fg(deskOnlineColor(th), "•")
	}
	clickTarget := DeskTargetDesk
	if active {
		clickTarget = DeskTargetDeskToggle
	}
	return th.Fg(glyphColor, "⊞") + " " + label + dot, clickTarget
}

func renderDeskBarEntry(th *theme.Theme, entry deskBarEntry, activeTarget, selectedMember string, _ int) (string, []deskBarHit) {
	if len(entry.members) == 0 {
		return "", nil
	}
	onBoard := activeTarget == "" || activeTarget == DeskTargetDesk
	if entry.group == "" || len(entry.members) == 1 {
		m := entry.members[0]
		s := renderDeskMember(th, m, activeTarget == m.Name, onBoard && selectedMember == m.Name, onBoard)
		return s, []deskBarHit{{target: m.Name, start: 0, end: ansi.Width(s)}}
	}
	var out strings.Builder
	var hits []deskBarHit
	pos := 0
	appendStr := func(s string) {
		out.WriteString(s)
		pos += ansi.Width(s)
	}
	online := entryHasOnline(entry)
	bracketColor := adaptiveHex(th, "#6B7280", "#64748B")
	appendStr(th.Fg(bracketColor, "[ "))
	if grp := sanitizeSingleLine(entry.group); grp != "" {
		appendStr(th.Fg(th.Dim, grp+" · "))
	}
	for i, m := range entry.members {
		if i > 0 {
			railColor := th.Dim
			if online {
				railColor = adaptiveHex(th, "#6B7280", "#94A3B8")
			}
			appendStr(th.Fg(railColor, " ─── "))
		}
		start := pos
		ms := renderDeskMember(th, m, activeTarget == m.Name, onBoard && selectedMember == m.Name, onBoard)
		appendStr(ms)
		hits = append(hits, deskBarHit{target: m.Name, start: start, end: pos})
	}
	appendStr(th.Fg(bracketColor, " ]"))
	return out.String(), hits
}

func entryHasOnline(entry deskBarEntry) bool {
	for _, m := range entry.members {
		if m.Online {
			return true
		}
	}
	return false
}

func renderDeskMember(th *theme.Theme, m DeskBarMember, active, selectedOnBoard, onBoard bool) string {
	var glyph string
	var gColor theme.Color
	switch {
	case !m.Online:
		glyph = "◌"
		gColor = th.Dim
	case m.State == desk.Approval:
		glyph = "◉"
		gColor = adaptiveHex(th, "#F59E0B", "#D97706")
	case m.State == desk.Working:
		glyph = "●"
		gColor = adaptiveHex(th, "#38BDF8", "#0284C7")
	case m.LastOutcome == desk.OutcomeError:
		glyph = "⊘"
		gColor = th.Error
	default:
		glyph = "●"
		gColor = deskOnlineColor(th)
	}

	var nameStyle theme.Style
	switch {
	case active || selectedOnBoard:
		nameStyle = th.Style().Fg(th.TextBright).Bold()
	case !m.Online:
		nameStyle = th.Style().Fg(th.Dim)
	case m.Unread:
		nameStyle = th.Style().Fg(th.TextBright).Bold()
	case onBoard:
		nameStyle = th.Style().Fg(th.Muted)
	default:
		nameStyle = th.Style().Fg(th.Text)
	}
	return th.Fg(gColor, glyph) + " " + nameStyle.Render(sanitizeSingleLine(m.Name))
}

func OrderDeskBarMembers(members []DeskBarMember) []string {
	entries := orderDeskBarEntries(members)
	out := make([]string, 0, len(members))
	for _, e := range entries {
		for _, m := range e.members {
			out = append(out, m.Name)
		}
	}
	return out
}

func entrySortAt(entry deskBarEntry) time.Time {
	if len(entry.members) == 0 {
		return time.Time{}
	}
	return entry.members[0].SortAt
}

func compareSortAt(a, b time.Time, online bool) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		if online {
			return -1
		}
		return 1
	case b.IsZero():
		if online {
			return 1
		}
		return -1
	case a.Equal(b):
		return 0
	case online:
		if a.Before(b) {
			return -1
		}
		return 1
	default:
		if a.After(b) {
			return -1
		}
		return 1
	}
}

func entrySortKey(entry deskBarEntry) string {
	if entry.group != "" {
		return entry.group
	}
	if len(entry.members) > 0 {
		return entry.members[0].Name
	}
	return ""
}

func orderDeskBarEntries(members []DeskBarMember) []deskBarEntry {
	byGroup := map[string][]DeskBarMember{}
	var singles []DeskBarMember
	for _, m := range members {
		if m.Group != "" {
			byGroup[m.Group] = append(byGroup[m.Group], m)
		} else {
			singles = append(singles, m)
		}
	}

	var entries []deskBarEntry
	for g, list := range byGroup {
		if len(list) < 2 {
			singles = append(singles, list...)
			continue
		}
		slices.SortFunc(list, compareDeskMembers)
		entries = append(entries, deskBarEntry{group: g, members: list})
	}
	for _, m := range singles {
		entries = append(entries, deskBarEntry{members: []DeskBarMember{m}})
	}
	slices.SortFunc(entries, func(a, b deskBarEntry) int {
		aOnline, bOnline := entryHasOnline(a), entryHasOnline(b)
		if aOnline != bOnline {
			if aOnline {
				return -1
			}
			return 1
		}
		aGroup, bGroup := 0, 0
		if a.group == "" {
			aGroup = 1
		}
		if b.group == "" {
			bGroup = 1
		}
		return cmp.Or(
			compareSortAt(entrySortAt(a), entrySortAt(b), aOnline),
			cmp.Compare(aGroup, bGroup),
			cmp.Compare(entrySortKey(a), entrySortKey(b)),
		)
	})
	return entries
}

func compareDeskMembers(a, b DeskBarMember) int {
	if a.Online != b.Online {
		if a.Online {
			return -1
		}
		return 1
	}
	return cmp.Or(
		compareSortAt(a.SortAt, b.SortAt, a.Online),
		cmp.Compare(a.Name, b.Name),
	)
}
