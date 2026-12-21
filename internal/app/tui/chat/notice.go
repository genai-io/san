package chat

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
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
	tui.Node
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
	n.Changed()
}

func (n *Notice) Render(ctx tui.RenderContext, width int) []string {
	return n.Cache(ctx, width, func(cols int) []string {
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

// RichNotice renders a width-responsive special transcript notice (such as a
// memory recall/update notice or agent notice) while reusing
// San's canonical Bubble Tea renderers.
type RichNotice struct {
	tui.Node
	render func(ctx tui.RenderContext, cols int) []string
}

func (r *RichNotice) Render(ctx tui.RenderContext, width int) []string {
	return r.Cache(ctx, width, func(cols int) []string {
		if r.render == nil {
			return []string{}
		}
		return r.render(ctx, cols)
	})
}

// SideNotice formats the persisted notice text recording one /btw exchange.
func SideNotice(question, answer string) string {
	return "/btw " + question + "\n\n" + answer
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
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, false
	}
	if rest, ok := strings.CutPrefix(trimmed, "sticky "); ok {
		return "cached " + strings.TrimSpace(rest), false, false
	}
	if rest, ok := strings.CutPrefix(trimmed, "escalate:"); ok {
		sub, _, _ := FormatAutoRouteReason(rest)
		if sub == "" {
			sub = "complex"
		}
		return "↑ " + sub, true, false
	}
	switch trimmed {
	case "standard":
		return "", false, false
	case "simple-task":
		return "fast", false, false
	case "complex-task":
		return "complex", false, false
	case "stack-trace":
		return "stack trace", false, false
	case "long-prompt":
		return "long prompt", false, false
	case "multi-step":
		return "multi-step", false, false
	case "multimodal-analysis":
		return "multimodal", false, false
	case "fallback", "fallback-main":
		return "fallback", false, true
	default:
		return trimmed, false, false
	}
}

// NewAutoRouteNotice renders a calm single-line Auto routing announcement on
// San's 2-column left rail (e.g. "◈ Auto ↑ Gemini 4 Neon (high) · complex").
func NewAutoRouteNotice(t AutoRouteTransition) *RichNotice {
	return &RichNotice{
		render: func(ctx tui.RenderContext, cols int) []string {
			if strings.TrimSpace(t.Model) == "" {
				return nil
			}
			th := ctx.ThemeOrDefault()
			innerW := max(1, cols-1)

			reasonText, reasonEsc, isFallback := FormatAutoRouteReason(t.Reason)
			escalated := t.Escalated || reasonEsc
			reasonClean := strings.TrimPrefix(reasonText, "↑ ")

			arrow := th.Fg(th.Dim, " → ")
			if escalated {
				arrow = th.Fg(th.Focus, " ↑ ")
			}
			line := th.Fg(th.Focus, "◈ ") + th.Fg(th.Muted, "Auto") + arrow + th.Fg(th.Text, t.Model)
			if t.Effort != "" && t.Effort != "off" && t.Effort != "none" {
				line += th.Fg(th.Dim, " ("+t.Effort+")")
			}
			if reasonClean != "" {
				clr := th.Dim
				if isFallback {
					clr = th.Warning
				}
				line += th.Fg(th.Dim, " · ") + th.Fg(clr, reasonClean)
			}
			if ansi.Width(line) <= innerW {
				return []string{line, ""}
			}
			wrapped := ansi.Wrap(line, max(1, innerW))
			rows := make([]string, 0, len(wrapped)+1)
			for i, wl := range wrapped {
				if i > 0 {
					rows = append(rows, "  "+wl)
				} else {
					rows = append(rows, wl)
				}
			}
			return append(rows, "")
		},
	}
}

// NewAutopilotNotice renders an autopilot annotation as a theme-reactive transcript card.
func NewAutopilotNotice(note string, warning bool) *RichNotice {
	return &RichNotice{
		render: func(ctx tui.RenderContext, cols int) []string {
			th := ctx.ThemeOrDefault()
			rows := renderAutopilotLines(th, note, warning, max(1, cols-1))
			return append(rows, "")
		},
	}
}

func renderAgentNoticeLine(th *theme.Theme, content string, width int, colors map[string]int) string {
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
	content = strings.Join(strings.Fields(content), " ")
	line := th.Fg(th.Dim, "●") + th.Fg(th.Text, " "+content)
	return TruncateText(line, max(1, width))
}

// NewAgentNotice renders a group or unstructured agent notice natively on tui-go.
func NewAgentNotice(content string, memberColors map[string]int) *RichNotice {
	colors := maps.Clone(memberColors)
	return &RichNotice{
		render: func(ctx tui.RenderContext, cols int) []string {
			th := ctx.ThemeOrDefault()
			line := renderAgentNoticeLine(th, content, max(1, cols-1), colors)
			if line == "" {
				return []string{}
			}
			return []string{line, ""}
		},
	}
}

// NewMemoryRecallNotice renders a memory recall notice (both live and resumed
// from "/memory-recalled {...json...}").
func NewMemoryRecallNotice(titles []string, compact bool) *RichNotice {
	cp := make([]string, 0, len(titles))
	for _, title := range titles {
		if clean := messagePreview(title); clean != "" {
			cp = append(cp, clean)
		}
	}
	return &RichNotice{
		render: func(ctx tui.RenderContext, cols int) []string {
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
		},
	}
}

// ParseMemoryRecallNotice parses a recorded "/memory-recalled <json>" payload.
func ParseMemoryRecallNotice(raw string) (*core.AutoMemoryRecallNotice, bool) {
	var data core.AutoMemoryRecallNotice
	if json.Unmarshal([]byte(raw), &data) != nil || len(data.Titles) == 0 {
		return nil, false
	}
	return &data, true
}

// RecallTitlesFromIDs converts recalled memory note IDs/paths to display titles.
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

// NewMemoryUpdateNotice renders an auto-memory update notice ("✢ Memory ...").
func NewMemoryUpdateNotice(text string) *RichNotice {
	return &RichNotice{
		render: func(ctx tui.RenderContext, cols int) []string {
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
		},
	}
}
