// Pure message rendering functions that take explicit parameters instead of model state.
package chat

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tui/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/infra/proc"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

const (
	// minWrapWidth is the minimum markdown wrap width.
	minWrapWidth = 40

	// streamWrapReserve is the column budget held back when plain-wrapping the
	// live streaming tail: 2 cols for the "● "/"✦ " gutter plus 2 cols of slack
	// so an ambiguous-width glyph (the spinner star ✶ counted 1 cell but drawn
	// 2, CJK, box-drawing) can't push a line into the last column — that makes
	// the inline-mode insertAbove miscount rows and weld a stale frame into
	// scrollback.
	streamWrapReserve = 4

	// agentContentIndent is the extra indent for agent prompt/response content
	// beyond toolResultExpandedStyle's PaddingLeft(4). Total indent = 4 + 4 = 8 chars.
	agentContentIndent = "    "
)

// toolResultIcon returns the icon for tool results based on error state.
func toolResultIcon(isError bool) string {
	if isError {
		return "✗"
	}
	return "⎿"
}

// InputPrompt marks the input line, in the live textarea and in scrollback
// alike. Its width doubles as the cursor's horizontal offset into the textarea
// (see app.inputCursor), so the glyph and that offset stay in step by
// construction.
const InputPrompt = "❭ "

var (
	userMsgStyle = lipgloss.NewStyle()

	InputPromptStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.Focus).
				Bold(true)

	// A settled reply bullet is the body text color; tool bullets use the
	// dimmer toolIconStyle. The conversation body stays monochrome — the focus
	// color is reserved for the user's "❭" marker.
	bulletStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.Text)

	// Matching neutral rules give the composer one stable boundary.
	SeparatorStyle = lipgloss.NewStyle().
			Foreground(widgets.AdaptiveColor{Dark: "#71717A", Light: "#A1A1AA"})

	ThinkingStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.Muted)

	systemMsgStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.TextDim).
			PaddingLeft(2)

	// Notices without a structured identity use a neutral marker.
	agentNoticeStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.TextDim)

	// A /btw exchange is an aside: its mark is muted so it never reads as part
	// of the turn it was asked beside.
	sideMarkStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.TextDim)

	// The tool call line stays readable — the action and its target (the file
	// being edited, the command being run) matter, and the live spinner rides
	// this line while the call is in flight.
	toolCallStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.Text)

	// A settled tool bullet recedes one step so the assistant's own ● — what
	// it says rather than what it did — stands out when scanning a turn. The
	// label beside it keeps the readable toolCallStyle.
	toolIconStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.TextDim)

	// AskUserQuestion reads as a question in the transcript, not a tool label.
	questionCallStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.TextBright).
				Bold(true)

	// Only the "⎿ … → size" result trailer recedes: it's secondary metadata,
	// dimmed to the same supporting tone as the expanded body so the eye lands
	// on the assistant's prose and the actions, not the bookkeeping.
	toolResultStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.TextDim)

	toolResultExpandedStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.TextDim).
				PaddingLeft(4)

	agentLabelStyle = lipgloss.NewStyle().
			Foreground(widgets.CurrentTheme.Success)

	// Judge decision labels: green when the judge auto-approved a
	// gray-zone tool call, amber when it escalated the call back to the user.
	decisionApprovedStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.Success)
	decisionEscalatedStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.Warning)

	// The autopilot continuation header: green like an auto-approved decision —
	// the copilot drove this turn forward — with a downward arrow that points at
	// the "❭" line right below it.
	autopilotStepStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.Success)

	trackerPendingStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.Muted)

	trackerCompletedStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.Success)

	PendingImageStyle = lipgloss.NewStyle().
				Foreground(widgets.CurrentTheme.Primary)
)

// RenderAutopilotMark is the "⎿ autopilot · <note>" annotation a copilot-produced
// turn wears — a continuation ("2/5") or a rewrite ("refined") — drawn tight
// below its "❭" line: the trailer corner hangs the note under the instruction to
// say the copilot, not the human, typed it (the same "⎿" trailer a tool result
// hangs under the call it came from).
func RenderAutopilotMark(note string) string {
	return autopilotStepStyle.Render("  ⎿  autopilot") +
		toolResultStyle.Render(" · "+note) + "\n"
}

// RenderUserMessage renders a user message with prompt and optional images.
// Wrapped and explicitly entered lines align under the text, not the prompt.
func RenderUserMessage(content, displayContent string, images []core.Attachment, mdRenderer *MDRenderer, width int) string {
	prompt := InputPromptStyle.Render(InputPrompt)
	if displayContent == "" {
		displayContent = content
	}
	if len(images) > 0 && core.InlineImageTokenRe.MatchString(displayContent) {
		displayContent = styleInlineImageTokens(displayContent)
	} else if len(images) > 0 {
		imgParts := make([]string, 0, len(images))
		for i := range images {
			imgParts = append(imgParts, PendingImageStyle.Render(fmt.Sprintf("[Image #%d]", i+1)))
		}
		prompt += strings.Join(imgParts, " ")
		if displayContent != "" {
			prompt += " "
		}
	}
	if displayContent == "" {
		if len(images) > 0 {
			return prompt + "\n"
		}
		return ""
	}
	return renderGutteredProse(prompt, strings.Repeat(" ", lipgloss.Width(prompt)), userMsgStyle, displayContent, width)
}

func renderGutteredProse(prefix, continuation string, style lipgloss.Style, text string, width int) string {
	if width <= 0 {
		width = 80
	}
	room := max(1, width-max(lipgloss.Width(prefix), lipgloss.Width(continuation)))
	var out strings.Builder
	for line := range strings.SplitSeq(WrapProse(text, room), "\n") {
		out.WriteString(prefix + style.Render(line) + "\n")
		prefix = continuation
	}
	return out.String()
}

func styleInlineImageTokens(content string) string {
	return core.InlineImageTokenRe.ReplaceAllStringFunc(content, func(token string) string {
		return PendingImageStyle.Render(token)
	})
}

// AssistantParams holds the parameters for rendering an assistant core.
type AssistantParams struct {
	Content           string
	Thinking          string
	ToolCalls         []core.ToolCall
	ToolCallsExpanded bool
	StreamActive      bool
	IsLast            bool
	// DockedModalActive freezes the bullet: the stream stays "active" across a
	// permission gate (it clears only on a text-only Done chunk), so without
	// this the live tail breathes while the turn is parked on the user's answer.
	DockedModalActive bool
	Frame             int // frame clock phase for the waiting row's live mark
	MDRenderer        *MDRenderer
	Width             int
	WaitStartedAt     time.Time // when the wait began; the waiting row shows its elapsed time
	// hideInlineWait omits both the message's waiting indicator and its empty
	// streaming placeholder when the caller handles waiting separately.
	hideInlineWait bool

	// ThinkingDisplay is the resolved reasoning-display mode, one of the
	// setting.ThinkingDisplay* constants. Only "full" draws the reasoning body;
	// "collapsed" replaces it with one "✦ Thought for 3.2s" line, "hidden"
	// draws nothing. Empty is treated as "full" so a caller that has not been
	// taught the setting keeps the historical behaviour.
	ThinkingDisplay string
	// ThinkingDuration is how long the message reasoned, reported by the
	// collapsed mode's "Thought for 3.2s" line.
	ThinkingDuration time.Duration

	// Streaming-commit offsets: how much of Content/Thinking is already in
	// scrollback (see FlushStreamingBlocks). Only the remainder is rendered
	// here. BulletEmitted swaps the "● " marker for a continuation gutter once
	// the turn's first content block has been committed; ThinkingEmitted does the
	// same for the "✦ " marker once the turn's first thinking block is committed.
	ContentCommittedLen  int
	ThinkingCommittedLen int
	BulletEmitted        bool
	ThinkingEmitted      bool

	// ViewportRows bounds the plain streaming tail; zero lays out all of it.
	ViewportRows int
}

// InterruptedMarker is the literal suffix MarkStreamInterrupted appends to an
// assistant message's Content when the user cancels mid-stream. It lives on
// the conv-side ChatMessage only — handleStreamCancel no longer pushes conv
// state back into the agent, so the marker reaches the LLM only via session
// save+reload. Stripped at render time so the UI shows a styled badge
// instead of inline text.
const InterruptedMarker = "[Interrupted]"

// collapsedThinking is the "Thought for 3.2s" line collapsed mode prints, or
// "". It waits until reasoning ends, since scrollback cannot be rewritten, and
// skips a message whose line the flush already printed (ThinkingEmitted).
func (p AssistantParams) collapsedThinking() string {
	if p.ThinkingDisplay != setting.ThinkingDisplayCollapsed || p.ThinkingEmitted {
		return ""
	}
	if p.Thinking == "" || (p.StreamActive && p.IsLast) {
		return ""
	}
	return RenderCollapsedThinking(p.ThinkingDuration)
}

// RenderCollapsedThinking renders "✦ Thought for 3.2s". An untimed message
// (restored from disk) shows just "✦ Thought".
func RenderCollapsedThinking(d time.Duration) string {
	label := "Thought"
	if d >= 50*time.Millisecond {
		rounded := d.Round(100 * time.Millisecond)
		if rounded < 10*time.Second {
			label += fmt.Sprintf(" for %.1fs", rounded.Seconds())
		} else {
			label += fmt.Sprintf(" for %.0fs", d.Round(time.Second).Seconds())
		}
	}
	return thinkingGutter(true) + ThinkingStyle.Render(label)
}

// continuationGutter is the 2-column blank that aligns continuation lines, and
// content blocks committed after the first, under the "● " assistant marker.
const continuationGutter = "  "

// contentGutter returns the 2-column lead for an assistant content block: the
// "● " marker for the turn's first content, or a blank gutter for blocks that
// continue a turn whose marker was already emitted.
func contentGutter(showBullet bool) string {
	if showBullet {
		return bulletStyle.Render("● ")
	}
	return continuationGutter
}

// thinkingGutter returns the 2-column lead for a reasoning block: the muted "✦"
// marker for the turn's first thinking block, or a blank continuation gutter for
// blocks committed after it, so progressively-committed reasoning aligns under
// the single leading glyph.
func thinkingGutter(showIcon bool) string {
	if showIcon {
		return ThinkingStyle.Render(widgets.ThinkingMark + " ")
	}
	return continuationGutter
}

// renderThinkingBlock renders reasoning text as the muted "✦" block shared by
// the live view and the scrollback commit path. The glyph and text both stay
// muted, matching the status-bar thinking indicator — no hue. showIcon leads the
// block with the "✦ " marker (the turn's first thinking) or a blank continuation
// gutter for blocks committed after it. With md set the reasoning is laid out as
// markdown (then re-toned muted); without it, a plain muted wrap — the live
// streaming tail passes nil to stay cheap, matching the content tail.
func renderThinkingBlock(thinking string, showIcon bool, width int, md *MDRenderer) string {
	body := mutedThinkingBody(thinking, width, md)
	if strings.TrimSpace(xansi.Strip(body)) == "" {
		return ""
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, thinkingGutter(showIcon), body)
}

// mutedThinkingBody lays reasoning out as markdown when a renderer is available,
// then flattens it to the single muted thinking tone: headings, lists and tables
// keep their structure but read as de-emphasized reasoning instead of a raw
// "###" / "| |" dump. Without a renderer it falls back to a plain muted wrap.
func mutedThinkingBody(thinking string, width int, md *MDRenderer) string {
	var text string
	if md != nil {
		if rendered, err := md.Render(thinking); err == nil {
			text = xansi.Strip(rendered) // drop markdown's hues; re-tone muted below
		}
	}
	if text == "" {
		// Drop bold markers as the markdown pass does, so a "**Title**" line
		// doesn't shift when the block settles.
		wrapWidth := max(width-streamWrapReserve, minWrapWidth)
		text = renderStreamingText(strings.ReplaceAll(thinking, "**", ""), wrapWidth)
	}
	var lines []string
	for line := range strings.SplitSeq(strings.Trim(text, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			lines = append(lines, "")
		} else {
			lines = append(lines, ThinkingStyle.Render(line))
		}
	}
	return strings.Join(lines, "\n")
}

// streamsPlainText reports whether the content is the live tail drawn as
// plain wrapped text rather than markdown.
func (p AssistantParams) streamsPlainText() bool {
	return p.StreamActive && p.IsLast && len(p.ToolCalls) == 0
}

// streamTail returns the plain streaming text that can reach the viewport and
// whether earlier lines were cut. Each source line takes at least one row, so
// one line more than the viewport keeps the visible rows and the overflow.
func (p AssistantParams) streamTail() (string, bool) {
	if !p.streamsPlainText() || p.ViewportRows <= 0 {
		return p.Content, false
	}
	return lastLines(p.Content, p.ViewportRows+1)
}

// lastLines returns the final n lines of s and whether earlier lines were cut.
func lastLines(s string, n int) (string, bool) {
	end := len(s)
	for range n {
		i := strings.LastIndexByte(s[:end], '\n')
		if i < 0 {
			return s, false
		}
		end = i
	}
	return s[end+1:], true
}

// sliceFrom returns the portion of s past the first n bytes — the not-yet-
// committed remainder of a streaming field. n out of range collapses to the
// natural answer (whole string for n<=0, empty once n has caught up to len).
func sliceFrom(s string, n int) string {
	switch {
	case n <= 0:
		return s
	case n >= len(s):
		return ""
	default:
		return s[n:]
	}
}

// RenderCommittedThinkingBlock renders a completed reasoning block for commit to
// native scrollback — the muted gutter plus the wrapped thinking text. showIcon
// leads with the "✦ " marker (the turn's first thinking block) or a blank
// continuation gutter for blocks committed after it. Returns "" when the slice
// renders empty (e.g. only blank lines).
func RenderCommittedThinkingBlock(thinking string, showIcon bool, width int, md *MDRenderer) string {
	if strings.TrimSpace(thinking) == "" {
		return ""
	}
	return renderThinkingBlock(thinking, showIcon, width, md)
}

// RenderCommittedContentBlock renders one or more completed markdown blocks of
// assistant content for commit to native scrollback. showBullet leads the block
// with the "● " marker (the turn's first content) or a blank continuation
// gutter. Returns "" when the slice renders empty (e.g. only blank lines).
func RenderCommittedContentBlock(content string, showBullet bool, md *MDRenderer) string {
	body := content
	if md != nil {
		body = renderMarkdownContent(md, content)
	}
	if strings.TrimSpace(body) == "" {
		return ""
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, contentGutter(showBullet), body)
}

// RenderAssistantMessage renders an assistant message with thinking, content, and tool calls.
func RenderAssistantMessage(params AssistantParams) string {
	var sb strings.Builder

	// Render only the not-yet-committed remainder: completed blocks of a
	// streaming message are already in scrollback (see FlushStreamingBlocks).
	params.Thinking = sliceFrom(params.Thinking, params.ThinkingCommittedLen)
	params.Content = sliceFrom(params.Content, params.ContentCommittedLen)

	interrupted := false
	switch {
	case strings.HasSuffix(params.Content, " "+InterruptedMarker):
		params.Content = strings.TrimSuffix(params.Content, " "+InterruptedMarker)
		interrupted = true
	case params.Content == InterruptedMarker:
		params.Content = ""
		interrupted = true
	}

	if params.Thinking != "" && setting.DrawsThinkingBody(params.ThinkingDisplay) {
		// The live streaming tail stays plain (nil renderer), matching the content
		// tail; a settled block lays out as muted markdown.
		thinkMD := params.MDRenderer
		if params.StreamActive && params.IsLast {
			thinkMD = nil
		}
		sb.WriteString(renderThinkingBlock(params.Thinking, !params.ThinkingEmitted, params.Width, thinkMD) + "\n\n")
	}

	if line := params.collapsedThinking(); line != "" {
		sb.WriteString(line + "\n\n")
	}

	if row := params.waitingRow(); row != "" {
		sb.WriteString(row + "\n")
	} else if content := formatAssistantContent(params); content != "" {
		// The first content of a turn leads with "● "; once a block has been
		// committed the bullet is spent and the remainder aligns under a gutter.
		_, cut := params.streamTail()
		aiIcon := contentGutter(!params.BulletEmitted && !cut)
		sb.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, aiIcon, content) + "\n")
	}

	if interrupted {
		sb.WriteString("  " + ThinkingStyle.Render("↩ cancelled") + "\n")
	}

	return sb.String()
}

// renderStreamingText keeps live CJK text on the same Unicode line boundaries
// as settled paragraphs. Expand tabs before measuring their display width.
func renderStreamingText(content string, width int) string {
	return wrapStreamingText(content, width, hasParagraphCJK(content))
}

// wrapStreamingText uses paragraph line breaking when unicodeWrap is set.
func wrapStreamingText(content string, width int, unicodeWrap bool) string {
	style := lipgloss.NewStyle()
	if unicodeWrap {
		content = wrapParagraph(style.Render(content), width)
	}
	return style.Width(width).Render(content)
}

// formatAssistantContent formats the assistant message content based on streaming state.
func formatAssistantContent(params AssistantParams) string {
	if params.streamsPlainText() {
		if params.Content == "" {
			if params.hideInlineWait {
				// The independent inference status already owns the placeholder.
				return ""
			}
			// Nothing new to draw (the gap right after a block commits): a lone
			// space keeps the row, so the tail does not jump between blocks.
			return " "
		}
		// Plain-wrap the streaming tail so its \n-line count matches the height
		// calc; reserve streamWrapReserve cols (gutter + last-column slack).
		wrapWidth := max(params.Width-streamWrapReserve, minWrapWidth)
		// The full text picks the line breaking, so a cut cannot reflow the
		// rows that stay visible.
		tail, _ := params.streamTail()
		return wrapStreamingText(tail, wrapWidth, hasParagraphCJK(params.Content))
	}

	if params.Content == "" {
		return ""
	}

	if params.MDRenderer != nil {
		return renderMarkdownContent(params.MDRenderer, params.Content)
	}

	return params.Content
}

// renderMarkdownContent renders content through the markdown renderer, dropping
// glamour's full-width blank margin lines so blocks don't accrue extra vertical
// gaps (especially when committed to scrollback block-by-block while streaming).
func renderMarkdownContent(mdRenderer *MDRenderer, content string) string {
	rendered, err := mdRenderer.Render(content)
	if err != nil {
		return content
	}
	return trimStyledBlankLines(rendered)
}

// waitingRow is the live "✦ On it · 12s" row, held at the foot of the
// message until the reply's first text, even while reasoning streams above
// it. The breathing star marks UI liveness, not model progress.
func (p AssistantParams) waitingRow() string {
	if p.hideInlineWait || !p.StreamActive || !p.IsLast || p.Content != "" || p.BulletEmitted || len(p.ToolCalls) > 0 {
		return ""
	}
	if p.DockedModalActive {
		return ""
	}
	return renderModelWait(p.Frame, p.Width, p.WaitStartedAt, p.WaitStartedAt, "")
}

const quietModelWaitAfter = 30 * time.Second

func modelWaitQuiet(startedAt, lastDataAt time.Time) bool {
	if lastDataAt.IsZero() {
		lastDataAt = startedAt
	}
	return !lastDataAt.IsZero() && time.Since(lastDataAt) >= quietModelWaitAfter
}

// The breathing mark is UI liveness, not proof of model progress. Explain a
// quiet connection only after real model data has stopped arriving.
func renderModelWait(frame, width int, startedAt, lastDataAt time.Time, label string) string {
	if label == "" && modelWaitQuiet(startedAt, lastDataAt) {
		label = "Waiting for model"
	}
	if label == "" {
		label = "On it"
	}
	if elapsed := formatElapsedTime(startedAt); elapsed != "" {
		if label != "" {
			label += " · "
		}
		label += elapsed
	}
	row := widgets.LiveStar(frame)
	if label != "" {
		row += ThinkingStyle.Render(" " + label)
	}
	if width > 0 {
		row = widgets.TruncateText(row, width)
	}
	return row
}

// Failure notice text is persisted. Keep its formatters and legacy text
// recognition together so wording cannot drift between creation and rendering.
const (
	failedTurnNoticePrefix      = "Turn failed; output is incomplete: "
	failedInferenceNoticePrefix = "Inference attempt "
	failedInferenceNoticeMarker = " failed:"
)

// FailedTurnNotice distinguishes a stopped, unfinished turn from a completed
// assistant reply, including when a partial reply has already reached history.
func FailedTurnNotice(err error) string {
	return failedTurnNoticePrefix + err.Error()
}

func isFailureNotice(content string) bool {
	return strings.HasPrefix(content, failedTurnNoticePrefix) ||
		strings.HasPrefix(content, failedInferenceNoticePrefix) && strings.Contains(content, failedInferenceNoticeMarker)
}

// RenderSystemMessage renders a system/notice core.
func RenderSystemMessage(content string) string {
	style := systemMsgStyle
	if isFailureNotice(content) {
		style = style.Foreground(widgets.CurrentTheme.Error)
	}
	return style.Render(content) + "\n"
}

// sideNoticePrefix marks a notice holding a /btw exchange,
// "/btw <question>\n\n<answer>". The text is the whole record, so a resumed
// session draws it the same way.
const sideNoticePrefix = "/btw "

// SideNotice is the notice text recording one /btw exchange.
func SideNotice(question, answer string) string {
	return sideNoticePrefix + question + "\n\n" + answer
}

// recapNoticePrefix marks a notice holding a recap, "/recap <facts>\n\n<body>".
// The text is the whole record, so a resumed session draws it the same way.
const recapNoticePrefix = "/recap "

// RecapNotice is the notice text recording one recap: facts San measured
// itself, and the lines the model wrote.
func RecapNotice(facts, body string) string {
	return recapNoticePrefix + facts + "\n\n" + body
}

// RenderRecap renders a recap dim and its body italic, an aside to the
// conversation. While generating it shows only its progress mark; afterward
// the same static mark leads the body, with measured facts below.
func RenderRecap(mark, facts, body string, width int) string {
	out := mark + "\n"
	if body != "" {
		prefix := mark + " "
		out = renderGutteredProse(prefix, strings.Repeat(" ", lipgloss.Width(prefix)), sideMarkStyle.Italic(true), body, width)
	}
	if facts != "" {
		for line := range strings.SplitSeq(facts, "\n") {
			out += renderGutteredLine(continuationGutter, continuationGutter, sideMarkStyle, line, width)
		}
	}
	return out
}

// RenderSideAnswer keeps the /btw answer visually separate from the main turn.
func RenderSideAnswer(question, answer string, width int, md *MDRenderer) string {
	if md != nil {
		answer = renderMarkdownContent(md, answer)
	}
	return renderSideExchange("○", question, answer, width)
}

// RenderSidePending animates the question marker without a separate status row.
func RenderSidePending(question string, frame, width int) string {
	circle := "○"
	if frame%2 != 0 {
		circle = "●"
	}
	return renderSideExchange(circle, question, "", width)
}

func renderSideExchange(circle, question, body string, width int) string {
	mark := sideMarkStyle.Render(circle + " btw · ")
	indent := strings.Repeat(" ", lipgloss.Width(mark))
	var out strings.Builder
	// Leave the last terminal column free for scrollback resizing.
	out.WriteString(renderGutteredProse(mark, indent, bulletStyle, question, max(1, width-1)))
	if body = strings.TrimRight(body, "\n"); body != "" {
		body = xansi.Hardwrap(body, max(1, width-3), true)
		for line := range strings.SplitSeq(body, "\n") {
			if strings.TrimSpace(xansi.Strip(line)) != "" {
				out.WriteString("  ")
				out.WriteString(line)
			}
			out.WriteByte('\n')
		}
	}
	return out.String()
}

// RenderAgentNotice renders an unstructured notice without guessing its outcome.
func RenderAgentNotice(content string, width int, colors map[string]int) string {
	// Older textual notices may carry a group sender and a delivery note.
	if rest, ok := strings.CutPrefix(content, "From @"); ok {
		name, subject, _ := strings.Cut(rest, ": ")
		name, note, found := strings.Cut(name, " · ")
		if !found {
			if i := strings.LastIndex(subject, " · "); i >= 0 {
				subject, note = subject[:i], subject[i+len(" · "):]
			}
		}
		if name != "" && !strings.Contains(name, " ") {
			return renderMemberLine("●", "From", name, subject, width, colors, note) + "\n"
		}
	}
	content = strings.Join(strings.Fields(content), " ")
	line := agentNoticeStyle.Render("●") + toolCallStyle.Render(" "+content)
	return widgets.TruncateText(line, max(1, width)) + "\n"
}

const autoApprovedLabel = "auto-approved"

// renderDecision renders the judge outcome as a one-line annotation
// between a tool call and its result: a "↳" arrow plus the decision — green
// "auto-approved" when the judge let it through, amber "escalated" when it
// handed the call back to the user — and the judge's (few-word) reason dimmed
// after it. Returns "" when the call was not judged. The "  ↳" indent aligns the
// arrow with the "⎿" result trailer on the line below.
func renderDecision(v *core.JudgeDecision) string {
	if v == nil {
		return ""
	}
	label, style := "escalated", decisionEscalatedStyle
	if v.Approved {
		label, style = autoApprovedLabel, decisionApprovedStyle
	}
	line := style.Render("  ↳ " + label)
	if v.Reason != "" {
		line += toolResultStyle.Render(" · " + v.Reason)
	}
	return line + "\n"
}

// ToolCallsParams holds the parameters for rendering tool calls.
type ToolCallsParams struct {
	AutoMemoryStore   system.MemoryStore
	ToolCalls         []core.ToolCall
	ToolCallsExpanded bool
	ResultMap         map[string]ToolResultData
	ParallelMode      bool
	// DockedModalActive marks the frames where a Question / Approval modal
	// owns the screen; the call it is asking about holds still until answered.
	DockedModalActive bool
	TaskActivity      map[int][]string
	PendingCalls      []core.ToolCall
	CurrentIdx        int
	// ToolStartedAt maps a running tool call's ID to when it began executing,
	// for the live elapsed timer on its row. Only in-flight calls appear.
	ToolStartedAt map[string]time.Time
	// ToolProgress maps a running command's ID to its latest progress.
	ToolProgress map[string]ToolProgress
	// BashPreviewLines is how many last output lines a shell row shows.
	BashPreviewLines int
	// AgentPreviewLines bounds the Agent activity and result preview.
	AgentPreviewLines int
	// AwaitingApprovalID is the call parked on a permission prompt: announced,
	// but not allowed to run yet.
	AwaitingApprovalID string
	ModelName          string
	InputTokens        int
	OutputTokens       int
	Frame              int
	AgentColors        map[string]string
	AgentIdentities    map[string]AgentDisplay
	MemberColors       map[string]int
	SpinnerView        string
	TaskOwnerMap       map[string]string
	MDRenderer         *MDRenderer
	Width              int
	// CompactAgentLabel reserves one row for identity in height-bounded worker views.
	CompactAgentLabel bool
	Interactive       bool
	allowToolGap      func() bool
}

// expandHints reports whether "(ctrl+o to expand)" affordances belong on this
// pass. They ride the live tail only, and not while a docked modal owns the
// keyboard: routeKeypress hands every key to the active overlay, so ctrl+o
// reaches the modal (where it toggles a preview, or nothing) and never the row
// offering the hint.
func (p ToolCallsParams) expandHints() bool {
	return p.Interactive && !p.DockedModalActive
}

// awaitsApproval reports whether this call is the one a permission prompt is
// asking about — started on paper, but not allowed to run yet.
func (p ToolCallsParams) awaitsApproval(toolCallID string) bool {
	return p.AwaitingApprovalID != "" && p.AwaitingApprovalID == toolCallID
}

// modalNamesNoCall reports whether a docked modal owns the screen without
// naming the call it is parked on: a Question or a secret prompt, which stop a
// call just as a permission request does but have no ID to hand over, or a
// permission request that somehow arrived without one. Nothing here can tell
// which in-flight row the user is deciding about, so every row falls back to
// the blunt freeze — a row that stalls for the length of the answer beats a row
// claiming a call is running when it is parked on the user (#440).
func (p ToolCallsParams) modalNamesNoCall() bool {
	return p.DockedModalActive && p.AwaitingApprovalID == ""
}

// parkedOnUser reports whether this row is waiting on an answer rather than
// doing work, so its glyph must hold instead of animating. runningRowDetail
// takes the two cases apart rather than calling this, because only a named
// call can say what it is waiting for.
func (p ToolCallsParams) parkedOnUser(toolCallID string) bool {
	return p.awaitsApproval(toolCallID) || p.modalNamesNoCall()
}

func (p ToolCallsParams) agentExecuting(tc core.ToolCall) bool {
	started, ok := p.ToolStartedAt[tc.ID]
	if !ok || started.IsZero() {
		return false
	}
	for i, pending := range p.PendingCalls {
		if pending.ID == tc.ID {
			return p.ParallelMode || i == p.CurrentIdx
		}
	}
	return false
}

// ToolResultData holds the data needed to render a tool result inline.
type ToolResultData struct {
	ToolName    string
	Content     string
	IsError     bool
	Interactive bool
	Expanded    bool
	ToolInput   string
	Width       int
	// BashPreviewLines is how many lines a finished shell result may show unfolded.
	BashPreviewLines int
	// AgentPreviewLines bounds the Agent activity and result preview.
	AgentPreviewLines int
	Details           any
	// CollapseDiff hides file-change bodies in transient viewers; immutable scrollback keeps them.
	CollapseDiff bool
	// Nested indicates this result is rendering immediately below its tool call.
	// Nested results show a terminal state without repeating the tool name.
	Nested bool
	// Decision is the judge decision for this call (nil if it was not
	// judged), drawn as a colored line between the call and its result.
	Decision *core.JudgeDecision
	// statusInHeading suppresses an already-rendered status, not result content.
	statusInHeading bool
}

// RenderToolCalls renders the tool calls section of an assistant core.
func RenderToolCalls(params ToolCallsParams) string {
	var sb strings.Builder
	var needsSeparator bool
	for _, tc := range params.ToolCalls {
		var block strings.Builder
		renderToolCall(&block, tc, params)
		if block.Len() == 0 {
			continue
		}
		if needsSeparator && (params.allowToolGap == nil || params.allowToolGap()) {
			sb.WriteByte('\n')
		}
		text := block.String()
		sb.WriteString(text)
		needsSeparator = !strings.HasSuffix(text, "\n\n")
	}
	if params.Width > 0 {
		// Keep command and parameter spaces intact.
		return xansi.Hardwrap(sb.String(), params.Width, true)
	}
	return sb.String()
}

func renderToolCall(sb *strings.Builder, tc core.ToolCall, params ToolCallsParams) {
	// Reads stay beside the call that used the memory. Other bookkeeping
	// stays quiet until the turn's change summary.
	if op, ok := parseMemoryOp(params.AutoMemoryStore, tc.Name, tc.Input); ok && !params.ToolCallsExpanded && !params.ResultMap[tc.ID].IsError {
		if op.verb == "Read" && !op.index {
			sb.WriteString(renderMemoryRead(tc, op, params))
		}
		return
	}
	switch tc.Name {
	case tool.ToolTaskCreate, tool.ToolTaskUpdate:
		return
	case tool.ToolTaskGet:
		// A bare TaskGet (no taskId) lists every task; that overview is
		// already shown in the tracker panel, so skip the row as the old
		// silent TaskList did. A single-task lookup still renders below.
		if taskGetIsList(tc.Input) {
			return
		}
	}
	resultData, hasResult := params.ResultMap[tc.ID]
	resultNote := ""
	if hasResult && !params.ToolCallsExpanded && !tool.IsAgentToolName(tc.Name) {
		if row, ok := settledToolHeading(tc, resultData, params.Width); ok {
			sb.WriteString(row)
			if tc.Name != tool.ToolEdit && tc.Name != tool.ToolWrite {
				return
			}
			resultData.statusInHeading = true
		}
	}
	if resultData.statusInHeading {
		// The file-change heading is already written; keep its diff below.
	} else if message := parseSendMessage(tc); message.to != "" {
		expanded := params.ToolCallsExpanded || resultData.Expanded
		status, timing := sendMessageReceipt(resultData)
		var notes []string
		if hasResult && !expanded && resultData.Decision == nil && status != "" {
			notes = []string{status, timing}
		}
		sb.WriteString(message.render(params, timing != "", notes...))
		if len(notes) > 0 {
			return
		}
		if expanded {
			sb.WriteString(message.renderInput(params.Width))
			resultData.Expanded = true
		}
	} else if tool.IsAgentToolName(tc.Name) {
		agent := parseAgentInput(tc.Input)
		heading := agent
		color := agentColor(configuredAgentColor(agent, params.AgentColors))
		identity, identified := params.AgentIdentities[tc.ID]
		if identified {
			heading.Description = agentDescription(identity.Name, heading.Description)
			if agent.Description != "" {
				heading.Prompt = ""
			} else {
				heading.Prompt = agentDescription(identity.Name, heading.Prompt)
			}
			heading.Name = AgentDisplayName(identity, params.AgentIdentities)
			color = agentIdentityColor(identity, params.AgentColors)
		}
		taskID := ""
		if hasResult && tc.Name == tool.ToolAgent {
			taskID = backgroundAgentTaskID(resultData)
			if taskID != "" && !identified {
				color = backgroundIdentityColor(taskID)
			}
		}
		label := formatAgentLabel(heading)
		rowWidth := params.Width
		detail := ""
		if tc.Name != tool.ToolSendMessage {
			if taskID != "" {
				name, _, _ := strings.Cut(label, ": ")
				detail = backgroundLaunchDetail(name, resultData, params)
				resultData.statusInHeading = detail != ""
			} else if details, ok := resultData.Details.(toolresult.AgentDetails); hasResult && ok && details.TaskID == "" &&
				!params.ToolCallsExpanded && !resultData.Expanded && resultData.Decision == nil {
				name, _, _ := strings.Cut(label, ": ")
				status, reason, style := compactAgentStatus(resultData, details)
				detail, resultNote = toolStatusDetail(name, status, compactFailureReason(reason, rowWidth), style, rowWidth)
				resultData.statusInHeading = detail != ""
			} else if !hasResult && params.agentExecuting(tc) && !params.parkedOnUser(tc.ID) {
				detail = runningRowDetail(tc, params)
				if rowWidth > 0 && lipgloss.Width(detail) > max(0, rowWidth-lipgloss.Width("● Agent")) {
					detail = ""
				}
			}
			rowWidth = toolHeadingWidth(rowWidth, detail)
		}
		if (params.CompactAgentLabel || hasResult && !params.ToolCallsExpanded) && rowWidth > 0 {
			label = widgets.TruncateText(label, max(1, rowWidth-widgets.ToolIconWidth))
		}
		if hasResult {
			sb.WriteString(appendRowDetail(renderAgentHeading(label, rowWidth, "●", color)+"\n", detail))
		} else {
			// The live dot breathes off the frame counter; on the call a
			// permission prompt is asking about that would advertise a
			// subagent as working before it was allowed to spawn.
			icon := "●"
			if params.agentExecuting(tc) && !params.parkedOnUser(tc.ID) {
				if identified {
					icon = lipgloss.NewStyle().Foreground(color).Faint(params.Frame%6 < 2).Render("●")
				} else {
					icon = widgets.LiveDot(params.Frame)
				}
			}
			sb.WriteString(appendRowDetail(renderAgentHeading(label, rowWidth, icon, color)+"\n", detail))
		}
		if params.ToolCallsExpanded && !hasResult && tc.Name != tool.ToolSendMessage {
			sb.WriteString(formatAgentDefinition(agent, params.Width))
		}
	} else if tc.Name == tool.ToolAskUserQuestion {
		sb.WriteString(renderAskUserCall(tc.Input, toolCallIcon(tc, params), params.Width))
	} else if result, ok := resultData.Details.(toolresult.BashDetails); tool.IsShellTool(tc.Name) && ok && result.TaskID != "" {
		name := shellCallTitle(tc, params)
		detail := backgroundLaunchDetail(name, resultData, params)
		sb.WriteString(renderBackgroundShellCall(name, tc.Input, result.TaskID, params.Width, detail))
		resultData.statusInHeading = detail != ""
	} else if params.ToolCallsExpanded && tool.IsShellTool(tc.Name) {
		command, description := extractBashCommand(tc.Input)
		sb.WriteString(renderShellCommandBlock(toolCallStyle, shellCallTitle(tc, params), command, description, params.Width, toolCallIcon(tc, params), ""))
	} else if params.ToolCallsExpanded || resultData.Expanded && hasCompactReceipt(tc.Name) {
		toolLine := renderToolLine(widgets.ToolDisplayName(tc.Name), params.Width)
		sb.WriteString(toolLine + "\n")
		var p map[string]any
		if err := json.Unmarshal([]byte(tc.Input), &p); err == nil {
			indent := strings.Repeat(" ", toolResultExpandedStyle.GetPaddingLeft())
			style := toolResultExpandedStyle.PaddingLeft(0)
			for k, v := range p {
				if s, ok := v.(string); ok {
					prefix := indent + k + ": "
					if len(s) > 80 || params.Width > 0 && lipgloss.Width(prefix) >= params.Width {
						sb.WriteString(renderGutteredLine(indent, indent, style, k+":", params.Width))
						sb.WriteString(renderGutteredLine(indent, indent, style, s, params.Width))
					} else {
						continuation := strings.Repeat(" ", lipgloss.Width(prefix))
						sb.WriteString(renderGutteredLine(prefix, continuation, style, s, params.Width))
					}
				}
			}
		}
	} else {
		icon := toolCallIcon(tc, params)
		detail := runningRowDetail(tc, params)
		rowWidth := params.Width
		if rowWidth > 0 {
			name := tc.Name
			if tool.IsShellTool(tc.Name) {
				name = shellCallTitle(tc, params)
			}
			detail = xansi.Truncate(detail, max(0, rowWidth-lipgloss.Width("● "+name)), "")
			rowWidth = max(1, rowWidth-lipgloss.Width(detail))
		}
		var row string
		if tc.Name == tool.ToolTaskGet && params.TaskOwnerMap != nil {
			args := extractTaskGetDisplay(tc.Input, params.TaskOwnerMap)
			row = renderToolLineWithIcon(fmt.Sprintf("%s(%s)", tc.Name, args), rowWidth, icon) + "\n"
		} else if tool.IsShellTool(tc.Name) {
			row = renderShellToolCall(shellCallTitle(tc, params), tc.Input, params.Width, icon, detail)
			detail = ""
		} else if hasCompactReceipt(tc.Name) {
			row = renderCompactToolRow(compactToolLabel(tc), detail, params.Width, icon)
			detail = ""
		} else {
			args := extractToolArgs(tc.Input)
			row = renderToolLineWithIcon(fmt.Sprintf("%s(%s)", widgets.ToolDisplayName(tc.Name), args), rowWidth, icon) + "\n"
		}
		sb.WriteString(appendRowDetail(row, detail))
		if _, done := params.ResultMap[tc.ID]; !done && tool.IsShellTool(tc.Name) {
			progress := params.ToolProgress[tc.ID]
			sb.WriteString(renderOutputPreview(progress.Tail, params.BashPreviewLines, params.Width,
				toolresult.BashDetails{LineCount: progress.LineCount, TailTruncated: progress.TailTruncated}, false))
		}
	}

	if hasResult {
		resultData.ToolInput = tc.Input
		resultData.Interactive = params.expandHints()
		resultData.Width = params.Width
		resultData.BashPreviewLines = params.BashPreviewLines
		resultData.AgentPreviewLines = params.AgentPreviewLines
		resultData.Nested = true
		// Decision sits between the call and its result, mirroring the
		// order things happened: judged → ran → produced this output.
		sb.WriteString(renderDecision(resultData.Decision))
		sb.WriteString(renderAgentLocalBody(resultNote, params.Width))
		sb.WriteString(RenderToolResultInline(resultData, params.MDRenderer))
	} else if tool.IsAgentToolName(tc.Name) && tc.Name != tool.ToolSendMessage { // a message runs no agent
		if params.awaitsApproval(tc.ID) {
			sb.WriteString(renderAgentLocalBody("Waiting for approval", params.Width))
		} else if !params.agentExecuting(tc) {
			sb.WriteString(renderAgentLocalBody("Pending", params.Width))
		} else {
			sb.WriteString(renderAgentActivityInline(tc, params.PendingCalls, params.TaskActivity, params.ToolCallsExpanded, params.Width, params.AgentPreviewLines))
		}
	}
}

// Prefer execution metadata. Only live queued calls can use the configured
// interpreter; old records without metadata keep their original tool name.
func shellCallTitle(tc core.ToolCall, params ToolCallsParams) string {
	if details, ok := params.ResultMap[tc.ID].Details.(toolresult.BashDetails); ok && details.ShellLabel != "" {
		return details.ShellLabel
	}
	if _, done := params.ResultMap[tc.ID]; !done {
		if label := params.ToolProgress[tc.ID].ShellLabel; label != "" {
			return label
		}
		if tc.ID != "" && slices.ContainsFunc(params.PendingCalls, func(pending core.ToolCall) bool {
			return pending.ID == tc.ID && pending.Name == tc.Name
		}) {
			for _, shell := range proc.Shells() {
				if label := shell.Label(); shell.Kind.ToolName() == tc.Name && label != "" {
					return label
				}
			}
		}
	}
	return tc.Name
}

// toolCallIcon picks a call's row glyph: the live dot while it is in flight, a
// static bullet once it has a result or is not the call being executed.
//
// The call a permission prompt is asking about holds a static bullet until it
// is allowed to run. A modal that names no call freezes every row — see
// modalNamesNoCall.
func toolCallIcon(tc core.ToolCall, params ToolCallsParams) string {
	if _, done := params.ResultMap[tc.ID]; done {
		return "●"
	}
	if params.parkedOnUser(tc.ID) {
		return "●"
	}

	idx := -1
	for i, pending := range params.PendingCalls {
		if pending.ID == tc.ID {
			idx = i
			break
		}
	}
	if idx == -1 {
		return "●"
	}

	// In parallel mode every in-flight call breathes; sequentially, only the
	// current call does.
	if params.ParallelMode || idx == params.CurrentIdx {
		return params.SpinnerView
	}

	return "●"
}

// runningRowDetail returns a dim " · 12s · 1.2k lines" suffix for a tool call
// that is still executing and has run at least a second — long enough to be
// worth telling the user it is alive, how long it has taken, and (for a command
// producing output) that output is flowing rather than hung. A call that has
// finished (its result is in) or has not started (no start stamp) gets "".
// The stamp map only holds in-flight calls, so membership already gates this:
// a not-yet-current sequential call has no entry and shows nothing.
//
// The call a permission prompt is asking about says so instead of counting: its
// start stamp predates the prompt, so an elapsed timer there would be measuring
// the user's own deliberation. A row frozen by modalNamesNoCall drops the
// detail instead — it is just as parked, but claiming to wait for an approval
// would name one nobody asked for.
func runningRowDetail(tc core.ToolCall, params ToolCallsParams) string {
	if _, done := params.ResultMap[tc.ID]; done {
		return ""
	}
	if params.awaitsApproval(tc.ID) {
		return toolResultStyle.Render(" · waiting for approval")
	}
	if params.modalNamesNoCall() {
		return ""
	}
	started, ok := params.ToolStartedAt[tc.ID]
	if !ok {
		return ""
	}
	elapsed := formatElapsedTime(started)
	if elapsed == "" {
		return ""
	}
	detail := " · " + elapsed
	if counter := params.ToolProgress[tc.ID].Counter; counter != "" {
		detail += " · " + counter
	}
	return toolResultStyle.Render(detail)
}

// appendRowDetail splices a trailing detail (an already-styled elapsed timer)
// into the first line of an already-rendered tool row, right before its
// newline — so a multi-line Bash block carries the timer on its header, not
// buried beside the command. Newlines never sit inside an ANSI escape, so
// slicing at the first one is safe.
func appendRowDetail(row, detail string) string {
	if detail == "" {
		return row
	}
	if nl := strings.IndexByte(row, '\n'); nl != -1 {
		return row[:nl] + detail + row[nl:]
	}
	return row + detail
}
