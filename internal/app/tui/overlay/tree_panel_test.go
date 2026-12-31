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
	var switchedFocus string
	var forkedSeq uint64
	var canceled bool
	var labeledSeq uint64
	var labeledText string
	var exportedSeq uint64
	var openedURL string
	const exportURL = "file:///tmp/session.html"
	branchCount := 2

	panel := NewTreePanel(TreePanelOptions{
		BranchCount:     2,
		BranchCountFunc: func() int { return branchCount },
		BuildRows: func(mode TreeFilterMode) []TreeNodeItem {
			if mode == TreeFilterUser {
				branchCount = 1
				return []TreeNodeItem{allItems[0], allItems[1], allItems[3]}
			}
			branchCount = 2
			return allItems
		},
		LoadDetail: func(item TreeNodeItem) []TreeDetailSection {
			if item.Seq == 4 {
				return []TreeDetailSection{
					{Kind: TreeDetailMeta, Title: "Node #4 · message.append", Body: "parent #2 · HEAD (active)"},
					{Kind: TreeDetailText, Title: "user · text", Body: "plan B full text\n" + strings.Repeat("line\n", 40) + "BOTTOM_LINE"},
					{Kind: TreeDetailReminder, Title: "system-reminder", Body: "injected reminder"},
				}
			}
			return nil
		},
		CanSummarize: func(seq uint64) bool {
			return seq != 4
		},
		OnLabel: func(seq uint64, label string) error {
			labeledSeq = seq
			labeledText = label
			return nil
		},
		OnFork: func(seq uint64) {
			forkedSeq = seq
		},
		OnExport: func(seq uint64) (string, error) {
			exportedSeq = seq
			return ansi.Hyperlink("session.html", exportURL), nil
		},
		OnOpenURL: func(u string) {
			openedURL = u
		},
		OnSwitch: func(seq uint64, summarize bool, focus string) {
			switchedSeq = seq
			switchedSummarize = summarize
			switchedFocus = focus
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
	for _, want := range []string{"Session Tree", "2 branch(es)", "● active", "○ other", "HEAD", "plan B"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered tree missing %q:\n%s", want, rendered)
		}
	}
	wideRendered := ansi.Strip(strings.Join(panel.Render(ctx, 120), "\n"))
	if !strings.Contains(wideRendered, "Ctrl+F fork") {
		t.Fatalf("wide rendered tree missing Ctrl+F fork hint:\n%s", wideRendered)
	}

	// Typing a search query switches the inspect hint from Space to Ctrl+O.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'p'})
	searching := ansi.Strip(strings.Join(panel.Render(ctx, 120), "\n"))
	if !strings.Contains(searching, "Ctrl+O inspect") {
		t.Fatalf("expected Ctrl+O inspect hint while searching:\n%s", searching)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})

	// Ctrl+S on a node where CanSummarize returns false shows an inline notice without entering prompt.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if panel.summarizing || !strings.Contains(panel.statusText, "HEAD") {
		t.Fatalf("Ctrl+S on non-summarizable HEAD got summarizing=%v status=%q", panel.summarizing, panel.statusText)
	}

	// Space opens detail; End followed by Down/PgDown/Wheel before Render must not overflow or panic.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnd})
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})
	panel.HandleKey(term.KeyEvent{Code: term.KeyPgDown})
	panel.HandleMouse(term.MouseEvent{Type: term.MouseWheel, WheelDelta: 3})
	endDetail := ansi.Strip(strings.Join(panel.Render(ctx, 84), "\n"))
	if !strings.Contains(endDetail, "BOTTOM_LINE") {
		t.Fatalf("End + Down/PgDown/Wheel before Render did not stay at bottom:\n%s", endDetail)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyHome})
	detailLines := panel.Render(ctx, 84)
	if len(detailLines) != len(renderedLines) {
		t.Fatalf("card height jumped on Space detail: tree=%d, detail=%d", len(renderedLines), len(detailLines))
	}
	tallCtx := tui.RenderContext{Viewport: tui.Size{Width: 120, Height: 70}}
	tallDetail := panel.Render(tallCtx, 110)
	detail := ansi.Strip(strings.Join(detailLines, "\n"))
	for _, want := range []string{"◈ Node #4", "▸ user · text", "Enter switch"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail view missing %q:\n%s", want, detail)
		}
	}
	panel.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 10, Y: panel.firstListY + panel.selected})
	if switchedSeq != 0 {
		t.Fatalf("click inside detail view unexpectedly switched branch to #%d", switchedSeq)
	}
	// Enter inside detail exits detail, marks cache dirty, and calls OnSwitch.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if panel.inDetail || switchedSeq != 4 || switchedSummarize {
		t.Fatalf("Enter in detail view got (inDetail=%v, seq=%d, summarize=%v), want (false, 4, false)", panel.inDetail, switchedSeq, switchedSummarize)
	}
	postDetailTree := ansi.Strip(strings.Join(panel.Render(ctx, 84), "\n"))
	if strings.Contains(postDetailTree, "◈ Node #4") || !strings.Contains(postDetailTree, "plan B") {
		t.Fatalf("Render after Enter in detail served stale detail frame:\n%s", postDetailTree)
	}
	switchedSeq = 0
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if panel.inDetail {
		t.Fatal("Esc did not exit detail view")
	}
	tallTree := panel.Render(tallCtx, 110)
	if len(tallTree) != len(tallDetail) {
		t.Fatalf("tall card height jumped between tree (%d) and detail (%d)", len(tallTree), len(tallDetail))
	}

	// Tab switches to User filter, updates dynamic BranchCount, and keeps HEAD selected with identical card height.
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
	if !strings.Contains(ansi.Strip(strings.Join(userLines, "\n")), "1 branch(es)") {
		t.Fatalf("expected dynamic BranchCount after Tab switch:\n%s", ansi.Strip(strings.Join(userLines, "\n")))
	}

	// Home / End jump to first and last visible rows.
	panel.HandleKey(term.KeyEvent{Code: term.KeyHome})
	if panel.selected != 0 {
		t.Fatalf("Home selected = %d, want 0", panel.selected)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnd})
	if panel.selected != len(panel.filtered)-1 {
		t.Fatalf("End selected = %d, want %d", panel.selected, len(panel.filtered)-1)
	}

	// Up selects #2, Ctrl+S opens inline focus prompt; Esc cancels without switching.
	panel.HandleKey(term.KeyEvent{Code: term.KeyUp})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if !panel.summarizing || switchedSeq != 0 {
		t.Fatalf("Ctrl+S should enter focus prompt first, got summarizing=%v switchedSeq=%d", panel.summarizing, switchedSeq)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if panel.summarizing || switchedSeq != 0 {
		t.Fatalf("Esc should cancel summarize prompt, got summarizing=%v switchedSeq=%d", panel.summarizing, switchedSeq)
	}

	// Ctrl+S with pasted + typed focus text suppresses mouse clicks and submits on Enter.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	panel.HandlePaste(term.PasteEvent{Text: "keep\nAPI "})
	panel.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 10, Y: panel.firstListY})
	if switchedSeq != 0 {
		t.Fatalf("mouse click during summarizing prompt unexpectedly switched branch to #%d", switchedSeq)
	}
	for _, r := range " design" {
		panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if switchedSeq != 2 || !switchedSummarize || switchedFocus != "keep API design" {
		t.Fatalf("Ctrl+S focus submit got (seq=%d, summarize=%v, focus=%q), want (2, true, %q)", switchedSeq, switchedSummarize, switchedFocus, "keep API design")
	}

	// Ctrl+F forks from the selected node.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'f', Mod: term.ModCtrl})
	if forkedSeq != 2 {
		t.Fatalf("Ctrl+F forkedSeq = %d, want 2", forkedSeq)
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
	if switchedSeq != 2 || switchedSummarize || switchedFocus != "" {
		t.Fatalf("Enter got (seq=%d, summarize=%v, focus=%q), want (2, false, \"\")", switchedSeq, switchedSummarize, switchedFocus)
	}

	// Esc cancels.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if !canceled {
		t.Fatal("Esc did not invoke OnCancel")
	}
}

func TestTreePanelVisualLayout(t *testing.T) {
	items := []TreeNodeItem{
		{Seq: 1, Kind: "root", Preview: "main", Time: "10:40", OnActiveBranch: true},
		{Seq: 2, Kind: "user", Preview: "investigate Read image policy", Time: "10:41", OnActiveBranch: true},
		{Seq: 5, Prefix: "├─ ", Kind: "ai", Preview: "Read internal/tool/fs/read.go, Edit a.go (+1)", FullText: "Read internal/tool/fs/read.go\nEdit a.go\nBash go test ./...", Meta: "10:41 · 3 tool calls", Time: "10:41", OnActiveBranch: true, IsToolCall: true},
		{Seq: 6, Prefix: "├─ ", Kind: "tool", Preview: "Read very/long/nested/directory/structure/path/to/internal/tool/fs/read.go [err]", Meta: "10:41 · 1 result (1 error)", Time: "10:41", OnActiveBranch: true, HasError: true},
		{Seq: 12, Prefix: "└─ ", Kind: "ai", Label: "very-long-checkpoint-bookmark-label-that-must-truncate", Preview: "fixed image gating and /tree", Meta: "10:42", Time: "10:42", OnActiveBranch: true, IsHead: true},
	}

	panel := NewTreePanel(TreePanelOptions{
		BranchCount: 2,
		BuildRows:   func(TreeFilterMode) []TreeNodeItem { return items },
	})
	panel.SetFocused(true)

	ctx := tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 28}}
	rendered := ansi.Strip(strings.Join(panel.Render(ctx, 84), "\n"))
	for _, want := range []string{
		"5 nodes",
		"⚑ 1",
		"❯ user",
		"⚙ ai",
		"✕ tool",
		"✦ ai",
		"◆ HEAD",
		"[err]",
		"▎ #12 · ai · ⚑",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered tree missing %q:\n%s", want, rendered)
		}
	}

	// Search must match collapsed 3rd+ tools via FullText.
	for _, r := range "go test" {
		panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	if len(panel.filtered) != 1 || panel.filtered[0].Seq != 5 {
		t.Fatalf("expected search for collapsed batch tool to match #5, got %+v", panel.filtered)
	}
}
