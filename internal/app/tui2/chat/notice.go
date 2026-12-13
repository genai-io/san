package chat

import (
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// NoticeKind classifies a non-turn transcript notice.
type NoticeKind uint8

const (
	NoticeInfo NoticeKind = iota
	NoticeSuccess
	NoticeWarning
	NoticeError
)

// Notice renders a muted or semantic status line inside the transcript.
type Notice struct {
	tui.RenderCache
	kind NoticeKind
	text string
}

func NewNotice(kind NoticeKind, text string) *Notice {
	return &Notice{kind: kind, text: text}
}

func (n *Notice) Render(ctx tui.RenderContext, width int) tui.Lines {
	return n.Cached(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		var clr theme.Color
		var mark string
		switch n.kind {
		case NoticeSuccess:
			clr, mark = th.Success, "✓ "
		case NoticeWarning:
			clr, mark = th.Warning, "⚠ "
		case NoticeError:
			clr, mark = th.Error, "✗ "
		default:
			clr, mark = th.Dim, "· "
		}
		innerW := max(1, cols-4)
		wrapped := ansi.Wrap(th.Fg(clr, n.text), innerW)
		out := make([]string, 0, len(wrapped)+1)
		for i, l := range wrapped {
			if i == 0 {
				out = append(out, "  "+th.Fg(clr, mark)+l)
			} else {
				out = append(out, "    "+l)
			}
		}
		out = append(out, "")
		return out
	})
}
