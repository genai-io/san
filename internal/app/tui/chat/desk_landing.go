package chat

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

type DeskLandingState struct {
	Autonomy     string
	ActiveCount  int
	OfflineCount int
	PendingCount int
}

// DeskLanding is the zero-overhead quiet initial screen shown in san desk
// before any conversation turns or background Desk AI events arrive.
type DeskLanding struct {
	tui.Node
	state        DeskLandingState
	onCycleMode  func()
	modeHitRow   int
	modeHitStart int
	modeHitEnd   int
}

func NewDeskLanding(onCycleMode func()) *DeskLanding {
	return &DeskLanding{onCycleMode: onCycleMode}
}

func (l *DeskLanding) Update(state DeskLandingState) {
	if l.state == state {
		return
	}
	l.state = state
	l.Changed()
}

func (l *DeskLanding) HandleClick(e tui.MouseEvent) bool {
	if l.onCycleMode != nil && l.modeHitEnd > l.modeHitStart && e.Y == l.modeHitRow && e.X >= l.modeHitStart && e.X < l.modeHitEnd {
		l.onCycleMode()
		return true
	}
	return false
}

func (l *DeskLanding) Render(ctx tui.RenderContext, width int) []string {
	if width <= 0 {
		return nil
	}
	return l.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		inset := 2
		if cols < 40 {
			inset = 1
		}
		if cols < 20 {
			inset = 0
		}
		cardW := cols - inset*2
		if cardW < 6 {
			inset = 0
			cardW = max(1, cols)
		}
		pad := strings.Repeat(" ", inset)
		bg := th.SurfaceBg
		innerW := max(1, cardW-4)

		stripe := th.Focus
		modeLabel := "manual"
		modeFg := th.Muted
		modeBg := adaptiveHex(th, "#252B36", "#E2E8F0")
		switch l.state.Autonomy {
		case "assist":
			modeLabel = "⏵ assist"
			modeFg = adaptiveHex(th, "#93C5FD", "#1D4ED8")
			modeBg = adaptiveHex(th, "#1E3A5F", "#DBEAFE")
		case "auto":
			stripe = adaptiveHex(th, "#F59E0B", "#D97706")
			modeLabel = "⏵⏵ auto"
			modeFg = adaptiveHex(th, "#FDE68A", "#92400E")
			modeBg = adaptiveHex(th, "#78350F", "#FDE68A")
		}

		titlePart := th.Style().Fg(th.Focus).Bg(bg).Bold().Render("⊞ San Desk") +
			th.Style().Bg(bg).Render("  ")
		modePill := th.Style().Fg(modeFg).Bg(modeBg).Bold().Render(" " + modeLabel + " ")
		leftHead := titlePart + modePill

		var rightParts []string
		if l.state.ActiveCount > 0 {
			rightParts = append(rightParts, th.Style().Fg(th.Muted).Bg(bg).Render(fmt.Sprintf("%d active", l.state.ActiveCount)))
		} else {
			rightParts = append(rightParts, th.Style().Fg(th.Muted).Bg(bg).Render("no active sessions"))
		}
		if l.state.OfflineCount > 0 {
			rightParts = append(rightParts, th.Style().Fg(th.Muted).Bg(bg).Render(fmt.Sprintf("%d offline", l.state.OfflineCount)))
		}
		if l.state.PendingCount > 0 {
			amber := adaptiveHex(th, "#FBBF24", "#B45309")
			rightParts = append(rightParts, th.Style().Fg(amber).Bg(bg).Bold().Render(fmt.Sprintf("◉ %d pending", l.state.PendingCount)))
		}
		rightHead := strings.Join(rightParts, th.Style().Fg(th.Dim).Bg(bg).Render(" · "))

		hint1 := "Ask Desk AI to inspect or coordinate sessions, or @name to message directly."
		if l.state.ActiveCount == 0 {
			hint1 = "Start san in any terminal — sessions attach to the top bar automatically."
		}
		hint2 := "Shift+Tab cycles manual / assist / auto  ·  Alt+M browses sessions  ·  click any tab above"

		rw := ansi.Width(rightHead)
		availLeft := innerW
		if rw > 0 && rw+4 < innerW {
			availLeft = max(1, innerW-rw-2)
		}
		if cols >= 6 && ansi.Width(leftHead) <= availLeft {
			l.modeHitRow = 2
			l.modeHitStart = inset + 3 + ansi.Width(titlePart)
			l.modeHitEnd = l.modeHitStart + ansi.Width(modePill)
		} else {
			l.modeHitRow = -1
			l.modeHitStart = 0
			l.modeHitEnd = 0
		}

		clamp := func(row string) string {
			if ansi.Width(row) > cols {
				return ansi.Truncate(row, cols, "")
			}
			return row
		}
		blank := clamp(pad + renderCardSurfaceRow(th, stripe, bg, "▎", innerW, ""))
		return []string{
			"",
			blank,
			clamp(pad + renderCardSurfaceRow(th, stripe, bg, "▎", innerW, composeSplitLineBg(th, bg, leftHead, rightHead, innerW))),
			clamp(pad + renderCardSurfaceRow(th, stripe, bg, "▎", innerW, th.Style().Fg(th.Text).Bg(bg).Render(ansi.Truncate(hint1, innerW, "…")))),
			clamp(pad + renderCardSurfaceRow(th, stripe, bg, "▎", innerW, th.Style().Fg(th.Muted).Bg(bg).Render(ansi.Truncate(hint2, innerW, "…")))),
			blank,
			"",
		}
	})
}
