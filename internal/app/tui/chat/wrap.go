package chat

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/genai-io/tui-go/ansi"
)

// WrapStyled wraps plain text to width with CJK-aware line breaking and applies
// style to every wrapped line individually so continuation lines never lose
// foreground/weight after each row's SGR reset.
func WrapStyled(text string, width int, style func(string) string) []string {
	lines := WrapProse(text, max(1, width))
	if style == nil {
		return lines
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = style(line)
	}
	return out
}

// WrapProse wraps plain text to width, breaking cleanly at spaces and CJK
// character boundaries so mixed CJK + ASCII paths/identifiers fill the
// available line width instead of breaking prematurely at an earlier space.
func WrapProse(text string, width int) []string {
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
	var atoms []wrapAtom
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		if r == ' ' {
			start := i
			for i < len(line) && line[i] == ' ' {
				i++
			}
			tok := line[start:i]
			atoms = append(atoms, wrapAtom{text: tok, width: len(tok), isSpace: true})
			continue
		}
		if isNoLineStartPunct(r) {
			tok := line[i : i+size]
			w := ansi.Width(tok)
			if len(atoms) > 0 && !atoms[len(atoms)-1].isSpace && atoms[len(atoms)-1].width+w <= width {
				atoms[len(atoms)-1].text += tok
				atoms[len(atoms)-1].width += w
			} else {
				atoms = append(atoms, wrapAtom{text: tok, width: w})
			}
			i += size
			continue
		}
		if isCJKWrapRune(r) {
			tok := line[i : i+size]
			atoms = append(atoms, wrapAtom{text: tok, width: ansi.Width(tok)})
			i += size
			continue
		}
		start := i
		i += size
		for i < len(line) {
			nr, nsize := utf8.DecodeRuneInString(line[i:])
			if nr == ' ' || isCJKWrapRune(nr) || isNoLineStartPunct(nr) {
				break
			}
			i += nsize
		}
		tok := line[start:i]
		atoms = append(atoms, wrapAtom{text: tok, width: ansi.Width(tok)})
	}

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
			if curW == 0 && (softWrap || a.width > width) {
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
	case '，', '。', '！', '？', '：', '；', '、', '）', '》', '】', '」', '』', '”', '’', '…':
		return true
	}
	return false
}
