package overlay

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// wrapStyled wraps plain text to width with CJK-aware line breaking and applies
// style to every line so wrapped continuation lines preserve attributes.
func wrapStyled(text string, width int, style func(string) string) []string {
	lines := wrapProse(text, max(1, width))
	if style == nil {
		return lines
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = style(line)
	}
	return out
}

// wrapProse wraps plain text to width, breaking cleanly at spaces and CJK
// character boundaries so mixed Chinese + ASCII paths/identifiers fill the
// available line width instead of breaking prematurely at an earlier space.
func wrapProse(text string, width int) []string {
	if width <= 0 {
		return []string{""}
	}
	if text == "" {
		return []string{""}
	}
	if strings.ContainsRune(text, '\r') {
		text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	}
	if strings.ContainsRune(text, '\t') {
		text = strings.ReplaceAll(text, "\t", "    ")
	}
	paragraphs := strings.Split(text, "\n")
	out := make([]string, 0, len(paragraphs))
	for _, para := range paragraphs {
		out = append(out, wrapProseLine(para, width)...)
	}
	return out
}

type wrapAtom struct {
	text    string
	width   int
	isSpace bool
}

func wrapProseLine(line string, width int) []string {
	if line == "" || ansi.Width(line) <= width {
		return []string{line}
	}
	atoms := tokenizeProse(line, width)
	var (
		out      []string
		cur      strings.Builder
		curW     int
		softWrap bool
	)
	flush := func() {
		out = append(out, strings.TrimRight(cur.String(), " "))
		cur.Reset()
		curW = 0
		softWrap = true
	}
	for _, a := range atoms {
		if a.isSpace {
			if curW == 0 && softWrap {
				continue
			}
			if curW+a.width <= width {
				cur.WriteString(a.text)
				curW += a.width
			} else {
				flush()
			}
			continue
		}
		if curW > 0 && curW+a.width > width {
			flush()
		}
		if a.width <= width {
			cur.WriteString(a.text)
			curW += a.width
			continue
		}
		// Single unbreakable token wider than width: split cleanly by rune widths.
		for _, r := range a.text {
			rs := string(r)
			rw := ansi.Width(rs)
			if curW > 0 && curW+rw > width {
				flush()
			}
			cur.WriteString(rs)
			curW += rw
		}
	}
	if cur.Len() > 0 || len(out) == 0 {
		out = append(out, strings.TrimRight(cur.String(), " "))
	}
	return out
}

func tokenizeProse(s string, width int) []wrapAtom {
	var atoms []wrapAtom
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == ' ' {
			start := i
			for i < len(s) && s[i] == ' ' {
				i++
			}
			tok := s[start:i]
			atoms = append(atoms, wrapAtom{text: tok, width: len(tok), isSpace: true})
			continue
		}
		if isCJKWrapRune(r) {
			tok := s[i : i+size]
			w := ansi.Width(tok)
			if isNoLineStartPunct(r) && len(atoms) > 0 && !atoms[len(atoms)-1].isSpace && atoms[len(atoms)-1].width+w <= width {
				atoms[len(atoms)-1].text += tok
				atoms[len(atoms)-1].width += w
			} else {
				atoms = append(atoms, wrapAtom{text: tok, width: w})
			}
			i += size
			continue
		}
		start := i
		i += size
		for i < len(s) {
			nr, nsize := utf8.DecodeRuneInString(s[i:])
			if nr == ' ' || isCJKWrapRune(nr) {
				break
			}
			i += nsize
		}
		tok := s[start:i]
		atoms = append(atoms, wrapAtom{text: tok, width: ansi.Width(tok)})
	}
	return atoms
}

func isCJKWrapRune(r rune) bool {
	if r < utf8.RuneSelf {
		return false
	}
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
		return true
	}
	return (r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFFEF)
}

func isNoLineStartPunct(r rune) bool {
	switch r {
	case '，', '。', '！', '？', '：', '；', '、', '）', '》', '】', '」', '』', '”', '’':
		return true
	}
	return false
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
