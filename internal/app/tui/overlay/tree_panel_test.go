package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestTreePanelNavigationFilterAndActions(t *testing.T) {
	allItems := []TreeNodeItem{
		{Seq: 1, Kind: "root", Preview: "san", FullText: "san", OnActiveBranch: true},
		{Seq: 2, Kind: "user", Preview: "plan A", FullText: "plan A full text", OnActiveBranch: true},
		{Seq: 3, Prefix: "├─ ", Kind: "ai", Preview: "branch A reply", FullText: "branch A full reply"},
		{Seq: 4, Prefix: "└─ ", Kind: "user", Preview: "plan B", FullText: "plan B full text", OnActiveBranch: true, IsHead: true},
	}

	var switchedSeq uint64
	var switchedSummarize bool
	var canceled bool
	var labeledSeq uint64
	var labeledText string
	var exportedSeq uint64
	var openedURL string
	const exportURL = "file:///tmp/session.html"

	panel := NewTreePanel(TreePanelOptions{
		BranchCount: 2,
		BuildRows: func(mode TreeFilterMode) []TreeNodeItem {
			if mode == TreeFilterUser {
				return []TreeNodeItem{allItems[0], allItems[1], allItems[3]}
			}
			return allItems
		},
		LoadDetail: func(item TreeNodeItem) []TreeDetailSection {
			if item.Seq == 4 {
				return []TreeDetailSection{
					{Kind: TreeDetailMeta, Title: "Node #4 · message.append", Body: "parent #2 · HEAD (active)"},
					{Kind: TreeDetailText, Title: "user · text", Body: "plan B full text"},
					{Kind: TreeDetailReminder, Title: "system-reminder", Body: "injected reminder"},
				}
			}
			return nil
		},
		OnLabel: func(seq uint64, label string) error {
			labeledSeq = seq
			labeledText = label
			return nil
		},
		OnExport: func(seq uint64) (string, error) {
			exportedSeq = seq
			return ansi.Hyperlink("session.html", exportURL), nil
		},
		OnOpenURL: func(u string) {
			openedURL = u
		},
		OnSwitch: func(seq uint64, summarize bool) {
			switchedSeq = seq
			switchedSummarize = summarize
		},
		OnCancel: func() {
			canceled = true
		},
	})

	// Verify tui.Focusable implementation.
	var _ tui.Focusable = panel
	panel.SetFocused(true)
	if !panel.Focused() {
		t.Fatal("Focused() = false after SetFocused(true)")
	}

	ctx := tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 30}}
	renderedLines := panel.Render(ctx, 84)
	rendered := ansi.Strip(strings.Join(renderedLines, "\n"))
	for _, want := range []string{"Session Tree", "● active", "○ other", "HEAD", "plan B"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered tree missing %q:\n%s", want, rendered)
		}
	}

	// Space opens the structured node detail view with matching outer height; clicks must not switch branches.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	detailLines := panel.Render(ctx, 84)
	if len(detailLines) != len(renderedLines) {
		t.Fatalf("card height jumped on Space detail: tree=%d, detail=%d", len(renderedLines), len(detailLines))
	}
	tallCtx := tui.RenderContext{Viewport: tui.Size{Width: 120, Height: 70}}
	tallDetail := panel.Render(tallCtx, 110)
	detail := ansi.Strip(strings.Join(detailLines, "\n"))
	for _, want := range []string{"◈ Node #4", "▸ user · text", "⚡ system-reminder", "injected reminder"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail view missing %q:\n%s", want, detail)
		}
	}
	panel.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 10, Y: panel.firstListY + panel.selected})
	if switchedSeq != 0 {
		t.Fatalf("click inside detail view unexpectedly switched branch to #%d", switchedSeq)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if panel.inDetail {
		t.Fatal("Esc did not exit detail view")
	}
	tallTree := panel.Render(tallCtx, 110)
	if len(tallTree) != len(tallDetail) {
		t.Fatalf("tall card height jumped between tree (%d) and detail (%d)", len(tallTree), len(tallDetail))
	}

	// Tab switches to User filter and keeps HEAD selected, with identical card height.
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if panel.mode != TreeFilterUser {
		t.Fatalf("mode = %v, want TreeFilterUser", panel.mode)
	}
	if len(panel.filtered) != 3 {
		t.Fatalf("filtered = %d, want 3", len(panel.filtered))
	}
	userLines := panel.Render(ctx, 84)
	if len(userLines) != len(renderedLines) {
		t.Fatalf("card height jumped on Tab: Default=%d, User=%d", len(renderedLines), len(userLines))
	}

	// Up selects #2, Ctrl+S triggers summarize switch.
	panel.HandleKey(term.KeyEvent{Code: term.KeyUp})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if switchedSeq != 2 || !switchedSummarize {
		t.Fatalf("Ctrl+S got (seq=%d, summarize=%v), want (2, true)", switchedSeq, switchedSummarize)
	}

	// Ctrl+L edits label inline and saves on Enter; moving clears the transient status.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'l', Mod: term.ModCtrl})
	for _, r := range "v2" {
		panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if labeledSeq != 2 || labeledText != "v2" {
		t.Fatalf("Ctrl+L got (seq=%d, label=%q), want (2, %q)", labeledSeq, labeledText, "v2")
	}
	if panel.statusText == "" {
		t.Fatal("expected statusText after Ctrl+L save")
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if panel.statusText != "" {
		t.Fatalf("expected statusText cleared on navigation, got %q", panel.statusText)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyUp})

	// Ctrl+E exports from the selected node and sets clickable statusText.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'e', Mod: term.ModCtrl})
	if exportedSeq != 2 || !strings.Contains(panel.statusText, "session.html") {
		t.Fatalf("Ctrl+E got (seq=%d, status=%q), want (2, contains session.html)", exportedSeq, panel.statusText)
	}
	exportedRows := panel.Render(ctx, 84)
	clicked := false
	for y, row := range exportedRows {
		plain := ansi.Strip(row)
		if idx := strings.Index(plain, "session.html"); idx >= 0 {
			panel.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: ansi.Width(plain[:idx]), Y: y})
			clicked = true
			break
		}
	}
	if !clicked || openedURL != exportURL {
		t.Fatalf("clicking exported status link: clicked=%v openedURL=%q, want %q", clicked, openedURL, exportURL)
	}

	// Enter triggers normal switch.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if switchedSeq != 2 || switchedSummarize {
		t.Fatalf("Enter got (seq=%d, summarize=%v), want (2, false)", switchedSeq, switchedSummarize)
	}

	// Esc cancels.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if !canceled {
		t.Fatal("Esc did not invoke OnCancel")
	}
}
