package chat

import (
	"github.com/genai-io/tui-go/ansi"
)

// WrapStyled wraps plain text to width and applies style to every wrapped line
// individually so continuation lines never lose foreground/weight after each
// row's SGR reset.
func WrapStyled(text string, width int, style func(string) string) []string {
	lines := ansi.Wrap(text, max(1, width))
	if style == nil {
		return lines
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = style(line)
	}
	return out
}
