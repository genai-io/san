package chat

import (
	"strings"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// Recap is the return-to-session note. While it is being written only its
// breathing ※ mark shows; it then settles in place into the italic summary
// with San's measured facts beneath, so the transcript never jumps.
type Recap struct {
	tui.Cache
	facts   string
	body    string
	pending bool
	frame   int
}

// NewRecap starts a recap being written for a user who is watching.
func NewRecap() *Recap { return &Recap{pending: true} }

// NewRecapSettled builds a written recap, such as one restored on resume.
func NewRecapSettled(facts, body string) *Recap {
	return &Recap{facts: facts, body: strings.TrimSpace(body)}
}

// Active reports whether the recap is still being written.
func (r *Recap) Active() bool { return r.pending }

// Settle replaces the live mark with the written recap.
func (r *Recap) Settle(facts, body string) {
	r.pending = false
	r.facts = facts
	r.body = strings.TrimSpace(body)
	r.Invalidate()
}

// Tick advances the breathing mark; it reports whether anything changed.
func (r *Recap) Tick() bool {
	if !r.pending {
		return false
	}
	r.frame++
	r.Invalidate()
	return true
}

func (r *Recap) Render(ctx tui.RenderContext, width int) tui.Lines {
	return r.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)
		innerW := max(1, cols-1)
		if r.pending {
			line := widgets.LiveRecap(r.frame) + " " + th.Fg(th.Dim, "Recapping…")
			return []string{ansi.Truncate(line, innerW, ""), ""}
		}
		mark := th.Fg(th.Accent, widgets.RecapMark)
		rendered := strings.TrimRight(oldchat.RenderRecap(mark, r.facts, r.body, innerW), "\n")
		if rendered == "" {
			return []string{}
		}
		return append(strings.Split(rendered, "\n"), "")
	})
}
