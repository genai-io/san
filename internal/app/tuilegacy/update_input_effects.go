// Input-driven side effects that don't belong to a single key handler:
// streaming cancel (Ctrl+C / Esc mid-stream), in-flight tool-call
// cancellation, clipboard image paste, and the quit-with-cancel path that
// gracefully stops the agent before tea.Quit.
package tuilegacy

import (
	"context"

	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/image"
)

type turnFinalizedMsg struct {
	receipt *core.TurnFinalization
	outbox  <-chan core.Event
	err     error
}

func (m *model) handleStreamCancel() tea.Cmd {
	m.pendingStopHook = nil
	m.pendingMessages.Hold(nil)
	m.cancelMemoryInput()
	m.queueContinuation = nil
	if m.pendingBranchSummary != nil {
		if err := m.cancelBranchSummary(); err != nil {
			m.conv.AddNotice("Branch summary cancellation failed: " + err.Error())
		} else {
			m.conv.AddNotice("Branch summary cancelled.")
		}
		return tea.Batch(m.CommitMessages()...)
	}
	if m.pendingCompaction != nil {
		if err := m.cancelManualCompaction(); err != nil {
			m.conv.AddNotice("Compaction cancellation failed: " + err.Error())
		}
		return tea.Batch(m.CommitMessages()...)
	}
	// The truncated reply and the cancelled tool results already tell the
	// model the turn was cut short; no extra reminder is needed.
	receipt := m.features.Agent.Cancel()
	outbox := m.features.Agent.Outbox()
	m.pruneUserPrompts()
	m.cancelPendingToolCalls()
	m.conv.MarkStreamInterrupted()
	m.conv.Stream.Stop()

	cmds := m.CommitMessages()
	if m.pendingMessages.Hold(receipt) {
		cmds = append(cmds, func() tea.Msg {
			// Wait is bounded by the captured run's lifetime, not a UI deadline.
			return turnFinalizedMsg{receipt: receipt, outbox: outbox, err: receipt.Wait(context.Background())}
		})
	}
	return tea.Batch(cmds...)
}

func (m *model) cancelPendingToolCalls() {
	toolCalls := m.conv.Tool.DrainPendingCalls()
	if idx := m.conv.StreamMessageIndex(); toolCalls == nil && idx >= 0 {
		toolCalls = m.conv.Messages[idx].ToolCalls
	}
	m.conv.AppendCancelledToolResults(toolCalls, func(tc core.ToolCall) string {
		return "Tool execution interrupted because the user sent a new message."
	}, m.TakeJudgeDecision)
}

func (m *model) pasteImageFromClipboard() (tea.Cmd, bool) {
	imgData, err := image.ReadClipboard()
	if err != nil {
		m.conv.Append(core.ChatMessage{Role: core.ChatNotice, Content: "Image paste error: " + err.Error()})
		return tea.Batch(m.CommitMessages()...), true
	}
	if imgData == nil {
		return nil, false
	}
	label := m.userInput.AddPendingImage(*imgData)
	m.userInput.Images.Selection = input.ImageSelection{}
	m.userInput.Textarea.InsertString(label)
	return nil, true
}

func (m *model) QuitWithCancel() (tea.Cmd, bool) {
	if err := m.StopAgentRuntime(); err != nil {
		m.conv.AddNotice("Cannot quit yet: " + err.Error())
		return tea.Batch(m.CommitMessages()...), true
	}
	m.conv.Stream.Stop()
	m.FireSessionEnd("prompt_input_exit")
	// Index flush happens once at the post-Run teardown seam (see run.go), the
	// single point every quit path converges on — including /exit and /quit,
	// which run this same shutdown sequence but never reach here.
	return tea.Quit, true
}
