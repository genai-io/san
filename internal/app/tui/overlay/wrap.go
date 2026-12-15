package overlay

import "github.com/genai-io/san/internal/app/tui/chat"

// wrapStyled wraps plain text to width with CJK-aware line breaking and applies
// style to every line so wrapped continuation lines preserve attributes.
func wrapStyled(text string, width int, style func(string) string) []string {
	return chat.WrapStyled(text, width, style)
}

// wrapProse wraps plain text to width, breaking cleanly at spaces and CJK
// character boundaries.
func wrapProse(text string, width int) []string {
	return chat.WrapProse(text, width)
}
