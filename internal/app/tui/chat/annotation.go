package chat

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// AnnotationKind classifies a human-only transcript annotation.
type AnnotationKind uint8

const (
	AnnotationInfo AnnotationKind = iota
	AnnotationSuccess
	AnnotationWarning
	AnnotationError
)

// Annotation renders a human-only transcript annotation on San's 2-column left
// rail (either a standard semantic-glyph text row or a custom-styled variant
// such as AutoRoute, Autopilot, or Memory recall). Annotations never enter LLM
// context; session-fact annotations are persisted as session.AnnotationAddPayload.
type Annotation struct {
	tui.Node
	kind   AnnotationKind
	text   string
	render func(ctx tui.RenderContext, cols int) []string
}

func NewAnnotation(kind AnnotationKind, text string) *Annotation {
	return &Annotation{kind: kind, text: text}
}

func newCustomAnnotation(render func(ctx tui.RenderContext, cols int) []string) *Annotation {
	return &Annotation{render: render}
}

func (a *Annotation) Set(kind AnnotationKind, text string) {
	if a.render == nil && a.kind == kind && a.text == text {
		return
	}
	a.render = nil
	a.kind = kind
	a.text = text
	a.Changed()
}

func annotationChrome(th *theme.Theme, kind AnnotationKind) (prefix string, bodyClr theme.Color) {
	bodyClr = th.Muted
	switch kind {
	case AnnotationSuccess:
		prefix = th.Fg(th.Success, "✓ ")
	case AnnotationWarning:
		prefix = th.Fg(th.Warning, "⚠ ")
	case AnnotationError:
		prefix = th.Fg(th.Error, "✗ ")
		bodyClr = th.Text
	default:
		prefix = th.Fg(th.Dim, "○ ")
	}
	return prefix, bodyClr
}

func NewLinkAnnotation(kind AnnotationKind, prefix, label, targetURL string) *Annotation {
	return newCustomAnnotation(func(ctx tui.RenderContext, cols int) []string {
		th := ctx.ThemeOrDefault()
		icon, bodyClr := annotationChrome(th, kind)
		prefixW := ansi.Width(icon)
		innerW := max(1, cols-1-prefixW)
		contPad := strings.Repeat(" ", prefixW)

		linkStyle := th.Style().Fg(th.Accent).Underline()
		renderLink := func(seg string) string {
			styled := linkStyle.Render(seg)
			if targetURL == "" {
				return styled
			}
			return ansi.Hyperlink(styled, targetURL)
		}

		var rows []string
		if ansi.Width(prefix)+ansi.Width(label) <= innerW {
			rows = []string{th.Fg(bodyClr, prefix) + renderLink(label)}
		} else {
			if p := strings.TrimRight(prefix, " "); p != "" {
				rows = append(rows, WrapStyled(p, innerW, func(line string) string {
					return th.Fg(bodyClr, line)
				})...)
			}
			for _, seg := range WrapProse(label, innerW) {
				rows = append(rows, renderLink(seg))
			}
		}

		out := make([]string, 0, len(rows)+1)
		for i, wl := range rows {
			if i == 0 {
				out = append(out, icon+wl)
			} else {
				out = append(out, contPad+wl)
			}
		}
		out = append(out, "")
		return out
	})
}

func (a *Annotation) Render(ctx tui.RenderContext, width int) []string {
	return a.Cache(ctx, width, func(cols int) []string {
		if a.render != nil {
			return a.render(ctx, cols)
		}
		th := ctx.ThemeOrDefault()
		prefix, bodyClr := annotationChrome(th, a.kind)
		prefixW := ansi.Width(prefix)
		innerW := max(1, cols-1-prefixW)
		contPad := strings.Repeat(" ", prefixW)

		rawLines := strings.Split(normalizeNewlines(a.text), "\n")
		out := make([]string, 0, len(rawLines)+1)
		first := true
		for _, raw := range rawLines {
			var wrapped []string
			if strings.Contains(raw, "\x1b[") {
				wrapped = ansi.Wrap(raw, innerW)
			} else {
				wrapped = WrapStyled(raw, innerW, func(line string) string {
					return th.Fg(bodyClr, line)
				})
			}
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

func SideAnnotation(question, answer string) string {
	return "/btw " + question + "\n\n" + answer
}

const (
	fastAnnotationPrefix = "/fast "
	fastMetaPrefix       = "/fast["
)

func sanitizeFastMetaField(s string) string {
	s = strings.NewReplacer("[", "", "]", "", "|", "", "\r", " ", "\n", " ").Replace(s)
	return strings.TrimSpace(s)
}

func FastAnnotation(question, answer, badge string) string {
	return FastAnnotationWithModel(question, answer, badge, "", "")
}

func FastAnnotationWithModel(question, answer, badge, model, effort string) string {
	var meta []string
	if strings.EqualFold(strings.TrimSpace(badge), "clarify") {
		meta = append(meta, "clarify")
	}
	if m := sanitizeFastMetaField(model); m != "" {
		meta = append(meta, "model="+m)
	}
	if e := sanitizeFastMetaField(effort); e != "" {
		meta = append(meta, "effort="+e)
	}
	prefix := fastAnnotationPrefix
	if len(meta) > 0 {
		prefix = fastMetaPrefix + strings.Join(meta, "|") + "] "
	}
	return prefix + sanitizeSideQuestion(question) + "\n\n" + answer
}

func ParseFastAnnotation(raw string) (question, answer, badge string, ok bool) {
	q, a, b, _, _, ok := ParseFastAnnotationWithModel(raw)
	return q, a, b, ok
}

func ParseFastAnnotationWithModel(raw string) (question, answer, badge, model, effort string, ok bool) {
	var rest string
	switch {
	case strings.HasPrefix(raw, fastMetaPrefix):
		afterOpen := strings.TrimPrefix(raw, fastMetaPrefix)
		metaStr, tail, found := strings.Cut(afterOpen, "] ")
		if !found {
			return "", "", "", "", "", false
		}
		for _, part := range strings.Split(metaStr, "|") {
			part = strings.TrimSpace(part)
			switch {
			case strings.EqualFold(part, "clarify"):
				badge = "clarify"
			case strings.HasPrefix(part, "model="):
				model = strings.TrimSpace(strings.TrimPrefix(part, "model="))
			case strings.HasPrefix(part, "effort="):
				effort = strings.TrimSpace(strings.TrimPrefix(part, "effort="))
			}
		}
		rest = tail
	case strings.HasPrefix(raw, fastAnnotationPrefix):
		rest = strings.TrimPrefix(raw, fastAnnotationPrefix)
	default:
		return "", "", "", "", "", false
	}
	q, a, _ := strings.Cut(rest, "\n\n")
	return q, a, badge, model, effort, true
}

func NewFastActionAnnotation(note string) *Annotation {
	return newCustomAnnotation(func(ctx tui.RenderContext, cols int) []string {
		th := ctx.ThemeOrDefault()
		clean := strings.Join(strings.Fields(ansi.Strip(normalizeNewlines(note))), " ")
		head := "  " + th.Fg(th.Focus, "↳  auto")
		w := max(1, cols-1)
		if clean == "" {
			return []string{ansi.Truncate(head, w, "…"), ""}
		}
		line := head + th.Fg(th.Dim, " · "+clean)
		if ansi.Width(line) <= w {
			return []string{line, ""}
		}
		wrapped := ansi.Wrap(th.Fg(th.Focus, "↳  auto")+th.Fg(th.Dim, " · "+clean), max(1, w-2))
		rows := make([]string, 0, len(wrapped)+1)
		for _, wl := range wrapped {
			rows = append(rows, "  "+wl)
		}
		return append(rows, "")
	})
}

// RenderAutopilotNote formats San's shared autopilot annotation without row
// indentation or a trailing newline.
func RenderAutopilotNote(th *theme.Theme, note string, warning bool) string {
	if th == nil {
		th = DarkTheme()
	}
	clr := th.Success
	if warning {
		clr = th.Warning
	}
	return th.Fg(clr, "↳  autopilot") + th.Fg(th.Dim, " · "+note)
}

// renderAutopilotLines renders an indented autopilot annotation wrapped cleanly
// to width with no embedded newlines in any returned row.
func renderAutopilotLines(th *theme.Theme, note string, warning bool, width int) []string {
	if th == nil {
		th = DarkTheme()
	}
	if width <= 0 {
		width = 80
	}
	clr := th.Success
	if warning {
		clr = th.Warning
	}
	clean := strings.Join(strings.Fields(ansi.Strip(normalizeNewlines(note))), " ")
	head := "  " + th.Fg(clr, "↳  autopilot")
	if clean == "" {
		return []string{ansi.Truncate(head, width, "…")}
	}
	line := head + th.Fg(th.Dim, " · "+clean)
	if ansi.Width(line) <= width {
		return []string{line}
	}
	innerW := max(1, width-2)
	wrapped := ansi.Wrap(RenderAutopilotNote(th, clean, warning), innerW)
	rows := make([]string, 0, len(wrapped))
	for _, wl := range wrapped {
		rows = append(rows, "  "+wl)
	}
	return rows
}

// AutoRouteTransition describes one visible Auto routing pick or escalation
// announced on the transcript's 2-column left rail.
type AutoRouteTransition struct {
	Show      bool
	Model     string
	Effort    string
	Reason    string
	Escalated bool
}

// FormatAutoRouteReason maps internal router reason tokens into concise,
// human-friendly status labels.
func FormatAutoRouteReason(raw string) (label string, escalated bool, isFallback bool) {
	return llm.FormatRouteReason(raw)
}

func renderAutoRouteLines(th *theme.Theme, t AutoRouteTransition, width int) []string {
	if strings.TrimSpace(t.Model) == "" {
		return nil
	}
	if width <= 0 {
		width = 80
	}
	reasonText, reasonEsc, isFallback := FormatAutoRouteReason(t.Reason)
	escalated := t.Escalated || reasonEsc
	reasonClean := strings.TrimPrefix(reasonText, "↑ ")

	prefix := "  " + th.Fg(th.Dim, "↳  ")
	if escalated {
		prefix = "  " + th.Fg(th.Focus, "↳  ")
	}
	prefixW := ansi.Width(prefix)
	innerW := max(1, width-prefixW)
	contPad := strings.Repeat(" ", prefixW)

	var body string
	if escalated {
		body = th.Fg(th.Focus, "↑ ")
	}
	body += th.Fg(th.Muted, t.Model)
	if t.Effort != "" && t.Effort != "off" && t.Effort != "none" {
		body += th.Fg(th.Dim, " ("+t.Effort+")")
	}
	if reasonClean != "" {
		if isFallback {
			body += th.Fg(th.Dim, " · ") + th.Fg(th.Warning, reasonClean)
		} else {
			body += th.Fg(th.Dim, " · ") + th.Style().Fg(th.Dim).Italic().Render(reasonClean)
		}
	}
	wrapped := ansi.Wrap(body, innerW)
	rows := make([]string, 0, len(wrapped))
	for i, wl := range wrapped {
		if i == 0 {
			rows = append(rows, prefix+wl)
		} else {
			rows = append(rows, contPad+wl)
		}
	}
	return rows
}

func NewAutopilotAnnotation(note string, warning bool) *Annotation {
	return newCustomAnnotation(func(ctx tui.RenderContext, cols int) []string {
		th := ctx.ThemeOrDefault()
		rows := renderAutopilotLines(th, note, warning, max(1, cols-1))
		return append(rows, "")
	})
}

func renderAgentAnnotationLine(th *theme.Theme, content string, width int, colors map[string]int) string {
	if rest, ok := strings.CutPrefix(content, "From @"); ok {
		name, subject, _ := strings.Cut(rest, ": ")
		name, note, found := strings.Cut(name, " · ")
		if !found {
			if i := strings.LastIndex(subject, " · "); i >= 0 {
				subject, note = subject[:i], subject[i+len(" · "):]
			}
		}
		if name != "" && !strings.Contains(name, " ") {
			return renderMemberLine(th, "●", "From", name, subject, width, colors, note)
		}
	}
	content = sanitizeSingleLine(content)
	line := th.Fg(th.Dim, "●") + th.Fg(th.Text, " "+content)
	return TruncateText(line, max(1, width))
}

func NewAgentAnnotation(content string, memberColors map[string]int) *Annotation {
	colors := maps.Clone(memberColors)
	return newCustomAnnotation(func(ctx tui.RenderContext, cols int) []string {
		th := ctx.ThemeOrDefault()
		line := renderAgentAnnotationLine(th, content, max(1, cols-1), colors)
		if line == "" {
			return []string{}
		}
		return []string{line, ""}
	})
}

func NewMemoryRecallAnnotation(titles []string, compact bool) *Annotation {
	cp := make([]string, 0, len(titles))
	for _, title := range titles {
		if clean := messagePreview(title); clean != "" {
			cp = append(cp, clean)
		}
	}
	return newCustomAnnotation(func(ctx tui.RenderContext, cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-1)
		if len(cp) == 0 {
			return []string{}
		}
		if compact {
			label := "recalled 1 note"
			if len(cp) > 1 {
				label = fmt.Sprintf("recalled %d notes", len(cp))
			}
			line := MemoryMark + " Memory · " + label
			joined := strings.Join(cp, ", ")
			if joined != "" && ansi.Width(line+" — "+joined) <= innerW {
				line += " — " + joined
			}
			return []string{th.Fg(th.Muted, ansi.Truncate(line, innerW, "…")), ""}
		}
		rows := make([]string, 0, len(cp)+1)
		for _, title := range cp {
			rows = append(rows, renderGutteredProseLines(th.Fg(th.Muted, MemoryMark+" "), "  ", th.Style().Fg(th.Muted), "Memory · recalled: "+title, innerW)...)
		}
		return append(rows, "")
	})
}

func ParseMemoryRecallAnnotation(raw string) (titles []string, compact bool, ok bool) {
	var data struct {
		Titles  []string `json:"titles"`
		Compact bool     `json:"compact,omitempty"`
	}
	if json.Unmarshal([]byte(raw), &data) != nil || len(data.Titles) == 0 {
		return nil, false, false
	}
	return data.Titles, data.Compact, true
}

func RecallTitlesFromIDs(ids []string) []string {
	titles := make([]string, 0, len(ids))
	for _, id := range ids {
		name := strings.TrimSuffix(filepath.Base(id), ".md")
		name = strings.Join(strings.Fields(ansi.Strip(name)), " ")
		if name != "" {
			titles = append(titles, name)
		}
	}
	return titles
}

func NewMemoryUpdateAnnotation(text string) *Annotation {
	return newCustomAnnotation(func(ctx tui.RenderContext, cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-1)
		lines := strings.Split(normalizeNewlines(strings.TrimSpace(text)), "\n")
		rows := make([]string, 0, len(lines)+1)
		first := true
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if first {
				first = false
				body := trimmed
				if after, ok := strings.CutPrefix(body, MemoryMark); ok {
					body = strings.TrimSpace(after)
				} else if !strings.HasPrefix(body, "Memory · ") {
					body = "Memory · " + body
				}
				rows = append(rows, renderGutteredProseLines(th.Fg(th.Muted, MemoryMark+" "), "  ", th.Style().Fg(th.Muted), body, innerW)...)
				continue
			}
			rows = append(rows, renderGutteredProseLines("  ", "  ", th.Style().Fg(th.Muted), trimmed, innerW)...)
		}
		if len(rows) == 0 {
			return []string{}
		}
		return append(rows, "")
	})
}
