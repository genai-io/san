package chat

import (
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// maxVisibleItems caps task rows; overflow is summarized in one extra row.
const maxVisibleItems = 8

// TrackerListParams holds the parameters for rendering the task tracker.
type TrackerListParams struct {
	Items            []*todo.Item
	StreamActive     bool
	Width            int
	Blockers         func(itemID string) []string
	CompletionShown  func(taskID string) bool
	Executing        func(t *todo.Item) bool
	Frame            int
	AgentColors      map[string]string
	AwaitingApproval map[string]bool
	WorkerStatus     func(taskID string) task.TaskInfo
}

type itemPhase int

const itemApproval itemPhase = -1

const (
	itemWaiting itemPhase = iota
	itemRunning
	itemStalled
	itemAborted
	itemFinished
)

// PlanProgress counts plan items (excluding background tasks) and how many completed.
func PlanProgress(items []*todo.Item) (done, total int) {
	for _, t := range items {
		if todo.BackgroundTaskID(t) == "" {
			total++
			if phaseOf(t, false) == itemFinished {
				done++
			}
		}
	}
	return done, total
}

func phaseOf(t *todo.Item, executing bool) itemPhase {
	switch t.Status {
	case todo.StatusCompleted:
		if todo.EndedAbnormally(t) {
			return itemAborted
		}
		return itemFinished
	case todo.StatusInProgress:
		if executing {
			return itemRunning
		}
		return itemStalled
	default:
		return itemWaiting
	}
}

func activeText(t *todo.Item) string {
	if t.ActiveForm != "" {
		return t.ActiveForm
	}
	return t.Subject
}

func summarizeTrackerHistory(failed, stopped, interrupted int) string {
	var parts []string
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	if stopped > 0 {
		parts = append(parts, fmt.Sprintf("%d stopped", stopped))
	}
	if interrupted > 0 {
		parts = append(parts, fmt.Sprintf("%d interrupted", interrupted))
	}
	return strings.Join(parts, " · ")
}

// RenderTaskHistoryHint renders "/tasks · <summary>" when space permits,
// keeping the "/tasks" entry point when the counts do not fit.
func RenderTaskHistoryHint(th *theme.Theme, history string, available int) string {
	const cmd = "/tasks"
	if history == "" || len(cmd) > available {
		return ""
	}
	if th == nil {
		th = DarkTheme()
	}
	hint := th.Fg(th.Dim, cmd)
	label := " · " + history
	if len(cmd)+ansi.Width(label) <= available {
		hint += th.Fg(th.Muted, label)
	}
	return hint
}

func partitionTrackerItems(params TrackerListParams) (active []*todo.Item, history string, plansDone, plans int) {
	active = make([]*todo.Item, 0, len(params.Items))
	var failed, stopped, interrupted int
	for _, t := range params.Items {
		id := todo.BackgroundTaskID(t)
		if id != "" && t.Status == todo.StatusCompleted && (params.CompletionShown == nil || params.CompletionShown(id)) {
			switch todo.BackgroundStatusDetail(t) {
			case string(task.StatusFailed):
				failed++
			case string(task.StatusStopped), string(task.StatusKilled):
				stopped++
			case todo.StatusDetailInterrupted:
				interrupted++
			}
			continue
		}
		active = append(active, t)
	}
	history = summarizeTrackerHistory(failed, stopped, interrupted)
	plansDone, plans = PlanProgress(params.Items)
	return active, history, plansDone, plans
}

func visibleTrackerItems(items []*todo.Item) ([]*todo.Item, [itemFinished + 1]int) {
	var hidden [itemFinished + 1]int
	if len(items) <= maxVisibleItems {
		return items, hidden
	}
	for _, t := range items {
		hidden[phaseOf(t, false)]++
	}
	remaining := maxVisibleItems
	for _, phase := range []itemPhase{itemStalled, itemAborted, itemWaiting, itemFinished} {
		shown := min(hidden[phase], remaining)
		hidden[phase] -= shown
		remaining -= shown
	}
	skip := hidden
	visible := make([]*todo.Item, 0, maxVisibleItems)
	for _, t := range items {
		phase := phaseOf(t, false)
		if skip[phase] > 0 {
			skip[phase]--
			continue
		}
		visible = append(visible, t)
	}
	return visible, hidden
}

func itemIDWidth(items []*todo.Item) int {
	width := 0
	for _, t := range items {
		if todo.BackgroundTaskID(t) == "" {
			width = max(width, len(t.ID)+1)
		}
	}
	return width
}

func formatElapsedTime(since time.Time) string {
	if since.IsZero() {
		return ""
	}
	d := time.Since(since)
	if d < time.Second {
		return ""
	}
	minutes := int(d.Minutes())
	seconds := int(d.Seconds()) % 60
	if minutes > 0 {
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}

func agentForeground(th *theme.Theme, t *todo.Item, agentColors map[string]string) (theme.Color, bool) {
	if t.Owner == "" || len(agentColors) == 0 {
		return theme.Color{}, false
	}
	color, ok := agentColors[strings.ToLower(t.Owner)]
	if !ok || color == "" {
		return theme.Color{}, false
	}
	return agentColor(th, color), true
}

func renderTrackerItemLine(prefix, subject, suffix string, width int) string {
	textWidth := width - ansi.Width(prefix+suffix)
	if textWidth <= 0 {
		subject = ""
	} else {
		subject = TruncateText(subject, textWidth)
	}
	return TruncateText(prefix+subject+suffix, max(1, width))
}

func renderTrackerItem(th *theme.Theme, t *todo.Item, phase itemPhase, width, idWidth int, blockers func(string) []string, frame int, agentColors map[string]string, progress string) string {
	gutter := " "
	if todo.BackgroundTaskID(t) == "" {
		gutter += fmt.Sprintf("%-*s ", idWidth, "#"+t.ID)
	}
	subject := t.Subject
	row := func(icon, subj, detail string) string {
		if progress != "" {
			avail := activityRowBudget(width) - ansi.Width(icon+gutter+subj+detail) - ansi.Width(" · ")
			room := max(width/2-3, avail)
			if room > 0 {
				detail += th.Fg(th.Muted, " · "+truncateActivityText(progress, room))
			}
		}
		return renderTrackerItemLine(icon+gutter, subj, detail, width)
	}

	agentFg, owned := agentForeground(th, t, agentColors)
	tintFg := func(fallback theme.Color, text string) string {
		if owned {
			return th.Fg(agentFg, text)
		}
		return th.Fg(fallback, text)
	}
	tintText := func(text string) string {
		if owned {
			return th.Fg(agentFg, text)
		}
		return text
	}

	switch phase {
	case itemApproval:
		return renderTrackerItemLine(tintFg(th.Muted, "○")+gutter, tintText(activeText(t)), th.Fg(th.Muted, " · Awaiting approval"), width)
	case itemAborted:
		abortedClr := th.Error
		if detail := todo.BackgroundStatusDetail(t); detail == "stopped" || detail == "killed" || detail == todo.StatusDetailInterrupted {
			abortedClr = th.Muted
		}
		detail := th.Fg(th.Muted, " ["+todo.BackgroundStatusDetail(t)+"]")
		return row(th.Fg(abortedClr, "●"), subject, detail)
	case itemFinished:
		detail := ""
		if todo.BackgroundTaskID(t) != "" {
			detail = th.Fg(th.Muted, " [completed]")
		}
		return row(tintFg(th.Success, "●"), tintText(subject), detail)
	case itemStalled:
		return row(th.Fg(th.Muted, "○"), activeText(t), th.Fg(th.Muted, " [stalled]"))
	case itemRunning:
		prefix := LiveTaskDot(th, frame) + gutter
		subj := tintText(activeText(t))
		detail := ""
		if elapsed := formatElapsedTime(t.StatusChangedAt); elapsed != "" {
			detail = th.Fg(th.Muted, " · "+elapsed)
		}
		used := ansi.Width(prefix+subj+detail) + ansi.Width(" · ")
		minRoom := min(8, ansi.Width(progress))
		room := activityRowBudget(width) - used
		if room < minRoom {
			room = width - used
		}
		if progress != "" && room >= minRoom {
			detail = th.Fg(th.Muted, " · "+truncateActivityText(progress, room)) + detail
		}
		return renderTrackerItemLine(prefix, subj, detail, width)
	default:
		detail := ""
		if blockers != nil {
			if bl := blockers(t.ID); len(bl) > 0 {
				blockerRefs := make([]string, len(bl))
				for i, b := range bl {
					blockerRefs[i] = "#" + b
				}
				detail = th.Fg(th.Error, " ← "+strings.Join(blockerRefs, ", "))
			}
		}
		return row(tintFg(th.Muted, "○"), tintText(subject), detail)
	}
}

func renderFoldedTrackerLine(th *theme.Theme, hidden [itemFinished + 1]int) string {
	var parts []string
	for _, group := range []struct {
		phase itemPhase
		label string
	}{
		{itemStalled, "more in progress"},
		{itemAborted, "failed/stopped"},
		{itemWaiting, "more pending"},
		{itemFinished, "completed"},
	} {
		if n := hidden[group.phase]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, group.label))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return th.Fg(th.Muted, "… "+strings.Join(parts, ", "))
}

// Tracker renders San's task & background-worker footer (≣ Tasks,
// Plan/Background workers grouping, live breathing dot, agent identity colors,
// live worker activity & elapsed time, and /tasks history) above the composer.
type Tracker struct {
	tui.Node
	params          TrackerListParams
	frame           int
	visible         bool
	composerHistory string
	inlineStatus    func(th *theme.Theme, maxW int) string
}

func NewTracker() *Tracker { return &Tracker{} }

// SetInlineStatus attaches a provider for a flush-right status badge rendered on
// the "≣ Tasks" header row.
func (t *Tracker) SetInlineStatus(fn func(th *theme.Theme, maxW int) string) {
	t.inlineStatus = fn
	t.Changed()
}

// SetParams updates the live tracker state from Host and invalidates cache.
func (t *Tracker) SetParams(params TrackerListParams) {
	t.params = params
	if len(params.Items) == 0 {
		t.visible = false
		t.composerHistory = ""
		t.Changed()
		return
	}
	active, history, plansDone, _ := partitionTrackerItems(params)
	t.visible = len(active) > 0 && (params.StreamActive || plansDone != len(active))
	if !t.visible {
		t.composerHistory = history
	} else {
		t.composerHistory = ""
	}
	t.Changed()
}

// Visible reports whether the tracker currently has visible rows to render.
func (t *Tracker) Visible() bool { return t.visible }

// ComposerHistory returns the collapsed task history summary (e.g. "1 failed")
// shown right-aligned above the composer when no tracker rows are shown.
func (t *Tracker) ComposerHistory() string { return t.composerHistory }

func (t *Tracker) Tick() {
	if !t.visible {
		return
	}
	t.frame++
	t.Changed()
}

func (t *Tracker) renderCached(ctx tui.RenderContext, width int) []string {
	return t.Cache(ctx, width, func(cols int) []string {
		if !t.visible {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		inset := 0
		if cols >= 32 {
			inset = 1
		}
		rightEdge := max(1, cols-1-inset)

		p := t.params
		p.Width = cols
		if cols >= 34 {
			p.Width = rightEdge
		}
		p.Frame = t.frame

		active, history, plansDone, plans := partitionTrackerItems(p)
		if len(active) == 0 || (!p.StreamActive && plansDone == len(active)) {
			t.visible = false
			return []string{}
		}

		innerW := max(1, p.Width)
		margin := ""
		if innerW >= 32 {
			margin = " "
			innerW--
		}
		headerStyle := th.Style().Fg(th.Dim).Bold()
		header := headerStyle.Render("Tasks")
		groupIndent := ""
		if ansi.Width("≣ Tasks") <= innerW {
			header = th.Fg(th.Muted, "≣") + " " + header
			groupIndent = "  "
		}
		if plans > 0 {
			progress := fmt.Sprintf(" (%d%%)", plansDone*100/plans)
			if ansi.Width(header+progress) <= innerW {
				header += th.Fg(th.Muted, progress)
			}
		}
		header = margin + TruncateText(header, innerW)
		available := p.Width - 1 - ansi.Width(header)
		if hint := RenderTaskHistoryHint(th, history, available-3); hint != "" {
			header += strings.Repeat(" ", available-ansi.Width(hint)) + hint
		}

		visible, hidden := visibleTrackerItems(active)
		idWidth := itemIDWidth(visible)

		rows := make([]string, 0, len(visible)+4)
		rows = append(rows, header)

		lastPlan := false
		for i, item := range visible {
			id := todo.BackgroundTaskID(item)
			isPlan := id == ""
			if plans > 0 && plans < len(active) && (i == 0 || isPlan != lastPlan) {
				label := "Background workers"
				if isPlan {
					label = "Plan"
				}
				rows = append(rows, margin+groupIndent+TruncateText(headerStyle.Render(label), innerW-len(groupIndent)))
			}
			lastPlan = isPlan
			phase := phaseOf(item, p.Executing != nil && p.Executing(item))
			haveWorkerStatus := !isPlan && p.WorkerStatus != nil
			var info task.TaskInfo
			if haveWorkerStatus {
				info = p.WorkerStatus(id)
			}
			if item.Status == todo.StatusInProgress && p.AwaitingApproval[id] && !isPlan && (!haveWorkerStatus || info.Status == task.StatusRunning) {
				phase = itemApproval
			}
			progress := ""
			if phase == itemAborted {
				progress = todo.BackgroundError(item)
			}
			if haveWorkerStatus && phase != itemApproval {
				if phase == itemAborted {
					if info.Error != "" {
						progress = info.Error
					}
					if info.Status != task.StatusFailed && isRoutineStopReason(progress) {
						progress = ""
					}
				} else if phase == itemRunning {
					progress = info.Progress
					if progress == "" {
						progress, _, _ = strings.Cut(info.LiveView, "\n")
					}
				}
				if info.OutputError != "" {
					if phase == itemAborted && progress != "" {
						progress += " · output log unavailable"
					} else if progress != "" {
						progress = "output log unavailable · " + progress
					} else {
						progress = "output log unavailable"
					}
				}
			}
			rows = append(rows, margin+renderTrackerItem(th, item, phase, innerW, idWidth, p.Blockers, p.Frame, p.AgentColors, strings.Join(strings.Fields(progress), " ")))
		}

		if folded := renderFoldedTrackerLine(th, hidden); folded != "" {
			rows = append(rows, margin+TruncateText(folded, innerW))
		}

		if len(rows) > 0 && t.inlineStatus != nil {
			row0W := ansi.Width(rows[0])
			avail := rightEdge - row0W - 3
			if avail >= 10 {
				if badge := t.inlineStatus(th, avail); badge != "" {
					pad := max(2, rightEdge-row0W-ansi.Width(badge))
					rows[0] = rows[0] + strings.Repeat(" ", pad) + badge
				}
			}
		}

		return rows
	})
}

func (t *Tracker) Render(ctx tui.RenderContext, width int) []string {
	rows := t.renderCached(ctx, width)
	if ctx.Viewport.Height > 0 && ctx.Viewport.Height < 16 {
		maxRows := max(2, ctx.Viewport.Height/4)
		if len(rows) > maxRows {
			return rows[:maxRows]
		}
	}
	return rows
}
