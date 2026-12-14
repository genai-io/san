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
// between neutral horizontal rules, matching San's original QuestionPrompt.
type Question struct {
	tui.Cache
	req      *tool.QuestionRequest
	qIdx     int
	selected int
	answers  map[int][]string
	onFinish func(*tool.QuestionResponse)
	focused  bool
}

func NewQuestion(req *tool.QuestionRequest, onFinish func(*tool.QuestionResponse)) *Question {
	return &Question{
		req:      req,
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

func (q *Question) HandleKey(k term.KeyEvent) tui.KeyResult {
	cur, ok := q.current()
	if !ok {
		return tui.KeyResult{Handled: true}
	}
	switch k.Code {
	case term.KeyEscape:
		if q.onFinish != nil {
			q.onFinish(&tool.QuestionResponse{RequestID: q.req.ID, Cancelled: true})
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		if len(cur.Options) > 0 {
			q.selected = (q.selected - 1 + len(cur.Options)) % len(cur.Options)
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		if len(cur.Options) > 0 {
			q.selected = (q.selected + 1) % len(cur.Options)
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		if len(cur.Options) > 0 && q.selected >= 0 && q.selected < len(cur.Options) {
			q.answers[q.qIdx] = []string{cur.Options[q.selected].Label}
		}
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
	return tui.KeyResult{Handled: true}
}

func (q *Question) Render(ctx tui.RenderContext, width int) tui.Lines {
	return q.Cache.Render(ctx, width, func(cols int) []string {
		cur, ok := q.current()
		if !ok {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		inner := max(1, cols-4)
		rule := th.Fg(th.Border, strings.Repeat("─", max(1, cols-1)))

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
		for i, opt := range cur.Options {
			if i == q.selected {
				prefix := th.Style().Fg(th.Focus).Bold().Render("▸ ")
				row := prefix + th.Style().Fg(th.TextBright).Bold().Render(opt.Label)
				if opt.Description != "" {
					row += "  " + th.Fg(th.Muted, opt.Description)
				}
				out = append(out, "  "+ansi.Truncate(row, inner, "…"))
			} else {
				row := "  " + th.Fg(th.Text, opt.Label)
				if opt.Description != "" {
					row += "  " + th.Fg(th.Dim, opt.Description)
				}
				out = append(out, "  "+ansi.Truncate(row, inner, "…"))
			}
		}
		out = append(out, "")
		out = append(out, "  "+th.Fg(th.Muted, "↑/↓ choose · Enter confirm · Esc cancel"))
		out = append(out, rule)
		return out
	})
}
