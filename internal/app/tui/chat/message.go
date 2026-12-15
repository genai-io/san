package chat

import (
	"fmt"
	"strings"
	"time"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
	"github.com/genai-io/tui-go/widget"
)

const userPromptGlyph = "❭ "

func normalizeNewlines(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
}

// UserMessage renders a submitted user prompt with OSC 133;A PromptStartMarker
// so fullscreen prompt navigation can jump directly between turns.
type UserMessage struct {
	tui.Cache
	content       string
	autopilotNote string
	images        []*widget.Image
	lastProto     ansi.ImageProtocol
}

func NewUserMessage(content string) *UserMessage {
	return &UserMessage{content: content}
}

func (u *UserMessage) SetAutopilotNote(note string) {
	u.autopilotNote = strings.TrimSpace(note)
	u.Invalidate()
}

func (u *UserMessage) SetImages(imgs []ai.Image) {
	u.images = u.images[:0]
	for _, im := range imgs {
		if w := NewInlineImage(im, "  "); w != nil {
			u.images = append(u.images, w)
		}
	}
	u.Invalidate()
}

func (u *UserMessage) Invalidate() {
	for _, im := range u.images {
		im.Invalidate()
	}
	u.Cache.Invalidate()
}

func (u *UserMessage) Render(ctx tui.RenderContext, width int) tui.Lines {
	if ctx.ImageProtocol != u.lastProto {
		u.lastProto = ctx.ImageProtocol
		u.Invalidate()
	}
	return u.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		prompt := th.Style().Fg(th.Focus).Bold().Render(userPromptGlyph)
		promptW := ansi.Width(userPromptGlyph)
		gutter := strings.Repeat(" ", promptW)
		innerW := max(1, cols-1-promptW)

		bodyText := u.content
		if strings.TrimSpace(bodyText) == "" && len(u.images) > 0 {
			pills := make([]string, len(u.images))
			for i := range u.images {
				pills[i] = fmt.Sprintf("[Image #%d]", i+1)
			}
			bodyText = strings.Join(pills, " ")
		}

		rawLines := strings.Split(normalizeNewlines(bodyText), "\n")
		var out []string
		for i, raw := range rawLines {
			wrapped := WrapStyled(raw, innerW, func(line string) string {
				return styleUserLineWithImagePills(line, th)
			})
			for j, wl := range wrapped {
				if i == 0 && j == 0 {
					out = append(out, ansi.PromptStartMarker+prompt+wl)
				} else {
					out = append(out, gutter+wl)
				}
			}
		}
		if u.autopilotNote != "" {
			out = append(out, "  "+th.Fg(th.Dim, "↳  ")+th.Fg(th.Muted, ansi.Truncate(u.autopilotNote, max(1, cols-6), "…")))
		}
		if ctx.ImageProtocol != ansi.ImageProtocolNone && len(u.images) > 0 {
			for _, im := range u.images {
				if imgLines := im.Render(ctx, cols).Rows; len(imgLines) > 0 {
					out = append(out, imgLines...)
				}
			}
		}
		out = append(out, "")
		return out
	})
}

func styleUserLineWithImagePills(line string, th *theme.Theme) string {
	locs := core.InlineImageTokenRe.FindAllStringIndex(line, -1)
	if len(locs) == 0 {
		return th.Fg(th.Text, line)
	}
	var b strings.Builder
	pos := 0
	for _, loc := range locs {
		if loc[0] > pos {
			b.WriteString(th.Fg(th.Text, line[pos:loc[0]]))
		}
		b.WriteString(th.Style().Fg(th.Focus).Bold().Render(line[loc[0]:loc[1]]))
		pos = loc[1]
	}
	if pos < len(line) {
		b.WriteString(th.Fg(th.Text, line[pos:]))
	}
	return b.String()
}

// ThinkingMode mirrors setting.ThinkingDisplay* values.
type ThinkingMode uint8

const (
	ThinkingCollapsed ThinkingMode = iota
	ThinkingExpanded
	ThinkingHidden
)

// AssistantMessage renders a streaming or settled assistant response using
// San's canonical oldchat.MDRenderer (preserving exact headings, accent inline
// code without boxes, blockquotes, CJK paragraph wrapping, and tables) inside
// a persistent tui.Cache component.
type AssistantMessage struct {
	tui.Cache
	thinking         string
	thinkingStart    time.Time
	thinkingDuration time.Duration
	thinkingMode     ThinkingMode
	text             string
	streaming        bool
	interrupted      bool

	md      *oldchat.MDRenderer
	mdWidth int
}

func NewAssistantMessage(thinkingMode ThinkingMode) *AssistantMessage {
	return &AssistantMessage{
		thinkingMode: thinkingMode,
		streaming:    true,
	}
}

func (a *AssistantMessage) SetThinkingMode(mode ThinkingMode) {
	if a.thinkingMode == mode {
		return
	}
	a.thinkingMode = mode
	a.Invalidate()
}

func (a *AssistantMessage) AppendThinking(delta string) {
	if delta == "" {
		return
	}
	if a.thinkingStart.IsZero() {
		a.thinkingStart = time.Now()
	}
	a.thinking += delta
	a.thinkingDuration = time.Since(a.thinkingStart)
	a.Invalidate()
}

func (a *AssistantMessage) SetThinking(text string, dur time.Duration) {
	a.thinking = text
	a.thinkingDuration = dur
	a.Invalidate()
}

func (a *AssistantMessage) AppendText(delta string) {
	if delta == "" {
		return
	}
	if !a.thinkingStart.IsZero() && a.thinkingDuration == 0 {
		a.thinkingDuration = time.Since(a.thinkingStart)
	}
	a.text += delta
	a.Invalidate()
}

func (a *AssistantMessage) SetText(text string) {
	if a.text == text {
		return
	}
	a.text = text
	a.Invalidate()
}

func (a *AssistantMessage) Finish(interrupted bool) {
	a.streaming = false
	a.interrupted = interrupted
	if !a.thinkingStart.IsZero() && a.thinkingDuration == 0 {
		a.thinkingDuration = time.Since(a.thinkingStart)
	}
	a.Invalidate()
}

func (a *AssistantMessage) Empty() bool {
	return strings.TrimSpace(a.thinking) == "" && strings.TrimSpace(a.text) == ""
}

func (a *AssistantMessage) mdRenderer(width int) *oldchat.MDRenderer {
	if a.md == nil || a.mdWidth != width {
		a.md = oldchat.NewMDRenderer(width)
		a.mdWidth = width
	}
	return a.md
}

// TickThinking refreshes live elapsed thinking time while the model is
// reasoning between deltas.
func (a *AssistantMessage) TickThinking() bool {
	if !a.streaming || a.thinkingStart.IsZero() || strings.TrimSpace(a.text) != "" {
		return false
	}
	a.thinkingDuration = time.Since(a.thinkingStart)
	a.Invalidate()
	return true
}

func formatThinkingDuration(d time.Duration) string {
	if d >= 10*time.Second {
		return fmt.Sprintf("%.0fs", d.Seconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func (a *AssistantMessage) Render(ctx tui.RenderContext, width int) tui.Lines {
	return a.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)
		var out []string

		// 1. Optional thinking block on San's exact 2-column rail (col 0 "✦ ", col 2 text).
		if strings.TrimSpace(a.thinking) != "" && a.thinkingMode != ThinkingHidden {
			switch a.thinkingMode {
			case ThinkingCollapsed:
				label := "Thought"
				if a.streaming && strings.TrimSpace(a.text) == "" {
					if a.thinkingDuration >= 100*time.Millisecond {
						label = "Thinking · " + formatThinkingDuration(a.thinkingDuration)
					} else {
						label = "Thinking…"
					}
				} else if a.thinkingDuration >= 100*time.Millisecond {
					label = "Thought for " + formatThinkingDuration(a.thinkingDuration)
				}
				out = append(out, th.Fg(th.Muted, "✦ "+label))
			case ThinkingExpanded:
				innerW := max(1, cols-1-2)
				wrapped := WrapStyled(strings.TrimSpace(a.thinking), innerW, func(line string) string {
					return th.Fg(th.Muted, line)
				})
				for i, line := range wrapped {
					if i == 0 {
						out = append(out, th.Fg(th.Muted, "✦ ")+line)
					} else {
						out = append(out, "  "+line)
					}
				}
			}
		}

		// 2. Markdown content rendered with San's canonical MDRenderer on the 2-column rail.
		// NewMDRenderer subtracts 4 cols internally, keeping symmetric 2-col left/right margins.
		body := strings.TrimSpace(a.text)
		if body != "" {
			if len(out) > 0 {
				out = append(out, "")
			}
			rawRendered, err := a.mdRenderer(cols).Render(body)
			if err != nil {
				rawRendered = body
			}
			rendered := trimStyledEdgeBlanks(rawRendered)
			mdLines := strings.Split(rendered, "\n")
			bullet := th.Fg(th.Text, "● ")
			for i, l := range mdLines {
				if i == 0 {
					out = append(out, bullet+l)
				} else {
					out = append(out, "  "+l)
				}
			}
		}

		if a.interrupted {
			out = append(out, "  "+th.Fg(th.Muted, ansi.Truncate("↩ cancelled", max(1, cols-3), "…")))
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		return out
	})
}

func trimStyledEdgeBlanks(rendered string) string {
	lines := strings.Split(strings.TrimRight(rendered, "\n"), "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(ansi.Strip(lines[start])) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(ansi.Strip(lines[end-1])) == "" {
		end--
	}
	return strings.Join(lines[start:end], "\n")
}
