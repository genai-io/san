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

func TestSessionPickerMasterDetailRenameAndActions(t *testing.T) {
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

	var resumed, forked, deleted, renamedID, renamedTo string
	p := NewSessionPicker(items, SessionPickerOptions{
		Workspace: "~/Workspace/genai-io/san",
		OnResume:  func(it SessionItem) { resumed = it.ID },
		OnFork:    func(it SessionItem) { forked = it.ID },
		OnDelete:  func(it SessionItem) { deleted = it.ID },
		OnRename: func(it SessionItem, name string) error {
			renamedID, renamedTo = it.ID, name
			return nil
		},
		LoadPreview: func(id string, onReady func(SessionPreview)) {
			if id == "8b3ca9e33c0c817aeb11b6a2" {
				onReady(SessionPreview{
					Omitted: 5,
					Turns: []SessionTurnPreview{
						{Role: "user", Text: "帮我全面排查新 TUI 的细节差异"},
						{Role: "assistant", Text: "已整理完 3 个核心改进点。", ToolCount: 2},
					},
				})
			}
		},
	})
	p.now = func() time.Time { return base }
	p.SetFocused(true)

	// 1. Wide terminal (>= 110 cols) renders Master-Detail split without redundant
	// time headers, left-column message counts, or repeated right-pane workspace/named/relative-time.
	wideCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 160, Height: 40}}
	widePlain := ansi.Strip(strings.Join(p.Render(wideCtx, 150).Rows, "\n"))
	for _, want := range []string{
		"Sessions",
		"~/Workspace/genai-io/san · 2 conversations",
		"◆ Fix TUI Parity",
		"current · 2m ago",
		"fork · yesterday",
		"18 msgs · 12-15 11:58",
		"deepseek-v4-pro · 2 branches · 8b3ca9e3",
		"帮我全面排查新 TUI 的细节差异",
		"5 earlier turns",
		"已整理完 3 个核心改进点。 · 2 tools",
	} {
		if !strings.Contains(widePlain, want) {
			t.Fatalf("wide SessionPicker missing %q:\n%s", want, widePlain)
		}
	}
	for _, forbid := range []string{"TODAY", "YESTERDAY", "current · 18 msgs · 2m ago", "fork · 10 msgs · yesterday", "named · 18 msgs", "8b3ca9e3 · ~/Workspace/genai-io/san"} {
		if strings.Contains(widePlain, forbid) {
			t.Fatalf("wide SessionPicker should omit redundant %q:\n%s", forbid, widePlain)
		}
	}

	// Clicking inside the right preview column must not accidentally resume a left-column row.
	p.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 120, Y: CardBodyStartY(false, true)})
	if resumed != "" {
		t.Fatalf("clicking right preview pane should not resume a session, got %q", resumed)
	}

	// 2. Narrow terminal (< 104 inner cols) gracefully degrades to single-column list (with message counts) + footer.
	narrowCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 28}}
	narrowPlain := ansi.Strip(strings.Join(p.Render(narrowCtx, 90).Rows, "\n"))
	if !strings.Contains(narrowPlain, "current · 18 msgs · 2m ago") || !strings.Contains(narrowPlain, "deepseek-v4-pro · 2 branches · 8b3ca9e3") {
		t.Fatalf("narrow SessionPicker missing expected single-column content:\n%s", narrowPlain)
	}

	// 3. Ctrl+R in-place rename edits and saves the selected session title.
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'r', Mod: term.ModCtrl})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	for _, r := range "Renamed Session" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if renamedID != "8b3ca9e33c0c817aeb11b6a2" || renamedTo != "Renamed Session" {
		t.Fatalf("rename callback got (%q, %q), want (first, Renamed Session)", renamedID, renamedTo)
	}

	// 4. Search filters by model name, and Ctrl+D requires two-step confirmation.
	for _, r := range "claude" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	filteredPlain := ansi.Strip(strings.Join(p.Render(wideCtx, 150).Rows, "\n"))
	if strings.Contains(filteredPlain, "Fix TUI Parity") || !strings.Contains(filteredPlain, "DataFabric MCP") {
		t.Fatalf("expected filter by model to leave only DataFabric MCP:\n%s", filteredPlain)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if deleted != "" {
		t.Fatalf("first Ctrl+D should only arm delete confirmation")
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if deleted != "9f00112233445566778899aa" {
		t.Fatalf("second Ctrl+D deleted = %q, want DataFabric session", deleted)
	}

	// 5. Clear filter, fork and resume work cleanly.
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
