package chat

import (
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/widget"
)

const userPromptGlyph = "❭ "

// UserMessage renders a submitted user prompt with OSC 133;A PromptStartMarker
// so fullscreen prompt navigation can jump directly between turns.
type UserMessage struct {
	tui.RenderCache
	content string
}

func NewUserMessage(content string) *UserMessage {
	return &UserMessage{content: content}
}

func (u *UserMessage) Render(ctx tui.RenderContext, width int) tui.Lines {
	return u.Cached(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		prompt := th.Style().Fg(th.Focus).Bold().Render(userPromptGlyph)
		promptW := ansi.Width(userPromptGlyph)
		gutter := strings.Repeat(" ", promptW)
		innerW := max(1, cols-promptW)

		rawLines := strings.Split(strings.ReplaceAll(u.content, "\r\n", "\n"), "\n")
		var out []string
		for i, raw := range rawLines {
			wrapped := ansi.Wrap(th.Fg(th.TextBright, raw), innerW)
			for j, wl := range wrapped {
				if i == 0 && j == 0 {
					out = append(out, ansi.PromptStartMarker+prompt+wl)
				} else {
					out = append(out, gutter+wl)
				}
			}
		}
		out = append(out, "")
		return out
	})
}

// ThinkingMode mirrors setting.ThinkingDisplay* values without coupling chat to setting.
type ThinkingMode uint8

const (
	ThinkingCollapsed ThinkingMode = iota
	ThinkingExpanded
	ThinkingHidden
)

// AssistantMessage renders a streaming or settled assistant response: optional
// thinking block + Markdown body (with Chroma highlighting and block-level cache).
type AssistantMessage struct {
	tui.RenderCache
	thinking         string
	thinkingStart    time.Time
	thinkingDuration time.Duration
	thinkingMode     ThinkingMode
	markdown         *widget.Markdown
	streaming        bool
	interrupted      bool
}

func NewAssistantMessage(thinkingMode ThinkingMode) *AssistantMessage {
	return &AssistantMessage{
		thinkingMode: thinkingMode,
		markdown: widget.NewMarkdown(widget.MarkdownOptions{
			CodeHighlighter: HighlightCode,
		}),
		streaming: true,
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
	a.markdown.Append(delta)
	a.Invalidate()
}

func (a *AssistantMessage) SetText(text string) {
	a.markdown.SetText(text)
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
	return strings.TrimSpace(a.thinking) == "" && strings.TrimSpace(a.markdown.Text()) == ""
}

func (a *AssistantMessage) Invalidate() {
	a.RenderCache.Invalidate()
	a.markdown.Invalidate()
}

func (a *AssistantMessage) Render(ctx tui.RenderContext, width int) tui.Lines {
	return a.Cached(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		var out []string

		// 1. Optional thinking block.
		if strings.TrimSpace(a.thinking) != "" && a.thinkingMode != ThinkingHidden {
			switch a.thinkingMode {
			case ThinkingCollapsed:
				label := "Thought"
				if a.thinkingDuration >= 100*time.Millisecond {
					label = fmt.Sprintf("Thought for %.1fs", a.thinkingDuration.Seconds())
				} else if a.streaming && strings.TrimSpace(a.markdown.Text()) == "" {
					label = "Thinking…"
				}
				out = append(out, "  "+th.Fg(th.Dim, "✦ "+label))
			case ThinkingExpanded:
				header := "✦ Thinking"
				if a.thinkingDuration >= 100*time.Millisecond {
					header = fmt.Sprintf("✦ Thought (%.1fs)", a.thinkingDuration.Seconds())
				}
				out = append(out, "  "+th.Fg(th.Dim, header))
				innerW := max(1, cols-4)
				for _, line := range ansi.Wrap(th.Fg(th.Dim, strings.TrimSpace(a.thinking)), innerW) {
					out = append(out, "  "+th.Fg(th.Border, "│ ")+line)
				}
			}
		}

		// 2. Markdown content with hanging 2-col bullet gutter.
		body := strings.TrimSpace(a.markdown.Text())
		if body != "" {
			if len(out) > 0 {
				out = append(out, "")
			}
			innerW := max(1, cols-2)
			mdLines := a.markdown.Render(ctx, innerW).Items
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
			out = append(out, "  "+th.Fg(th.Warning, "[Interrupted]"))
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		return out
	})
}
