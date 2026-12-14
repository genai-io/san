package tuilegacy

import (
	"context"
	"errors"
	"iter"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

const routineQuestionAnswer = `{"action":"answer","answers":[{"questionId":"q1","optionIds":["q1-o2"]}]}`

func autopilotQuestionModel(t *testing.T, driver *aitest.Driver, recording bool) *model {
	t.Helper()
	m := userPromptModel()
	m.features.Agent = &runtime.Runtime{}
	if recording {
		attachTurnSession(t, m)
	}
	m.env.SessionPermissions.SetMode(setting.ModeAutoPilot)
	m.env.AutoPilot.Steers.Question = true
	m.env.LLMProvider = &compactHTTPProvider{client: ai.NewClientWithDriver(driver, ai.Model{
		ID: "question-model", API: ai.APIOpenAIChat, Unsupported: ai.Unsupported{SchemaWithTools: true},
	}, ai.WithTools(ai.Schema{Name: "default_tool"}), ai.WithToolChoice(ai.ToolChoiceRequired))}
	m.rebuildAutopilotJudge()
	return m
}

func mainAgentQuestion(ctx context.Context, m *model) *chat.UserPromptRequest {
	prompt := userPromptQuestion(m, ctx, "question")
	prompt.Source = tool.AgentInteractionSource{}
	prompt.Question.Request.Questions[0].Options = []tool.QuestionOption{{Label: "first"}, {Label: "second"}}
	return prompt
}

func TestAutopilotAnswersBeforeOpeningQuestionModal(t *testing.T) {
	driver := aitest.New(aitest.Says(routineQuestionAnswer))
	m := autopilotQuestionModel(t, driver, true)
	prompt := mainAgentQuestion(t.Context(), m)
	cmd := m.enqueueUserPrompt(prompt)
	if cmd == nil || m.conv.Modal.Question.IsActive() || m.userPrompts.shown {
		t.Fatal("routine question opened a modal before the copilot answered")
	}
	m.handleAutopilotQuestion(cmd().(autopilotQuestionMsg))
	select {
	case response := <-prompt.Question.Reply:
		if response.RequestID != prompt.Question.Request.ID || len(response.Answers[0]) != 1 || response.Answers[0][0] != "second" {
			t.Fatalf("invalid translated answer: %+v", response)
		}
	default:
		t.Fatal("no agent answer")
	}
	if m.conv.Modal.Question.IsActive() || m.userPrompts.active != nil || driver.Calls() != 1 {
		t.Fatal("auto-answer did not cleanly finish the interaction")
	}
	if req := driver.Last(); req.Schema == nil || len(req.Tools) != 0 || req.ToolChoice != ai.ToolChoiceAuto {
		t.Fatalf("question request was not structured and tool-free: %+v", req)
	}
	p := m.features.Session.Snapshot()
	if len(p.Events()) != 3 || p.Events()[1].Payload.(*session.InferenceStartPayload).Purpose != session.PurposeAutopilot || len(p.Unfinished().Inferences) != 0 {
		t.Fatal("question attempt did not finish recording")
	}
}

func TestAutopilotQuestionHumanFallback(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		worker      bool
	}{
		{"user preference", `{"action":"defer","answers":[]}`, false},
		{"invalid ID", `{"action":"answer","answers":[{"questionId":"q1","optionIds":["second"]}]}`, false},
		{"worker question", routineQuestionAnswer, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			driver := aitest.New(aitest.Says(tc.reply))
			m := autopilotQuestionModel(t, driver, false)
			prompt := mainAgentQuestion(t.Context(), m)
			if tc.worker {
				prompt.Source.AgentID = "worker"
			}
			cmd := m.enqueueUserPrompt(prompt)
			if tc.worker {
				if cmd != nil || driver.Calls() != 0 {
					t.Fatal("worker question tried the copilot")
				}
			} else {
				if cmd == nil || m.conv.Modal.Question.IsActive() {
					t.Fatal("question should wait for one bounded attempt")
				}
				m.handleAutopilotQuestion(cmd().(autopilotQuestionMsg))
				if driver.Calls() != 1 {
					t.Fatal("deferred or invalid answer retried")
				}
			}
			if !m.conv.Modal.Question.IsActive() || m.userPrompts.active != prompt || len(prompt.Question.Reply) != 0 {
				t.Fatal("the original question was not handed to the human")
			}
		})
	}
}

func TestAutopilotQuestionTimesOutEvenIfProviderDoesNotReturn(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	driver := aitest.New(func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
		close(entered)
		<-release
		return aitest.Says(routineQuestionAnswer)(ctx, req)
	})
	m := autopilotQuestionModel(t, driver, false)
	prompt := mainAgentQuestion(t.Context(), m)
	cmd := m.enqueueUserPrompt(prompt)
	result := make(chan tea.Msg, 1)
	go func() { result <- cmd() }()
	deadline := time.After(agentQuestionBudget + 2*time.Second)
	select {
	case <-entered:
	case <-deadline:
		t.Fatal("copilot attempt did not dispatch")
	}
	select {
	case result := <-result:
		msg := result.(autopilotQuestionMsg)
		if !errors.Is(msg.err, context.DeadlineExceeded) {
			t.Fatalf("expected question timeout, got %v", msg.err)
		}
		m.handleAutopilotQuestion(msg)
	case <-deadline:
		t.Fatal("modal depended on a provider that ignored cancellation")
	}
	if !m.conv.Modal.Question.IsActive() || len(prompt.Question.Reply) != 0 {
		t.Fatal("deadline did not give the original question to the human")
	}
}

func TestAutopilotQuestionLateAnswerCannotReachAnotherInteraction(t *testing.T) {
	driver := aitest.New(aitest.Says(routineQuestionAnswer))
	m := autopilotQuestionModel(t, driver, false)
	ctx, cancel := context.WithCancel(t.Context())
	first := mainAgentQuestion(ctx, m)
	msg := m.enqueueUserPrompt(first)().(autopilotQuestionMsg)
	if msg.err != nil || len(msg.answers) == 0 {
		t.Fatalf("fixture did not produce a valid late answer: %+v", msg)
	}
	cancel()
	second := mainAgentQuestion(t.Context(), m) // same display IDs, different owner request
	m.env.SessionPermissions.SetMode(setting.ModeNormal)
	m.enqueueUserPrompt(second)
	m.handleAutopilotQuestion(msg)
	if !m.conv.Modal.Question.IsActive() || m.userPrompts.active != second || len(second.Question.Reply) != 0 {
		t.Fatal("late answer affected a different question")
	}
}
