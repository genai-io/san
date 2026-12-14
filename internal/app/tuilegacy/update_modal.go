// Operation-mode cycling (Shift+Tab) and the question-modal protocol used
// by AskUserQuestion-style prompts surfaced from tools.
package tuilegacy

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
)

func (m *model) cycleOperationMode() {
	allowBypass := m.features.Setting.AllowBypass()
	m.env.OperationMode = m.env.OperationMode.NextWithBypass(allowBypass)
	m.modeHintUntil = time.Now().Add(modeHintFor)
	m.applyOperationMode()
	m.persistOperationMode()
}

// applyOperationMode re-applies the current mode's permission posture and hook
// mode — the shared tail of any mode change.
func (m *model) applyOperationMode() {
	wasDriving := m.env.SessionPermissions != nil && m.autopilotEngaged()
	m.env.ApplyModePermissions(m.env.CWD)
	if m.autopilot != nil && wasDriving != m.autopilotEngaged() {
		m.refreshAutopilotSnapshot() // mode changes invalidate in-flight decisions
	}
	m.features.Hook.SetPermissionMode(m.env.OperationModeName())
	if !m.promptSuggestionEnabled() {
		m.clearPromptSuggestion()
	}
}

func (m *model) persistOperationMode() {
	if err := setting.UpdateLastOperationMode(m.env.OperationMode); err != nil {
		log.Logger().Warn("persist operation mode", zap.Error(err))
	}
}

// enterAutoPilotMode switches the operation posture to AutoPilot without cycling,
// so the /autopilot panel's Start button engages the copilot even from another
// mode (otherwise the kick's autopilotEngaged() gate would drop it).
func (m *model) enterAutoPilotMode() {
	m.env.OperationMode = setting.ModeAutoPilot
	m.applyOperationMode()
	m.persistOperationMode()
}

func (m *model) updateMode(msg tea.Msg) (tea.Cmd, bool) {
	if msg, ok := msg.(chat.UserPromptRequestMsg); ok {
		return m.enqueueUserPrompt(msg.Request), true
	}
	return nil, false
}

func (m *model) handleQuestionResponse(msg chat.QuestionResponseMsg) tea.Cmd {
	req := m.userPrompts.active
	if !m.validUserPrompt(req) || req.Question == nil || req.Question.Request != msg.Request {
		return nil
	}
	response := msg.Response
	if msg.Cancelled {
		response = &tool.QuestionResponse{RequestID: msg.Request.ID, Cancelled: true}
	}
	if response == nil || response.RequestID != msg.Request.ID {
		return nil
	}
	select {
	case req.Question.Reply <- response:
	default:
	}
	m.finishUserPrompt()
	return m.advanceUserPrompts()
}

func (m *model) handleSecretPromptResponse(msg input.SecretPromptResponseMsg) tea.Cmd {
	req := m.userPrompts.active
	if !m.validUserPrompt(req) || req.Secret == nil || req.ID != msg.RequestID {
		return nil
	}
	select {
	case req.Secret.Reply <- chat.SecretPromptResponse{Value: msg.Value, Cancelled: msg.Cancelled}:
	default:
	}
	m.finishUserPrompt()
	return m.advanceUserPrompts()
}
