package chat

import (
	"fmt"
	"strings"
	"time"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// WaitIndicator renders San's iconic calm breathing star (widgets.LiveStar)
// with the foreground status label ("On it", "Thinking", "Compacting…")
// and live elapsed time right above the composer's top separator, sharing the
// row with optional right-aligned collapsed task history hints (e.g. "1 failed · /tasks").
type WaitIndicator struct {
	tui.Cache
	active            bool
	label             string
	startedAt         time.Time
	frame             int
	now               func() time.Time
	historyHint       string
	updateNotice      string
	visibilityContext func(term.Size) (trackerVisible, queueVisible bool)
}

func NewWaitIndicator() *WaitIndicator { return &WaitIndicator{} }

func (w *WaitIndicator) currentTime() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// WaitQuietAfter is the elapsed wait before a routine "On it" indicator
// escalates to "Thinking".
const WaitQuietAfter = 4 * time.Second

func (w *WaitIndicator) Active() bool { return w.active }

// SetHistoryHint sets the right-aligned collapsed task history summary shown
// when the task tracker itself is collapsed.
func (w *WaitIndicator) SetHistoryHint(hint string) {
	if w.historyHint == hint {
		return
	}
	w.historyHint = hint
	w.Invalidate()
}

// SetUpdateNotice sets the right-aligned installed update banner shown on the
// footer status row (e.g. "v1.2.3 installed · Restart to update").
func (w *WaitIndicator) SetUpdateNotice(notice string) {
	if w.updateNotice == notice {
		return
	}
	w.updateNotice = notice
	w.Invalidate()
}

// SetVisibilityContext wires layout predicates so Render knows whether the
// left wait status is currently suppressed while still rendering right-aligned hints.
func (w *WaitIndicator) SetVisibilityContext(fn func(term.Size) (trackerVisible, queueVisible bool)) {
	w.visibilityContext = fn
}

// Visible reports whether the footer status row should be shown above the
// composer given whether the task tracker or queued-prompt preview is visible.
func (w *WaitIndicator) Visible(trackerVisible, queueVisible bool) bool {
	if w.waitVisible(trackerVisible, queueVisible) {
		return true
	}
	return (!trackerVisible && w.historyHint != "") || w.updateNotice != ""
}

// waitVisible applies tuilegacy's foreground wait priority rules:
//   - Explicit status labels ("Retrying…", "Compacting…", "Drafting command…") stay visible.
//   - Routine "On it" (< WaitQuietAfter) yields to either tasks or queued prompts.
//   - Quiet "Thinking" (>= WaitQuietAfter) yields to the task tracker, but shows
//     when only a queued prompt is visible.
func (w *WaitIndicator) waitVisible(trackerVisible, queueVisible bool) bool {
	if !w.active {
		return false
	}
	if w.label != "" {
		return true
	}
	if trackerVisible {
		return false
	}
	if queueVisible && !w.isQuiet(w.currentTime()) {
		return false
	}
	return true
}

func (w *WaitIndicator) isQuiet(now time.Time) bool {
	return !w.startedAt.IsZero() && now.Sub(w.startedAt) >= WaitQuietAfter
}

func (w *WaitIndicator) Start(label string) {
	if !w.active {
		w.startedAt = w.currentTime()
		w.frame = 0
	}
	w.active = true
	w.label = label
	w.Invalidate()
}

func (w *WaitIndicator) SetLabel(label string) {
	if w.label == label {
		return
	}
	w.label = label
	w.Invalidate()
}

func (w *WaitIndicator) Stop() {
	if !w.active {
		return
	}
	w.active = false
	w.label = ""
	w.startedAt = time.Time{}
	w.Invalidate()
}

func (w *WaitIndicator) Tick() {
	if !w.active {
		return
	}
	w.frame++
	w.Invalidate()
}

// TickClock refreshes the sub-second elapsed timer without speeding up the
// breathing star frame.
func (w *WaitIndicator) TickClock() {
	if !w.active {
		return
	}
	w.Invalidate()
}

func (w *WaitIndicator) Render(ctx tui.RenderContext, width int) tui.Lines {
	return w.Cache.Render(ctx, width, func(cols int) []string {
		trackerVis, queueVis := false, false
		if w.visibilityContext != nil {
			trackerVis, queueVis = w.visibilityContext(ctx.Viewport)
		}
		showWait := w.waitVisible(trackerVis, queueVis)
		showHistory := !trackerVis && w.historyHint != ""
		showUpdate := w.updateNotice != ""
		if !showWait && !showHistory && !showUpdate {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)

		avail := max(1, cols-1)
		left := ""
		if showWait {
			now := w.currentTime()
			var elapsed time.Duration
			if !w.startedAt.IsZero() {
				elapsed = now.Sub(w.startedAt)
			}

			label := w.label
			if label == "" {
				if w.isQuiet(now) {
					label = "Thinking"
				} else {
					label = "On it"
				}
			}
			if formatted := formatWaitElapsed(elapsed); formatted != "" {
				label += " · " + formatted
			}
			row := widgets.LiveStar(w.frame) + " " + th.Fg(th.Muted, label)
			left = ansi.Truncate(row, avail, "…")
		}
		if !showHistory && !showUpdate {
			return []string{left}
		}

		leftW := ansi.Width(left)
		hintBudget := avail - leftW
		if left != "" {
			hintBudget -= 3 // footerStatusGap matching tuilegacy
		}
		var rightParts []string
		// Prioritize the installed-update prompt ("Restart to update") over
		// collapsed task history on narrow viewports, matching tuilegacy.
		if showUpdate {
			const cta = "Restart to update"
			if prefix, ok := strings.CutSuffix(w.updateNotice, cta); ok && prefix != "" {
				full := th.Fg(th.Muted, prefix) + th.Fg(th.Success, cta)
				if hintBudget >= ansi.Width(full) {
					rightParts = append(rightParts, full)
					hintBudget -= ansi.Width(full) + 3
				} else if hintBudget >= ansi.Width(cta) {
					rightParts = append(rightParts, th.Fg(th.Success, cta))
					hintBudget -= ansi.Width(cta) + 3
				}
			} else if hintBudget >= ansi.Width(w.updateNotice) {
				rightParts = append(rightParts, th.Fg(th.Success, w.updateNotice))
				hintBudget -= ansi.Width(w.updateNotice) + 3
			}
		}
		if showHistory && hintBudget > 0 {
			if h := oldchat.RenderTaskHistoryHint(w.historyHint, hintBudget); h != "" {
				rightParts = append(rightParts, h)
			}
		}
		right := strings.Join(rightParts, "   ")
		if right == "" {
			if left == "" {
				return []string{}
			}
			return []string{left}
		}
		pad := max(0, avail-leftW-ansi.Width(right))
		return []string{left + strings.Repeat(" ", pad) + right}
	})
}

func formatWaitElapsed(d time.Duration) string {
	if d < 10*time.Millisecond {
		return ""
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		tenths := int(d / (100 * time.Millisecond))
		return fmt.Sprintf("%d.%ds", tenths/10, tenths%10)
	}
	minutes := int(d / time.Minute)
	seconds := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm %ds", minutes, seconds)
}

// FormatToolProgressLabel maps an internal tool protocol name into a calm,
// concise status phrase for WaitIndicator while tool arguments are streaming.
func FormatToolProgressLabel(toolName string) string {
	switch toolName {
	case tool.ToolBash, tool.ToolPowerShell:
		return "Drafting command…"
	case tool.ToolAgent:
		return "Delegating…"
	case tool.ToolAgentStop:
		return "Stopping agent…"
	case tool.ToolSendMessage:
		return "Messaging…"
	case tool.ToolRead:
		return "Reading…"
	case tool.ToolEdit:
		return "Editing…"
	case tool.ToolWrite:
		return "Writing…"
	case tool.ToolWebSearch:
		return "Searching…"
	case tool.ToolWebFetch:
		return "Fetching…"
	case tool.ToolAskUserQuestion:
		return "Drafting question…"
	case tool.ToolSkill:
		return "Loading skill…"
	case tool.ToolCron:
		return "Scheduling…"
	}
	if rest, ok := strings.CutPrefix(toolName, "mcp__"); ok {
		if server, _, ok := strings.Cut(rest, "__"); ok && server != "" {
			return fmt.Sprintf("Calling %s…", server)
		}
		return "Calling MCP…"
	}
	return "Working…"
}
