package overlay

import (
	"strings"

	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// wrapStyled wraps plain text to width and applies style to every line so
// wrapped continuation lines preserve foreground, bold, and italic attributes.
func wrapStyled(text string, width int, style func(string) string) []string {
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

// clipInputTail keeps the rightmost maxCols visible when typing exceeds the
// input box width, prefixing "…" when clipped.
func clipInputTail(s string, maxCols int) string {
	if maxCols <= 0 {
		return ""
	}
	if ansi.Width(s) <= maxCols {
		return s
	}
	if maxCols == 1 {
		return "…"
	}
	runes := []rune(s)
	budget := maxCols - 1
	start := len(runes)
	used := 0
	for start > 0 {
		w := ansi.Width(string(runes[start-1]))
		if used+w > budget {
			break
		}
		used += w
		start--
	}
	return "…" + string(runes[start:])
}

// surfaceSpan represents one styled text segment inside a full-width SurfaceBg row.
type surfaceSpan struct {
	text   string
	style  theme.Style
	rawSeq string // raw non-printing sequence (e.g. ansi.CursorMarker + SoftCursor)
}

// renderSurfaceRow renders spans onto a continuous SurfaceBg row of exact visual
// width innerW, applying Bg(th.SurfaceBg) per span and on trailing padding so
// inner SGR resets never break the background tint.
func renderSurfaceRow(th *theme.Theme, innerW int, spans ...surfaceSpan) string {
	var b strings.Builder
	used := 0
	for _, sp := range spans {
		if sp.rawSeq != "" {
			b.WriteString(sp.rawSeq)
			used += ansi.Width(sp.rawSeq)
			continue
		}
		if sp.text == "" {
			continue
		}
		rem := innerW - used
		if rem <= 0 {
			break
		}
		txt := sp.text
		if ansi.Width(txt) > rem {
			txt = ansi.Truncate(txt, rem, "…")
		}
		b.WriteString(sp.style.Bg(th.SurfaceBg).Render(txt))
		used += ansi.Width(txt)
	}
	if pad := innerW - used; pad > 0 {
		b.WriteString(th.Style().Bg(th.SurfaceBg).Render(strings.Repeat(" ", pad)))
	}
	return b.String()
}
