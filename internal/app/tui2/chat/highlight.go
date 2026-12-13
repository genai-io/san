// Package chat provides persistent, cached tui.Component implementations for
// San's conversation transcript and fixed bottom dock.
package chat

import (
	"bytes"
	"strings"

	"github.com/alecthomas/chroma/v2/formatters"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"

	"github.com/genai-io/tui-go/theme"
)

// HighlightCode syntax-highlights a fenced code block using Chroma, matching
// the active theme's dark/light appearance and color profile.
func HighlightCode(lang, code string, th *theme.Theme) []string {
	if code == "" {
		return nil
	}
	if th == nil || th.Profile == theme.ProfileNone {
		return strings.Split(code, "\n")
	}

	lexer := lexers.Get(lang)
	if lexer == nil {
		lines := strings.Split(code, "\n")
		for i, l := range lines {
			lines[i] = th.Fg(th.Text, l)
		}
		return lines
	}

	styleName := "monokai"
	if th.Appearance == theme.AppearanceLight {
		styleName = "github"
	}
	style := styles.Get(styleName)
	if style == nil {
		style = styles.Fallback
	}

	formatterName := "terminal256"
	if th.Profile == theme.ProfileTrueColor {
		formatterName = "terminal16m"
	} else if th.Profile == theme.ProfileANSI16 {
		formatterName = "terminal"
	}
	formatter := formatters.Get(formatterName)
	if formatter == nil {
		formatter = formatters.Fallback
	}

	iter, err := lexer.Tokenise(nil, code)
	if err != nil {
		return strings.Split(code, "\n")
	}
	var buf bytes.Buffer
	if err := formatter.Format(&buf, style, iter); err != nil {
		return strings.Split(code, "\n")
	}
	return strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
}
