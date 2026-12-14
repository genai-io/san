// Suggest predicts the next input outside AutoPilot and shows it as ghost text
// (Tab accepts it). The side request reuses the main conversation's prompt.
package tuilegacy

import (
	"context"

	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/autopilot"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
)

func (m *model) promptSuggestionEnabled() bool {
	return m.env.AutoPilot.Steers.SuggestOn() && !m.autopilotEngaged()
}

func (m *model) clearPromptSuggestion() {
	m.suggestOwed = false
	m.userInput.PromptSuggestion.Clear()
}

func (m *model) startPromptSuggestion() tea.Cmd {
	if m.env.LLMProvider == nil || !m.promptSuggestionEnabled() {
		return nil
	}
	// Nobody reads ghost text in an unfocused terminal; it is fetched on return.
	if !m.unfocusedSince.IsZero() {
		m.suggestOwed = true
		return nil
	}
	if m.assistantReplies() < 2 {
		return nil
	}
	req := m.newAsideRequest(session.PurposeSuggest, true, autopilot.SuggestionPrompt())
	return m.userInput.PromptSuggestion.Start(func(ctx context.Context) (string, error) {
		resp, err := req.complete(ctx)
		if err != nil {
			closeAside(req.snapshot.Recording())
			return "", err
		}
		if finishErr := req.snapshot.Recording().Finish(context.WithoutCancel(ctx)); finishErr != nil {
			return "", finishErr
		}
		return resp.Content.Text(), nil
	})
}

// owedSuggestion fetches the hint skipped while the terminal was unfocused,
// unless a turn is at work: its end fetches one anyway.
func (m *model) owedSuggestion() tea.Cmd {
	owed := m.suggestOwed
	m.suggestOwed = false
	if !owed || m.conv.Stream.Active {
		return nil
	}
	return m.startPromptSuggestion()
}

// assistantReplies counts the assistant's messages in the conversation.
func (m *model) assistantReplies() int {
	n := 0
	for _, msg := range m.conv.Messages {
		if msg.Role == core.ChatAssistant {
			n++
		}
	}
	return n
}
