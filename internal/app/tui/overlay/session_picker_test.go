package overlay

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

func TestSessionPickerLayoutFilterAndDeleteConfirm(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	items := []SessionItem{
		{
			ID:         "8b3ca9e33c0c817aeb11b6a2",
			Title:      "Fix TUI Parity",
			Named:      true,
			Preview:    "检查一下 resume 面板的显示效果",
			Model:      "deepseek-v4-pro",
			Messages:   18,
			Branches:   2,
			LastActive: base.Add(-2 * time.Minute),
			Current:    true,
			Workspace:  "~/Workspace/genai-io/san",
		},
		{
			ID:         "9f00112233445566778899aa",
			Title:      "DataFabric MCP 架构调研",
			Named:      true,
			Preview:    "所以建议：展示时归为一组",
			Model:      "claude-sonnet-4",
			Messages:   10,
			LastActive: base.Add(-26 * time.Hour),
			Forked:     true,
			Workspace:  "~/Workspace/genai-io/san",
		},
	}

	var resumed, forked, deleted string
	p := NewSessionPicker(items, SessionPickerOptions{
		Workspace: "~/Workspace/genai-io/san",
		OnResume:  func(it SessionItem) { resumed = it.ID },
		OnFork:    func(it SessionItem) { forked = it.ID },
		OnDelete:  func(it SessionItem) { deleted = it.ID },
	})
	p.now = func() time.Time { return base }
	p.SetFocused(true)

	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 140, Height: 36}}
	plain := ansi.Strip(strings.Join(p.Render(ctx, 120).Rows, "\n"))

	for _, want := range []string{
		"Sessions",
		"~/Workspace/genai-io/san · 2 conversations",
		"Fix TUI Parity",
		"检查一下 resume 面板的显示效果",
		"current · 18 msgs · 2m ago",
		"fork · 10 msgs · yesterday",
		"deepseek-v4-pro · 2 branches · 8b3ca9e3",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("SessionPicker missing %q:\n%s", want, plain)
		}
	}

	// Search filters by model name too.
	for _, r := range "claude" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	filteredPlain := ansi.Strip(strings.Join(p.Render(ctx, 120).Rows, "\n"))
	if strings.Contains(filteredPlain, "Fix TUI Parity") || !strings.Contains(filteredPlain, "DataFabric MCP") {
		t.Fatalf("expected filter by model to leave only DataFabric MCP:\n%s", filteredPlain)
	}

	// Ctrl+D arms two-step confirmation first, second Ctrl+D deletes.
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if deleted != "" {
		t.Fatalf("first Ctrl+D should only arm delete confirmation")
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if deleted != "9f00112233445566778899aa" {
		t.Fatalf("second Ctrl+D deleted = %q, want DataFabric session", deleted)
	}

	// Clear filter, fork and resume work cleanly.
	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'f', Mod: term.ModCtrl})
	if forked != "8b3ca9e33c0c817aeb11b6a2" {
		t.Fatalf("forked = %q, want first session", forked)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if resumed != "8b3ca9e33c0c817aeb11b6a2" {
		t.Fatalf("resumed = %q, want first session", resumed)
	}
}
