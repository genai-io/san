package chat

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
	"github.com/genai-io/tui-go/widget"
)

type mdSegmentKind uint8

const (
	mdSegmentProse mdSegmentKind = iota
	mdSegmentCode
)

type mdSegment struct {
	kind mdSegmentKind
	raw  string
	lang string
	code string
}

type mdSegCacheKey struct {
	kind         mdSegmentKind
	raw          string
	width        int
	themeVersion uint64
	appearance   theme.Appearance
	profile      theme.Profile
}

// chatMarkdown delegates prose to widget.Markdown and renders fenced code
// blocks as clean, indented syntax-highlighted lines without border rails or
// floating language labels so code stays calm and easy to copy.
type chatMarkdown struct {
	source   string
	prose    *widget.Markdown
	segCache map[mdSegCacheKey][]string
}

func newChatMarkdown() *chatMarkdown {
	return &chatMarkdown{
		prose: widget.NewMarkdown(widget.MarkdownOptions{
			CodeHighlighter: HighlightCodeBlock,
			InlineCodeStyle: InlineCodeStyle,
		}),
		segCache: make(map[mdSegCacheKey][]string),
	}
}

func (m *chatMarkdown) SetText(text string) {
	m.source = text
}

func (m *chatMarkdown) Render(ctx tui.RenderContext, width int) []string {
	width = max(1, width)
	th := ctx.ThemeOrDefault()
	segments := splitMarkdownSegments(m.source)
	if len(segments) == 0 {
		return []string{}
	}

	if len(m.segCache) > 512 {
		clear(m.segCache)
	}

	var out []string
	for _, seg := range segments {
		key := mdSegCacheKey{
			kind:         seg.kind,
			raw:          seg.raw,
			width:        width,
			themeVersion: th.Version,
			appearance:   th.Appearance,
			profile:      th.Profile,
		}
		rendered, ok := m.segCache[key]
		if !ok {
			if seg.kind == mdSegmentCode {
				rendered = renderCodeBlock(seg.lang, seg.code, width, th)
			} else {
				m.prose.SetText(seg.raw)
				rendered = m.prose.Render(ctx, width)
			}
			m.segCache[key] = rendered
		}
		if len(rendered) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, rendered...)
	}
	return out
}

func renderCodeBlock(lang, code string, width int, th *theme.Theme) []string {
	if code == "" {
		return nil
	}
	if th == nil {
		th = DarkTheme()
	}
	width = max(1, width)
	indent := "  "
	innerW := width - len(indent)
	if innerW < 4 {
		indent = ""
		innerW = width
	}

	var out []string
	for _, cl := range HighlightCodeBlock(lang, code, th) {
		if ansi.Strip(cl) == "" {
			out = append(out, "")
			continue
		}
		for _, wline := range ansi.Wrap(cl, innerW) {
			out = append(out, indent+wline)
		}
	}
	return out
}

func splitMarkdownSegments(src string) []mdSegment {
	if strings.ContainsRune(src, '\r') {
		src = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(src)
	}
	rawLines := strings.Split(src, "\n")
	var segments []mdSegment
	var prose []string

	flushProse := func() {
		if len(prose) == 0 {
			return
		}
		joined := strings.Join(prose, "\n")
		prose = prose[:0]
		if strings.TrimSpace(joined) == "" {
			return
		}
		segments = append(segments, mdSegment{kind: mdSegmentProse, raw: joined})
	}

	for i := 0; i < len(rawLines); {
		if fenceChar, fenceLen, indent, lang, ok := parseCodeFenceStart(rawLines[i]); ok {
			flushProse()
			start := i
			i++
			var body []string
			for i < len(rawLines) {
				if isCodeFenceEnd(rawLines[i], fenceChar, fenceLen) {
					i++
					break
				}
				body = append(body, trimLeadingSpaces(rawLines[i], indent))
				i++
			}
			segments = append(segments, mdSegment{
				kind: mdSegmentCode,
				raw:  strings.Join(rawLines[start:i], "\n"),
				lang: lang,
				code: strings.Join(body, "\n"),
			})
			continue
		}
		prose = append(prose, rawLines[i])
		i++
	}
	flushProse()
	return segments
}

func parseCodeFenceStart(line string) (fenceChar byte, fenceLen, indent int, lang string, ok bool) {
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	if indent > 3 {
		return 0, 0, 0, "", false
	}
	rest := line[indent:]
	if len(rest) < 3 || (rest[0] != '`' && rest[0] != '~') {
		return 0, 0, 0, "", false
	}
	fenceChar = rest[0]
	for fenceLen < len(rest) && rest[fenceLen] == fenceChar {
		fenceLen++
	}
	if fenceLen < 3 {
		return 0, 0, 0, "", false
	}
	info := strings.TrimSpace(rest[fenceLen:])
	if fenceChar == '`' && strings.ContainsRune(info, '`') {
		return 0, 0, 0, "", false
	}
	return fenceChar, fenceLen, indent, info, true
}

func isCodeFenceEnd(line string, fenceChar byte, minLen int) bool {
	lead := 0
	for lead < len(line) && line[lead] == ' ' {
		lead++
	}
	if lead > 3 {
		return false
	}
	rest := line[lead:]
	n := 0
	for n < len(rest) && rest[n] == fenceChar {
		n++
	}
	return n >= minLen && strings.TrimRight(rest[n:], " \t") == ""
}

func trimLeadingSpaces(line string, maxSpaces int) string {
	n := 0
	for n < maxSpaces && n < len(line) && line[n] == ' ' {
		n++
	}
	return line[n:]
}
