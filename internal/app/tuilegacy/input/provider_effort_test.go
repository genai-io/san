package input

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/llm"
)

func effortSelector(t *testing.T) (*ProviderSelector, *llm.Store) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	store, err := llm.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	s := NewProviderSelector()
	s.store, s.active, s.activeTab = store, true, providerTabModels
	s.width, s.height = 100, 30
	s.allModels = []providerModelItem{
		{ID: "plain", DisplayName: "Plain", ContextWindow: 128_000},
		{ID: "sol", DisplayName: "Sol", ContextWindow: 500_000, Thinks: true, IsCurrent: true,
			Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
	}
	s.visibleItems = []providerListItem{{Kind: providerItemModel, Model: &s.allModels[0]}, {Kind: providerItemModel, Model: &s.allModels[1]}}
	s.modelColumns = measureModelColumns(s.visibleItems, s.panel().ContentWidth())
	return &s, store
}

func TestModelsArrowKeysStepThinkingLevel(t *testing.T) {
	s, store := effortSelector(t)
	s.focusCurrentModel()
	if s.selectedIdx != 1 {
		t.Fatalf("picker opened on row %d, not the current model", s.selectedIdx)
	}
	row := xansi.Strip(s.renderModelRow(s.visibleItems[1], true))
	if !strings.Contains(row, "‹ medium ›") || strings.Contains(row, "thinking") {
		t.Fatalf("focused row should show a stepper instead of a label: %q", row)
	}
	cmd := s.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyRight})
	if cmd == nil {
		t.Fatal("→ did not change the level")
	}
	if msg, ok := cmd().(providerThinkingEffortChangedMsg); !ok || msg.ModelID != "sol" || msg.Effort != "high" {
		t.Fatalf("unexpected message %#v", cmd())
	}
	if store.ThinkingEffort("sol") != "high" || s.activeTab != providerTabModels {
		t.Fatal("→ must save the level and stay on the Models tab")
	}
	if row := xansi.Strip(s.renderModelRow(s.visibleItems[1], true)); !strings.Contains(row, "‹ high") || strings.Contains(row, "›") {
		t.Fatalf("top rung should drop the right arrow: %q", row)
	}
	if s.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyRight}) != nil {
		t.Fatal("the ladder must clamp at its top")
	}
	if row := xansi.Strip(s.renderModelRow(s.visibleItems[1], false)); strings.ContainsAny(row, "‹›") || !strings.Contains(row, "high") {
		t.Fatalf("unfocused row should show the bare level: %q", row)
	}
	s.selectedIdx = 0
	if s.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyLeft}) != nil || s.activeTab != providerTabModels {
		t.Fatal("← on a model without a ladder must do nothing")
	}
	if s.HandleKeypress(tea.KeyPressMsg{Code: tea.KeyTab}); s.activeTab != providerTabProviders {
		t.Fatal("Tab still switches tabs")
	}
}
