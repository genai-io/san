package chat

import (
	"fmt"
	"strings"
	"time"
	"unicode"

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
	tui.Node
	content       string
	autopilotNote string
	autoRoute     *AutoRouteTransition
	images        []*widget.Image
	lastProto     ansi.ImageProtocol
	cachedProto   ansi.ImageProtocol
	hasRendered   bool
}

func NewUserMessage(content string) *UserMessage {
	return &UserMessage{content: content}
}

func (u *UserMessage) SetAutopilotNote(note string) {
	u.autopilotNote = strings.TrimSpace(note)
	u.Changed()
}

func (u *UserMessage) SetAutoRoute(t AutoRouteTransition) {
	if !t.Show || strings.TrimSpace(t.Model) == "" {
		u.autoRoute = nil
	} else {
		cp := t
		u.autoRoute = &cp
	}
	u.Changed()
}

func (u *UserMessage) SetImages(imgs []ai.Image) {
	u.images = u.images[:0]
	for _, im := range imgs {
		if w := NewInlineImage(im, "  "); w != nil {
			u.images = append(u.images, w)
		}
	}
	u.Changed()
}

func (u *UserMessage) Invalidate() {
	for _, im := range u.images {
		im.Invalidate()
	}
	u.Node.Invalidate()
}

func (u *UserMessage) Render(ctx tui.RenderContext, width int) []string {
	// Never call u.Invalidate()/u.Changed() inside Render: tui.List.sync clears
	// dirtyList after iterating, leaving dirtyFlags[idx] stuck true so later
	// mutations like SetAutoRoute would be dropped.
	protoChanged := u.hasRendered && ctx.ImageProtocol != u.lastProto
	u.lastProto = ctx.ImageProtocol
	u.hasRendered = true
	if protoChanged {
		for _, im := range u.images {
			im.Invalidate()
		}
	}
	build := func(cols int) []string {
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
		if u.autoRoute != nil {
			out = append(out, renderAutoRouteLines(th, *u.autoRoute, max(1, cols-1))...)
		}
		if ctx.ImageProtocol != ansi.ImageProtocolNone && len(u.images) > 0 {
			for _, im := range u.images {
				if imgLines := im.Render(ctx, cols); len(imgLines) > 0 {
					out = append(out, imgLines...)
				}
			}
		}
		out = append(out, "")
		return out
	}
	if len(u.images) > 0 && ctx.ImageProtocol != u.cachedProto {
		return build(width)
	}
	return u.Cache(ctx, width, func(cols int) []string {
		u.cachedProto = ctx.ImageProtocol
		return build(cols)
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
// tui-go's native block-cached widget.Markdown and zero-dependency syntax
// highlighting, keeping streaming frames O(1) without re-parsing completed blocks.
type AssistantMessage struct {
	tui.Node
	thinkingBuf       strings.Builder
	hasThinkingText   bool
	thinkingStart     time.Time
	thinkingDuration  time.Duration
	lastThinkingLabel string
	thinkingMode      ThinkingMode
	textBuf           strings.Builder
	hasBodyText       bool
	streaming         bool
	interrupted       bool
	md                *chatMarkdown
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
	a.Changed()
}

func (a *AssistantMessage) HandleClick(e tui.MouseEvent) bool {
	if e.Y != 0 || !a.hasThinkingText || a.thinkingMode == ThinkingHidden {
		return false
	}
	if a.thinkingMode == ThinkingCollapsed {
		a.SetThinkingMode(ThinkingExpanded)
	} else {
		a.SetThinkingMode(ThinkingCollapsed)
	}
	return true
}

// AppendThinking appends a streamed reasoning delta and reports whether visible
// UI state changed (collapsed/hidden modes skip per-token re-renders after the
// initial header appears; TickThinking refreshes elapsed duration smoothly).
func (a *AssistantMessage) AppendThinking(delta string) bool {
	if delta == "" {
		return false
	}
	firstVisible := !a.hasThinkingText && strings.TrimSpace(delta) != ""
	if firstVisible {
		a.hasThinkingText = true
	}
	if a.thinkingStart.IsZero() {
		a.thinkingStart = time.Now()
	}
	a.thinkingBuf.WriteString(delta)
	a.thinkingDuration = time.Since(a.thinkingStart)
	switch a.thinkingMode {
	case ThinkingHidden:
		return false
	case ThinkingCollapsed:
		if !firstVisible {
			return false
		}
		a.Changed()
		return true
	default:
		a.Changed()
		return true
	}
}

func (a *AssistantMessage) SetThinking(text string, dur time.Duration) {
	a.thinkingBuf.Reset()
	a.thinkingBuf.WriteString(text)
	a.hasThinkingText = strings.TrimSpace(text) != ""
	a.thinkingDuration = dur
	a.lastThinkingLabel = ""
	a.Changed()
}

func (a *AssistantMessage) AppendText(delta string) {
	if delta == "" {
		return
	}
	if !a.thinkingStart.IsZero() && a.thinkingDuration == 0 {
		a.thinkingDuration = time.Since(a.thinkingStart)
	}
	a.textBuf.WriteString(delta)
	if !a.hasBodyText && strings.TrimSpace(delta) != "" {
		a.hasBodyText = true
	}
	a.Changed()
}

func (a *AssistantMessage) SetText(text string) {
	if a.textBuf.String() == text {
		return
	}
	a.textBuf.Reset()
	a.textBuf.WriteString(text)
	a.hasBodyText = strings.TrimSpace(text) != ""
	a.Changed()
}

func (a *AssistantMessage) Finish(interrupted bool) {
	a.streaming = false
	a.interrupted = interrupted
	if !a.thinkingStart.IsZero() && a.thinkingDuration == 0 {
		a.thinkingDuration = time.Since(a.thinkingStart)
	}
	if !a.hasBodyText {
		a.md = nil
	}
	a.Changed()
}

func (a *AssistantMessage) Empty() bool {
	return !a.hasThinkingText && !a.hasBodyText
}

func (a *AssistantMessage) HasBodyText() bool { return a.hasBodyText }

// TickThinking refreshes live elapsed thinking time while the model is
// reasoning between deltas, skipping invalidation when the formatted label
// hasn't changed (e.g. sub-second ticks after 10s).
func (a *AssistantMessage) TickThinking() bool {
	if !a.streaming || !a.hasThinkingText || a.thinkingStart.IsZero() || a.hasBodyText || a.thinkingMode != ThinkingCollapsed {
		return false
	}
	a.thinkingDuration = time.Since(a.thinkingStart)
	label := a.collapsedThinkingLabel()
	if label == a.lastThinkingLabel {
		return false
	}
	a.lastThinkingLabel = label
	a.Changed()
	return true
}

func (a *AssistantMessage) collapsedThinkingLabel() string {
	if a.streaming && !a.hasBodyText {
		if a.thinkingDuration >= 100*time.Millisecond {
			return "Thinking · " + formatThinkingDuration(a.thinkingDuration)
		}
		return "Thinking…"
	}
	if a.thinkingDuration >= 100*time.Millisecond {
		return "Thought for " + formatThinkingDuration(a.thinkingDuration)
	}
	return "Thought"
}

func formatThinkingDuration(d time.Duration) string {
	if d >= 10*time.Second {
		return fmt.Sprintf("%.0fs", d.Seconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func (a *AssistantMessage) Render(ctx tui.RenderContext, width int) []string {
	return a.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		var out []string

		// 1. Optional thinking block on San's exact 2-column rail (col 0 "✦ ", col 2 text).
		if a.hasThinkingText && a.thinkingMode != ThinkingHidden {
			switch a.thinkingMode {
			case ThinkingCollapsed:
				label := a.collapsedThinkingLabel()
				a.lastThinkingLabel = label
				out = append(out, th.Fg(th.Muted, "✦ "+label))
			case ThinkingExpanded:
				innerW := max(1, cols-1-2)
				thinking := collapseThinkingBlankLines(a.thinkingBuf.String())
				if thinking != "" {
					wrapped := WrapStyled(thinking, innerW, func(line string) string {
						if line == "" {
							return ""
						}
						return th.Fg(th.Muted, line)
					})
					for i, line := range wrapped {
						if i == 0 {
							out = append(out, th.Fg(th.Muted, "✦ ")+line)
						} else if line == "" {
							out = append(out, "")
						} else {
							out = append(out, "  "+line)
						}
					}
				}
			}
		}

		// 2. Markdown content rendered with tui-go's native block-cached widget.Markdown
		// on San's 2-column rail with symmetric 2-col left/right breathing margins.
		if a.hasBodyText {
			body := strings.TrimSpace(a.textBuf.String())
			if body != "" {
				if len(out) > 0 {
					out = append(out, "")
				}
				md := a.md
				if md == nil {
					md = newChatMarkdown()
					if a.streaming {
						a.md = md
					}
				}
				md.SetText(body)
				mdLines := md.Render(ctx, max(1, cols-4))
				if !a.streaming {
					a.md = nil
				}
				bullet := th.Fg(th.Text, "● ")
				for i, l := range mdLines {
					if i == 0 {
						out = append(out, bullet+l)
					} else {
						out = append(out, "  "+l)
					}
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

// collapseThinkingBlankLines normalizes line endings, trims leading/trailing
// visually blank lines, and collapses runs of consecutive blank lines to one.
func collapseThinkingBlankLines(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	var out []string
	pendingBlank := false
	for line := range strings.SplitSeq(s, "\n") {
		plain := strings.TrimSpace(ansi.Strip(line))
		if plain == "" || ansi.Width(plain) == 0 {
			if len(out) > 0 {
				pendingBlank = true
			}
			continue
		}
		if len(out) == 0 {
			line = strings.TrimLeftFunc(line, unicode.IsSpace)
		}
		if pendingBlank {
			out = append(out, "")
			pendingBlank = false
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
