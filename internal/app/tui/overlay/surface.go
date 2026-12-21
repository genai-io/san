package overlay

import (
	"strings"

	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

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
	if innerW <= 0 {
		return ""
	}
	totalW := 0
	for _, sp := range spans {
		if sp.rawSeq != "" {
			totalW += ansi.Width(sp.rawSeq)
		} else if sp.text != "" {
			totalW += ansi.Width(sp.text)
		}
	}
	budget := innerW
	if totalW > innerW {
		budget = innerW - 1
	}

	var b strings.Builder
	used := 0
	for _, sp := range spans {
		if sp.rawSeq != "" {
			w := ansi.Width(sp.rawSeq)
			if used+w > budget {
				b.WriteString(th.Style().Fg(th.Dim).Bg(th.SurfaceBg).Render("…"))
				used++
				break
			}
			b.WriteString(sp.rawSeq)
			used += w
			continue
		}
		if sp.text == "" {
			continue
		}
		w := ansi.Width(sp.text)
		if used+w <= budget {
			b.WriteString(sp.style.Bg(th.SurfaceBg).Render(sp.text))
			used += w
			continue
		}
		head := ansi.Truncate(sp.text, budget-used, "")
		if head != "" {
			b.WriteString(sp.style.Bg(th.SurfaceBg).Render(head))
			used += ansi.Width(head)
		}
		ellStyle := sp.style
		if strings.TrimSpace(sp.text) == "" {
			ellStyle = th.Style().Fg(th.Dim)
		}
		b.WriteString(ellStyle.Bg(th.SurfaceBg).Render("…"))
		used++
		break
	}
	if pad := innerW - used; pad > 0 {
		b.WriteString(th.Style().Bg(th.SurfaceBg).Render(strings.Repeat(" ", pad)))
	}
	return b.String()
}
