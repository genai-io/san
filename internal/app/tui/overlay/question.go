package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// Question presents an interactive AskUserQuestion prompt docked cleanly in
// place of the composer (between the dock's single top and bottom separators)
// so the transcript above stays fully visible and scrollable.
//
// Supports multi-question pill tabs (←/→, Tab, mouse click), single-select and
// MultiSelect (Space), numbered quick-pick (1-9), wrapped descriptions, and
// zero-friction custom responses: highlighting the custom row lets you type or
// paste directly without pressing Enter first.
type Question struct {
	tui.Cache
	req        *tool.QuestionRequest
	caller     string
	qIdx       int
	selected   int
	checked    map[int]map[int]bool // qIdx -> optionIdx -> checked (MultiSelect)
	customText map[int][]rune       // qIdx -> live custom response runes
	answers    map[int][]string
	onFinish   func(*tool.QuestionResponse)
	focused    bool

	// Cached hit geometry for accurate mouse clicking inside the docked slot.
	tabSpans    []tabSpan
	tabRowY     int
	optionRowsY []int
}

func NewQuestion(req *tool.QuestionRequest, onFinish func(*tool.QuestionResponse)) *Question {
	// Strip a trailing model-supplied "Other" option so it does not duplicate
	// the built-in direct-type custom response row (matching tuilegacy).
	if req != nil {
		cp := *req
		cp.Questions = make([]tool.Question, len(req.Questions))
		for i, q := range req.Questions {
			opts := make([]tool.QuestionOption, 0, len(q.Options))
			for _, o := range q.Options {
				if strings.EqualFold(strings.TrimSpace(o.Label), "other") {
					continue
				}
				opts = append(opts, o)
			}
			q.Options = opts
			cp.Questions[i] = q
		}
		req = &cp
	}
	return &Question{
		req:        req,
		checked:    make(map[int]map[int]bool),
		customText: make(map[int][]rune),
		answers:    make(map[int][]string),
		onFinish:   onFinish,
	}
}

// SetCaller labels a subagent question with its caller attribution.
func (q *Question) SetCaller(caller string) {
	q.caller = strings.TrimSpace(caller)
	q.Invalidate()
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
	return len(cur.Options) + 1 // +1 for live custom free-text response
}

func (q *Question) onCustomRow(cur tool.Question) bool {
	return q.selected == len(cur.Options)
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
	q.selected = len(cur.Options)
	q.customText[q.qIdx] = append(q.customText[q.qIdx], []rune(clean)...)
	q.Invalidate()
	return tui.KeyResult{Handled: true, Render: true}
}

func (q *Question) HandleKey(k term.KeyEvent) tui.KeyResult {
	cur, ok := q.current()
	if !ok {
		return tui.KeyResult{Handled: true}
	}
	total := q.optionCount(cur)
	inCustom := q.onCustomRow(cur)

	switch k.Code {
	case term.KeyEscape:
		if inCustom && len(q.customText[q.qIdx]) > 0 {
			q.customText[q.qIdx] = nil
			q.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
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
		if len(q.req.Questions) > 1 && (!inCustom || len(q.customText[q.qIdx]) == 0) {
			q.qIdx = (q.qIdx - 1 + len(q.req.Questions)) % len(q.req.Questions)
			q.selected = 0
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRight:
		if len(q.req.Questions) > 1 && (!inCustom || len(q.customText[q.qIdx]) == 0) {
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
	case term.KeyBackspace:
		if inCustom && len(q.customText[q.qIdx]) > 0 {
			buf := q.customText[q.qIdx]
			q.customText[q.qIdx] = buf[:len(buf)-1]
			q.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) && k.Rune == 'c' {
			if q.onFinish != nil {
				q.onFinish(&tool.QuestionResponse{RequestID: q.req.ID, Cancelled: true})
			}
			return tui.KeyResult{Handled: true, Render: true}
		}
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return tui.KeyResult{Handled: true}
		}
		// Highlighting the custom row accepts direct typing immediately — no Enter required.
		if inCustom {
			q.customText[q.qIdx] = append(q.customText[q.qIdx], k.Rune)
			q.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
		if k.Rune == ' ' && cur.MultiSelect && q.selected < len(cur.Options) {
			q.toggleChecked(q.selected)
			return tui.KeyResult{Handled: true, Render: true}
		}
		if k.Rune >= '1' && k.Rune <= '9' {
			idx := int(k.Rune - '1')
			if idx < total {
				q.selected = idx
				if idx < len(cur.Options) && cur.MultiSelect {
					q.toggleChecked(idx)
				} else {
					q.Invalidate()
				}
				return tui.KeyResult{Handled: true, Render: true}
			}
		}
	case term.KeyEnter:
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

func (q *Question) commitAnswer(cur tool.Question) tui.KeyResult {
	custom := strings.TrimSpace(string(q.customText[q.qIdx]))
	if cur.MultiSelect {
		var chosen []string
		for i, opt := range cur.Options {
			if q.checked[q.qIdx][i] {
				chosen = append(chosen, opt.Label)
			}
		}
		if custom != "" {
			chosen = append(chosen, custom)
		}
		if len(chosen) == 0 {
			if q.onCustomRow(cur) {
				// Nothing typed yet on the custom row; stay on it rather than submitting empty.
				return tui.KeyResult{Handled: true}
			}
			if q.selected >= 0 && q.selected < len(cur.Options) {
				chosen = []string{cur.Options[q.selected].Label}
			}
		}
		q.answers[q.qIdx] = chosen
	} else {
		if q.onCustomRow(cur) {
			if custom == "" {
				return tui.KeyResult{Handled: true}
			}
			q.answers[q.qIdx] = []string{custom}
		} else if len(cur.Options) > 0 && q.selected >= 0 && q.selected < len(cur.Options) {
			q.answers[q.qIdx] = []string{cur.Options[q.selected].Label}
		}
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
	if !ok {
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
						return tui.MouseResult{Handled: true}
					}
					if cur.MultiSelect {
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
		const gutterX = 2
		// Keep a comfortable reading measure on ultrawide monitors while staying full-width on compact terminals.
		contentW := min(max(1, cols-gutterX*2), 96)

		var out []string
		out = append(out, "") // clean top breathing row below the dock's top separator

		// 1. Header lockup or multi-question pill tab strip.
		if len(q.req.Questions) > 1 {
			tabs := make([]string, len(q.req.Questions))
			for i, item := range q.req.Questions {
				name := strings.TrimSpace(item.Header)
				if name == "" {
					name = fmt.Sprintf("Q%d", i+1)
				}
				if len(q.answers[i]) > 0 {
					name = "✓ " + name
				}
				tabs[i] = name
			}
			activePill := th.Style().Fg(activeTabTextColor(th)).Bg(th.Focus).Bold()
			idleTab := th.Style().Fg(th.Muted).Bold()
			parts := make([]string, len(tabs))
			q.tabSpans = make([]tabSpan, len(tabs))
			q.tabRowY = len(out)
			curX := gutterX + 2 // "  ✦ "
			for i, name := range tabs {
				if i > 0 {
					curX += 2
				}
				label := " " + strings.ToUpper(name) + " "
				w := ansi.Width(label)
				q.tabSpans[i] = tabSpan{StartX: curX, EndX: curX + w}
				curX += w
				if i == q.qIdx {
					parts[i] = activePill.Render(label)
				} else {
					parts[i] = idleTab.Render(label)
				}
			}
			headerRow := "  " + th.Fg(th.Focus, "✦ ") + strings.Join(parts, "  ")
			out = append(out, ansi.Truncate(headerRow, max(1, cols-1), "…"))
			out = append(out, "")
		} else {
			q.tabSpans = nil
			q.tabRowY = -1
			hdr := strings.TrimSpace(cur.Header)
			if hdr != "" || q.caller != "" {
				row := "  " + th.Fg(th.Focus, "✦ ")
				if hdr != "" {
					row += th.Style().Fg(th.Muted).Bold().Render(strings.ToUpper(hdr))
				}
				if q.caller != "" {
					row += th.Style().Fg(th.Muted).Italic().Render("   " + q.caller)
				}
				out = append(out, ansi.Truncate(row, max(1, cols-1), "…"))
			}
		}

		// 2. Question prompt text.
		for _, line := range wrapStyled(cur.Question, contentW, func(s string) string {
			return th.Style().Fg(th.TextBright).Bold().Render(s)
		}) {
			out = append(out, "  "+line)
		}
		out = append(out, "")

		// 3. Numbered choices with San's left focus bar (▎) and radio/checkbox marks.
		q.optionRowsY = make([]int, q.optionCount(cur))
		for i, opt := range cur.Options {
			q.optionRowsY[i] = len(out)
			highlighted := i == q.selected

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

			prefix := "    "
			labelText := fmt.Sprintf("%d. %s", i+1, opt.Label)
			var styledLabel string
			if highlighted {
				prefix = "  " + th.Fg(th.Focus, "▎ ")
				styledLabel = th.Style().Fg(th.TextBright).Bold().Render(labelText)
			} else {
				styledLabel = th.Fg(th.Text, labelText)
			}
			row := prefix + mark + " " + styledLabel

			if desc := strings.TrimSpace(opt.Description); desc != "" {
				inline := row + th.Fg(th.Dim, " — ") + th.Style().Fg(th.Muted).Italic().Render(desc)
				if ansi.Width(inline) <= contentW+gutterX {
					out = append(out, inline)
				} else {
					out = append(out, ansi.Truncate(row, contentW+gutterX, "…"))
					descPad := "        "
					for _, dl := range wrapStyled(desc, max(1, contentW-6), func(s string) string {
						return th.Style().Fg(th.Muted).Italic().Render(s)
					}) {
						out = append(out, descPad+dl)
					}
				}
			} else {
				out = append(out, ansi.Truncate(row, contentW+gutterX, "…"))
			}
		}

		// 4. Direct-type custom response row (no Enter needed to start typing).
		otherIdx := len(cur.Options)
		q.optionRowsY[otherIdx] = len(out)
		otherNum := fmt.Sprintf("%d. ", otherIdx+1)
		customVal := string(q.customText[q.qIdx])
		highlighted := q.selected == otherIdx

		if highlighted {
			markText := "(●)"
			markStyle := th.Style().Fg(th.Focus)
			if cur.MultiSelect {
				if strings.TrimSpace(customVal) != "" {
					markText = "[✓]"
				} else {
					markText = "[ ]"
					markStyle = th.Style().Fg(th.Dim)
				}
			}
			var spans []surfaceSpan
			spans = append(spans,
				surfaceSpan{text: " ", style: th.Style()},
				surfaceSpan{text: markText, style: markStyle},
				surfaceSpan{text: " ", style: th.Style()},
				surfaceSpan{text: otherNum, style: th.Style().Fg(th.TextBright).Bold()},
			)
			fieldW := max(1, contentW-1-ansi.Width(" "+markText+" "+otherNum)-1)
			if customVal == "" {
				if q.focused {
					spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
				}
				spans = append(spans, surfaceSpan{text: "Type custom response…", style: th.Style().Fg(th.Muted).Italic()})
			} else {
				spans = append(spans, surfaceSpan{text: clipInputTail(customVal, fieldW), style: th.Style().Fg(th.TextBright)})
				if q.focused {
					spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
				}
			}
			out = append(out, "  "+th.Fg(th.Focus, "▎")+renderSurfaceRow(th, max(1, contentW-1), spans...))
		} else {
			mark := th.Fg(th.Dim, "( )")
			if cur.MultiSelect {
				if strings.TrimSpace(customVal) != "" {
					mark = th.Fg(th.Focus, "[✓]")
				} else {
					mark = th.Fg(th.Dim, "[ ]")
				}
			} else if strings.TrimSpace(customVal) != "" {
				mark = th.Fg(th.Focus, "(●)")
			}
			body := th.Style().Fg(th.Muted).Italic().Render("Type custom response…")
			if strings.TrimSpace(customVal) != "" {
				body = th.Fg(th.TextBright, customVal)
			}
			out = append(out, ansi.Truncate("    "+mark+" "+th.Fg(th.Text, otherNum)+body, contentW+gutterX, "…"))
		}

		// 5. Compact muted hint row + bottom breathing row above the dock's bottom separator.
		out = append(out, "")
		hints := "↑/↓ choose · 1-9 jump · Enter confirm · Esc cancel"
		if highlighted {
			hints = "Type directly · Enter submit · ↑/↓ other options · Esc clear/cancel"
		} else if cur.MultiSelect {
			hints = "↑/↓ move · Space toggle · Enter submit · Esc cancel"
		}
		if len(q.req.Questions) > 1 {
			hints += " · ←/→ switch question"
		}
		out = append(out, "  "+th.Fg(th.Muted, ansi.Truncate(hints, contentW, "…")))
		out = append(out, "")
		return out
	})
}
