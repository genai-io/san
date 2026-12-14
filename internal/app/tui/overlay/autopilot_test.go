package overlay

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func testCtx(w, h int) tui.RenderContext {
	return tui.RenderContext{
		Viewport: term.Size{Width: w, Height: h},
	}
}

func renderPlain(c tui.Component, w, h int) string {
	lines := c.Render(testCtx(w, h), w).Rows
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = ansi.Strip(l)
	}
	return strings.Join(out, "\n")
}

func TestAutopilotMenuCanonicalSectionsAndRows(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p := NewAutopilot(setting.AutoPilotSettings{}, AutopilotCallbacks{
		Driving: false,
	})
	p.SetFocused(true)

	got := renderPlain(p, 102, 36)
	for _, want := range []string{
		"✦ Autopilot",
		"ALWAYS",
		"Suggest",
		"your next input · Tab to accept",
		"WHILE IT DRIVES · shift+tab to drive",
		"Mission",
		"the goal it works toward",
		"not set · Enter to write",
		"System",
		"(system prompt)",
		"built-in",
		"Model",
		"same as session",
		"Review tool calls",
		"Shell prompts",
		"Answer agent questions",
		"Advance mission",
		"needs a mission",
		"Save preset…",
		"Load preset…",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("canonical menu missing %q:\n%s", want, got)
		}
	}

	// Verify no row exceeds card width on narrow or wide widths.
	for _, w := range []int{56, 72, 102} {
		for i, row := range p.Render(testCtx(w, 24), w).Rows {
			if rw := ansi.Width(row); rw > w {
				t.Errorf("width %d row %d overflowed: got %d cols (%q)", w, i, rw, ansi.Strip(row))
			}
		}
	}
}

func TestAutopilotDrivingModeAndAdvanceMissionLadder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var saved setting.AutoPilotSettings
	savedCalled := false
	closed := false

	p := NewAutopilot(setting.AutoPilotSettings{
		Mission: "fix all failing tests",
	}, AutopilotCallbacks{
		Driving: true,
		OnSave: func(cfg setting.AutoPilotSettings) {
			saved = cfg
			savedCalled = true
		},
		OnClose: func() { closed = true },
	})
	p.SetFocused(true)

	got := renderPlain(p, 102, 36)
	if !strings.Contains(got, "while you drive") || strings.Contains(got, "shift+tab to drive") {
		t.Fatalf("expected driving-mode labels, got:\n%s", got)
	}
	if !strings.Contains(got, "20-turn limit") {
		t.Fatalf("expected default 20-turn limit for Advance mission:\n%s", got)
	}

	// Navigate down to Advance mission (Suggest -> Mission -> System -> Model -> Review -> Shell -> Answer -> Advance = 7 downs).
	for range 7 {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	// Toggle Advance mission on and step continuation limit up (20 -> 50 -> 100 -> no limit).
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})

	after := renderPlain(p, 102, 36)
	if !strings.Contains(after, "no limit") {
		t.Fatalf("expected no limit after stepping right to end of ladder:\n%s", after)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if !savedCalled || !closed {
		t.Fatalf("expected Esc to save (%v) and close (%v)", savedCalled, closed)
	}
	if !saved.Steers.TurnEnd || !saved.ContinuationsUnlimited() {
		t.Fatalf("unexpected saved config: TurnEnd=%v MaxContinuations=%d", saved.Steers.TurnEnd, saved.MaxContinuations)
	}
}

func TestAutopilotMissionSystemModelAndPresetSubViews(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var saved setting.AutoPilotSettings

	p := NewAutopilot(setting.AutoPilotSettings{}, AutopilotCallbacks{
		Driving: true,
		ModelSource: func() []string {
			return []string{"anthropic/claude-haiku-4-5", "openai/gpt-5-mini"}
		},
		EffortSource: func(ref string) []string {
			if ref == "anthropic/claude-haiku-4-5" {
				return []string{"low", "medium", "high"}
			}
			return nil
		},
		RefineMission: func(_ context.Context, draft string, deliver func(string, error)) {
			deliver("Refined: "+draft, nil)
		},
		OnSave: func(cfg setting.AutoPilotSettings) { saved = cfg },
	})
	p.SetFocused(true)

	// 1. Open Mission editor (1 down from Suggest -> Mission), type draft, Ctrl+R refine, Enter to commit.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if got := renderPlain(p, 96, 30); !strings.Contains(got, "Autopilot  ›  Mission") {
		t.Fatalf("expected Mission breadcrumb:\n%s", got)
	}
	for _, r := range "ship tests" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'r', Mod: term.ModCtrl})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if savedMission := p.snap.Mission; savedMission != "Refined: ship tests" {
		t.Fatalf("mission = %q, want %q", savedMission, "Refined: ship tests")
	}

	// 2. Open System prompt editor (1 down -> System), verify note, Esc without editing keeps built-in.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if got := renderPlain(p, 96, 30); !strings.Contains(got, "Safety rules are fixed") {
		t.Fatalf("expected fixed safety rules note:\n%s", got)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if p.snap.SystemPrompt != "" {
		t.Fatalf("unchanged system prompt should stay empty (built-in), got %q", p.snap.SystemPrompt)
	}

	// 3. Open Model picker (1 down -> Model), pick anthropic -> claude-haiku-4-5 -> low.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	p.HandleKey(term.KeyEvent{Code: term.KeyDown}) // session model -> anthropic
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if got := renderPlain(p, 96, 30); !strings.Contains(got, "Model › anthropic") {
		t.Fatalf("expected provider breadcrumb:\n%s", got)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter}) // claude-haiku-4-5 -> effort picker
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})  // default -> low
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if p.snap.Model != "anthropic/claude-haiku-4-5" || p.snap.ThinkingEffort != "low" {
		t.Fatalf("picked model=%q effort=%q, want anthropic/claude-haiku-4-5 low", p.snap.Model, p.snap.ThinkingEffort)
	}

	// 4. Save preset (5 downs: Review -> Shell -> Answer -> Advance -> Save preset…).
	for range 5 {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	for _, r := range "ci-fix" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if got := renderPlain(p, 96, 30); !strings.Contains(got, "1 saved") {
		t.Fatalf("expected preset count to update to 1 saved:\n%s", got)
	}

	// 5. Save and close.
	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if saved.Model != "anthropic/claude-haiku-4-5" || saved.Mission != "Refined: ship tests" {
		t.Fatalf("unexpected final saved config: %+v", saved)
	}
}
