package chat

import (
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// WaitIndicator renders San's iconic calm breathing star (LiveStar)
// with the foreground status label ("On it", "Thinking", "Compacting…")
// and live elapsed time right above the composer's top separator, sharing the
// row with optional right-aligned collapsed task history hints (e.g. "1 failed · /tasks").
type WaitIndicator struct {
	tui.Node
	active            bool
	label             string
	model             string // subtle dim model name shown during routine On it / Thinking in Auto mode
	detail            string // optional streaming progress detail (e.g. "2.4 KB")
	startedAt         time.Time
	lastElapsedText   string
	lastQuiet         bool
	frame             int
	now               func() time.Time
	historyHint       string
	updateNotice      string
	onChange          func()
	visibilityContext func(term.Size) (trackerVisible, queueVisible bool)
	hasVisSnapshot    bool
	lastTrackerVis    bool
	lastQueueVis      bool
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

func (w *WaitIndicator) Active() bool           { return w.active }
func (w *WaitIndicator) Label() string          { return w.label }
func (w *WaitIndicator) HasExplicitLabel() bool { return w.active && w.label != "" }
func (w *WaitIndicator) HasUpdateNotice() bool  { return w.updateNotice != "" }

// SetOnChange registers a callback invoked whenever wait state mutates so a
// parent Tracker displaying the inline wait status stays live in sync.
func (w *WaitIndicator) SetOnChange(fn func()) { w.onChange = fn }

// SetModel sets an optional dim model hint rendered beside routine "On it" /
// "Thinking" waits (e.g. in Auto mode). Explicit labels omit it.
func (w *WaitIndicator) SetModel(model string) {
	model = strings.TrimSpace(model)
	if w.model == model {
		return
	}
	w.model = model
	if w.active && w.label == "" {
		w.invalidateWait()
	}
}

func (w *WaitIndicator) invalidateWait() {
	w.Changed()
	if w.onChange != nil {
		w.onChange()
	}
}

// InlineStatus renders the active explicit phase label (e.g. "✦ Drafting command… · 1.5s")
// for flush-right embedding into the Tracker's "≣ Tasks" header row, preventing
// the wait line and task list from stacking awkwardly on top of each other.
func (w *WaitIndicator) InlineStatus(th *theme.Theme, maxWidth int) string {
	if !w.active || w.label == "" || maxWidth <= 0 {
		return ""
	}
	now := w.currentTime()
	var elapsed time.Duration
	if !w.startedAt.IsZero() {
		elapsed = now.Sub(w.startedAt)
	}
	label := w.label
	if w.detail != "" {
		label += " · " + w.detail
	}
	formatted := formatWaitElapsed(elapsed)
	w.lastElapsedText = formatted
	if formatted != "" {
		label += " · " + formatted
	}
	return ansi.Truncate(LiveStar(th, w.frame)+" "+th.Fg(th.Muted, label), maxWidth, "…")
}

// SetHistoryHint sets the right-aligned collapsed task history summary shown
// when the task tracker itself is collapsed.
func (w *WaitIndicator) SetHistoryHint(hint string) {
	if w.historyHint == hint {
		return
	}
	w.historyHint = hint
	w.Changed()
}

// SetUpdateNotice sets the right-aligned installed update banner shown on the
// footer status row (e.g. "v1.2.3 installed · Restart to update").
func (w *WaitIndicator) SetUpdateNotice(notice string) {
	if w.updateNotice == notice {
		return
	}
	w.updateNotice = notice
	w.Changed()
}

// SetVisibilityContext wires layout predicates so Render knows whether the
// left wait status is currently suppressed while still rendering right-aligned hints.
func (w *WaitIndicator) SetVisibilityContext(fn func(term.Size) (trackerVisible, queueVisible bool)) {
	w.visibilityContext = fn
	w.hasVisSnapshot = false
	w.Changed()
}

// Visible reports whether the footer status row should be shown above the
// composer given whether the task tracker or queued-prompt preview is visible.
func (w *WaitIndicator) Visible(trackerVisible, queueVisible bool) bool {
	if w.waitVisible(trackerVisible, queueVisible) {
		return true
	}
	return (!trackerVisible && w.historyHint != "") || w.updateNotice != ""
}

// waitVisible applies the foreground wait priority rules:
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
	now := w.currentTime()
	if !w.active || w.label != label {
		w.startedAt = now
		w.lastElapsedText = ""
		w.lastQuiet = false
		w.detail = ""
	}
	if !w.active {
		w.frame = 0
	}
	w.active = true
	w.label = label
	w.invalidateWait()
}

// StartProgress activates or updates a tool-argument streaming wait state
// (e.g. "Drafting command… · 2.4 KB"), resetting the phase timer whenever the
// phase label changes and skipping invalidation when rendered text is unchanged.
func (w *WaitIndicator) StartProgress(label string, inputBytes int) bool {
	detail := formatProgressBytes(inputBytes)
	if w.active && w.label == label && w.detail == detail {
		return false
	}
	now := w.currentTime()
	if !w.active || w.label != label {
		w.startedAt = now
		w.lastElapsedText = ""
		w.lastQuiet = false
	}
	if !w.active {
		w.frame = 0
	}
	w.active = true
	w.label = label
	w.detail = detail
	w.invalidateWait()
	return true
}

func (w *WaitIndicator) SetLabel(label string) {
	if w.label == label {
		return
	}
	w.label = label
	w.detail = ""
	w.startedAt = w.currentTime()
	w.lastElapsedText = ""
	w.lastQuiet = false
	w.invalidateWait()
}

func (w *WaitIndicator) Stop() {
	if !w.active {
		return
	}
	w.active = false
	w.label = ""
	w.detail = ""
	w.startedAt = time.Time{}
	w.lastElapsedText = ""
	w.lastQuiet = false
	w.invalidateWait()
}

func (w *WaitIndicator) Tick() {
	if !w.active {
		return
	}
	w.frame++
	w.invalidateWait()
}

// TickClock refreshes the sub-second elapsed timer without speeding up the
// breathing star frame, skipping invalidation when the displayed time string
// hasn't changed (e.g. sub-second ticks after 1m).
func (w *WaitIndicator) TickClock() bool {
	if !w.active {
		return false
	}
	now := w.currentTime()
	var elapsed time.Duration
	if !w.startedAt.IsZero() {
		elapsed = now.Sub(w.startedAt)
	}
	text := formatWaitElapsed(elapsed)
	quiet := w.label == "" && w.isQuiet(now)
	if text == w.lastElapsedText && quiet == w.lastQuiet {
		return false
	}
	w.lastElapsedText = text
	w.lastQuiet = quiet
	w.invalidateWait()
	return true
}

func (w *WaitIndicator) Render(ctx tui.RenderContext, width int) []string {
	trackerVis, queueVis := false, false
	if w.visibilityContext != nil {
		trackerVis, queueVis = w.visibilityContext(ctx.Viewport)
	}
	if !w.hasVisSnapshot || trackerVis != w.lastTrackerVis || queueVis != w.lastQueueVis {
		w.hasVisSnapshot = true
		w.lastTrackerVis = trackerVis
		w.lastQueueVis = queueVis
		w.Changed()
	}
	return w.Cache(ctx, width, func(cols int) []string {
		// When Tracker is visible it renders Wait's explicit label inline on its
		// header row, so WaitIndicator only renders update notices when standalone.
		showWait := !trackerVis && w.waitVisible(false, queueVis)
		showHistory := !trackerVis && w.historyHint != ""
		showUpdate := w.updateNotice != ""
		if !showWait && !showHistory && !showUpdate {
			return []string{}
		}
		th := ctx.ThemeOrDefault()

		avail := max(1, cols-1)
		left := ""
		if showWait {
			now := w.currentTime()
			var elapsed time.Duration
			if !w.startedAt.IsZero() {
				elapsed = now.Sub(w.startedAt)
			}

			var row string
			if w.label == "" {
				base := "On it"
				if w.isQuiet(now) {
					base = "Thinking"
				}
				row = LiveStar(th, w.frame) + " " + th.Fg(th.Muted, base)
				if w.model != "" {
					row += th.Fg(th.Dim, " · "+w.model)
				}
				if w.detail != "" {
					row += th.Fg(th.Muted, " · "+w.detail)
				}
				formatted := formatWaitElapsed(elapsed)
				w.lastElapsedText = formatted
				w.lastQuiet = w.isQuiet(now)
				if formatted != "" {
					row += th.Fg(th.Muted, " · "+formatted)
				}
			} else {
				label := w.label
				if w.detail != "" {
					label += " · " + w.detail
				}
				formatted := formatWaitElapsed(elapsed)
				w.lastElapsedText = formatted
				w.lastQuiet = false
				if formatted != "" {
					label += " · " + formatted
				}
				row = LiveStar(th, w.frame) + " " + th.Fg(th.Muted, label)
			}
			left = ansi.Truncate(row, avail, "…")
		}
		if !showHistory && !showUpdate {
			return []string{left}
		}

		leftW := ansi.Width(left)
		hintBudget := avail - leftW
		if left != "" {
			hintBudget -= 3 // footer status gap
		}
		var rightParts []string
		// Prioritize the installed-update prompt ("Restart to update") over
		// collapsed task history on narrow viewports.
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
			if h := RenderTaskHistoryHint(th, w.historyHint, hintBudget); h != "" {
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

func formatProgressBytes(n int) string {
	if n < 1024 {
		return ""
	}
	if n >= 1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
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
	case tool.ToolSubagent:
		return "Delegating…"
	case tool.ToolPeer:
		return "Messaging peer…"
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
	case tool.ToolGenerateImage:
		return "Generating image…"
	case tool.ToolToolSearch:
		return "Searching tools…"
	case tool.ToolToolScript:
		return "Running script…"
	}
	if rest, ok := strings.CutPrefix(toolName, "mcp__"); ok {
		if server, _, ok := strings.Cut(rest, "__"); ok && server != "" {
			return fmt.Sprintf("Calling %s…", server)
		}
		return "Calling MCP…"
	}
	return "Working…"
}
