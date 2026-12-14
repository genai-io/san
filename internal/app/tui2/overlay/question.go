package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// Question presents an interactive AskUserQuestion prompt docked cleanly
// between faint horizontal rules. Supports single-select, MultiSelect (Space),
// free-text "Other" input with hardware IME cursor, multi-question back
// navigation (Shift+Tab / Left), and mouse click selection.
type Question struct {
	tui.Cache
	req            *tool.QuestionRequest
	qIdx           int
	selected       int
	checked        map[int]map[int]bool // qIdx -> optionIdx -> checked (for MultiSelect)
	answers        map[int][]string
	typingOther    bool
	otherBuf       []rune
	firstOptionRow int
	onFinish       func(*tool.QuestionResponse)
	focused        bool
}

func NewQuestion(req *tool.QuestionRequest, onFinish func(*tool.QuestionResponse)) *Question {
	return &Question{
		req:      req,
		checked:  make(map[int]map[int]bool),
		answers:  make(map[int][]string),
		onFinish: onFinish,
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
	return len(cur.Options) + 1 // +1 for "Other (type custom answer)"
}

func (q *Question) HandlePaste(ev term.PasteEvent) tui.KeyResult {
	if !q.typingOther {
		return tui.KeyResult{Handled: true}
	}
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", " ").Replace(ev.Text))
	if clean != "" {
		q.otherBuf = append(q.otherBuf, []rune(clean)...)
		q.Invalidate()
	}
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
		if q.qIdx > 0 {
			q.qIdx--
			q.selected = 0
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyTab:
		if k.Mod.Has(term.ModShift) && q.qIdx > 0 {
			q.qIdx--
			q.selected = 0
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if k.Rune == ' ' && cur.MultiSelect && q.selected < len(cur.Options) {
			if q.checked[q.qIdx] == nil {
				q.checked[q.qIdx] = make(map[int]bool)
			}
			q.checked[q.qIdx][q.selected] = !q.checked[q.qIdx][q.selected]
			q.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
	case term.KeyEnter:
		if q.selected == len(cur.Options) {
			q.typingOther = true
			q.otherBuf = q.otherBuf[:0]
			q.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
		return q.commitAnswer(cur)
	}
	return tui.KeyResult{Handled: true}
}

func (q *Question) handleOtherKey(k term.KeyEvent) tui.KeyResult {
	switch k.Code {
	case term.KeyEscape:
		q.typingOther = false
		q.otherBuf = nil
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
		q.otherBuf = nil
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
	total := q.optionCount(cur)
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		idx := e.Y - q.firstOptionRow
		if idx >= 0 && idx < total {
			if q.selected == idx {
				if idx == len(cur.Options) {
					q.typingOther = true
					q.otherBuf = q.otherBuf[:0]
					q.Invalidate()
				} else if cur.MultiSelect {
					if q.checked[q.qIdx] == nil {
						q.checked[q.qIdx] = make(map[int]bool)
					}
					q.checked[q.qIdx][idx] = !q.checked[q.qIdx][idx]
					q.Invalidate()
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
	return tui.MouseResult{Handled: true}
}

func (q *Question) Render(ctx tui.RenderContext, width int) tui.Lines {
	return q.Cache.Render(ctx, width, func(cols int) []string {
		cur, ok := q.current()
		if !ok {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		inner := max(1, cols-4)
		rule := th.Style().Fg(th.Border).Faint().Render(strings.Repeat("─", max(1, cols-1)))

		var out []string
		out = append(out, rule)
		title := cur.Question
		if len(q.req.Questions) > 1 {
			title = fmt.Sprintf("[%d/%d] %s", q.qIdx+1, len(q.req.Questions), title)
		}
		for _, l := range ansi.Wrap(th.Style().Fg(th.TextBright).Bold().Render(title), inner) {
			out = append(out, "  "+l)
		}
		out = append(out, "")
		q.firstOptionRow = len(out)

		for i, opt := range cur.Options {
			box := ""
			if cur.MultiSelect {
				if q.checked[q.qIdx][i] {
					box = th.Fg(th.Focus, "[✓] ")
				} else {
					box = th.Fg(th.Dim, "[ ] ")
				}
			}
			if i == q.selected && !q.typingOther {
				prefix := th.Style().Fg(th.Focus).Bold().Render("▸ ")
				row := prefix + box + th.Style().Fg(th.TextBright).Bold().Render(opt.Label)
				if opt.Description != "" {
					row += "  " + th.Fg(th.Muted, opt.Description)
				}
				out = append(out, "  "+ansi.Truncate(row, inner, "…"))
			} else {
				row := "  " + box + th.Fg(th.Text, opt.Label)
				if opt.Description != "" {
					row += "  " + th.Fg(th.Dim, opt.Description)
				}
				out = append(out, "  "+ansi.Truncate(row, inner, "…"))
			}
		}

		// "Other" custom answer row.
		otherIdx := len(cur.Options)
		if q.typingOther {
			val := string(q.otherBuf)
			cursor := ""
			if q.focused {
				cursor = ansi.CursorMarker + ansi.SoftCursor(" ")
			}
			field := "  " + th.Fg(th.Focus, "Other: ") + th.Fg(th.TextBright, val) + cursor
			out = append(out, "  "+th.Style().Bg(th.SurfaceBg).Render(ansi.PadRight(field, inner)))
		} else if q.selected == otherIdx {
			prefix := th.Style().Fg(th.Focus).Bold().Render("▸ ")
			out = append(out, "  "+prefix+th.Style().Fg(th.TextBright).Bold().Render("Other")+"  "+th.Fg(th.Muted, "type a custom answer"))
		} else {
			out = append(out, "    "+th.Fg(th.Muted, "Other")+"  "+th.Fg(th.Dim, "type a custom answer"))
		}

		out = append(out, "")
		hints := "↑/↓ choose · Enter confirm · Esc cancel"
		if q.typingOther {
			hints = "Type answer · Enter submit · Esc back to options"
		} else if cur.MultiSelect {
			hints = "↑/↓ navigate · Space toggle · Enter submit · Esc cancel"
		}
		if !q.typingOther && q.qIdx > 0 {
			hints += " · Shift+Tab previous"
		}
		out = append(out, "  "+th.Fg(th.Muted, hints))
		out = append(out, rule)
		return out
	})
}
