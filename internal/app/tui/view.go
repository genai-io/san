// Bubble Tea View: composes the terminal UI from active content, input area, and status bar.
package tui

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/input"
	"github.com/genai-io/san/internal/app/tui/widgets"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
)

var ghostTextStyle = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
var liveFlowNode = regexp.MustCompile(`(◉|●|○) (?:Failed |Blocked |Not selected )?[A-Za-z][A-Za-z0-9_#-]*`)
var liveFlowEdge = regexp.MustCompile(`[─━┄]+[▶→]?|[→↑│╰╯]`)

// View dispatches to one of four layouts, top-down:
//
//  1. Loading splash (env not ready yet)
//  2. Active fullscreen overlay (slash-command picker / etc.)
//  3. Active docked modal (Question / Approval) — wrapped between separators
//  4. Normal mode — chat section + status + input strip
//
// The active overlay (cases 2 & 3) comes from activeOverlay — the same
// source the key router uses — so the panel that owns the keyboard is always
// the one drawn on screen.
func (m *model) View() tea.View {
	if frame, ok := m.scrollbackFrameForPrint(); ok {
		return frame
	}
	content, cursor := m.viewString()
	v := tea.NewView(content)
	v.Cursor = cursor
	v.ReportFocus = true // Recap follows the terminal's focus
	// Full-screen panels are transient, not transcript: drawn inline, their
	// top rows outlive the close. The alternate screen keeps them out of
	// history and restores the conversation on close. A docked modal stays
	// inline, where the composer sat, under the conversation it asks about.
	if ov, active := m.activeOverlay(); active && !isDockedModal(ov) {
		v.AltScreen = true
	}
	return v
}

// viewString renders the UI to a styled string; View wraps it in a tea.View.
// The second return is where the terminal's cursor belongs in that frame, or
// nil for the layouts that show no composer — overlays own the keyboard there,
// and their own editors paint a virtual cursor instead.
func (m *model) viewString() (string, *tea.Cursor) {
	if !m.env.Ready {
		return "\n  " + brandMark() + ghostTextStyle.Render("  ·  Loading…"), nil
	}

	ov, hasOverlay := m.activeOverlay()
	if hasOverlay && !isDockedModal(ov) {
		return ov.Render(), nil // fullscreen slash-command picker
	}

	// One column short of the terminal, deliberately. Writing the last column
	// leaves the terminal owing a line break rather than having taken one, and
	// how it settles that debt against the line feed that follows is not
	// something the renderer can predict. Only a full redraw rewrites an
	// unchanged rule, so the debt is settled on resize and nowhere else, which
	// is exactly when a miscount strands a row above the composer. The
	// separators are the only rows in the live view that ever reach the last
	// column. The other half of that miscount — the rows a narrowing terminal
	// rewraps — is corrected in the Bubble Tea replacement pinned in go.mod.
	separator := chat.SeparatorStyle.Render(strings.Repeat("─", max(1, m.env.Width-1)))
	trackerView, history := m.renderTrackerList()

	if hasOverlay { // docked modal (Question / Approval)
		return m.renderDockedModalView(ov, separator, trackerView), nil
	}
	return m.renderNormalView(separator, trackerView, history)
}

// renderDockedModalView composes a docked modal with the live chat tail still
// visible above it. The assistant text that streams in right before a tool call
// is the rationale for the permission being requested, so dropping it while the
// modal is up hides the reasoning at exactly the moment the user has to act on
// it.
//
// The modal claims its rows first and the chat tail gets what is left: rendering
// the tail unbounded would push the modal's answer options off the bottom of the
// screen, which is worse than showing no text at all.
func (m *model) renderDockedModalView(ov overlayPanel, separator, trackerView string) string {
	m.resizeApprovalPanel()
	bottom := m.renderDockedBottom(ov, separator, trackerView)
	params := m.messageRenderParams()
	params.DockedModalActive = true
	return m.renderTranscriptViewport(bottom, params) + bottom
}

func (m *model) renderDockedBottom(ov overlayPanel, separator, trackerView string) string {
	modal := "\n" + separator + "\n"
	if context := m.userPromptQueueContext(); context != "" {
		modal += context + "\n"
	}
	modal += ov.Render()
	return m.renderChatIndicators(trackerView, modal) + modal
}

// isDockedModal reports whether the active overlay docks above the input area
// — rendered between separators with the task tracker still visible — rather
// than taking over the full screen like the slash-command pickers do. Only
// the Question, Approval, and secret-item modals dock.
func isDockedModal(ov overlayPanel) bool {
	switch ov.(type) {
	case *chat.QuestionPrompt, *input.ApprovalModel, *input.SecretPromptModel:
		return true
	}
	return false
}

// renderNormalView composes the standard layout: chat scrollback area,
// queue preview, textarea + suggestions, and the bottom status line.
//
// Recent settled rows and the active tail share the space above the composer.
// Older settled rows enter native scrollback through model_scrollback.go.
// Padding the unused space keeps the composer at the bottom as content changes.
func (m *model) renderNormalView(separator, trackerView, history string) (string, *tea.Cursor) {
	bottom, inputRow := m.renderNormalBottom(separator, trackerView, history)
	transcript := m.renderTranscriptViewport(bottom, m.messageRenderParams())
	if transcript == "" && rowCount(bottom) > m.env.Height && strings.HasPrefix(bottom, "\n") {
		bottom = strings.TrimPrefix(bottom, "\n")
		inputRow--
	}
	return transcript + bottom, m.inputCursor(strings.Count(transcript, "\n") + inputRow)
}

func (m *model) renderNormalBottom(separator, trackerView, history string) (string, int) {
	footer := m.renderFooter(separator, trackerView != "")
	status := footer.status
	if footer.routineWait {
		status = "" // Only reserve a row for routine waiting after other indicators have been laid out.
	}
	footerBody := footer.before + footer.after
	// The first newline joins the block to the transcript and is not a screen row.
	room := max(0, m.env.Height-strings.Count(footerBody, "\n"))
	statusRow := ""
	if room > 0 {
		statusRow = m.renderFooterStatus(status, history)
		if statusRow != "" {
			room--
			footerBody += "\n"
		}
	}
	// Reserve pending prompts first, and keep them above Tasks.
	queue := ""
	if preview := m.renderQueuePreview(room); preview != "" {
		queue = "\n" + preview
	}
	indicators := m.renderChatIndicators(trackerView, queue+footerBody)
	if footer.routineWait && queue == "" && strings.TrimSpace(indicators) == "" && (room > 0 || statusRow != "") {
		statusRow = m.renderFooterStatus(footer.status, history)
		indicators = "" // A clipped blank spacer need not compete with the status.
	}
	above := queue + indicators + footer.before
	if statusRow != "" {
		above += statusRow + "\n"
	}
	return above + separator + footer.after, strings.Count(above, "\n") + 1
}

// renderTranscriptViewport renders the transcript in the rows left by the composer or
// docked prompt. layoutTranscript decides which rows fit before clipping.
func (m *model) renderTranscriptViewport(bottom string, params chat.RenderContext) string {
	available := m.transcriptRows(bottom)
	if available <= 0 {
		return ""
	}
	settled := wrapScrollbackLines(m.flush.visible, m.env.Width)
	section := m.layoutTranscript(params, available, settled).render()
	var content string
	if m.handingOff() {
		// The oldest row not yet in history stays on top until it scrolls off.
		content = headLines(section, available)
	} else {
		content = tailLines(section, available)
		if strings.Count(section, "\n")+1 > available {
			if workers, active := chat.RenderActiveWorkers(params, available); active {
				content = workers
			}
		}
	}
	// Empty rows go below, so the live content stays put under the conversation.
	content += strings.Repeat("\n", available-1-strings.Count(content, "\n"))
	return content
}

// transcriptRows is the number of rows available above the bottom block. Its
// first newline joins the block to the transcript, so it is not counted twice.
func (m *model) transcriptRows(bottom string) int {
	return m.env.Height - strings.Count(bottom, "\n")
}

// inputCursor returns where the terminal cursor belongs inside the composer.
// baseRow is the frame row the textarea's first line lands on; the textarea
// reports its cursor relative to that, and the prompt shifts it right.
func (m *model) inputCursor(baseRow int) *tea.Cursor {
	cursor := m.userInput.Textarea.Cursor()
	if cursor == nil { // textarea is blurred
		return nil
	}
	cursor.Position.X += lipgloss.Width(chat.InputPrompt)
	cursor.Position.Y += baseRow
	return cursor
}

// tailLines returns the last maxLines newline-delimited lines of s, keeping the
// latest content visible when the live tail is taller than the available
// height. s is returned unchanged when it already fits.
func tailLines(s string, maxLines int) string {
	// No room at all — the footer already fills the screen. Returning s here
	// would push the frame past the terminal height, and the renderer resolves
	// that by dropping rows off the top, which eats into the input strip.
	if maxLines <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	return strings.Join(lines[len(lines)-maxLines:], "\n")
}

// headLines returns the first maxLines newline-delimited lines of s.
func headLines(s string, maxLines int) string {
	if maxLines <= 0 {
		return ""
	}
	lines := strings.SplitN(s, "\n", maxLines+1)
	return strings.Join(lines[:min(len(lines), maxLines)], "\n")
}

type composerFooter struct {
	before, after string // content before and after the top rule
	status        string
	routineWait   bool
}

func (m *model) renderFooter(separator string, showingTasks bool) composerFooter {
	var b strings.Builder
	if suggestions := m.userInput.Suggestions.Render(m.env.Width); suggestions != "" {
		// Candidates grow upward so opening them does not move the composer.
		b.WriteString("\n")
		b.WriteString(suggestions)
	}
	// Foreground activity is independent of the work shown in Tasks.
	params := m.messageRenderParams()
	var status string
	var routineWait bool
	switch {
	case m.conv.Compact.Active && !params.DockedModalActive:
		status = chat.RenderCompactStatus(m.env.Width, params.Frame, m.conv.Compact)
	case m.memoryInput != nil:
		detail := ""
		if time.Since(m.memoryInput.startedAt) >= 250*time.Millisecond {
			detail = "Memory"
		}
		status = chat.RenderPreparationStatus(params, m.memoryInput.startedAt, detail)
	default:
		var priority chat.WaitPriority
		status, priority = chat.RenderForegroundWait(params)
		routineWait = priority == chat.WaitUnlessBusy
		if showingTasks && priority == chat.WaitUnlessTasks {
			status = ""
		}
	}
	footer := composerFooter{status: status, routineWait: routineWait}
	if width := m.env.Width - 1; m.memoryUpdate != nil && m.memoryUpdate.manual && width > 0 {
		updateStatus := ghostTextStyle.Render(ansi.Truncate(widgets.MemoryMark+" Updating memory…", width, "…"))
		b.WriteString("\n" + updateStatus)
	}
	b.WriteString("\n")
	footer.before = b.String()
	b.Reset()
	b.WriteString("\n")
	b.WriteString(m.renderInputView())
	b.WriteString("\n")
	b.WriteString(separator)
	b.WriteString("\n")
	if statusLine := m.renderModeStatus(); statusLine != "" {
		b.WriteString(statusLine)
	} else {
		b.WriteString(" ")
	}
	if gitBar := m.renderGitBar(); gitBar != "" {
		b.WriteString("\n")
		b.WriteString(gitBar)
	}
	footer.after = b.String()
	return footer
}

const footerStatusGap = "   "

// Foreground status shares a row with optional right-aligned hints, not the input rule.
func (m *model) renderFooterStatus(status, history string) string {
	width := max(1, m.env.Width-1)
	status = ansi.Truncate(status, width, "…")
	available := width - lipgloss.Width(status)
	hintBudget := available
	if status != "" {
		hintBudget -= len(footerStatusGap)
	}
	hint := m.renderFooterHint(hintBudget, history)
	if hint == "" {
		return status
	}
	return status + strings.Repeat(" ", available-lipgloss.Width(hint)) + hint
}

func (m *model) renderFooterHint(available int, history string) string {
	if history == "" && m.updateInstalled == "" {
		return ""
	}
	const restart = "Restart to update"
	showUpdate := m.updateInstalled != "" && len(restart) <= available
	if showUpdate {
		available -= len(restart)
	}

	muted := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)
	var hint string
	if history != "" {
		const command = "/tasks"
		historyBudget := available
		if showUpdate {
			historyBudget -= len(footerStatusGap)
		}
		if len(command) <= historyBudget {
			hint = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim).Render(command)
			label := " · " + history
			if len(command)+lipgloss.Width(label) <= historyBudget {
				hint += muted.Render(label)
			}
			available = historyBudget - lipgloss.Width(hint)
		}
	}

	right := hint
	if showUpdate {
		version := "v" + m.updateInstalled + " installed · "
		notice := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Success).Render(restart)
		if lipgloss.Width(version) <= available {
			notice = muted.Render(version) + notice
		}
		right = notice
		if hint != "" {
			right += footerStatusGap + hint
		}
	}
	return right
}

func (m model) renderInputView() string {
	prompt := chat.InputPromptStyle.Render(chat.InputPrompt)
	if m.missionOfferVisible() && !m.userInput.Suggestions.IsVisible() {
		offer := "Start the mission? enter to start · esc to skip"
		if m.env.AutoPilot.MissionState == setting.MissionPaused {
			offer = "Resume the mission? enter to resume · esc to skip"
		}
		return prompt + ghostTextStyle.Render(offer)
	}
	if m.userInput.PromptSuggestion.Text != "" && m.userInput.Textarea.Value() == "" &&
		!m.conv.Stream.Active && !m.userInput.Suggestions.IsVisible() {
		return prompt + ghostTextStyle.Render(m.userInput.PromptSuggestion.Text)
	}
	return prompt + hangComposerRows(m.userInput.RenderTextarea())
}

// hangComposerRows aligns continuation text with the prompt-adjusted cursor,
// matching the prompt-width gutter used by committed user messages.
func hangComposerRows(view string) string {
	lines := strings.Split(view, "\n")
	if len(lines) < 2 {
		return view
	}
	gutter := strings.Repeat(" ", lipgloss.Width(chat.InputPrompt))
	for i := 1; i < len(lines); i++ {
		lines[i] = gutter + lines[i]
	}
	return strings.Join(lines, "\n")
}

type transcriptLayout struct {
	pendingPrint string
	settledRows  []uv.Line
	welcome      string
	live         string
	overflowRows int
}

func (l transcriptLayout) render() string {
	return composeTranscript(l.pendingPrint, l.settledRows, l.welcome, l.live)
}

// layoutTranscript shares the viewport budget between rendering and scrollback.
// Pending scrollback and the welcome banner are not eligible for eviction.
func (m *model) layoutTranscript(params chat.RenderContext, availableRows int, settledRows []uv.Line) transcriptLayout {
	pendingPrint, welcome := m.pendingScrollbackView(), m.liveWelcome()
	welcomeRows := rowCount(welcome)
	liveRows := availableRows - rowCount(pendingPrint) - welcomeRows - len(settledRows)
	live, gapsRemoved := chat.FitActiveBody(params, liveRows)
	// The pending print is transient; charging it to settled rows would queue
	// another print merely because the first one has not landed yet.
	keepRows := availableRows - welcomeRows - rowCount(live)
	if !gapsRemoved {
		// Preserve the ordinary handoff margin unless tool gaps freed space.
		keepRows--
	}
	overflowRows := max(0, len(settledRows)-max(0, keepRows))
	return transcriptLayout{pendingPrint: pendingPrint, welcome: welcome, live: live, settledRows: settledRows, overflowRows: overflowRows}
}

func (m *model) renderChatSection(active string) string {
	return composeTranscript(m.pendingScrollbackView(), wrapScrollbackLines(m.flush.visible, m.env.Width), m.liveWelcome(), active)
}

func composeTranscript(pending string, settled []uv.Line, welcome, active string) string {
	var parts []string
	if pending != "" {
		parts = append(parts, pending)
	}
	if len(settled) > 0 {
		parts = append(parts, uv.Lines(settled).Render())
	}
	if welcome != "" {
		parts = append(parts, welcome)
	}
	if active != "" {
		parts = append(parts, active)
	}
	return strings.Join(parts, "\n")
}

// Activity uses only the rows left by the composer or docked modal.
func (m *model) renderChatIndicators(trackerView, bottom string) string {
	var parts []string

	if trackerView != "" {
		// Leading "\n" forces a blank line between the assistant content
		// (often flushed to scrollback via tea.Println) and the tracker
		// block that anchors the bottom of the active view.
		parts = append(parts, "\n"+strings.TrimSuffix(trackerView, "\n"))
	}

	if !m.conv.Compact.Active {
		if compactView := chat.RenderCompactStatus(m.env.Width, m.conv.Spinner.Frame(), m.conv.Compact); compactView != "" {
			parts = append(parts, "", compactView, "")
		}
	}

	if live := m.btwLive(); live != "" {
		parts = append(parts, "", live, "")
	}

	if live := m.recapLive(); live != "" {
		parts = append(parts, "", strings.TrimSuffix(live, "\n"), "")
	}

	if len(parts) == 0 {
		return ""
	}
	available := m.env.Height - strings.Count(bottom, "\n") - 1
	available -= min(max(0, available), chat.ActiveWorkerRows(m.messageRenderParams()))
	if available <= 0 {
		return ""
	}
	// A clipped block must still start on its own row.
	return "\n" + tailLines(strings.Join(parts, "\n"), available)
}

// liveWelcome returns the startup splash for the live view while it is still
// pending — i.e. before the first scrollback commit. Drawing it here keeps the
// banner visible from launch and lets it track the model the user picks (the
// view re-renders on selection); the identical banner is frozen into scrollback
// by takeWelcomeBanner on the first commit, after which welcomePending is false
// and this returns "".
func (m model) liveWelcome() string {
	if !m.welcomePending {
		return ""
	}
	return m.welcomeBannerText()
}

// Pointer receiver: Executing below is a *model method value, so a value
// receiver would take the address of the copy and force the whole model onto
// the heap on every frame.
func (m *model) renderTrackerList() (rows, history string) {
	if !m.conv.ShowTasks {
		return "", ""
	}
	items := m.features.Tracker.List()
	var running []task.BackgroundTask
	if m.features.Task != nil {
		running = m.features.Task.ListRunning()
		liveFlowIDs := make(map[string]bool)
		for _, bg := range running {
			info := bg.GetStatus()
			if info.Scheduler && info.LiveView != "" {
				liveFlowIDs[info.ID] = true
			}
		}
		if len(liveFlowIDs) > 0 {
			filtered := make([]*todo.Item, 0, len(items))
			for _, item := range items {
				id := todo.BackgroundTaskID(item)
				covered := liveFlowIDs[id]
				if worker, ok := m.features.Task.Get(id); ok {
					// Only hide children represented by a visible scheduler graph.
					// Unrelated workers (and children without a graph) keep their rows.
					covered = covered || liveFlowIDs[worker.GetStatus().ParentTaskID]
				}
				if !covered {
					filtered = append(filtered, item)
				}
			}
			items = filtered
		}
	}
	view, history := chat.RenderTrackerList(chat.TrackerListParams{
		Items:            items,
		StreamActive:     m.conv.Stream.Active,
		Width:            m.env.Width,
		CompletionShown:  m.taskCompletionShown,
		Blockers:         m.features.Tracker.OpenBlockers,
		Executing:        m.executingTrackerItem,
		Frame:            m.conv.Spinner.Frame(),
		AgentColors:      m.agentColors(),
		AwaitingApproval: m.pendingTaskApprovals(),
		WorkerStatus: func(id string) task.TaskInfo {
			if m.features.Task != nil {
				if worker, ok := m.features.Task.Get(id); ok {
					return worker.GetStatus()
				}
			}
			return task.TaskInfo{}
		},
	})
	return appendLiveFlowViews(view, running, m.conv.Spinner.Frame(), m.env.Width), history
}

func appendLiveFlowViews(view string, running []task.BackgroundTask, frame, width int) string {
	type liveFlow struct {
		info task.TaskInfo
		task task.BackgroundTask
	}
	var flows []liveFlow
	for _, bg := range running {
		info := bg.GetStatus()
		if info.Scheduler && info.LiveView != "" {
			flows = append(flows, liveFlow{info: info, task: bg})
		}
	}
	sort.Slice(flows, func(i, j int) bool {
		if flows[i].info.StartTime.Equal(flows[j].info.StartTime) {
			return flows[i].info.ID < flows[j].info.ID
		}
		return flows[i].info.StartTime.Before(flows[j].info.StartTime)
	})
	for _, wf := range flows {
		if view != "" {
			view += "\n"
		}
		live := wf.info.LiveView
		if renderer, ok := wf.task.(interface{ RenderLiveView(int) string }); ok {
			live = renderer.RenderLiveView(width)
		}
		view += styleFlowLiveView(live, frame)
	}
	return view
}

func styleFlowLiveView(live string, frame int) string {
	body := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Text)
	focus := body.Foreground(widgets.CurrentTheme.Focus)
	marker := focus.Faint(frame%6 < 2).Render("●")
	live = liveFlowNode.ReplaceAllStringFunc(live, func(node string) string {
		glyph, name, _ := strings.Cut(node, " ")
		switch {
		case glyph == "◉":
			return marker + " " + focus.Bold(true).Render(name)
		case strings.HasPrefix(name, "Failed "):
			return body.Foreground(widgets.CurrentTheme.Error).Render(node)
		case glyph == "●":
			return body.Foreground(widgets.CurrentTheme.TextDim).Render(node)
		default:
			return body.Foreground(widgets.CurrentTheme.TextDisabled).Render(node)
		}
	})
	live = liveFlowEdge.ReplaceAllStringFunc(live, func(edge string) string {
		if strings.HasPrefix(edge, "━") {
			return focus.Faint(frame%6 < 2).Render(edge)
		}
		return body.Foreground(widgets.CurrentTheme.TextDim).Render(edge)
	})
	lines := strings.Split(strings.ReplaceAll(live, "◉", marker), "\n")
	if len(lines) > 0 {
		indent := len(lines[0]) - len(strings.TrimLeft(lines[0], " "))
		header := lines[0][indent:]
		if title, ok := strings.CutPrefix(header, "Flow · "); ok {
			name, count := title, ""
			last := strings.LastIndex(title, " · ")
			if round := strings.LastIndex(title, " · round "); round >= 0 {
				last = round
			}
			if last >= 0 {
				name, count = title[:last], title[last:]
			}
			lines[0] = lines[0][:indent] + widgets.FlowLabel(strings.TrimRight(name, " "))
			if last >= 0 {
				padding := len(name) - len(strings.TrimRight(name, " "))
				lines[0] += lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted).Render(strings.Repeat(" ", padding) + count)
			}
		}
	}
	return strings.Join(lines, "\n")
}

func (m model) renderModeStatus() string {
	modelName := chat.ModelStatusLabel(m.env.GetModelDisplayName(), m.env.EffectiveThinkingEffort())
	if status := m.features.Hook.CurrentStatusMessage(); status != "" {
		modelName = status
	}
	judgeApprovals := 0
	if m.judgeApprovals != nil {
		judgeApprovals = int(m.judgeApprovals.Load())
	}
	judgeEscalations := 0
	if m.judgeEscalations != nil {
		judgeEscalations = int(m.judgeEscalations.Load())
	}
	statusMessage := m.userInput.Provider.StatusMessage
	if !m.userInput.LastCtrlC.IsZero() {
		statusMessage = ctrlCExitHint
	}
	window, budget := widgets.GetContextLimits(m.features.LLM.Store(), m.env.CurrentModel)
	return chat.RenderModeStatus(chat.OperationModeParams{
		Mode:              m.env.OperationMode,
		ContextTokens:     m.env.ContextTokens,
		ContextWindow:     window,
		ContextBudget:     budget,
		ModelName:         modelName,
		StatusMessage:     statusMessage,
		SubscriptionUsage: m.subscriptionUsageLabel(),
		ConversationCost:  m.env.ConversationCost,
		Compressions:      m.env.Compressions,
		ShowContextBar:    m.env.ShowContextBar,
		Width:             m.env.Width,
		JudgeApprovals:    judgeApprovals,
		JudgeEscalations:  judgeEscalations,
		AutopilotThinking: m.autopilotDeciding,
		ModeHint:          time.Now().Before(m.modeHintUntil),
		Group:             m.grp.name,
		GroupSelf:         m.groupSelfName(),
		GroupHold:         m.groupHolds(),
		GroupWaiting:      len(m.grp.announced),
		GroupApproval:     m.membersAwaitingApproval(),
	})
}

// Decorative grouping yields first as the composer or active workers grow.
func (m model) footerHasBreathingRoom() bool {
	reserved := strings.Count(m.renderInputView(), "\n") + chat.ActiveWorkerRows(m.messageRenderParams())
	return m.env.Height-reserved >= 18 && !m.userInput.Suggestions.IsVisible()
}

func (m model) renderQueuePreview(maxRows int) string {
	rawItems := m.userInput.Queue.Items()
	if len(rawItems) == 0 || maxRows <= 0 {
		return ""
	}
	previews := make([]chat.QueuePreviewItem, len(rawItems))
	for i, item := range rawItems {
		previews[i] = chat.QueuePreviewItem{
			Content:   item.Content,
			HasImages: len(item.Images) > 0,
		}
	}

	if len(previews) == 1 || m.footerHasBreathingRoom() {
		preview := strings.TrimSuffix(chat.RenderQueuePreview(previews, m.userInput.Queue.SelectIdx, m.env.Width), "\n")
		if rowCount(preview) <= maxRows {
			return preview
		}
	}
	hint := fmt.Sprintf("  +%d more", len(previews)-1)
	preview := strings.TrimSuffix(chat.RenderQueuePreviewLimit(previews, m.userInput.Queue.SelectIdx, m.env.Width-lipgloss.Width(hint), 1, false), "\n")
	return preview + ghostTextStyle.Italic(true).Render(hint)
}

func (m model) messageRenderParams() chat.RenderContext {
	var activeAgentIDs []string
	var managedAgents []chat.AgentView
	waiting := m.pendingTaskApprovals()
	if m.features.Task != nil {
		for _, worker := range m.features.Task.List() {
			info := worker.GetStatus()
			if info.Type != task.TaskTypeAgent {
				continue
			}
			if info.ParentSessionID != "" && info.ParentSessionID != m.sessionID() {
				continue
			}
			if info.Status == task.StatusRunning || !m.taskCompletionsShown[taskCompletionKey(info.ID, info.Attempt)] {
				activeAgentIDs = append(activeAgentIDs, info.ID, info.AgentSessionID)
				if info.ScheduledChild() && info.OwnerAgentID == "" {
					managedAgents = append(managedAgents, chat.AgentView{
						ID: info.ID, SessionID: info.AgentSessionID, Name: info.AgentName, Description: info.Description,
						StartedAt: info.StartTime, Duration: info.EndTime.Sub(info.StartTime), Activity: info.Activity,
						Status: string(info.Status), Output: info.Output, Error: info.Error, AwaitingApproval: waiting[info.ID],
					})
				}
			}
		}
	}
	sort.Slice(managedAgents, func(i, j int) bool {
		a, b := managedAgents[i], managedAgents[j]
		if a.StartedAt.Equal(b.StartedAt) {
			return a.ID < b.ID
		}
		return a.StartedAt.Before(b.StartedAt)
	})
	m.conv.SetActiveAgentIdentities(activeAgentIDs)
	return chat.RenderContext{
		// Conversation state
		Messages:        m.conv.Messages,
		AutoMemoryStore: m.conv.AutoMemoryStore,
		CommittedCount:  m.conv.CommittedCount,
		InlinedResults:  chat.PrecomputeInlinedResults(m.conv.Messages, m.conv.CommittedCount, m.conv.Tool.PendingCalls...),

		// Streaming + tool execution
		StreamActive:        m.conv.Stream.Active,
		StreamWaiting:       m.conv.Stream.Waiting,
		StreamStartedAt:     m.conv.Stream.StartedAt,
		StreamMessageID:     m.conv.Stream.MessageID,
		BuildingTool:        m.conv.Stream.BuildingTool,
		Inferring:           m.conv.Stream.Inferring,
		InferenceAttempt:    m.conv.Stream.Attempt,
		InferenceLastDataAt: m.conv.Stream.LastDataAt,
		PendingCalls:        m.conv.Tool.PendingCalls,
		CurrentIdx:          m.conv.Tool.CurrentIdx,
		ToolStartedAt:       m.conv.Tool.StartedAt,
		ToolProgress:        m.conv.Tool.Progress,
		AwaitingApprovalID:  m.conv.Tool.AwaitingApprovalID,

		// Renderer env
		Width:             m.env.Width,
		MDRenderer:        m.conv.MDRenderer,
		ThinkingDisplay:   m.env.ThinkingDisplay,
		BashPreviewLines:  m.env.BashPreviewLines,
		AgentPreviewLines: m.env.AgentPreviewLines,

		// Per-tick UI state
		SpinnerView:  m.conv.Spinner.View(),
		Frame:        m.conv.Spinner.Frame(),
		ModelName:    m.env.GetModelDisplayName(),
		InputTokens:  m.env.InputTokens,
		OutputTokens: m.env.OutputTokens,

		// Decorations
		AgentIdentities: m.conv.AgentDisplaySnapshot(),
		AgentColors:     m.agentColors(),
		MemberColors:    m.grp.colors,
		TaskActivity:    m.conv.TaskActivity,
		ManagedAgents:   managedAgents,
		TaskOwnerMap:    buildTaskOwnerMap(m.features.Tracker.List()),

		// Modal interlock is left false here and set by
		// renderDockedModalView, the only caller rendering under a modal.
	}
}

func (m model) agentColors() map[string]string {
	return buildAgentColors(m.features.Subagent.ListConfigs())
}

func buildAgentColors(configs []*subagent.AgentConfig) map[string]string {
	if len(configs) == 0 {
		return nil
	}
	colors := make(map[string]string, len(configs))
	for _, cfg := range configs {
		if cfg == nil || cfg.Color == "" {
			continue
		}
		colors[strings.ToLower(cfg.Name)] = cfg.Color
	}
	return colors
}

func buildTaskOwnerMap(tasks []*todo.Item) map[string]string {
	if len(tasks) == 0 {
		return nil
	}
	ownerMap := make(map[string]string, len(tasks))
	for _, t := range tasks {
		if t.Owner != "" {
			ownerMap[t.ID] = t.Owner
		}
	}
	if len(ownerMap) == 0 {
		return nil
	}
	return ownerMap
}
