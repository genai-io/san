package chat

import (
	"fmt"
	"strings"
	"time"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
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
	content   string
	images    []*widget.Image
	lastProto ansi.ImageProtocol
}

func NewUserMessage(content string) *UserMessage {
	return &UserMessage{content: content}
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
		innerW := max(1, cols-promptW)

		rawLines := strings.Split(normalizeNewlines(u.content), "\n")
		var out []string
		for i, raw := range rawLines {
			wrapped := ansi.Wrap(th.Fg(th.Text, raw), innerW)
			for j, wl := range wrapped {
				if i == 0 && j == 0 {
					out = append(out, ansi.PromptStartMarker+prompt+wl)
				} else {
					out = append(out, gutter+wl)
				}
			}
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
				if a.thinkingDuration >= 100*time.Millisecond {
					label = fmt.Sprintf("Thought for %.1fs", a.thinkingDuration.Seconds())
				} else if a.streaming && strings.TrimSpace(a.text) == "" {
					label = "Thinking…"
				}
				out = append(out, th.Fg(th.Muted, "✦ "+label))
			case ThinkingExpanded:
				innerW := max(1, cols-2)
				wrapped := ansi.Wrap(th.Fg(th.Muted, strings.TrimSpace(a.thinking)), innerW)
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
		// Cap narrative prose measure at 100 cols on ultrawide monitors for comfortable
		// reading; tables and fenced code blocks keep the full terminal width.
		body := strings.TrimSpace(a.text)
		if body != "" {
			if len(out) > 0 {
				out = append(out, "")
			}
			mdW := cols
			if mdW > 104 && !strings.Contains(body, "|") && !strings.Contains(body, "```") {
				mdW = 100
			}
			rawRendered, err := a.mdRenderer(mdW).Render(body)
			if err != nil {
				rawRendered = body
			}
			rendered := strings.TrimRight(rawRendered, "\n")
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
			out = append(out, "  "+th.Fg(th.Muted, "↩ cancelled"))
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		return out
	})
}
