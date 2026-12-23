package chat

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

const (
	DeskTargetDesk     = desk.DeskName
	DeskTargetOverflow = "+more"
)

type DeskBarMember struct {
	Name        string
	Group       string
	State       desk.State
	LastOutcome desk.Outcome
	Online      bool
	Unread      bool
}

type DeskBarState struct {
	ActiveTarget string
	DeskUnread   bool
	Autonomy     string
	Members      []DeskBarMember
}

type deskBarHit struct {
	target     string
	start, end int
}

type DeskBar struct {
	tui.Node
	state    DeskBarState
	frame    int
	onSelect func(target string)
	hits     []deskBarHit
	overflow []DeskBarMember
}

var _ tui.MouseHandler = (*DeskBar)(nil)

func NewDeskBar(onSelect func(target string)) *DeskBar {
	return &DeskBar{
		state:    DeskBarState{ActiveTarget: DeskTargetDesk},
		onSelect: onSelect,
	}
}

func (b *DeskBar) Update(state DeskBarState) {
	if state.ActiveTarget == "" {
		state.ActiveTarget = DeskTargetDesk
	}
	if state.ActiveTarget == b.state.ActiveTarget &&
		state.DeskUnread == b.state.DeskUnread &&
		state.Autonomy == b.state.Autonomy &&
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
	if e.Type != term.MousePress || e.Button != term.MouseLeft || e.Y != 0 {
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

		inset := 1
		if cols < 32 {
			inset = 0
		}
		var line strings.Builder
		b.hits = b.hits[:0]
		b.overflow = b.overflow[:0]

		x := 0
		write := func(s string) {
			line.WriteString(s)
			x += ansi.Width(s)
		}
		if inset > 0 {
			write(" ")
		}

		deskText := renderDeskTab(th, state.ActiveTarget == DeskTargetDesk, state.DeskUnread)
		deskStart := x
		write(deskText)
		b.hits = append(b.hits, deskBarHit{target: DeskTargetDesk, start: deskStart, end: x})

		entries := orderDeskBarEntries(state.Members)
		if len(entries) == 0 {
			hint := "  " + th.Fg(th.Dim, "no sessions yet · open san in any terminal")
			if x+ansi.Width(hint) < cols-inset {
				write(hint)
			}
			return b.finalizeRender(line.String(), th, cols)
		}

		rightMeta := renderDeskBarRightMeta(th, state.Members, state.Autonomy)
		rightMetaW := ansi.Width(rightMeta)
		rightReserve := 0
		if rightMetaW > 0 && cols >= 68 {
			rightReserve = rightMetaW + 3
		}

		maxX := cols - inset - rightReserve
		sep := th.Fg(th.Dim, "  │  ")
		sepW := ansi.Width(sep)
		overflowReserve := ansi.Width(fmt.Sprintf("   ○ +%d", len(state.Members)))

		var folded []DeskBarMember
		shownAny := false
		sepWritten := false
		prevOnline := true
		for i, entry := range entries {
			entryOnline := entryHasOnline(entry)
			gap := ""
			if !sepWritten {
				gap = sep
			} else if prevOnline && !entryOnline {
				gap = sep
			} else {
				gap = "   "
			}
			hasMore := i < len(entries)-1
			reserve := 0
			if hasMore || len(folded) > 0 {
				reserve = overflowReserve
			}

			segText, segHits := renderDeskBarEntry(th, entry, state.ActiveTarget, frame)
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
				b.hits = append(b.hits, deskBarHit{target: h.target, start: baseX + h.start, end: baseX + h.end})
			}
			shownAny = true
			prevOnline = entryOnline
		}

		if len(folded) > 0 {
			b.overflow = folded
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
		}

		if rightReserve > 0 {
			targetStart := cols - inset - rightMetaW
			if pad := targetStart - x; pad >= 2 {
				line.WriteString(strings.Repeat(" ", pad))
				line.WriteString(rightMeta)
			}
		}

		return b.finalizeRender(line.String(), th, cols)
	})
}

func (b *DeskBar) finalizeRender(row string, th *theme.Theme, cols int) []string {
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
	return []string{row, renderDeskHairline(th, cols)}
}

func deskOnlineColor(th *theme.Theme) theme.Color {
	return adaptiveHex(th, "#10B981", "#059669")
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

func renderDeskBarRightMeta(th *theme.Theme, members []DeskBarMember, autonomy string) string {
	approvals := 0
	for _, m := range members {
		if m.Online && m.State == desk.Approval {
			approvals++
		}
	}
	if approvals > 0 {
		return th.Fg(adaptiveHex(th, "#F59E0B", "#B45309"), fmt.Sprintf("◉ %d awaiting approval", approvals))
	}
	switch autonomy {
	case "advisor":
		return th.Fg(th.Accent, "advisor") + th.Fg(th.Dim, " · Tab ⇄")
	case "orchestrator":
		return th.Fg(deskOnlineColor(th), "orchestrator") + th.Fg(th.Dim, " · Tab ⇄")
	}
	return th.Fg(th.Dim, "Tab ⇄ · Alt+M")
}

func renderDeskHairline(th *theme.Theme, width int) string {
	return th.Fg(th.Border, strings.Repeat("─", max(1, width)))
}

func renderDeskTab(th *theme.Theme, active, unread bool) string {
	glyphColor := th.Muted
	if active {
		glyphColor = th.Accent
	}
	glyph := th.Fg(glyphColor, "◎")
	label := "Desk"
	if active {
		label = th.Style().Fg(th.TextBright).Bold().Underline().Render(label)
	} else {
		label = th.Fg(th.Muted, label)
	}
	dot := ""
	if unread && !active {
		dot = " " + th.Fg(deskOnlineColor(th), "•")
	}
	return glyph + " " + label + dot
}

func renderDeskBarEntry(th *theme.Theme, entry deskBarEntry, activeTarget string, frame int) (string, []deskBarHit) {
	if len(entry.members) == 0 {
		return "", nil
	}
	if entry.group == "" || len(entry.members) == 1 {
		m := entry.members[0]
		s := renderDeskMember(th, m, activeTarget == m.Name, frame)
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
	bracketColor := adaptiveHex(th, "#4B5563", "#94A3B8")
	appendStr(th.Fg(bracketColor, "[ "))
	if grp := sanitizeSingleLine(entry.group); grp != "" {
		appendStr(th.Fg(th.Dim, grp+" · "))
	}
	for i, m := range entry.members {
		if i > 0 {
			if online {
				appendStr(renderGroupFlowRail(th, frame+i))
			} else {
				appendStr(th.Fg(th.Dim, " ───── "))
			}
		}
		start := pos
		ms := renderDeskMember(th, m, activeTarget == m.Name, frame)
		appendStr(ms)
		hits = append(hits, deskBarHit{target: m.Name, start: start, end: pos})
	}
	appendStr(th.Fg(bracketColor, " ]"))
	return out.String(), hits
}

var deskSpinGlyphs = [...]string{"◜", "◠", "◝", "◞", "◡", "◟"}

func entryHasOnline(entry deskBarEntry) bool {
	for _, m := range entry.members {
		if m.Online {
			return true
		}
	}
	return false
}

func renderDeskMember(th *theme.Theme, m DeskBarMember, active bool, frame int) string {
	var glyph string
	var gColor theme.Color
	switch {
	case !m.Online:
		glyph = "◌"
		gColor = th.Dim
	case m.State == desk.Approval:
		if (frame/2)%2 == 0 {
			glyph = "◉"
		} else {
			glyph = "◎"
		}
		amberSeq := [6]theme.Color{
			adaptiveHex(th, "#B45309", "#B45309"),
			adaptiveHex(th, "#D97706", "#C2410C"),
			adaptiveHex(th, "#F59E0B", "#D97706"),
			adaptiveHex(th, "#FBBF24", "#EA580C"),
			adaptiveHex(th, "#F59E0B", "#D97706"),
			adaptiveHex(th, "#D97706", "#C2410C"),
		}
		gColor = breathColor(frame, amberSeq)
	case m.State == desk.Working:
		idx := ((frame % len(deskSpinGlyphs)) + len(deskSpinGlyphs)) % len(deskSpinGlyphs)
		glyph = deskSpinGlyphs[idx]
		blueSeq := [6]theme.Color{
			adaptiveHex(th, "#38BDF8", "#0284C7"),
			adaptiveHex(th, "#60A5FA", "#2563EB"),
			adaptiveHex(th, "#818CF8", "#4F46E5"),
			adaptiveHex(th, "#60A5FA", "#2563EB"),
			adaptiveHex(th, "#38BDF8", "#0284C7"),
			adaptiveHex(th, "#22D3EE", "#0891B2"),
		}
		gColor = breathColor(frame, blueSeq)
	case m.LastOutcome == desk.OutcomeError:
		glyph = "⊘"
		gColor = th.Error
	case m.Unread:
		glyph = "●"
		mintSeq := [6]theme.Color{
			adaptiveHex(th, "#059669", "#047857"),
			adaptiveHex(th, "#10B981", "#059669"),
			adaptiveHex(th, "#34D399", "#10B981"),
			adaptiveHex(th, "#6EE7B7", "#059669"),
			adaptiveHex(th, "#34D399", "#10B981"),
			adaptiveHex(th, "#10B981", "#047857"),
		}
		gColor = breathColor(frame/2, mintSeq)
	default:
		glyph = "●"
		gColor = deskOnlineColor(th)
	}

	var nameStyle theme.Style
	switch {
	case active:
		nameStyle = th.Style().Fg(th.TextBright).Bold().Underline()
	case !m.Online:
		nameStyle = th.Style().Fg(th.Dim)
	case m.Unread:
		nameStyle = th.Style().Fg(th.TextBright).Bold()
	default:
		nameStyle = th.Style().Fg(th.Text)
	}
	return th.Fg(gColor, glyph) + " " + nameStyle.Render(sanitizeSingleLine(m.Name))
}

func renderGroupFlowRail(th *theme.Theme, frame int) string {
	railDim := adaptiveHex(th, "#374151", "#CBD5E1")
	beadTail := adaptiveHex(th, "#3B82F6", "#60A5FA")
	beadCore := adaptiveHex(th, "#38BDF8", "#2563EB")
	step := ((frame % 8) + 8) % 8
	pos := step
	if pos > 4 {
		pos = 8 - pos
	}
	chars := [5]string{"─", "─", "─", "─", "─"}
	colors := [5]theme.Color{railDim, railDim, railDim, railDim, railDim}
	chars[pos] = "●"
	colors[pos] = beadCore
	if pos > 0 {
		chars[pos-1] = "━"
		colors[pos-1] = beadTail
	}
	if pos < 4 {
		chars[pos+1] = "━"
		colors[pos+1] = beadTail
	}
	var b strings.Builder
	b.WriteByte(' ')
	for i := range chars {
		b.WriteString(th.Fg(colors[i], chars[i]))
	}
	b.WriteByte(' ')
	return b.String()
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

func entryPriority(entry deskBarEntry) int {
	best := 5
	for _, m := range entry.members {
		if p := memberPriority(m); p < best {
			best = p
		}
	}
	return best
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
			cmp.Compare(entryPriority(a), entryPriority(b)),
			cmp.Compare(aGroup, bGroup),
			cmp.Compare(entrySortKey(a), entrySortKey(b)),
		)
	})
	return entries
}

func memberPriority(m DeskBarMember) int {
	switch {
	case !m.Online:
		return 5
	case m.State == desk.Approval:
		return 0
	case m.State == desk.Working:
		return 1
	case m.LastOutcome == desk.OutcomeError:
		return 2
	case m.Unread:
		return 3
	default:
		return 4
	}
}

func compareDeskMembers(a, b DeskBarMember) int {
	return cmp.Or(
		cmp.Compare(memberPriority(a), memberPriority(b)),
		cmp.Compare(a.Name, b.Name),
	)
}
