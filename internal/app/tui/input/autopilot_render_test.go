package input

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestAutopilotResizeKeepsFrameWithinTerminal(t *testing.T) {
	p := NewAutopilotSelector()
	p.Enter(120, 40)

	p.Resize(68, 28)
	rendered := p.Render()

	if got := lipgloss.Width(rendered); got != 68 {
		t.Fatalf("rendered width = %d, want 68", got)
	}
	if got := lipgloss.Height(rendered); got != 26 {
		t.Fatalf("rendered height = %d, want 26", got)
	}
}

func TestAutopilotNarrowFrameDoesNotOverflowTerminal(t *testing.T) {
	p := NewAutopilotSelector()
	p.Enter(60, 28)

	if got := lipgloss.Width(p.Render()); got != 60 {
		t.Fatalf("rendered width = %d, want 60", got)
	}
}

func TestAutopilotSuggestShowsPauseNote(t *testing.T) {
	p := NewAutopilotSelector()
	p.SetEngagedSource(func() bool { return true })
	p.Enter(60, 28)

	rendered := p.Render()
	if !strings.Contains(rendered, "paused in Autopilot") || strings.Contains(rendered, "Tab to accept") {
		t.Fatal("Suggest should explain the pause instead of showing the accept shortcut")
	}
	if got := lipgloss.Width(rendered); got != 60 {
		t.Fatalf("rendered width = %d, want 60", got)
	}
}

// The menu separates input suggestions from driving controls. The System row
// labels the editable portion of the system prompt.
func TestAutopilotMenuGroups(t *testing.T) {
	p := NewAutopilotSelector()
	p.Enter(120, 40)

	rendered := p.Render()
	if strings.Contains(rendered, "Recap") {
		t.Error("Recap settings belong in /reflect, not Autopilot")
	}
	for _, want := range []string{"ALWAYS", "your next input · Tab to accept", "WHILE IT DRIVES", "shift+tab to drive", "(system prompt)", "Continue", "Load preset…"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("menu is missing %q", want)
		}
	}

	p.openSystemPrompt()
	if !strings.Contains(p.Render(), "Safety rules are fixed") {
		t.Error("the system prompt editor does not say the safety rules are fixed")
	}
}
