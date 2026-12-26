package chat

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

type DeskBoardAction string

const (
	BoardActionApply         DeskBoardAction = "apply"
	BoardActionOpen          DeskBoardAction = "open"
	BoardActionReply         DeskBoardAction = "reply"
	BoardActionDiagnose      DeskBoardAction = "diagnose"
	BoardActionSnooze        DeskBoardAction = "snooze"
	BoardActionStop          DeskBoardAction = "stop"
	BoardActionOpenOverflow  DeskBoardAction = "overflow"
	BoardActionToggleOffline DeskBoardAction = "toggle_offline"
)

type DeskBoardSpotlight struct {
	Kind               string
	Severity           string
	Member             string
	Meta               string
	Elapsed            string
	Title              string
	Detail             string
	Summary            string
	RootCause          string
	NextAction         string
	HasSuggestedPrompt bool
	RecapLoading       bool
	FallbackExcerpt    string
	CanDiagnose        bool
}

type DeskBoardSession struct {
	Name        string
	Role        string
	Agent       string
	Transport   string
	Group       string
	Mode        string
	Model       string
	Cwd         string
	Branch      string
	Hold        bool
	EditedFiles int
	HasConflict bool
	State       desk.State
	LastOutcome desk.Outcome
	LastPrompt  string
	StatusText  string
	Online      bool
	Unread      bool
	Snoozed     bool
	StateSince  time.Time
	Live        *desk.Live
	Recap       *desk.Recap
}

type DeskBoardState struct {
	Spotlight       *DeskBoardSpotlight
	Sessions        []DeskBoardSession
	Selected        string
	Autonomy        string
	QueueCount      int
	OfflineExpanded bool
	Now             time.Time
}

type boardRect struct {
	left, top, right, bottom int
	member                   string
	action                   DeskBoardAction
}

func (r boardRect) contains(x, y int) bool {
	return y >= r.top && y <= r.bottom && x >= r.left && x < r.right
}

type boardCardPalette struct {
	stripe   theme.Color
	bg       theme.Color
	pillBg   theme.Color
	pillFg   theme.Color
	titleFg  theme.Color
	bodyFg   theme.Color
	metaFg   theme.Color
	footerFg theme.Color
	barChar  string
}

type DeskBoard struct {
	tui.Node
	state             DeskBoardState
	frame             int
	onOpenSession     func(string)
	onContextSession  func(string)
	onSpotlightAction func(DeskBoardAction)
	rects             []boardRect
	lastCols          int
}

func NewDeskBoard(onOpenSession, onContextSession func(string), onSpotlightAction func(DeskBoardAction)) *DeskBoard {
	return &DeskBoard{
		onOpenSession:     onOpenSession,
		onContextSession:  onContextSession,
		onSpotlightAction: onSpotlightAction,
	}
}

func (b *DeskBoard) Update(state DeskBoardState) {
	b.state = state
	b.Changed()
}

func (b *DeskBoard) AdvanceFrame() {
	b.frame++
	b.Changed()
}

func (b *DeskBoard) Columns() int {
	switch {
	case b.lastCols >= 136:
		return 3
	case b.lastCols >= 84:
		return 2
	default:
		return 1
	}
}

func (b *DeskBoard) LastWidth() int {
	return b.lastCols
}

func (b *DeskBoard) CardRect(member string) (left, top, right, bottom int, ok bool) {
	if member == "" {
		return 0, 0, 0, 0, false
	}
	for _, r := range b.rects {
		if r.member == member && r.action == "" {
			return r.left, r.top, r.right, r.bottom, true
		}
	}
	return 0, 0, 0, 0, false
}

func (b *DeskBoard) HandleClick(e tui.MouseEvent) bool {
	if e.Y < 0 {
		return false
	}
	for _, r := range b.rects {
		if r.contains(e.X, e.Y) {
			if r.action != "" {
				if b.onSpotlightAction != nil {
					b.onSpotlightAction(r.action)
				}
				return true
			}
			if r.member != "" {
				if b.onOpenSession != nil {
					b.onOpenSession(r.member)
				}
				return true
			}
		}
	}
	return false
}

func (b *DeskBoard) HandleRightClick(x, y int) bool {
	if y < 0 {
		return false
	}
	for _, r := range b.rects {
		if r.contains(x, y) && r.member != "" {
			if b.onContextSession != nil {
				b.onContextSession(r.member)
			}
			return true
		}
	}
	return false
}

func (b *DeskBoard) Render(ctx tui.RenderContext, width int) []string {
	if width <= 0 {
		b.rects = b.rects[:0]
		return []string{""}
	}
	b.lastCols = width
	return b.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		state := b.state
		now := state.Now
		if now.IsZero() {
			now = time.Now()
		}
		b.rects = b.rects[:0]

		// Headers and col-0 rail icons start at column 0 (matching Composer/UserMessage),
		// while surface cards sit symmetrically with 2-col left and right margins
		// aligned directly under the header text at column 2.
		cardInset := 2
		if cols < 52 {
			cardInset = 1
		}
		if cols < 20 {
			cardInset = 0
		}
		headerW := max(1, cols-cardInset)
		cardW := max(1, cols-cardInset*2)
		cardPad := strings.Repeat(" ", cardInset)

		var out []string
		out = append(out, "")

		if state.Spotlight != nil {
			spotLines, spotBtns := b.renderSpotlight(th, *state.Spotlight, cardW)
			baseY := len(out)
			for _, l := range spotLines {
				out = append(out, cardPad+l)
			}
			for _, btn := range spotBtns {
				b.rects = append(b.rects, boardRect{
					left:   cardInset + btn.left,
					top:    baseY + btn.top,
					right:  cardInset + btn.right,
					bottom: baseY + btn.bottom,
					action: btn.action,
				})
			}
			out = append(out, "")
		}

		var active, offline []DeskBoardSession
		for _, s := range state.Sessions {
			if s.Online {
				active = append(active, s)
			} else {
				offline = append(offline, s)
			}
		}

		if len(active) == 0 && len(offline) == 0 {
			for _, l := range renderEmptyBoard(th, cardW) {
				out = append(out, cardPad+l)
			}
			return append(out, "")
		}

		gridCols := b.Columns()
		if len(active) > 0 {
			out = append(out, renderBoardSectionHeader(th, "ACTIVE", len(active), "right-click to edit", headerW))
			out = append(out, "")
			b.appendTileGrid(&out, th, active, gridCols, cardInset, cardW, now, false)
		} else {
			banner := renderNoActiveBanner(th, cardW)
			out = append(out, cardPad+banner)
		}

		if len(offline) > 0 {
			out = append(out, "")
			headerY := len(out)
			if !state.OfflineExpanded {
				out = append(out, renderOfflineToggleLine(th, len(offline), false, len(active) > 0, headerW))
				b.rects = append(b.rects, boardRect{
					left:   0,
					top:    headerY,
					right:  headerW,
					bottom: headerY,
					action: BoardActionToggleOffline,
				})
			} else {
				out = append(out, renderOfflineToggleLine(th, len(offline), true, len(active) > 0, headerW))
				b.rects = append(b.rects, boardRect{
					left:   0,
					top:    headerY,
					right:  headerW,
					bottom: headerY,
					action: BoardActionToggleOffline,
				})
				out = append(out, "")
				limit := gridCols * 2
				if len(active) == 0 {
					limit = gridCols * 3
				}
				shown := offline
				hidden := 0
				if len(offline) > limit {
					shown = offline[:limit]
					hidden = len(offline) - limit
				}
				b.appendTileGrid(&out, th, shown, gridCols, cardInset, cardW, now, true)
				if hidden > 0 {
					out = append(out, "")
					y := len(out)
					pill := th.Style().Fg(th.Muted).Bg(th.SurfaceBg).Render(fmt.Sprintf(" ◌ +%d more offline ", hidden))
					hint := th.Fg(boardFooterFg(th), "  click to browse · /drop to clean")
					out = append(out, cardPad+ansi.Truncate(pill+hint, cardW, "…"))
					b.rects = append(b.rects, boardRect{
						left:   cardInset,
						top:    y,
						right:  cardInset + cardW,
						bottom: y,
						action: BoardActionOpenOverflow,
					})
				}
			}
		}

		return append(out, "")
	})
}

type DeskChatToggle struct {
	tui.Node
	expanded bool
	count    int
	preview  string
	unread   bool
	onToggle func()
}

func NewDeskChatToggle(onToggle func()) *DeskChatToggle {
	return &DeskChatToggle{onToggle: onToggle}
}

func (t *DeskChatToggle) Update(expanded bool, count int, preview string, unread bool) {
	preview = sanitizeSingleLine(preview)
	if t.expanded == expanded && t.count == count && t.preview == preview && t.unread == unread {
		return
	}
	t.expanded = expanded
	t.count = count
	t.preview = preview
	t.unread = unread
	t.Changed()
}

func (t *DeskChatToggle) HandleClick(e tui.MouseEvent) bool {
	if e.Y < 0 || e.Y > 1 {
		return false
	}
	if t.onToggle != nil {
		t.onToggle()
	}
	return true
}

func (t *DeskChatToggle) Render(ctx tui.RenderContext, width int) []string {
	if width <= 0 || t.count == 0 || t.expanded {
		return nil
	}
	return t.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-2)
		if cols < 20 {
			innerW = cols
		}
		footerFg := boardFooterFg(th)

		promptClr := footerFg
		if t.unread {
			promptClr = deskOnlineColor(th)
		}
		summary := t.preview
		if summary == "" {
			unit := "messages"
			if t.count == 1 {
				unit = "message"
			}
			summary = fmt.Sprintf("%d %s", t.count, unit)
		} else if !strings.HasSuffix(summary, "…") {
			summary += "…"
		}
		left := th.Fg(promptClr, userPromptGlyph) + th.Fg(footerFg, summary)
		right := th.Fg(footerFg, "click to expand")
		return []string{composeSplitLine(left, right, innerW), ""}
	})
}

type DeskChatFooter struct {
	tui.Node
	visible    bool
	labelEndX  int
	onCollapse func()
}

func NewDeskChatFooter(onCollapse func()) *DeskChatFooter {
	return &DeskChatFooter{onCollapse: onCollapse}
}

func (f *DeskChatFooter) Update(visible bool) {
	if f.visible == visible {
		return
	}
	f.visible = visible
	if !visible {
		f.labelEndX = 0
	}
	f.Changed()
}

func (f *DeskChatFooter) HandleClick(e tui.MouseEvent) bool {
	if !f.visible || e.Y != 0 {
		return false
	}
	if f.labelEndX > 0 && (e.X < 2 || e.X >= f.labelEndX) {
		return false
	}
	if f.onCollapse != nil {
		f.onCollapse()
	}
	return true
}

func (f *DeskChatFooter) Render(ctx tui.RenderContext, width int) []string {
	if !f.visible || width <= 0 {
		return nil
	}
	return f.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		footerFg := boardFooterFg(th)
		label := "↳ click or Esc to collapse"
		avail := max(1, cols-4)
		shown := ansi.Truncate(label, avail, "…")
		f.labelEndX = 2 + ansi.Width(shown)
		return []string{"  " + th.Fg(footerFg, shown), ""}
	})
}

func renderNoActiveBanner(th *theme.Theme, width int) string {
	bg := th.SurfaceBg
	stripe := th.Focus
	inner := max(1, width-4)
	text := th.Style().Fg(th.TextBright).Bg(bg).Bold().Render("ACTIVE · 0") +
		th.Style().Fg(th.Muted).Bg(bg).Render("   Start ") +
		th.Style().Fg(th.Focus).Bg(bg).Bold().Render("san") +
		th.Style().Fg(th.Muted).Bg(bg).Render(" in any terminal — live sessions attach here automatically")
	return renderCardSurfaceRow(th, stripe, bg, "▎", inner, text)
}

func renderBoardSectionHeader(th *theme.Theme, label string, count int, hint string, width int) string {
	icon := "■ "
	iconColor := th.Dim
	switch label {
	case "ACTIVE":
		icon = "■ "
		iconColor = deskOnlineColor(th)
	case "OFFLINE":
		icon = "□ "
		iconColor = th.Dim
	}
	left := th.Fg(iconColor, icon) + th.Style().Fg(th.Text).Bold().Render(label) + th.Fg(boardFooterFg(th), fmt.Sprintf("  %d", count))
	if hint == "" {
		return left
	}
	return composeSplitLine(left, th.Fg(boardFooterFg(th), hint), width)
}

func renderOfflineToggleLine(th *theme.Theme, count int, expanded, hasActive bool, width int) string {
	hint := ""
	if !expanded {
		hint = "show"
	} else if hasActive {
		hint = "hide"
	}
	return renderBoardSectionHeader(th, "OFFLINE", count, hint, width)
}

func boardFooterFg(th *theme.Theme) theme.Color {
	return adaptiveHex(th, "#8690A0", "#5E6B7C")
}

func (b *DeskBoard) appendTileGrid(out *[]string, th *theme.Theme, list []DeskBoardSession, maxCols, inset, innerW int, now time.Time, compact bool) {
	if len(list) == 0 {
		return
	}
	cols := min(maxCols, len(list))
	if cols < 1 {
		cols = 1
	}
	gapW := 2
	pad := strings.Repeat(" ", inset)
	baseTileW := (innerW - gapW*(cols-1)) / cols
	remW := innerW - (baseTileW*cols + gapW*(cols-1))
	if len(list) == 1 && !compact && innerW > 74 {
		baseTileW = 74
		remW = 0
	}
	if baseTileW < 34 {
		cols = 1
		baseTileW = innerW
		remW = 0
	}
	tileWidthFor := func(col int) int {
		if col < remW {
			return baseTileW + 1
		}
		return baseTileW
	}
	gap := strings.Repeat(" ", gapW)

	for i := 0; i < len(list); i += cols {
		end := min(i+cols, len(list))
		rowItems := list[i:end]
		rendered := make([][]string, len(rowItems))
		widths := make([]int, len(rowItems))
		maxRows := 0
		for j, s := range rowItems {
			w := tileWidthFor(j)
			widths[j] = w
			if compact {
				rendered[j] = b.renderCompactOfflineTile(th, s, w, now)
			} else {
				rendered[j] = b.renderSessionTile(th, s, w, now)
			}
			if len(rendered[j]) > maxRows {
				maxRows = len(rendered[j])
			}
		}
		baseY := len(*out)
		for r := 0; r < maxRows; r++ {
			var line strings.Builder
			line.WriteString(pad)
			for j := range rowItems {
				if j > 0 {
					line.WriteString(gap)
				}
				seg := ""
				if r < len(rendered[j]) {
					seg = rendered[j][r]
				}
				if j < len(rowItems)-1 {
					line.WriteString(padRightVisual(seg, widths[j]))
				} else {
					line.WriteString(seg)
				}
			}
			*out = append(*out, line.String())
		}
		xCur := inset
		for j, s := range rowItems {
			w := widths[j]
			b.rects = append(b.rects, boardRect{
				left:   xCur,
				top:    baseY,
				right:  xCur + w,
				bottom: baseY + maxRows - 1,
				member: s.Name,
			})
			xCur += w + gapW
		}
		if end < len(list) {
			*out = append(*out, "")
		}
	}
}

func renderEmptyBoard(th *theme.Theme, width int) []string {
	bg := th.SurfaceBg
	stripe := th.Focus
	inner := max(10, width-4)
	blank := renderCardSurfaceRow(th, stripe, bg, "▌", inner, "")
	head := th.Style().Fg(th.Focus).Bg(bg).Bold().Render("⊞ San Desk") +
		th.Style().Fg(th.Dim).Bg(bg).Render("  ·  control room ready")
	line1 := th.Style().Fg(th.Text).Bg(bg).Render("Start ") +
		th.Style().Fg(th.Focus).Bg(bg).Bold().Render("san") +
		th.Style().Fg(th.Text).Bg(bg).Render(" in any terminal, or connect external agents with ") +
		th.Style().Fg(th.Focus).Bg(bg).Bold().Render("san desk setup") +
		th.Style().Fg(th.Text).Bg(bg).Render(".")
	line2 := th.Style().Fg(th.Muted).Bg(bg).Render("Type below to talk to Desk AI  ·  click Desk to switch view")
	return []string{
		blank,
		renderCardSurfaceRow(th, stripe, bg, "▌", inner, head),
		renderCardSurfaceRow(th, stripe, bg, "▌", inner, line1),
		renderCardSurfaceRow(th, stripe, bg, "▌", inner, line2),
		blank,
	}
}

func spotlightPalette(th *theme.Theme, severity string) boardCardPalette {
	switch severity {
	case "approval":
		return boardCardPalette{
			stripe:  adaptiveHex(th, "#F59E0B", "#D97706"),
			bg:      adaptiveHex(th, "#2B2112", "#FEF7E0"),
			pillBg:  adaptiveHex(th, "#78350F", "#FDE68A"),
			pillFg:  adaptiveHex(th, "#FDE68A", "#92400E"),
			titleFg: th.TextBright,
			bodyFg:  th.Text,
			metaFg:  th.Muted,
			barChar: "▌",
		}
	case "error":
		return boardCardPalette{
			stripe:  adaptiveHex(th, "#F87171", "#DC2626"),
			bg:      errorSurfaceBg(th),
			pillBg:  adaptiveHex(th, "#7F1D1D", "#FECACA"),
			pillFg:  adaptiveHex(th, "#FECACA", "#991B1B"),
			titleFg: th.TextBright,
			bodyFg:  th.Text,
			metaFg:  th.Muted,
			barChar: "▌",
		}
	default:
		return boardCardPalette{
			stripe:  adaptiveHex(th, "#34D399", "#059669"),
			bg:      adaptiveHex(th, "#142720", "#ECFDF5"),
			pillBg:  adaptiveHex(th, "#064E3B", "#A7F3D0"),
			pillFg:  adaptiveHex(th, "#6EE7B7", "#065F46"),
			titleFg: th.TextBright,
			bodyFg:  th.Text,
			metaFg:  th.Muted,
			barChar: "▌",
		}
	}
}

func sessionCardPalette(th *theme.Theme, s DeskBoardSession, selected bool) boardCardPalette {
	footerFg := boardFooterFg(th)
	var p boardCardPalette
	switch {
	case !s.Online:
		p = boardCardPalette{
			stripe:   adaptiveHex(th, "#4B5563", "#94A3B8"),
			bg:       adaptiveHex(th, "#1A1E26", "#F1F5F9"),
			pillBg:   adaptiveHex(th, "#232833", "#E2E8F0"),
			pillFg:   adaptiveHex(th, "#9BA3B0", "#475569"),
			titleFg:  th.Muted,
			bodyFg:   th.Muted,
			metaFg:   th.Dim,
			footerFg: footerFg,
			barChar:  "▎",
		}
	case s.State == desk.Approval:
		p = boardCardPalette{
			stripe:   adaptiveHex(th, "#F59E0B", "#D97706"),
			bg:       adaptiveHex(th, "#2B2112", "#FEF7E0"),
			pillBg:   adaptiveHex(th, "#78350F", "#FDE68A"),
			pillFg:   adaptiveHex(th, "#FDE68A", "#92400E"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Muted,
			footerFg: adaptiveHex(th, "#B5A17E", "#6E5A38"),
			barChar:  "▌",
		}
	case s.LastOutcome == desk.OutcomeError && s.State == desk.Idle:
		p = boardCardPalette{
			stripe:   adaptiveHex(th, "#F87171", "#DC2626"),
			bg:       errorSurfaceBg(th),
			pillBg:   adaptiveHex(th, "#7F1D1D", "#FECACA"),
			pillFg:   adaptiveHex(th, "#FECACA", "#991B1B"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Muted,
			footerFg: adaptiveHex(th, "#BC9197", "#7A4C52"),
			barChar:  "▌",
		}
	case s.State == desk.Working:
		p = boardCardPalette{
			stripe:   adaptiveHex(th, "#38BDF8", "#0284C7"),
			bg:       adaptiveHex(th, "#152434", "#EFF6FF"),
			pillBg:   adaptiveHex(th, "#0C4A6E", "#BAE6FD"),
			pillFg:   adaptiveHex(th, "#7DD3FC", "#075985"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Muted,
			footerFg: adaptiveHex(th, "#89A4C2", "#47607A"),
			barChar:  "▌",
		}
	case s.Unread:
		p = boardCardPalette{
			stripe:   adaptiveHex(th, "#34D399", "#059669"),
			bg:       adaptiveHex(th, "#142720", "#ECFDF5"),
			pillBg:   adaptiveHex(th, "#064E3B", "#A7F3D0"),
			pillFg:   adaptiveHex(th, "#6EE7B7", "#065F46"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Muted,
			footerFg: adaptiveHex(th, "#83AD9E", "#3B6658"),
			barChar:  "▌",
		}
	default:
		p = boardCardPalette{
			stripe:   adaptiveHex(th, "#34D399", "#10B981"),
			bg:       th.SurfaceBg,
			pillBg:   adaptiveHex(th, "#1D332B", "#DCFCE7"),
			pillFg:   adaptiveHex(th, "#6EE7B7", "#15803D"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Dim,
			footerFg: footerFg,
			barChar:  "▎",
		}
	}

	if selected {
		p.stripe = th.Focus
		p.bg = adaptiveHex(th, "#233044", "#E2EEFF")
		p.titleFg = th.TextBright
		p.bodyFg = th.Text
		p.footerFg = adaptiveHex(th, "#94ACC8", "#435C7A")
		p.barChar = "▌"
	}
	return p
}

func (b *DeskBoard) renderSpotlight(th *theme.Theme, sp DeskBoardSpotlight, width int) ([]string, []boardRect) {
	pal := spotlightPalette(th, sp.Severity)
	bg := pal.bg
	innerW := max(16, width-4)

	glyph := "●"
	switch sp.Severity {
	case "approval":
		glyph = "◉"
	case "error":
		glyph = "⊘"
	}

	pill := th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Bold().Render(" " + sanitizeSingleLine(sp.Kind) + " ")
	leftHead := th.Style().Fg(pal.stripe).Bg(bg).Bold().Render(glyph) + th.Style().Bg(bg).Render(" ")
	if sp.Member != "" {
		leftHead += th.Style().Fg(pal.titleFg).Bg(bg).Bold().Render(sanitizeSingleLine(sp.Member)) + th.Style().Bg(bg).Render("  ")
	}
	leftHead += pill
	if sp.Elapsed != "" {
		leftHead += th.Style().Fg(pal.metaFg).Bg(bg).Render("  " + sp.Elapsed)
	}
	rightHead := ""
	if sp.Meta != "" {
		rightHead = th.Style().Fg(pal.metaFg).Bg(bg).Render(sanitizeSingleLine(sp.Meta))
	}

	var rows []string
	rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, ""))
	rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, composeSplitLineBg(th, bg, leftHead, rightHead, innerW)))

	if sp.Detail != "" {
		rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
			th.Style().Fg(pal.bodyFg).Bg(bg).Render(ansi.Truncate(sanitizeSingleLine(sp.Detail), innerW, "…"))))
	} else if sp.Title != "" {
		rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
			th.Style().Fg(pal.bodyFg).Bg(bg).Render(ansi.Truncate(sanitizeSingleLine(sp.Title), innerW, "…"))))
	}

	switch {
	case sp.RecapLoading:
		rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
			th.Style().Fg(pal.stripe).Bg(bg).Render("✦")+th.Style().Fg(pal.metaFg).Bg(bg).Render(" diagnosing via Worker Recap…")))
	case sp.RootCause != "":
		rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
			th.Style().Fg(pal.metaFg).Bg(bg).Render("Cause  ")+th.Style().Fg(pal.bodyFg).Bg(bg).Render(ansi.Truncate(sanitizeSingleLine(sp.RootCause), max(8, innerW-7), "…"))))
		if sp.NextAction != "" {
			rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
				th.Style().Fg(pal.metaFg).Bg(bg).Render("Next   ")+th.Style().Fg(pal.titleFg).Bg(bg).Bold().Render(ansi.Truncate(sanitizeSingleLine(sp.NextAction), max(8, innerW-7), "…"))))
		}
	case sp.Summary != "":
		rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
			th.Style().Fg(pal.metaFg).Bg(bg).Render("Recap  ")+th.Style().Fg(pal.bodyFg).Bg(bg).Render(ansi.Truncate(sanitizeSingleLine(sp.Summary), max(8, innerW-7), "…"))))
		if sp.NextAction != "" {
			rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
				th.Style().Fg(pal.metaFg).Bg(bg).Render("Next   ")+th.Style().Fg(pal.titleFg).Bg(bg).Bold().Render(ansi.Truncate(sanitizeSingleLine(sp.NextAction), max(8, innerW-7), "…"))))
		}
	case sp.FallbackExcerpt != "":
		first, second, _ := strings.Cut(strings.TrimSpace(sp.FallbackExcerpt), "\n")
		if first != "" {
			rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
				th.Style().Fg(pal.metaFg).Bg(bg).Render(ansi.Truncate(sanitizeSingleLine(first), innerW, "…"))))
		}
		if second != "" {
			rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW,
				th.Style().Fg(pal.metaFg).Bg(bg).Render(ansi.Truncate(sanitizeSingleLine(second), innerW, "…"))))
		}
	}

	if sp.RecapLoading || sp.RootCause != "" || sp.Summary != "" || sp.FallbackExcerpt != "" {
		rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, ""))
	}

	type btnSpec struct {
		key     string
		label   string
		action  DeskBoardAction
		primary bool
	}
	var specs []btnSpec
	if sp.Severity == "approval" && sp.Member != "" {
		specs = append(specs, btnSpec{key: "Enter", label: "Review & approve", action: BoardActionOpen, primary: true})
		specs = append(specs, btnSpec{label: "Reply", action: BoardActionReply})
	} else {
		if sp.HasSuggestedPrompt {
			specs = append(specs, btnSpec{key: "Enter", label: "Apply & send", action: BoardActionApply, primary: true})
		}
		if sp.Member != "" {
			specs = append(specs, btnSpec{label: "Open", action: BoardActionOpen})
			specs = append(specs, btnSpec{label: "Reply", action: BoardActionReply})
		}
	}
	if sp.CanDiagnose && !sp.HasSuggestedPrompt && !sp.RecapLoading {
		specs = append(specs, btnSpec{label: "Recap", action: BoardActionDiagnose})
	}
	specs = append(specs, btnSpec{label: "Snooze", action: BoardActionSnooze})

	primaryFg := adaptiveHex(th, "#0B1220", "#FFFFFF")
	secBtnBg := adaptiveHex(th, "#2D3542", "#E2E8F0")

	var btnLine strings.Builder
	var btns []boardRect
	x := 0
	actionRowY := len(rows)
	for i, spec := range specs {
		sep := ""
		if i > 0 {
			sep = th.Style().Bg(bg).Render("  ")
		}
		var piece string
		if spec.primary {
			piece = th.Style().Fg(primaryFg).Bg(th.Focus).Bold().Render(" " + spec.key + " " + spec.label + " ")
		} else if spec.key != "" {
			piece = th.Style().Fg(th.Muted).Bg(secBtnBg).Render(" "+spec.key+" ") +
				th.Style().Fg(th.TextBright).Bg(secBtnBg).Render(spec.label+" ")
		} else {
			piece = th.Style().Fg(th.TextBright).Bg(secBtnBg).Render(" " + spec.label + " ")
		}
		sepW := ansi.Width(sep)
		pw := ansi.Width(piece)
		if x+sepW+pw > innerW {
			break
		}
		btnLine.WriteString(sep)
		x += sepW
		start := x
		btnLine.WriteString(piece)
		x += pw
		btns = append(btns, boardRect{
			left:   3 + start,
			top:    actionRowY,
			right:  3 + x,
			bottom: actionRowY,
			action: spec.action,
		})
	}
	rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, btnLine.String()))
	rows = append(rows, renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, ""))
	return rows, btns
}

func (b *DeskBoard) renderSessionTile(th *theme.Theme, s DeskBoardSession, width int, now time.Time) []string {
	selected := b.state.Selected == s.Name
	pal := sessionCardPalette(th, s, selected)
	bg := pal.bg
	innerW := max(14, width-4)

	// Row 1: status glyph + bold name + optional group tag  <--->  colored status pill / elapsed.
	glyph, glyphColor := b.boardGlyph(th, s)
	nameStyle := th.Style().Fg(pal.titleFg).Bg(bg)
	if s.Online || selected {
		nameStyle = nameStyle.Bold()
	}
	left1 := th.Style().Fg(glyphColor).Bg(bg).Render(glyph) +
		th.Style().Bg(bg).Render(" ") +
		nameStyle.Render(sanitizeSingleLine(s.Name))
	if agent := strings.TrimSpace(s.Agent); agent != "" && !strings.EqualFold(agent, "san") {
		agentBg := adaptiveHex(th, "#253042", "#E2E8F0")
		left1 += th.Style().Bg(bg).Render(" ") +
			th.Style().Fg(th.Muted).Bg(agentBg).Render(" "+sanitizeSingleLine(agent)+" ")
	}
	if s.Group != "" {
		grpBg := adaptiveHex(th, "#2E3A4E", "#D8E3F0")
		left1 += th.Style().Bg(bg).Render(" ") +
			th.Style().Fg(th.Text).Bg(grpBg).Render(" "+sanitizeSingleLine(s.Group)+" ")
	}
	elapsed := formatBoardElapsed(s.StateSince, s.Live, now)
	badge := renderBoardStatusBadge(th, pal, s)
	var rightParts []string
	if badge != "" {
		rightParts = append(rightParts, badge)
	}
	if showBoardCardElapsed(s, elapsed) {
		rightParts = append(rightParts, th.Style().Fg(pal.footerFg).Bg(bg).Render(elapsed))
	}
	right1 := strings.Join(rightParts, th.Style().Bg(bg).Render("  "))
	row1 := composeSplitLineBg(th, bg, left1, right1, innerW)

	// Row 2: primary semantic headline (live tool > recap summary > last prompt > role).
	headline, headStyle := boardCardHeadline(th, pal, s)
	row2 := headStyle.Render(ansi.Truncate(sanitizeSingleLine(headline), innerW, "…"))

	// Row 3: recessed metadata footer — path + branch + files/conflict on left, compact model + mode on right.
	leftMeta := renderBoardFooterLeft(th, bg, pal.footerFg, s, innerW)
	rightMeta := renderBoardFooterMeta(th, bg, pal.footerFg, s)
	row3 := composeSplitLineBg(th, bg, leftMeta, rightMeta, innerW)

	blank := renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, "")
	return []string{
		blank,
		renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, row1),
		renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, row2),
		renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, row3),
		blank,
	}
}

func (b *DeskBoard) renderCompactOfflineTile(th *theme.Theme, s DeskBoardSession, width int, now time.Time) []string {
	selected := b.state.Selected == s.Name
	pal := sessionCardPalette(th, s, selected)
	bg := pal.bg
	innerW := max(14, width-4)

	nameStyle := th.Style().Fg(pal.titleFg).Bg(bg)
	if selected {
		nameStyle = nameStyle.Bold()
	}
	left1 := th.Style().Fg(th.Dim).Bg(bg).Render("◌ ") + nameStyle.Render(sanitizeSingleLine(s.Name))
	elapsed := formatBoardElapsed(s.StateSince, nil, now)
	right1 := ""
	if elapsed != "" {
		right1 = th.Style().Fg(pal.footerFg).Bg(bg).Render(elapsed)
	}
	row1 := composeSplitLineBg(th, bg, left1, right1, innerW)

	summary := ""
	switch {
	case s.Recap != nil && strings.TrimSpace(s.Recap.Summary) != "":
		summary = s.Recap.Summary
	case strings.TrimSpace(s.LastPrompt) != "":
		summary = s.LastPrompt
	case s.Role != "" && !strings.EqualFold(s.Role, "Untitled Session"):
		summary = s.Role
	case s.Cwd != "":
		summary = compactBoardPath(s.Cwd)
	}
	row2 := th.Style().Fg(pal.footerFg).Bg(bg).Italic().Render(ansi.Truncate(sanitizeSingleLine(summary), innerW, "…"))
	return []string{
		renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, row1),
		renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, row2),
	}
}

func renderBoardFooterLeft(th *theme.Theme, bg, footerFg theme.Color, s DeskBoardSession, innerW int) string {
	if s.Online && s.State == desk.Working && s.Live != nil && strings.TrimSpace(s.Live.Snippet) != "" {
		return th.Style().Fg(footerFg).Bg(bg).Italic().Render("“" + sanitizeSingleLine(s.Live.Snippet) + "”")
	}
	sep := th.Style().Fg(footerFg).Bg(bg).Render(" · ")
	var parts []string
	if s.Cwd != "" {
		p := compactBoardPath(s.Cwd)
		if innerW < 44 {
			if base := filepath.Base(filepath.Clean(sanitizeSingleLine(s.Cwd))); base != "" && base != "." && base != string(filepath.Separator) {
				p = base
			}
		}
		parts = append(parts, th.Style().Fg(footerFg).Bg(bg).Render(p))
	}
	if br := sanitizeSingleLine(s.Branch); br != "" {
		brColor := adaptiveHex(th, "#7DD3FC", "#3B628A")
		parts = append(parts, th.Style().Fg(brColor).Bg(bg).Render(ansi.Truncate(br, 20, "…")))
	}
	if s.HasConflict {
		parts = append(parts, th.Style().Fg(th.Error).Bg(bg).Bold().Render("! conflict"))
	} else if s.EditedFiles > 0 {
		unit := "files"
		if s.EditedFiles == 1 {
			unit = "file"
		}
		parts = append(parts, th.Style().Fg(footerFg).Bg(bg).Render(fmt.Sprintf("%d %s", s.EditedFiles, unit)))
	}
	return strings.Join(parts, sep)
}

func (b *DeskBoard) boardGlyph(th *theme.Theme, s DeskBoardSession) (string, theme.Color) {
	switch {
	case !s.Online:
		return "◌", th.Dim
	case s.State == desk.Approval:
		amberSeq := [6]theme.Color{
			adaptiveHex(th, "#B45309", "#D97706"),
			adaptiveHex(th, "#B45309", "#D97706"),
			adaptiveHex(th, "#F59E0B", "#B45309"),
			adaptiveHex(th, "#FDE68A", "#92400E"),
			adaptiveHex(th, "#FDE68A", "#92400E"),
			adaptiveHex(th, "#F59E0B", "#B45309"),
		}
		return "◉", breathColor(b.frame, amberSeq)
	case s.State == desk.Working:
		blueSeq := [6]theme.Color{
			adaptiveHex(th, "#2B6CB0", "#3B82F6"),
			adaptiveHex(th, "#2B6CB0", "#3B82F6"),
			adaptiveHex(th, "#38BDF8", "#0284C7"),
			adaptiveHex(th, "#93C5FD", "#1D4ED8"),
			adaptiveHex(th, "#93C5FD", "#1D4ED8"),
			adaptiveHex(th, "#38BDF8", "#0284C7"),
		}
		return "●", breathColor(b.frame, blueSeq)
	case s.LastOutcome == desk.OutcomeError:
		return "⊘", th.Error
	default:
		return "●", deskOnlineColor(th)
	}
}

func showBoardCardElapsed(s DeskBoardSession, elapsed string) bool {
	if elapsed == "" {
		return false
	}
	if s.State == desk.Working || s.State == desk.Approval {
		return true
	}
	return !strings.HasSuffix(elapsed, "s")
}

func renderBoardStatusBadge(th *theme.Theme, pal boardCardPalette, s DeskBoardSession) string {
	switch {
	case !s.Online:
		return ""
	case s.State == desk.Approval:
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Bold().Render(" APPROVAL ")
	case s.LastOutcome == desk.OutcomeError && s.State == desk.Idle:
		lbl := " ERROR "
		if s.Snoozed {
			lbl = " SNOOZED "
		}
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Bold().Render(lbl)
	case s.State == desk.Working:
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Bold().Render(" RUNNING ")
	case s.Unread:
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Bold().Render(" UNREAD ")
	case s.Hold:
		holdBg := adaptiveHex(th, "#2D2A1F", "#FEF3C7")
		holdFg := adaptiveHex(th, "#FCD34D", "#92400E")
		return th.Style().Fg(holdFg).Bg(holdBg).Bold().Render(" HOLD ")
	default:
		return ""
	}
}

func boardCardHeadline(th *theme.Theme, pal boardCardPalette, s DeskBoardSession) (string, theme.Style) {
	bg := pal.bg
	if s.Online && s.State == desk.Working {
		if s.Live != nil && s.Live.Tool != "" {
			detail := strings.TrimSpace(s.Live.Detail)
			if tool.IsShellTool(s.Live.Tool) {
				if detail != "" && !strings.EqualFold(detail, "zsh") && !strings.EqualFold(detail, "bash") && !strings.EqualFold(detail, "sh") {
					return "$ " + detail, th.Style().Fg(pal.bodyFg).Bg(bg)
				}
				if lp := strings.TrimSpace(s.LastPrompt); lp != "" {
					return lp, th.Style().Fg(pal.bodyFg).Bg(bg)
				}
				return s.Live.Tool, th.Style().Fg(pal.bodyFg).Bg(bg)
			}
			if detail != "" {
				return s.Live.Tool + "(" + detail + ")", th.Style().Fg(pal.bodyFg).Bg(bg)
			}
			return s.Live.Tool, th.Style().Fg(pal.bodyFg).Bg(bg)
		}
		if s.StatusText != "" {
			return s.StatusText, th.Style().Fg(pal.bodyFg).Bg(bg).Italic()
		}
		return "thinking…", th.Style().Fg(pal.metaFg).Bg(bg).Italic()
	}
	if s.Online && s.State == desk.Approval && s.StatusText != "" {
		return s.StatusText, th.Style().Fg(pal.bodyFg).Bg(bg)
	}
	if s.Recap != nil && strings.TrimSpace(s.Recap.Summary) != "" {
		return s.Recap.Summary, th.Style().Fg(pal.bodyFg).Bg(bg).Italic()
	}
	if lp := strings.TrimSpace(s.LastPrompt); lp != "" {
		return lp, th.Style().Fg(pal.bodyFg).Bg(bg)
	}
	if r := strings.TrimSpace(s.Role); r != "" && !strings.EqualFold(r, "Untitled Session") {
		return r, th.Style().Fg(pal.metaFg).Bg(bg).Italic()
	}
	if s.Online && s.LastOutcome == desk.OutcomeError {
		return "last turn failed", th.Style().Fg(th.Error).Bg(bg)
	}
	if !s.Online {
		return "inactive session", th.Style().Fg(th.Dim).Bg(bg).Italic()
	}
	return "ready for input", th.Style().Fg(th.Dim).Bg(bg).Italic()
}

func renderBoardFooterMeta(th *theme.Theme, bg, footerFg theme.Color, s DeskBoardSession) string {
	var parts []string
	if m := CompactBoardModel(s.Model); m != "" {
		parts = append(parts, th.Style().Fg(footerFg).Bg(bg).Render(m))
	}
	if mode := compactBoardMode(s.Mode); mode != "" && mode != "normal" {
		clr := footerFg
		if mode == "yolo" {
			clr = yoloColor(th)
		} else if mode == "accept" {
			clr = adaptiveHex(th, "#60A5FA", "#3B628A")
		}
		parts = append(parts, th.Style().Fg(clr).Bg(bg).Render(mode))
	}
	return strings.Join(parts, th.Style().Fg(footerFg).Bg(bg).Render(" · "))
}

func CompactBoardModel(raw string) string {
	s := sanitizeSingleLine(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, " (off)")
	if strings.HasPrefix(s, "auto (") && strings.HasSuffix(s, ")") {
		inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "auto ("), ")"))
		if inner != "" {
			s = "auto · " + shortenModelInner(inner)
		}
	}
	return ansi.Truncate(s, 20, "…")
}

func shortenModelInner(s string) string {
	fields := strings.Fields(s)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "claude") {
		return strings.Join(fields[1:], " ")
	}
	if len(fields) >= 3 && strings.EqualFold(fields[0], "gemini") {
		return strings.Join(fields[2:], " ")
	}
	if len(fields) >= 2 && strings.EqualFold(fields[0], "gemini") {
		return strings.Join(fields[1:], " ")
	}
	return s
}

func compactBoardPath(raw string) string {
	s := sanitizeSingleLine(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "~/") && len(s) <= 18 {
		return s
	}
	clean := filepath.Clean(s)
	sep := string(filepath.Separator)
	parts := strings.Split(strings.Trim(clean, sep), sep)
	if len(parts) <= 2 {
		return s
	}
	return "…/" + parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

func compactBoardMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "accept edits", "accept-edits":
		return "accept"
	case "bypass permissions", "yolo":
		return "yolo"
	case "autopilot":
		return "pilot"
	default:
		return mode
	}
}

func formatBoardElapsed(since time.Time, live *desk.Live, now time.Time) string {
	ref := since
	if live != nil && !live.StartedAt.IsZero() {
		ref = live.StartedAt
	}
	if ref.IsZero() {
		return ""
	}
	d := now.Sub(ref)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func renderCardSurfaceRow(th *theme.Theme, stripe, bg theme.Color, barChar string, innerW int, content string) string {
	ellipsis := th.Style().Fg(th.Muted).Bg(bg).Render("…")
	content = ansi.Truncate(content, innerW, ellipsis)
	padR := max(0, innerW-ansi.Width(content))
	lead := th.Style().Fg(stripe).Bg(bg).Render(barChar) + th.Style().Bg(bg).Render("  ")
	tail := th.Style().Bg(bg).Render(strings.Repeat(" ", padR+1))
	return lead + content + tail
}

func composeSplitLineBg(th *theme.Theme, bg theme.Color, left, right string, width int) string {
	if width <= 0 {
		return ""
	}
	ellipsis := th.Style().Fg(th.Muted).Bg(bg).Render("…")
	rw := ansi.Width(right)
	if rw == 0 || rw+4 >= width {
		return ansi.Truncate(left, width, ellipsis)
	}
	maxLeft := width - rw - 2
	left = ansi.Truncate(left, max(1, maxLeft), ellipsis)
	lw := ansi.Width(left)
	gap := max(1, width-lw-rw)
	return left + th.Style().Bg(bg).Render(strings.Repeat(" ", gap)) + right
}

func composeSplitLine(left, right string, width int) string {
	if width <= 0 {
		return ""
	}
	rw := ansi.Width(right)
	if rw == 0 || rw+4 >= width {
		return ansi.Truncate(left, width, "…")
	}
	maxLeft := width - rw - 2
	left = ansi.Truncate(left, max(1, maxLeft), "…")
	lw := ansi.Width(left)
	gap := max(1, width-lw-rw)
	return left + strings.Repeat(" ", gap) + right
}

func padRightVisual(s string, width int) string {
	w := ansi.Width(s)
	if w >= width {
		return ansi.Truncate(s, width, "")
	}
	return s + strings.Repeat(" ", width-w)
}

// DeskLiveFooter renders a live streaming tail at the bottom of a read-only
// Desk Member page while the remote worker is actively running.
type DeskLiveFooter struct {
	tui.Node
	member string
	live   *desk.Live
	frame  int
	now    time.Time
}

func NewDeskLiveFooter(member string, live *desk.Live, now time.Time) *DeskLiveFooter {
	return &DeskLiveFooter{member: member, live: live, now: now}
}

func (f *DeskLiveFooter) Update(live *desk.Live, now time.Time) {
	f.live = live
	f.now = now
	f.Changed()
}

func (f *DeskLiveFooter) AdvanceFrame() {
	f.frame++
	f.Changed()
}

func (f *DeskLiveFooter) Render(ctx tui.RenderContext, width int) []string {
	if f.live == nil || width <= 0 {
		return nil
	}
	return f.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		if f.live.Tool != "" {
			rawInput := f.live.ToolArgs
			if rawInput == "" && f.live.Detail != "" {
				key := "path"
				if tool.IsShellTool(f.live.Tool) {
					key = "command"
				}
				if b, err := json.Marshal(map[string]string{key: f.live.Detail}); err == nil {
					rawInput = string(b)
				}
			}
			tc := NewToolCall("", f.live.Tool, rawInput, 4, 4)
			if !f.live.StartedAt.IsZero() {
				tc.startedAt = f.live.StartedAt
			}
			if !f.now.IsZero() {
				now := f.now
				tc.now = func() time.Time { return now }
			}
			tc.frame = f.frame
			if snip := strings.TrimSpace(f.live.Snippet); snip != "" {
				tc.progress = &ToolProgress{Tail: snip}
			}
			return tc.Render(ctx, cols)
		}
		label := "Thinking"
		if f.live.Phase == "text" {
			label = "Responding"
		}
		elapsed := formatBoardElapsed(time.Time{}, f.live, f.now)
		head := LiveStar(th, f.frame) + " " + th.Fg(th.Muted, label)
		if elapsed != "" {
			head += th.Fg(th.Dim, " · "+elapsed)
		}
		out := []string{ansi.Truncate(head, max(1, cols-1), "…")}
		if f.live.Phase == "text" {
			if snip := sanitizeSingleLine(f.live.Snippet); snip != "" {
				out = append(out, continuationGutter+th.Fg(th.Text, ansi.Truncate(snip, max(1, cols-5), "…")))
			}
		}
		return append(out, "")
	})
}
