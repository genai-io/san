package chat

import (
	"strings"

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

// Notice renders a restrained system notice inside the transcript: only the
// compact semantic prefix glyph takes an accent hue while the message body
// stays calm neutral Muted/Text.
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
		var prefix string
		bodyClr := th.Muted
		switch n.kind {
		case NoticeSuccess:
			prefix = th.Fg(th.Success, "✓ ")
		case NoticeWarning:
			prefix = th.Fg(th.Warning, "⚠ ")
		case NoticeError:
			prefix = th.Fg(th.Error, "✗ ")
			bodyClr = th.Text
		}
		prefixW := ansi.Width(prefix)
		innerW := max(1, cols-2-prefixW)
		contPad := "  " + strings.Repeat(" ", prefixW)

		rawLines := strings.Split(strings.ReplaceAll(n.text, "\r\n", "\n"), "\n")
		out := make([]string, 0, len(rawLines)+1)
		first := true
		for _, raw := range rawLines {
			wrapped := ansi.Wrap(th.Fg(bodyClr, raw), innerW)
			for _, wl := range wrapped {
				if first {
					out = append(out, "  "+prefix+wl)
					first = false
				} else {
					out = append(out, contPad+wl)
				}
			}
		}
		out = append(out, "")
		return out
	})
}
