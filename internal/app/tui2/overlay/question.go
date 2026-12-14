package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// Question presents an interactive AskUserQuestion prompt inside San's unified
// rounded card frame. Supports multi-question tabs (←/→, Tab, mouse click),
// single-select and MultiSelect (Space), numbered quick-pick (1-9), inline
// "Other" free-text input with hardware IME cursor, and wrapped descriptions.
type Question struct {
	tui.Cache
	req         *tool.QuestionRequest
	qIdx        int
	selected    int
	checked     map[int]map[int]bool // qIdx -> optionIdx -> checked (MultiSelect)
	customText  map[int]string       // qIdx -> saved custom answer
	answers     map[int][]string
	typingOther bool
	otherBuf    []rune
	onFinish    func(*tool.QuestionResponse)
	focused     bool

	// Cached hit geometry for accurate mouse clicking.
	tabSpans    []tabSpan
	tabRowY     int
	optionRowsY []int // overlay-local Y coordinate for each option row
}

func NewQuestion(req *tool.QuestionRequest, onFinish func(*tool.QuestionResponse)) *Question {
	return &Question{
		req:        req,
		checked:    make(map[int]map[int]bool),
		customText: make(map[int]string),
		answers:    make(map[int][]string),
		onFinish:   onFinish,
	}
}

func (q *Question) Focused() bool     { return q.focused }
func (q *Question) SetFocused(f bool) { q.focused = f; q.Invalidate() }

func (q *Question) current() (tool.Question, bool) {
	if q.req == nil || q.qIdx < 0 || q.qIdx >= len(q.req.Questions) {
		return tool.Question{}, false
	}
	return q.req.Questions[q.qIdx], true
}

func (q *Question) optionCount(cur tool.Question) int {
	return len(cur.Options) + 1 // +1 for custom free-text response
}

func (q *Question) HandlePaste(ev term.PasteEvent) tui.KeyResult {
	cur, ok := q.current()
	if !ok {
		return tui.KeyResult{Handled: true}
	}
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", " ").Replace(ev.Text))
	if clean == "" {
		return tui.KeyResult{Handled: true}
	}
	if !q.typingOther {
		q.selected = len(cur.Options)
		q.typingOther = true
		q.otherBuf = []rune(q.customText[q.qIdx])
	}
	q.otherBuf = append(q.otherBuf, []rune(clean)...)
	q.Invalidate()
	return tui.KeyResult{Handled: true, Render: true}
}

func (q *Question) HandleKey(k term.KeyEvent) tui.KeyResult {
	cur, ok := q.current()
	if !ok {
		return tui.KeyResult{Handled: true}
	}
	if q.typingOther {
		return q.handleOtherKey(k)
	}
	total := q.optionCount(cur)
	switch k.Code {
	case term.KeyEscape:
		if q.onFinish != nil {
			q.onFinish(&tool.QuestionResponse{RequestID: q.req.ID, Cancelled: true})
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		q.selected = (q.selected - 1 + total) % total
		q.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		q.selected = (q.selected + 1) % total
		q.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyLeft:
		if len(q.req.Questions) > 1 {
			q.qIdx = (q.qIdx - 1 + len(q.req.Questions)) % len(q.req.Questions)
			q.selected = 0
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRight:
		if len(q.req.Questions) > 1 {
			q.qIdx = (q.qIdx + 1) % len(q.req.Questions)
			q.selected = 0
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyTab:
		if len(q.req.Questions) > 1 {
			if k.Mod.Has(term.ModShift) {
				q.qIdx = (q.qIdx - 1 + len(q.req.Questions)) % len(q.req.Questions)
			} else {
				q.qIdx = (q.qIdx + 1) % len(q.req.Questions)
			}
			q.selected = 0
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			if k.Rune == ' ' && cur.MultiSelect && q.selected < len(cur.Options) {
				q.toggleChecked(q.selected)
				return tui.KeyResult{Handled: true, Render: true}
			}
			if k.Rune >= '1' && k.Rune <= '9' {
				idx := int(k.Rune - '1')
				if idx < total {
					q.selected = idx
					if idx == len(cur.Options) {
						q.openOther()
					} else if cur.MultiSelect {
						q.toggleChecked(idx)
					} else {
						q.Invalidate()
					}
					return tui.KeyResult{Handled: true, Render: true}
				}
			}
		}
	case term.KeyEnter:
		if q.selected == len(cur.Options) {
			q.openOther()
			return tui.KeyResult{Handled: true, Render: true}
		}
		return q.commitAnswer(cur)
	}
	return tui.KeyResult{Handled: true}
}

func (q *Question) toggleChecked(idx int) {
	if q.checked[q.qIdx] == nil {
		q.checked[q.qIdx] = make(map[int]bool)
	}
	q.checked[q.qIdx][idx] = !q.checked[q.qIdx][idx]
	q.Invalidate()
}

func (q *Question) openOther() {
	q.typingOther = true
	q.otherBuf = []rune(q.customText[q.qIdx])
	q.Invalidate()
}

func (q *Question) handleOtherKey(k term.KeyEvent) tui.KeyResult {
	switch k.Code {
	case term.KeyEscape:
		q.typingOther = false
		q.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyBackspace:
		if len(q.otherBuf) > 0 {
			q.otherBuf = q.otherBuf[:len(q.otherBuf)-1]
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		text := strings.TrimSpace(string(q.otherBuf))
		if text == "" {
			return tui.KeyResult{Handled: true}
		}
		q.typingOther = false
		q.customText[q.qIdx] = text
		q.answers[q.qIdx] = []string{text}
		return q.advanceOrFinish()
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			q.otherBuf = append(q.otherBuf, k.Rune)
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (q *Question) commitAnswer(cur tool.Question) tui.KeyResult {
	if cur.MultiSelect {
		var chosen []string
		for i, opt := range cur.Options {
			if q.checked[q.qIdx][i] {
				chosen = append(chosen, opt.Label)
			}
		}
		if len(chosen) == 0 && q.selected >= 0 && q.selected < len(cur.Options) {
			chosen = []string{cur.Options[q.selected].Label}
		}
		q.answers[q.qIdx] = chosen
	} else if len(cur.Options) > 0 && q.selected >= 0 && q.selected < len(cur.Options) {
		q.answers[q.qIdx] = []string{cur.Options[q.selected].Label}
	}
	return q.advanceOrFinish()
}

func (q *Question) advanceOrFinish() tui.KeyResult {
	if q.qIdx+1 < len(q.req.Questions) {
		q.qIdx++
		q.selected = 0
		q.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	}
	if q.onFinish != nil {
		q.onFinish(&tool.QuestionResponse{
			RequestID: q.req.ID,
			Answers:   q.answers,
		})
	}
	return tui.KeyResult{Handled: true, Render: true}
}

func (q *Question) HandleMouse(e term.MouseEvent) tui.MouseResult {
	cur, ok := q.current()
	if !ok || q.typingOther {
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		if len(q.req.Questions) > 1 && e.Y == q.tabRowY {
			for i, sp := range q.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					if q.qIdx != i {
						q.qIdx = i
						q.selected = 0
						q.Invalidate()
					}
					return tui.MouseResult{Handled: true, Render: true}
				}
			}
		}
		for idx, rowY := range q.optionRowsY {
			if e.Y == rowY {
				if q.selected == idx {
					if idx == len(cur.Options) {
						q.openOther()
					} else if cur.MultiSelect {
						q.toggleChecked(idx)
					} else {
						q.commitAnswer(cur)
					}
				} else {
					q.selected = idx
					q.Invalidate()
				}
				return tui.MouseResult{Handled: true, Render: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (q *Question) Render(ctx tui.RenderContext, width int) tui.Lines {
	return q.Cache.Render(ctx, width, func(cols int) []string {
		cur, ok := q.current()
		if !ok {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)

		var tabNames []string
		bodyStartY := 3 // top border (0) + header (1) + rule (2)
		if len(q.req.Questions) > 1 {
			tabNames = make([]string, len(q.req.Questions))
			for i, item := range q.req.Questions {
				name := strings.TrimSpace(item.Header)
				if name == "" {
					name = fmt.Sprintf("Q%d", i+1)
				}
				if len(q.answers[i]) > 0 {
					name = "✓ " + name
				}
				tabNames[i] = name
			}
			_, q.tabSpans = layoutTabStrip(th, tabNames, q.qIdx, innerW)
			q.tabRowY = 3
			bodyStartY = 5 // + blank (2) + tab row (3) + rule (4)
		} else {
			q.tabSpans = nil
			q.tabRowY = -1
		}

		tagline := strings.TrimSpace(cur.Header)
		if len(q.req.Questions) > 1 {
			tagline = fmt.Sprintf("question %d of %d", q.qIdx+1, len(q.req.Questions))
		} else if tagline == "" {
			if cur.MultiSelect {
				tagline = "select one or more"
			} else {
				tagline = "choose an option"
			}
		}

		var body []string
		// Question prompt text wrapped cleanly.
		for _, line := range ansi.Wrap(th.Style().Fg(th.TextBright).Bold().Render(cur.Question), innerW) {
			body = append(body, line)
		}
		body = append(body, "")

		q.optionRowsY = make([]int, q.optionCount(cur))
		for i, opt := range cur.Options {
			q.optionRowsY[i] = bodyStartY + len(body)
			highlighted := i == q.selected && !q.typingOther

			var mark string
			if cur.MultiSelect {
				if q.checked[q.qIdx][i] {
					mark = th.Fg(th.Focus, "[✓]")
				} else {
					mark = th.Fg(th.Dim, "[ ]")
				}
			} else {
				if highlighted {
					mark = th.Fg(th.Focus, "(●)")
				} else {
					mark = th.Fg(th.Dim, "( )")
				}
			}

			gutter := "  "
			labelText := fmt.Sprintf("%d. %s", i+1, opt.Label)
			var styledLabel string
			if highlighted {
				gutter = th.Fg(th.Focus, "▎ ")
				styledLabel = th.Style().Fg(th.TextBright).Bold().Render(labelText)
			} else {
				styledLabel = th.Fg(th.Text, labelText)
			}
			row := gutter + mark + " " + styledLabel

			// Place short descriptions inline; wrap longer ones neatly underneath.
			if desc := strings.TrimSpace(opt.Description); desc != "" {
				inline := row + th.Fg(th.Dim, " — ") + th.Style().Fg(th.Muted).Italic().Render(desc)
				if ansi.Width(inline) <= innerW {
					body = append(body, inline)
				} else {
					body = append(body, ansi.Truncate(row, innerW, "…"))
					descIndent := "      "
					for _, dl := range ansi.Wrap(th.Style().Fg(th.Muted).Italic().Render(desc), max(1, innerW-len(descIndent))) {
						body = append(body, descIndent+dl)
					}
				}
			} else {
				body = append(body, ansi.Truncate(row, innerW, "…"))
			}
		}

		// Custom free-text "Other" row.
		otherIdx := len(cur.Options)
		q.optionRowsY[otherIdx] = bodyStartY + len(body)
		otherNum := fmt.Sprintf("%d. ", otherIdx+1)
		if q.typingOther {
			val := string(q.otherBuf)
			cursor := ""
			if q.focused {
				cursor = ansi.CursorMarker + ansi.SoftCursor(" ")
			}
			mark := th.Fg(th.Focus, "(●)")
			if cur.MultiSelect {
				mark = th.Fg(th.Focus, "[✓]")
			}
			field := " " + mark + " " + th.Style().Fg(th.TextBright).Bold().Render(otherNum) + th.Fg(th.TextBright, val) + cursor
			body = append(body, th.Fg(th.Focus, "▎")+th.Style().Bg(th.SurfaceBg).Render(ansi.PadRight(field, max(1, innerW-1))))
		} else {
			highlighted := q.selected == otherIdx
			saved := q.customText[q.qIdx]
			mark := th.Fg(th.Dim, "( )")
			if cur.MultiSelect {
				if saved != "" {
					mark = th.Fg(th.Focus, "[✓]")
				} else {
					mark = th.Fg(th.Dim, "[ ]")
				}
			} else if highlighted || saved != "" {
				mark = th.Fg(th.Focus, "(●)")
			}
			gutter := "  "
			numStyled := th.Fg(th.Text, otherNum)
			if highlighted {
				gutter = th.Fg(th.Focus, "▎ ")
				numStyled = th.Style().Fg(th.TextBright).Bold().Render(otherNum)
			}
			content := th.Style().Fg(th.Muted).Italic().Render("Type custom response…")
			if saved != "" {
				content = th.Fg(th.TextBright, saved)
			}
			body = append(body, ansi.Truncate(gutter+mark+" "+numStyled+content, innerW, "…"))
		}

		hints := "↑/↓ choose · 1-9 jump · Enter confirm · Esc cancel"
		if q.typingOther {
			hints = "Type custom answer · Enter submit · Esc back to options"
		} else if cur.MultiSelect {
			hints = "↑/↓ move · Space toggle · Enter submit · Esc cancel"
		}
		if !q.typingOther && len(q.req.Questions) > 1 {
			hints += " · ←/→ switch question"
		}

		return RenderCard(ctx, cols, CardFrame{
			Glyph:      "✦",
			Title:      "Question",
			Tagline:    tagline,
			Tabs:       tabNames,
			ActiveTab:  q.qIdx,
			Focused:    q.focused,
			ShowCursor: q.typingOther,
			Body:       body,
			Hints:      hints,
		}).Rows
	})
}
