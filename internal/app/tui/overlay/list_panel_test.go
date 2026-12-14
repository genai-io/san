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
	for _, want := range []string{"⚙", "Settings", "Theme", "‹ dark ›", "Git status bar", "on", "Color palette."} {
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

func TestListPanelSteadyHeightAcrossNavigationScrollStatusAndTabs(t *testing.T) {
	rows := []ListRow{
		{ID: "s1", Name: "short", Description: "One line.", Tab: 1, Enabled: true},
		{ID: "s2", Name: "long-desc", Description: strings.Repeat("Detailed description text ", 8), Hint: "[arg]", Tab: 1, Warning: true},
		{ID: "s3", Name: "no-desc", Description: "", Tab: 1},
		{ID: "s4", Name: "s4", Description: "Desc 4", Tab: 1, Enabled: true},
		{ID: "s5", Name: "s5", Description: "Desc 5", Hint: "[x]", Tab: 1, Enabled: true},
		{ID: "s6", Name: "s6", Description: "Desc 6", Tab: 1, Enabled: true},
		{ID: "s7", Name: "s7", Description: "Desc 7", Tab: 1, Enabled: true},
		{ID: "s8", Name: "s8", Description: "Desc 8", Tab: 1, Enabled: true},
		{ID: "s9", Name: "s9", Description: "Desc 9", Tab: 1, Enabled: true},
		{ID: "s10", Name: "s10", Description: "Desc 10", Tab: 1, Enabled: true},
		{ID: "s11", Name: "s11", Description: "Desc 11", Tab: 1, Enabled: true},
		{ID: "s12", Name: "s12", Description: "Desc 12", Tab: 1, Enabled: true},
	}
	panel := NewListPanel(rows, ListPanelOptions{
		Glyph:          "✦",
		Title:          "Skills",
		Tagline:        "● active · ◐ enabled · ○ disabled",
		Tabs:           []string{"Project", "User"},
		Searchable:     true,
		ShowStatusDot:  true,
		ShowInlineDesc: true,
	})
	panel.SetFocused(true)

	ctx := testCtx(102, 28)
	baseH := len(panel.Render(ctx, 102).Rows)

	// Navigating through every item (0/1/2-line desc, with/without hint, scrolling top/middle/bottom) must never change height.
	for i := range len(rows) {
		panel.HandleKey(term.KeyEvent{Code: term.KeyDown})
		if h := len(panel.Render(ctx, 102).Rows); h != baseH {
			t.Fatalf("step %d height = %d, want steady %d", i, h, baseH)
		}
	}

	// Setting a status message must not change card height.
	panel.SetStatus("short → active (model & slash)", false)
	if h := len(panel.Render(ctx, 102).Rows); h != baseH {
		t.Fatalf("height with status = %d, want steady %d", h, baseH)
	}

	// Switching to empty Project tab must not change card height.
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if h := len(panel.Render(ctx, 102).Rows); h != baseH {
		t.Fatalf("height on empty tab = %d, want steady %d", h, baseH)
	}

	// Switching back and filtering to zero matches must not change card height.
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	for _, r := range "nomatchxyz" {
		panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	if h := len(panel.Render(ctx, 102).Rows); h != baseH {
		t.Fatalf("height with zero filter matches = %d, want steady %d", h, baseH)
	}
}
