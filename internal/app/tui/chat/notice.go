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

// Notice renders a restrained system notice on San's 2-column left rail
// (col 0 semantic glyph, col 2 body text), matching Welcome, UserMessage,
// AssistantMessage, ToolCall, and WaitIndicator.
type Notice struct {
	tui.Cache
	kind NoticeKind
	text string
}

func NewNotice(kind NoticeKind, text string) *Notice {
	return &Notice{kind: kind, text: text}
}

// Set updates the notice kind and body in place so async commands (such as
// /quota or /mcp connect) replace their loading row instead of appending a
// second line.
func (n *Notice) Set(kind NoticeKind, text string) {
	if n.kind == kind && n.text == text {
		return
	}
	n.kind = kind
	n.text = text
	n.Invalidate()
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
		default:
			prefix = th.Fg(th.Dim, "○ ")
		}
		prefixW := ansi.Width(prefix)
		innerW := max(1, cols-1-prefixW)
		contPad := strings.Repeat(" ", prefixW)

		rawLines := strings.Split(normalizeNewlines(n.text), "\n")
		out := make([]string, 0, len(rawLines)+1)
		first := true
		for _, raw := range rawLines {
			styled := raw
			if !strings.Contains(raw, "\x1b[") {
				styled = th.Fg(bodyClr, raw)
			}
			wrapped := ansi.Wrap(styled, innerW)
			for _, wl := range wrapped {
				if first {
					out = append(out, prefix+wl)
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
