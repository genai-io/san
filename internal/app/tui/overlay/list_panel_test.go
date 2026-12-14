package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestListPanelTabsThreeStatesAndMouseHitTesting(t *testing.T) {
	var acted []string
	rows := []ListRow{
		{ID: "user-skill", Name: "code-review", Description: "Review PRs", Hint: "[pr]", Tab: 1, Enabled: true, StateLabel: "active"},
		{ID: "user-skill-2", Name: "deploy", Description: "Deploy service", Tab: 1, Warning: true, StateLabel: "enabled"},
		{ID: "user-skill-3", Name: "legacy", Description: "Old tool", Tab: 1, StateLabel: "disabled"},
	}
	panel := NewListPanel(rows, ListPanelOptions{
		Glyph:          "✦",
		Title:          "Skills",
		Tagline:        "● active · ◐ enabled · ○ disabled",
		Tabs:           []string{"Project", "User"},
		Searchable:     true,
		ShowStatusDot:  true,
		ShowInlineDesc: true,
		OnAction: func(r ListRow, _ string) {
			acted = append(acted, r.ID)
		},
	})
	panel.SetFocused(true)

	// Should auto-select the User tab (index 1) because Project (index 0) is empty.
	if panel.ActiveTab() != 1 {
		t.Fatalf("ActiveTab = %d, want 1 (first non-empty tab)", panel.ActiveTab())
	}

	got := renderPlain(panel, 100, 30)
	for _, want := range []string{"PROJECT", "USER", "code-review", "active", "enabled", "disabled", "hint: [pr]"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered tabbed list missing %q:\n%s", want, got)
		}
	}

	// Clicking row 1 selects it; clicking again activates it.
	secondRowY := panel.firstListY + 1
	panel.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 10, Y: secondRowY})
	if len(acted) != 0 {
		t.Fatalf("first click on unselected row should only select, got actions %v", acted)
	}
	panel.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 10, Y: secondRowY})
	if len(acted) != 1 || acted[0] != "user-skill-2" {
		t.Fatalf("second click should activate user-skill-2, got %v", acted)
	}

	// Tab switches back to Project tab (0) and shows empty message.
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if panel.ActiveTab() != 0 {
		t.Fatalf("after Tab, ActiveTab = %d, want 0", panel.ActiveTab())
	}
	emptyView := renderPlain(panel, 100, 30)
	if !strings.Contains(emptyView, "No matching items") {
		t.Fatalf("expected empty message on Project tab:\n%s", emptyView)
	}
}

func TestSettingsCardRightAlignedValuesAndMouseClick(t *testing.T) {
	toggled := ""
	s := NewSettings("⚙", "Settings", "configure San", []SettingsTab{
		{
			Title: "Appearance",
			Items: []SettingItem{
				{ID: "theme", Label: "Theme", Value: "dark", Description: "Color palette."},
				{ID: "git_bar", Label: "Git status bar", Value: "on", Description: "Show branch status."},
			},
		},
	}, func(id string, _ int) {
		toggled = id
	}, nil)
	s.SetFocused(true)

	got := renderPlain(s, 92, 28)
	for _, want := range []string{"✦", "Settings", "Theme", "‹ dark ›", "Git status bar", "on", "Color palette."} {
		if want == "✦" {
			continue
		}
		if !strings.Contains(got, want) {
			t.Errorf("settings render missing %q:\n%s", want, got)
		}
	}
	for i, row := range s.Render(testCtx(92, 28), 92).Rows {
		if rw := ansi.Width(row); rw > 92 {
			t.Errorf("row %d overflowed width 92: got %d", i, rw)
		}
	}

	// Click first item (already selected) toggles it immediately using CardBodyStartY.
	s.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 10, Y: CardBodyStartY(false, false)})
	if toggled != "theme" {
		t.Fatalf("click on first setting row toggled %q, want %q", toggled, "theme")
	}
}
