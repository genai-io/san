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
	labels := []string{"Review tool calls", "Shell prompts", "Answer agent questions", "Advance mission"}
	for _, width := range []int{48, 60, 68, 120} {
		p := NewAutopilotSelector()
		p.Enter(width, 28)
		rendered := p.Render()
		if got := lipgloss.Width(rendered); got != width {
			t.Errorf("rendered width = %d, want %d", got, width)
		}
		rest := rendered
		for _, label := range labels {
			var found bool
			_, rest, found = strings.Cut(rest, label)
			if !found {
				t.Fatalf("width %d: missing or out-of-order label %q", width, label)
			}
		}
	}
}

func TestAutopilotSuggestShowsModeNote(t *testing.T) {
	p := NewAutopilotSelector()
	p.SetEngagedSource(func() bool { return true })
	p.Enter(60, 28)

	rendered := p.Render()
	if !strings.Contains(rendered, "while you drive") || strings.Contains(rendered, "Tab to accept") {
		t.Fatal("Suggest should show when it applies instead of showing the accept shortcut")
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
	for _, want := range []string{"ALWAYS", "your next input · Tab to accept", "WHILE IT DRIVES", "shift+tab to drive", "(system prompt)", "Advance mission", "Load preset…"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("menu is missing %q", want)
		}
	}

	p.openSystemPrompt()
	if !strings.Contains(p.Render(), "Safety rules are fixed") {
		t.Error("the system prompt editor does not say the safety rules are fixed")
	}
}
