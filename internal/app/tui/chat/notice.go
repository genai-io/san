package chat

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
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
	tui.Cache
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
	n.Invalidate()
}

func (n *Notice) Render(ctx tui.RenderContext, width int) tui.Lines {
	return n.Cache.Render(ctx, width, func(cols int) []string {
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
// /recap card, memory recall/update notice, or agent notice) while reusing
// San's canonical Bubble Tea renderers.
type RichNotice struct {
	tui.Cache
	render func(ctx tui.RenderContext, cols int) []string
}

func (r *RichNotice) Render(ctx tui.RenderContext, width int) tui.Lines {
	return r.Cache.Render(ctx, width, func(cols int) []string {
		if r.render == nil {
			return []string{}
		}
		return r.render(ctx, cols)
	})
}

// NewRecapNotice renders a /recap notice matching tuilegacy/chat.RenderRecap.
func NewRecapNotice(facts, body string) *RichNotice {
	return &RichNotice{
		render: func(ctx tui.RenderContext, cols int) []string {
			th := ctx.ThemeOrDefault()
			syncWidgetsTheme(th)
			mark := th.Fg(th.Accent, widgets.RecapMark)
			rendered := strings.TrimRight(oldchat.RenderRecap(mark, facts, body, max(1, cols-1)), "\n")
			if rendered == "" {
				return []string{}
			}
			rows := strings.Split(rendered, "\n")
			return append(rows, "")
		},
	}
}

// NewAgentNotice renders a group/agent notice using oldchat.RenderAgentNotice.
func NewAgentNotice(content string, memberColors map[string]int) *RichNotice {
	return &RichNotice{
		render: func(ctx tui.RenderContext, cols int) []string {
			th := ctx.ThemeOrDefault()
			syncWidgetsTheme(th)
			rendered := strings.TrimRight(oldchat.RenderAgentNotice(content, max(1, cols-1), memberColors), "\n")
			if rendered == "" {
				return []string{}
			}
			rows := strings.Split(rendered, "\n")
			return append(rows, "")
		},
	}
}

// NewMemoryRecallNotice renders a memory recall notice (both live and resumed
// from "/memory-recalled {...json...}").
func NewMemoryRecallNotice(titles []string, compact bool) *RichNotice {
	cp := make([]string, len(titles))
	copy(cp, titles)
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
				line := widgets.MemoryMark + " Memory · " + label
				joined := strings.Join(cp, ", ")
				if joined != "" && ansi.Width(line+" — "+joined) <= innerW {
					line += " — " + joined
				}
				return []string{th.Fg(th.Muted, ansi.Truncate(line, innerW, "…")), ""}
			}
			rows := make([]string, 0, len(cp)+1)
			for _, title := range cp {
				line := widgets.MemoryMark + " Memory · recalled " + title
				rows = append(rows, th.Fg(th.Muted, ansi.Truncate(line, innerW, "…")))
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
			for i, line := range lines {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" {
					continue
				}
				if i == 0 && !strings.HasPrefix(trimmed, widgets.MemoryMark) {
					trimmed = widgets.MemoryMark + " Memory · " + trimmed
				}
				wrapped := WrapStyled(trimmed, innerW, func(w string) string {
					return th.Fg(th.Muted, w)
				})
				rows = append(rows, wrapped...)
			}
			if len(rows) == 0 {
				return []string{}
			}
			return append(rows, "")
		},
	}
}
