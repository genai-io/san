package chat

import (
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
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
	tui.Cache
	kind NoticeKind
	text string
}

func NewNotice(kind NoticeKind, text string) *Notice {
	return &Notice{kind: kind, text: text}
}

func (n *Notice) Render(ctx tui.RenderContext, width int) tui.Lines {
	return n.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		clr := th.Muted
		switch n.kind {
		case NoticeSuccess:
			clr = th.Success
		case NoticeWarning:
			clr = th.Warning
		case NoticeError:
			clr = th.Error
		}
		// Match original San's systemMsgStyle: 2-space left padding, no extra glyph noise.
		innerW := max(1, cols-2)
		wrapped := ansi.Wrap(th.Fg(clr, n.text), innerW)
		out := make([]string, 0, len(wrapped)+1)
		for _, l := range wrapped {
			out = append(out, "  "+l)
		}
		out = append(out, "")
		return out
	})
}
