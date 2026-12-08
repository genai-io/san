package input

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/setting"
)

func TestCompactionFieldValidation(t *testing.T) {
	for _, tc := range []struct {
		field int
		text  string
		want  int
	}{
		{compactionPercent, "", 0}, {compactionPercent, "1", 1}, {compactionPercent, "100", 100},
		{compactionPercent, "0", -1}, {compactionPercent, "101", -1}, {compactionPercent, "1.5", -1},
		{compactionTokens, "", 0}, {compactionTokens, "120", 120}, {compactionTokens, " 120k ", 120},
		{compactionTokens, "120K", 120}, {compactionTokens, "0k", -1}, {compactionTokens, "-1", -1},
		{compactionTokens, "k", -1}, {compactionTokens, "9999999999999999999999k", -1},
	} {
		got, err := parseThreshold(tc.field, tc.text)
		if (err != nil) != (tc.want == -1) || (err == nil && got != tc.want) {
			t.Errorf("field %d, %q: got (%d, %v), want %d (-1 means invalid)", tc.field, tc.text, got, err, tc.want)
		}
	}
}

func TestCompactionTabPreviewAndSave(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	svc := setting.New(nil)
	popup := NewSettingsSelector(svc)
	budget := 190000
	popup.SetCompactionPreview(func() (int, int) { return 200000, budget })
	popup.Enter(100, 30)
	press := func(code rune) tea.Cmd { return popup.HandleKeypress(tea.KeyPressMsg{Code: code}) }
	for range 3 {
		press(tea.KeyTab)
	}
	panel := func() *compactionPanel {
		t.Helper()
		p, ok := popup.ActivePanel().(*compactionPanel)
		if !ok {
			t.Fatalf("expected Compaction, got %s", popup.ActivePanel().Title())
		}
		return p
	}
	viewHas := func(wants ...string) {
		t.Helper()
		view := popup.Render()
		for _, want := range wants {
			if !strings.Contains(view, want) {
				t.Fatalf("missing %q in view:\n%s", want, view)
			}
		}
	}
	replace := func(text string) {
		for range panel().input.Value() {
			press(tea.KeyBackspace)
		}
		popup.HandlePaste(text)
	}
	persisted := func(cmd tea.Cmd, want core.CompactionPolicy) {
		t.Helper()
		if cmd == nil || !popup.IsActive() || panel().Modal() || panel().Dirty() {
			t.Fatalf("expected edit to save and return to the panel, error: %v", panel().err)
		}
		if msg := cmd(); msg != (CompactionSavedMsg{}) {
			t.Fatalf("save emitted %T", msg)
		}
		if err := svc.Reload(cwd); err != nil {
			t.Fatal(err)
		}
		if got := svc.Compaction(); !got.Equal(want) {
			t.Fatalf("reloaded policy = %+v, want %+v", got, want)
		}
		popup.RefreshCompaction()
	}
	viewHas("When", "Window usage", "90%", "Token usage", "180K (auto)", "How", "● Default", "+ New prompt")
	budget = 168_000
	viewHas("168K (auto)")
	budget = 190_000
	press(tea.KeyEnter)
	press(tea.KeyTab)
	if !panel().Modal() {
		t.Fatal("Tab left the field editor")
	}
	replace("101")
	press(tea.KeyEnter)
	if !panel().Modal() || panel().err == nil {
		t.Fatal("invalid percent should keep the field editor open")
	}
	press(tea.KeyEscape)
	if !popup.IsActive() || panel().Dirty() {
		t.Fatal("Escape should discard the field edit without closing the popup")
	}
	press(tea.KeyDown)
	press(tea.KeyEnter)
	popup.HandlePaste("120k")
	persisted(press(tea.KeyEnter), core.CompactionPolicy{Percent: 90, TokensK: 120})
	viewHas("120K", "When · Triggers at 120K", "● Default")
	press(tea.KeyUp)
	press(tea.KeyEnter)
	replace("50%")
	viewHas("When · Triggers at 100K")
	persisted(press(tea.KeyEnter), core.CompactionPolicy{Percent: 50, TokensK: 120})
	viewHas("50%", "120K", "When · Triggers at 100K")
	budget = 80_000
	viewHas("When · Triggers at 80K")
	budget = 190_000
	press(tea.KeyEnter)
	replace("90%")
	persisted(press(tea.KeyEnter), core.CompactionPolicy{Percent: 90, TokensK: 120})
	for range 3 {
		press(tea.KeyDown)
	}
	press(tea.KeyEnter)
	popup.HandlePaste("Debugging")
	press(tea.KeyEnter)
	panel().promptEditor.SetValue("Keep errors and next steps.")
	want := core.CompactionPolicy{Percent: 90, TokensK: 120, Prompts: map[string]string{"Debugging": "Keep errors and next steps."}}
	persisted(popup.HandleKeypress(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}), want)
	viewHas("● Default", "○ Debugging")
	want.Prompt = "Debugging"
	persisted(press(tea.KeyEnter), want)
	viewHas("○ Default", "● Debugging")
	press(tea.KeyUp)
	want.Prompt = ""
	persisted(press(tea.KeyEnter), want)
	viewHas("● Default", "○ Debugging")

	popup.SetSettings(svc)
	popup.Enter(100, 30)
	press(tea.KeyEnter)
	replace("")
	want.Percent = 0
	persisted(press(tea.KeyEnter), want)
	press(tea.KeyDown)
	press(tea.KeyEnter)
	replace("")
	want.Percent, want.TokensK = core.DefaultCompactionPercent, 0
	persisted(press(tea.KeyEnter), want)
	viewHas("90%", "● Default", "○ Debugging")
}
