package input

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/command"
)

func TestSideCommandsRunMidTurn(t *testing.T) {
	for in, want := range map[string]bool{"/btw why?": true, "/recap": true, "/group join shop": true, "/grouping": false, "/compact": false} {
		if got := IsSideCommand(in); got != want {
			t.Errorf("IsSideCommand(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestExecuteCustomCommandExpandsTemplateArgs(t *testing.T) {
	inputModel := &Model{}
	ctrl := NewSlashCommandController(SlashCommandEnv{Input: inputModel})
	pc := &command.CustomCommand{
		Name: "review",
		Body: "Focus on $1 in ${2:-repo} ($ARGUMENTS).",
	}
	ctrl.executeCustomCommand(pc, `"race condition" internal/runtime`)
	want := "Focus on race condition in internal/runtime (\"race condition\" internal/runtime)."
	if !strings.Contains(inputModel.Skill.PendingInstructions, want) {
		t.Fatalf("PendingInstructions = %q, want substring %q", inputModel.Skill.PendingInstructions, want)
	}
	if inputModel.Skill.PendingArgs != `/review "race condition" internal/runtime` {
		t.Fatalf("PendingArgs = %q", inputModel.Skill.PendingArgs)
	}
}
