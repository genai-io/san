package chat

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

const recapAnnotationPrefix = "/recap "

// RecapAnnotation formats the persisted annotation text recording one recap: measured
// facts followed by the model-written summary.
func RecapAnnotation(facts, body string) string {
	return recapAnnotationPrefix + facts + "\n\n" + body
}

// Recap is the return-to-session note. While it is being written only its
// breathing ※ mark shows; it then settles in place into the italic summary
// with San's measured facts beneath, so the transcript never jumps.
type Recap struct {
	tui.Node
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
	r.Changed()
}

// Tick advances the breathing mark; it reports whether anything changed.
func (r *Recap) Tick() bool {
	if !r.pending {
		return false
	}
	r.frame++
	r.Changed()
	return true
}

func (r *Recap) Render(ctx tui.RenderContext, width int) []string {
	return r.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-1)
		if r.pending {
			line := LiveRecap(th, r.frame) + " " + th.Fg(th.Dim, "Recapping…")
			return []string{ansi.Truncate(line, innerW, ""), ""}
		}
		mark := th.Fg(th.Accent, RecapMark)
		dimStyle := th.Style().Fg(th.Dim)
		italicDim := th.Style().Fg(th.Dim).Italic()

		var rows []string
		if r.body != "" {
			prefix := mark + " "
			cont := strings.Repeat(" ", ansi.Width(prefix))
			rows = append(rows, renderGutteredProseLines(prefix, cont, italicDim, r.body, innerW)...)
		} else {
			rows = append(rows, mark)
		}
		if r.facts != "" {
			for line := range strings.SplitSeq(r.facts, "\n") {
				rows = append(rows, renderGutteredLines(continuationGutter, continuationGutter, dimStyle, line, innerW)...)
			}
		}
		if len(rows) == 0 {
			return []string{}
		}
		return append(rows, "")
	})
}
