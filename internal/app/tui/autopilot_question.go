package tui

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"
	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/tool"
)

const agentQuestionBudget = 4 * time.Second

type autopilotQuestionMsg struct {
	request *autopilotRequest
	prompt  *chat.UserPromptRequest
	answers map[int][]string
	err     error
}

func (m *model) answerAgentQuestionCmd(prompt *chat.UserPromptRequest) tea.Cmd {
	if prompt.Source.AgentID != "" || !m.autopilotEngaged() || !m.env.AutoPilot.Steers.Question || m.autopilot == nil {
		return nil
	}
	rt := m.autopilot.Load()
	if rt == nil || rt.sessionID != m.sessionID() || !rt.judge.Available() {
		return nil
	}
	parent := prompt.Context
	if parent == nil {
		parent = context.Background()
	}
	r := m.prepareAutopilotRequest(parent, agentQuestionBudget)
	m.userPrompts.questionDecision = r
	mission := m.env.AutoPilot.ActiveMission()
	evidence := autopilotRecentTranscript(m.conv.Messages, 2000)
	req := prompt.Question.Request
	return func() tea.Msg {
		msg := autopilotQuestionMsg{request: r, prompt: prompt}
		// The modal should not wait on a transport that is slow to honor
		// cancellation. The buffered result cannot block a late provider.
		result := make(chan autopilotQuestionMsg, 1)
		go func(msg autopilotQuestionMsg) {
			recording, err := r.attempt()
			if err == nil {
				msg.answers, err = rt.judge.AnswerAgentQuestion(r.ctx, req, mission, evidence, recording.Admission())
			}
			msg.err = err
			result <- msg
		}(msg)
		select {
		case out := <-result:
			return out
		case <-r.ctx.Done():
			msg.err = r.ctx.Err()
			return msg
		}
	}
}

func (m *model) currentQuestionDecision(r *autopilotRequest) bool {
	return r.belongsTo(m) && r.ctx.Err() == nil && m.autopilot.Load() == r.snapshot &&
		m.autopilotEngaged() && m.env.AutoPilot.Steers.Question
}

func (m *model) handleAutopilotQuestion(msg autopilotQuestionMsg) tea.Cmd {
	r := msg.request
	if r == nil || m.userPrompts.questionDecision != r || m.userPrompts.active != msg.prompt {
		r.close()
		return nil
	}
	m.userPrompts.questionDecision = nil
	defer r.close()
	if !m.validUserPrompt(msg.prompt) || !m.currentQuestionDecision(r) || msg.err != nil || len(msg.answers) == 0 {
		return m.advanceUserPrompts() // show the original question, not another model attempt
	}
	if err := r.take().Finish(context.Background()); err != nil {
		log.Logger().Warn("record Autopilot question decision", zap.Error(err))
		return m.advanceUserPrompts()
	}
	if !m.validUserPrompt(msg.prompt) || !m.currentQuestionDecision(r) {
		return m.advanceUserPrompts()
	}
	req := msg.prompt.Question.Request
	m.conv.AddNotice(chat.RenderAutopilotNote("answered for you", false))
	return m.handleQuestionResponse(chat.QuestionResponseMsg{
		Request:  req,
		Response: &tool.QuestionResponse{RequestID: req.ID, Answers: msg.answers},
	})
}
