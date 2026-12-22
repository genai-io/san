package chat

import (
	"fmt"
	"slices"
	"strings"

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
	Role        string
	Group       string
	State       desk.State
	LastOutcome desk.Outcome
	Online      bool
	Unread      bool
}

type DeskBarState struct {
	ActiveTarget string
	DeskUnread   bool
	Members      []DeskBarMember
	Frame        int
}

type deskBarHit struct {
	target     string
	start, end int
}

type DeskBar struct {
	tui.Node
	state    DeskBarState
	onSelect func(target string)
	hits     []deskBarHit
	overflow []DeskBarMember
}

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
	b.state = state
	b.Changed()
}

func (b *DeskBar) AdvanceFrame() {
	b.state.Frame++
	b.Changed()
}

func (b *DeskBar) OverflowMembers() []DeskBarMember {
	return slices.Clone(b.overflow)
}

func (b *DeskBar) HandleMouse(e term.MouseEvent) bool {
	if e.Type != term.MousePress || e.Button != term.MouseLeft || e.Y != 0 {
		return false
	}
	for _, hit := range b.hits {
		if e.X >= hit.start && e.X < hit.end {
			if b.onSelect != nil {
				b.onSelect(hit.target)
			}
			return true
		}
	}
	return false
}

type deskBarEntry struct {
	group   string
	members []DeskBarMember
}

func (b *DeskBar) Render(ctx tui.RenderContext, width int) []string {
	if width <= 0 {
		return []string{"", ""}
	}
	th := ctx.ThemeOrDefault()
	state := b.state

	inset := 1
	if width < 32 {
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
		if x+ansi.Width(hint) < width-inset {
			write(hint)
		}
		return []string{line.String(), renderDeskHairline(th, width)}
	}

	rightMeta := renderDeskBarRightMeta(th, state.Members)
	rightMetaW := ansi.Width(rightMeta)
	rightReserve := 0
	if rightMetaW > 0 && width >= 68 {
		rightReserve = rightMetaW + 3
	}

	write(th.Fg(th.Dim, "  │  "))
	maxX := width - inset - rightReserve
	const overflowReserve = 8

	var folded []DeskBarMember
	shownAny := false
	prevOnline := true
	for i, entry := range entries {
		entryOnline := entryHasOnline(entry)
		gap := ""
		if shownAny {
			if prevOnline && !entryOnline {
				gap = th.Fg(th.Dim, "  │  ")
			} else {
				gap = "   "
			}
		}
		hasMore := i < len(entries)-1
		reserve := 0
		if hasMore || len(folded) > 0 {
			reserve = overflowReserve
		}

		segText, segHits := renderDeskBarEntry(th, entry, state.ActiveTarget, state.Frame)
		segW := ansi.Width(gap) + ansi.Width(segText)
		if x+segW+reserve > maxX {
			folded = append(folded, entry.members...)
			continue
		}
		if gap != "" {
			write(gap)
		}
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
		label := th.Fg(th.Muted, fmt.Sprintf("○ +%d", len(folded)))
		if shownAny {
			label = "   " + label
		}
		if x+ansi.Width(label) <= maxX {
			start := x
			if shownAny {
				start += 3
			}
			write(label)
			b.hits = append(b.hits, deskBarHit{target: DeskTargetOverflow, start: start, end: x})
		}
	}

	if rightReserve > 0 {
		targetStart := width - inset - rightMetaW
		if pad := targetStart - x; pad >= 2 {
			line.WriteString(strings.Repeat(" ", pad))
			line.WriteString(rightMeta)
		}
	}

	return []string{line.String(), renderDeskHairline(th, width)}
}

func renderDeskBarRightMeta(th *theme.Theme, members []DeskBarMember) string {
	approvals := 0
	for _, m := range members {
		if m.Online && m.State == desk.Approval {
			approvals++
		}
	}
	if approvals > 0 {
		return th.Fg(adaptiveHex(th, "#F59E0B", "#B45309"), fmt.Sprintf("◉ %d awaiting approval", approvals))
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
		dot = " " + th.Fg(adaptiveHex(th, "#34D399", "#059669"), "•")
	}
	return glyph + " " + label + dot
}

func renderDeskBarEntry(th *theme.Theme, entry deskBarEntry, activeTarget string, frame int) (string, []deskBarHit) {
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
	bracketColor := adaptiveHex(th, "#4B5563", "#94A3B8")
	appendStr(th.Fg(bracketColor, "[ "))
	if entry.group != "" {
		appendStr(th.Fg(th.Dim, entry.group+" · "))
	}
	for i, m := range entry.members {
		if i > 0 {
			appendStr(renderGroupFlowRail(th, frame+i))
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
		gColor = adaptiveHex(th, "#10B981", "#059669")
	}

	nameStyle := th.Style().Fg(th.Muted)
	if m.Online {
		nameStyle = th.Style().Fg(th.Text)
		if m.Unread {
			nameStyle = th.Style().Fg(th.TextBright).Bold()
		}
	} else {
		nameStyle = th.Style().Fg(th.Dim)
	}
	if active {
		nameStyle = th.Style().Fg(th.TextBright).Bold().Underline()
	}
	return th.Fg(gColor, glyph) + " " + nameStyle.Render(m.Name)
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
	groupNames := make([]string, 0, len(byGroup))
	for g, list := range byGroup {
		if len(list) < 2 {
			singles = append(singles, list...)
			continue
		}
		groupNames = append(groupNames, g)
	}
	slices.Sort(groupNames)
	for _, g := range groupNames {
		list := byGroup[g]
		slices.SortFunc(list, compareDeskMembers)
		entries = append(entries, deskBarEntry{group: g, members: list})
	}
	slices.SortFunc(singles, compareDeskMembers)
	for _, m := range singles {
		entries = append(entries, deskBarEntry{members: []DeskBarMember{m}})
	}
	return entries
}

func memberPriority(m DeskBarMember) int {
	switch {
	case m.Online && m.State == desk.Approval:
		return 0
	case m.Online && m.LastOutcome == desk.OutcomeError:
		return 1
	case m.Online && m.State == desk.Working:
		return 2
	case m.Online && m.Unread:
		return 3
	case m.Online:
		return 4
	default:
		return 5
	}
}

func compareDeskMembers(a, b DeskBarMember) int {
	pa, pb := memberPriority(a), memberPriority(b)
	if pa != pb {
		if pa < pb {
			return -1
		}
		return 1
	}
	return strings.Compare(a.Name, b.Name)
}
