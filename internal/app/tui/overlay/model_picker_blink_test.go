package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestAutoTabSystem1AndSystem2AndRolesDeskSlot(t *testing.T) {
	choices := []ModelChoice{
		{ProviderID: "anthropic", ProviderName: "Anthropic", AuthMethod: "api_key", ModelID: "claude-haiku-4-5", Display: "Claude Haiku 4.5"},
		{ProviderID: "anthropic", ProviderName: "Anthropic", AuthMethod: "api_key", ModelID: "claude-opus-5", Display: "Claude Opus 5"},
	}
	var savedInst string
	p := NewModelPicker(choices, nil, ModelPickerCallbacks{
		OnUpdateAutoInstruction: func(inst string) { savedInst = inst },
	})
	p.SetAutoConfig(AutoPoolConfig{
		MainLabel: "Claude Opus 5",
		Entries: []setting.AutoModelEntry{
			{Model: "anthropic:api_key/claude-opus-5"},
		},
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotBlink:    {Model: "anthropic:api_key/claude-haiku-4-5", Effort: "low"},
			setting.SlotSubagent: {Model: setting.AutoRouteName},
			setting.SlotDesk:     {Model: setting.AutoRouteName},
		},
	})

	ctx := tui.RenderContext{}

	// Models tab must only show real providers/models and omit Auto · Virtual Provider.
	modelsOut := ansi.Strip(strings.Join(p.Render(ctx, 110), "\n"))
	if strings.Contains(modelsOut, "Auto · Virtual Provider") {
		t.Fatalf("Models tab should not show Auto · Virtual Provider:\n%s", modelsOut)
	}

	// Auto tab shows activation row, uniform Fast model (System 1), Reasoning models (System 2),
	// and the System 1 → System 2 instruction section, with no role list.
	p.switchToTab(modelTabAuto)
	autoOut := ansi.Strip(strings.Join(p.Render(ctx, 110), "\n"))
	for _, want := range []string{"[ ] Use Auto for this session", "Fast model (System 1)", "Reasoning models (System 2)", "1 selected", "Switch rule", "Fast → Reasoning · default"} {
		if !strings.Contains(autoOut, want) {
			t.Fatalf("expected %q in Auto tab:\n%s", want, autoOut)
		}
	}
	if strings.Contains(autoOut, "Subagents") || strings.Contains(autoOut, "Desk") {
		t.Fatalf("Auto tab must not list roles:\n%s", autoOut)
	}

	// Focus instruction row, preview right pane, edit inline, save, and reset.
	for i, r := range p.autoConfigRows {
		if r.kind == autoConfigInstruction {
			p.autoConfigSelected = i
			p.Changed()
			break
		}
	}
	previewOut := ansi.Strip(strings.Join(p.Render(ctx, 110), "\n"))
	if !strings.Contains(previewOut, "Fast (System 1) → Reasoning (System 2)") {
		t.Fatalf("expected instruction preview title in right pane:\n%s", previewOut)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	p.HandlePaste(term.PasteEvent{Text: "Prefer fast model for docs and quick Q&A."})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if savedInst != "Prefer fast model for docs and quick Q&A." {
		t.Fatalf("savedInst = %q, want custom instruction", savedInst)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	if savedInst != "" {
		t.Fatalf("expected Backspace to reset instruction to default, got %q", savedInst)
	}

	// Roles tab in normal mode renders only the 5 session roles (plus Current (Main) row) and omits Desk.
	p.switchToTab(modelTabSlots)
	rolesOut := ansi.Strip(strings.Join(p.Render(ctx, 110), "\n"))
	for _, want := range []string{"Current (Main)  Claude Opus 5", "Subagents", "Compaction", "Reflect", "Autopilot", "Image"} {
		if !strings.Contains(rolesOut, want) {
			t.Fatalf("expected %q in flat Roles tab:\n%s", want, rolesOut)
		}
	}
	for _, hidden := range []string{"General", "Desk", "System 1 (Blink)", "Branch summary", "Btw", "Suggest", "Recall", "Memory", "Skill", "Recap", "Judge", "Steer"} {
		if strings.Contains(rolesOut, hidden) {
			t.Fatalf("Roles tab should omit %q by default:\n%s", hidden, rolesOut)
		}
	}

	// Roles tab in Desk mode shows Current (Desk) plus only Desk and Compaction by default.
	p.SetAutoConfig(AutoPoolConfig{
		DeskMode:  true,
		MainLabel: "Claude Haiku 4.5 (low)",
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotDesk: {Model: setting.AutoRouteName},
		},
	})
	deskRolesOut := ansi.Strip(strings.Join(p.Render(ctx, 110), "\n"))
	if !strings.Contains(deskRolesOut, "Current (Desk)  Claude Haiku 4.5 (low)") || !strings.Contains(deskRolesOut, "Desk") || !strings.Contains(deskRolesOut, "Compaction") {
		t.Fatalf("expected flat Desk Roles list with Current (Desk), Desk, and Compaction:\n%s", deskRolesOut)
	}
	for _, hidden := range []string{"General", "Btw", "Subagents", "Reflect", "Autopilot", "Branch summary", "Suggest", "Image"} {
		if strings.Contains(deskRolesOut, hidden) {
			t.Fatalf("Desk Roles tab should omit %q by default:\n%s", hidden, deskRolesOut)
		}
	}
}
