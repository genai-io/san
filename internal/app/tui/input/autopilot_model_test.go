package input

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/setting"
)

func newModelPickPanel() AutopilotSelector {
	p := NewAutopilotSelector()
	p.SetModelSource(func() []string {
		return []string{"anthropic/claude-haiku-4-5", "openai/gpt-5-mini", "openai/gpt-5-nano"}
	})
	p.SetEffortSource(func(ref string) []string {
		if ref == "openai/gpt-5-mini" {
			return []string{"low", "medium", "high"}
		}
		return nil
	})
	p.Enter(120, 40)
	return p
}

func press(p *AutopilotSelector, keys ...tea.KeyPressMsg) {
	for _, k := range keys {
		p.HandleKeypress(k)
	}
}

func typeText(p *AutopilotSelector, s string) {
	for _, r := range s {
		p.HandleKeypress(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

var (
	keyDown  = tea.KeyPressMsg{Code: tea.KeyDown}
	keyEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
	keyEsc   = tea.KeyPressMsg{Code: tea.KeyEscape}
	keySpace = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	keyLeft  = tea.KeyPressMsg{Code: tea.KeyLeft}
	keyRight = tea.KeyPressMsg{Code: tea.KeyRight}
)

// rowIndex finds a menu row by label so tests don't hard-code positions.
func rowIndex(t *testing.T, p *AutopilotSelector, label string) int {
	t.Helper()
	for i, r := range p.rows() {
		if r.label == label {
			return i
		}
	}
	t.Fatalf("no %q row", label)
	return -1
}

func TestAutopilotModelPickProviderModelThinking(t *testing.T) {
	p := newModelPickPanel()
	p.beginModelPick()

	// Rows: session model, anthropic, openai → openai, filter "mini", then a rung.
	press(&p, keyDown, keyDown, keyEnter)
	if p.pickVendor != "openai" {
		t.Fatalf("pickVendor = %q, want openai", p.pickVendor)
	}
	typeText(&p, "mini")
	press(&p, keyEnter)
	if p.pickModel != "openai/gpt-5-mini" {
		t.Fatalf("a reasoning model should open its thinking rungs, pickModel = %q", p.pickModel)
	}
	press(&p, keyDown, keyEnter) // default, low → low

	if p.snap.Model != "openai/gpt-5-mini" || p.snap.ThinkingEffort != "low" {
		t.Fatalf("model = %q effort = %q, want openai/gpt-5-mini low", p.snap.Model, p.snap.ThinkingEffort)
	}
	if p.view != apMenu {
		t.Fatalf("view = %v, want menu after pick", p.view)
	}

	// A model that doesn't reason skips the rung step and drops the old rung.
	p.beginModelPick()
	p.modelCursor = 1 // anthropic
	press(&p, keyEnter, keyEnter)
	if p.snap.Model != "anthropic/claude-haiku-4-5" || p.snap.ThinkingEffort != "" {
		t.Fatalf("model = %q effort = %q, want haiku with no rung", p.snap.Model, p.snap.ThinkingEffort)
	}

	// The provider list's first row resets to the session model.
	p.beginModelPick()
	p.modelCursor = 0
	press(&p, keyEnter)
	if p.snap.Model != "" {
		t.Fatalf("model = %q, want empty (session model)", p.snap.Model)
	}
}

func TestAutopilotEscSaves(t *testing.T) {
	p := newModelPickPanel()
	if cmd := p.HandleKeypress(keyEsc); p.IsActive() || cmd != nil {
		t.Fatal("esc on an unedited panel should close without a save")
	}

	p.Enter(120, 40)
	p.snap.Model = "anthropic/claude-haiku-4-5"
	cmd := p.HandleKeypress(keyEsc)
	if p.IsActive() || cmd == nil {
		t.Fatal("esc on an edited panel should dismiss it and save")
	}
	if msg, ok := cmd().(AutopilotSavedMsg); !ok || msg.Config.Model != "anthropic/claude-haiku-4-5" {
		t.Fatalf("esc emitted %#v, want AutopilotSavedMsg with the picked model", cmd())
	}
}

// Enter works the row like space, so a reflexive enter opens or toggles
// rather than closing the panel.
func TestAutopilotEnterWorksTheRow(t *testing.T) {
	p := newModelPickPanel()
	p.cursor = rowIndex(t, &p, "Mission")
	if cmd := p.HandleKeypress(keyEnter); !p.IsActive() || cmd != nil {
		t.Fatal("enter should act on the row, not close the panel")
	}
	if p.view == apMenu {
		t.Fatal("enter on Mission should open its editor")
	}
}

func TestAutopilotAnswerSwitchesAreIndependent(t *testing.T) {
	p := newModelPickPanel()
	shell := rowIndex(t, &p, "Shell prompts")
	question := rowIndex(t, &p, "Answer agent questions")

	p.cursor = shell
	press(&p, keySpace)
	if !p.rows()[shell].on || p.rows()[question].on {
		t.Fatal("enabling shell replies should leave agent questions off")
	}
	p.cursor = question
	press(&p, keyEnter)
	if !p.rows()[shell].on || !p.rows()[question].on {
		t.Fatal("enabling agent answers should leave shell replies on")
	}
	p.cursor = shell
	press(&p, keySpace)
	if p.rows()[shell].on || !p.rows()[question].on {
		t.Fatal("disabling shell replies should leave agent answers on")
	}

	cmd := p.HandleKeypress(keyEsc)
	if cmd == nil {
		t.Fatal("changing the answer switches should save")
	}
	msg, ok := cmd().(AutopilotSavedMsg)
	if !ok || msg.Config.Steers.BashPrompt || !msg.Config.Steers.Question {
		t.Fatalf("saved config should keep the switches independent: %+v", msg)
	}
}

func TestAutopilotContinueNeedsMissionAndStepsItsCap(t *testing.T) {
	p := newModelPickPanel()
	p.cursor = rowIndex(t, &p, "Advance mission")
	press(&p, keySpace)
	if p.snap.Steers.TurnEnd {
		t.Fatal("Continue turned on without a mission")
	}

	p.snap.Mission = "ship the release"
	press(&p, keySpace)
	if !p.snap.Steers.TurnEnd {
		t.Fatal("Continue did not turn on with a mission")
	}

	// Default 20 → 50 → 100 → no limit, and back down.
	press(&p, keyRight, keyRight, keyRight)
	if !p.snap.ContinuationsUnlimited() {
		t.Fatalf("cap = %d, want no limit", p.snap.MaxContinuations)
	}
	press(&p, keyLeft)
	if p.snap.MaxContinuations != 100 {
		t.Fatalf("cap = %d, want 100", p.snap.MaxContinuations)
	}
	p.snap.MaxContinuations = 37 // hand-set, off the ladder
	press(&p, keyLeft)
	if p.snap.MaxContinuations != 20 {
		t.Fatalf("cap = %d, want 20 (nearest rung below 37)", p.snap.MaxContinuations)
	}
}

func TestAutopilotMissionRowShowsState(t *testing.T) {
	p := newModelPickPanel()
	if got := p.missionValue(); !strings.HasPrefix(got, "not set") {
		t.Fatalf("empty mission reads %q", got)
	}
	p.snap.Mission = "ship it"
	p.snap.MissionState = setting.MissionRunning
	p.baseline = p.snap.Clone()
	if got := p.missionValue(); got != "ship it · running" {
		t.Fatalf("mission reads %q, want running", got)
	}
	p.snap.Mission = "ship the docs" // an edit starts over
	if got := p.missionValue(); got != "ship the docs · ready" {
		t.Fatalf("edited mission reads %q, want ready", got)
	}
}
