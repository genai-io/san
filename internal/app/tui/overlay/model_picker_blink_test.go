package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestAutoTabSystem1AndSystem2AndRolesDeskSlot(t *testing.T) {
	choices := []ModelChoice{
		{ProviderID: "anthropic", ProviderName: "Anthropic", AuthMethod: "api_key", ModelID: "claude-haiku-4-5", Display: "Claude Haiku 4.5"},
		{ProviderID: "anthropic", ProviderName: "Anthropic", AuthMethod: "api_key", ModelID: "claude-opus-5", Display: "Claude Opus 5"},
	}
	p := NewModelPicker(choices, nil, ModelPickerCallbacks{})
	p.SetAutoConfig(AutoPoolConfig{
		MainLabel: "Claude Opus 5",
		Entries: []setting.AutoModelEntry{
			{Model: "anthropic:api_key/claude-opus-5"},
		},
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotRouter:   {Model: "anthropic:api_key/claude-haiku-4-5", Effort: "low"},
			setting.SlotSubagent: {Model: setting.AutoRouteName},
			setting.SlotDesk:     {Model: setting.AutoRouteName},
		},
	})

	ctx := tui.RenderContext{}

	// Auto tab shows Fast model (System 1) and Reasoning models (System 2), with no role list.
	p.switchToTab(modelTabAuto)
	autoOut := ansi.Strip(strings.Join(p.Render(ctx, 110), "\n"))
	if !strings.Contains(autoOut, "Fast model (System 1)") || !strings.Contains(autoOut, "Reasoning models (1) · System 2") {
		t.Fatalf("expected Fast/Reasoning System 1/2 headers in Auto tab:\n%s", autoOut)
	}
	if strings.Contains(autoOut, "Subagents") || strings.Contains(autoOut, "Desk") {
		t.Fatalf("Auto tab must not list roles:\n%s", autoOut)
	}

	// Roles tab in normal mode renders flat list starting with single-line Current (Main) row.
	p.switchToTab(modelTabSlots)
	rolesOut := ansi.Strip(strings.Join(p.Render(ctx, 110), "\n"))
	if !strings.Contains(rolesOut, "Current (Main)  Claude Opus 5") || !strings.Contains(rolesOut, "Desk") || !strings.Contains(rolesOut, "Reflect") {
		t.Fatalf("expected flat Roles list with Current (Main), Desk, and Reflect:\n%s", rolesOut)
	}
	if strings.Contains(rolesOut, "General") || strings.Contains(rolesOut, "System 1 (Blink)") || strings.Contains(rolesOut, "Branch summary") {
		t.Fatalf("Roles tab should omit General header, duplicate System 1, and unset Branch summary:\n%s", rolesOut)
	}

	// Roles tab in Desk mode renders flat list starting with single-line Current (Desk) row and hides single-repo roles.
	p.SetAutoConfig(AutoPoolConfig{
		DeskMode:  true,
		MainLabel: "Claude Haiku 4.5 (low)",
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotDesk: {Model: setting.AutoRouteName},
		},
	})
	deskRolesOut := ansi.Strip(strings.Join(p.Render(ctx, 110), "\n"))
	if !strings.Contains(deskRolesOut, "Current (Desk)  Claude Haiku 4.5 (low)") || !strings.Contains(deskRolesOut, "Desk") || !strings.Contains(deskRolesOut, "Compaction") || !strings.Contains(deskRolesOut, "Btw") {
		t.Fatalf("expected flat Desk Roles list with Current (Desk) and Desk-relevant roles:\n%s", deskRolesOut)
	}
	if strings.Contains(deskRolesOut, "General") {
		t.Fatalf("Desk Roles tab should omit General section header:\n%s", deskRolesOut)
	}
	for _, hidden := range []string{"Subagents", "Reflect", "Autopilot", "Branch summary", "Suggest", "Image"} {
		if strings.Contains(deskRolesOut, hidden) {
			t.Fatalf("Desk Roles tab should hide single-repo role %q:\n%s", hidden, deskRolesOut)
		}
	}
}
