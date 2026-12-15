package chat

import (
	"strings"
	"time"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// SideNote renders a /btw side question and its answer cleanly on San's open
// canvas, matching PR #903's unified block + rail language:
//   - col-0 timeline marker (widgets.LiveDot breathing while pending, quiet ○
//     once settled, error ○ on failure) anchored on row 0 of the question block
//   - full-width subtle SurfaceBg (or errorSurfaceBg) question block with
//     symmetric 2-col outer margins and 1-col inner padding, holding the quiet
//     "btw" label, wrapped question lines, and inline · duration/status badge
//   - full Markdown answer rendered on the clean transparent canvas behind
//     San's classic │ / └ rail aligned at col 2 beneath the block
type SideNote struct {
	tui.Cache
	question string
	answer   string
	pending  bool
	isErr    bool
	started  time.Time
	elapsed  time.Duration
	frame    int
	lastSec  int

	md      *oldchat.MDRenderer
	mdWidth int
}

// NewSideNote starts a pending /btw aside card with a live elapsed timer.
func NewSideNote(question string) *SideNote {
	return &SideNote{
		question: sanitizeSideQuestion(question),
		pending:  true,
		started:  time.Now(),
	}
}

// NewSideNoteSettled builds a completed /btw aside card (for resumed sessions).
func NewSideNoteSettled(question, answer string) *SideNote {
	trimmed := strings.TrimSpace(normalizeNewlines(answer))
	isErr := strings.HasPrefix(trimmed, "Error: ")
	if isErr {
		trimmed = sanitizeSideError(trimmed)
	}
	return &SideNote{
		question: sanitizeSideQuestion(question),
		answer:   trimmed,
		pending:  false,
		isErr:    isErr,
	}
}

func sanitizeSideQuestion(s string) string {
	s = sanitizeShellLine(strings.NewReplacer("\r", " ", "\n", " ").Replace(s))
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func sanitizeSideError(s string) string {
	lines := strings.Split(normalizeNewlines(s), "\n")
	for i, ln := range lines {
		lines[i] = sanitizeShellLine(ln)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (s *SideNote) Active() bool { return s.pending }

// SetAnswer settles the side note with the final response or error text.
func (s *SideNote) SetAnswer(answer string, isErr bool) {
	s.pending = false
	cleaned := strings.TrimSpace(normalizeNewlines(answer))
	if isErr {
		cleaned = sanitizeSideError(cleaned)
	}
	s.answer = cleaned
	s.isErr = isErr
	if !s.started.IsZero() && s.elapsed == 0 {
		s.elapsed = time.Since(s.started)
	}
	s.Invalidate()
}

// Tick advances the breathing LiveDot while the aside request is in flight.
func (s *SideNote) Tick() {
	if !s.pending {
		return
	}
	s.frame++
	s.Invalidate()
}

// TickClock invalidates the pending block when the displayed tenth-of-a-second
// elapsed timer changes, keeping render work zero between increments.
func (s *SideNote) TickClock() bool {
	if !s.pending || s.started.IsZero() {
		return false
	}
	tenths := int(time.Since(s.started) / (100 * time.Millisecond))
	if tenths == s.lastSec {
		return false
	}
	s.lastSec = tenths
	s.Invalidate()
	return true
}

func (s *SideNote) mdRenderer(width int) *oldchat.MDRenderer {
	if s.md == nil || s.mdWidth != width {
		s.md = oldchat.NewMDRenderer(width)
		s.mdWidth = width
	}
	return s.md
}

func (s *SideNote) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.Cache.Render(ctx, width, func(cols int) []string {
		if cols <= 0 {
			cols = 80
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)

		bg := th.SurfaceBg
		dotClr := th.Dim
		tagClr := th.Muted
		railClr := th.Border
		switch {
		case s.pending:
			tagClr = th.Focus
		case s.isErr:
			bg = errorSurfaceBg(th)
			dotClr = th.Error
			tagClr = th.Error
			railClr = th.Error
		}

		// Symmetric 2-col outer margins and 1-col inner padding, identical to tool_shell.go.
		leftMargin := min(2, max(0, cols-2))
		rightMargin := min(2, max(0, cols-leftMargin-3))
		blockW := max(1, cols-leftMargin-rightMargin)
		innerPad := 1
		if blockW < 4 {
			innerPad = 0
		}
		blockRoom := max(1, blockW-2*innerPad)

		const tagText = "btw"
		const tagGap = "  "
		tagW := len(tagText) + len(tagGap)
		qRoom := max(1, blockRoom-tagW)

		qLines := ansi.Wrap(s.question, qRoom)
		if len(qLines) == 0 {
			qLines = []string{""}
		}

		badgeText, badgeClr := s.headerBadge(th)
		inlineSep := th.Style().Fg(th.Dim).Bg(bg).Render(" · ")
		const inlineSepW = 3

		type blockRow struct {
			text  string
			width int
		}
		var blockRows []blockRow
		badgePlaced := false
		for i, ql := range qLines {
			var prefix string
			if i == 0 {
				prefix = th.Style().Fg(tagClr).Bg(bg).Bold().Render(tagText) + th.Style().Bg(bg).Render(tagGap)
			} else {
				prefix = th.Style().Bg(bg).Render(strings.Repeat(" ", tagW))
			}
			styled := prefix + th.Style().Fg(th.TextBright).Bg(bg).Render(ql)
			w := tagW + ansi.Width(ql)
			if i == len(qLines)-1 && badgeText != "" {
				bw := ansi.Width(badgeText)
				if w+inlineSepW+bw <= blockRoom {
					styled += inlineSep + th.Style().Fg(badgeClr).Bg(bg).Render(badgeText)
					w += inlineSepW + bw
					badgePlaced = true
				}
			}
			blockRows = append(blockRows, blockRow{text: styled, width: w})
		}
		if !badgePlaced && badgeText != "" {
			bText := ansi.Truncate(badgeText, max(1, qRoom), "…")
			styled := th.Style().Bg(bg).Render(strings.Repeat(" ", tagW)) + th.Style().Fg(badgeClr).Bg(bg).Render(bText)
			blockRows = append(blockRows, blockRow{text: styled, width: tagW + ansi.Width(bText)})
		}

		var rows []string
		dotPrefix := ""
		contPrefix := strings.Repeat(" ", leftMargin)
		if leftMargin > 0 {
			var rawDot string
			if s.pending {
				rawDot = widgets.LiveDot(s.frame) + " "
			} else {
				rawDot = th.Fg(dotClr, "○ ")
			}
			dotPrefix = ansi.Truncate(rawDot, leftMargin, "")
		}
		bgSpace := th.Style().Bg(bg)
		padLeftStr := ""
		if innerPad > 0 {
			padLeftStr = bgSpace.Render(strings.Repeat(" ", innerPad))
		}
		for i, br := range blockRows {
			prefix := contPrefix
			if i == 0 {
				prefix = dotPrefix
			}
			content := br.text
			contentW := br.width
			if contentW > blockRoom {
				content = ansi.Truncate(content, blockRoom, "")
				contentW = ansi.Width(content)
			}
			trailPad := max(0, blockW-innerPad-contentW)
			row := prefix + padLeftStr + content
			if trailPad > 0 {
				row += bgSpace.Render(strings.Repeat(" ", trailPad))
			}
			rows = append(rows, ansi.Truncate(row, cols, ""))
		}

		// Render settled answer body on the clean transparent canvas with San's
		// classic │ / └ rail aligned at col 2 beneath the question block.
		if !s.pending && s.answer != "" {
			effectiveOutW := max(1, cols-rightMargin)
			const outIndentW = 4 // "  │ " / "  └ "
			outRoom := max(1, effectiveOutW-outIndentW)

			var bodyLines []string
			if s.isErr {
				for _, rawLine := range strings.Split(s.answer, "\n") {
					wrapped := WrapStyled(rawLine, outRoom, func(line string) string {
						return th.Fg(th.Error, line)
					})
					if len(wrapped) == 0 {
						bodyLines = append(bodyLines, "")
						continue
					}
					bodyLines = append(bodyLines, wrapped...)
				}
			} else {
				// NewMDRenderer subtracts 4 cols internally; add 4 so Markdown wraps to outRoom.
				rawRendered, err := s.mdRenderer(outRoom + 4).Render(s.answer)
				if err != nil {
					rawRendered = s.answer
				}
				rendered := strings.TrimRight(rawRendered, "\n")
				bodyLines = strings.Split(rendered, "\n")
			}

			for i, line := range bodyLines {
				marker := "│ "
				if i == len(bodyLines)-1 {
					marker = "└ "
				}
				if strings.TrimSpace(ansi.Strip(line)) == "" && i < len(bodyLines)-1 {
					rows = append(rows, ansi.Truncate(contPrefix+th.Fg(railClr, "│"), effectiveOutW, ""))
					continue
				}
				rows = append(rows, ansi.Truncate(contPrefix+th.Fg(railClr, marker)+line, effectiveOutW, ""))
			}
		}

		rows = append(rows, "")
		return rows
	})
}

func (s *SideNote) headerBadge(th *theme.Theme) (string, theme.Color) {
	switch {
	case s.pending:
		if !s.started.IsZero() {
			if dur := formatWaitElapsed(time.Since(s.started)); dur != "" {
				return dur, th.Dim
			}
		}
		return "thinking", th.Dim
	case s.isErr:
		if dur := formatWaitElapsed(s.elapsed); dur != "" {
			return "error · " + dur, th.Error
		}
		return "error", th.Error
	default:
		if dur := formatWaitElapsed(s.elapsed); dur != "" {
			return dur, th.Dim
		}
		return "aside", th.Dim
	}
}
