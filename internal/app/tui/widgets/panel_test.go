package widgets

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// TestRenderPanelTabsCount confirms a tab's count is rendered only when it is
// greater than zero — so count-less tabs (e.g. /settings) show just their name
// instead of a stray "0", while count-bearing tabs (skills/agents) keep it.
func TestRenderPanelTabsCount(t *testing.T) {
	tabs := []PanelTab{
		{Name: "withcount", Count: 7, Show: true},
		{Name: "nocount", Count: 0, Show: true},
	}
	out := ansi.Strip(RenderPanelTabs(tabs, 0))

	if !strings.Contains(out, "withcount 7") {
		t.Fatalf("a tab with a positive count should render it, got:\n%q", out)
	}
	if !strings.Contains(out, "nocount") {
		t.Fatalf("a count-less tab should still render its name, got:\n%q", out)
	}
	if strings.Contains(out, "0") {
		t.Fatalf("a zero count should not be rendered, got:\n%q", out)
	}
}

func TestHintLineSpellsKeysOneWay(t *testing.T) {
	for in, want := range map[string]string{
		"esc close · enter details":         "Esc close · Enter details",
		"↑↓ navigate . Enter details":       "↑/↓ navigate . Enter details",
		"^N add · ctrl+o open · pgup/dn":    "Ctrl+N add · Ctrl+O open · PgUp/PgDn",
		"Type to filter · y allow once":     "Type to filter · y allow once",
		"shift+tab cycle · n/esc deny":      "Shift+Tab cycle · n/Esc deny",
		"↑↓ select · enter\ns stop · esc x": "↑/↓ select · Enter\ns stop · Esc x",
	} {
		if got := strings.ReplaceAll(strings.TrimRight(ansi.Strip(HintLine(in)), " "), "    \n", "\n"); got != want {
			t.Errorf("HintLine(%q) = %q, want %q", in, got, want)
		}
	}
}
