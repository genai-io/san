package input

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/tool/perm"
)

func approvalKey(p *ApprovalModel, s string) *ApprovalResponseMsg {
	var k tea.KeyPressMsg
	switch s {
	case "enter":
		k.Code = tea.KeyEnter
	case "esc":
		k.Code = tea.KeyEscape
	case "ctrl+c":
		k.Code, k.Mod = 'c', tea.ModCtrl
	default:
		k.Code = []rune(s)[0]
		k.Text = s
	}
	_, r := p.handleKeypress(k)
	return r
}
func TestApprovalScopeConfirmation(t *testing.T) {
	for _, tc := range []struct {
		key     string
		persist bool
	}{{"2", false}, {"3", true}} {
		p := NewApproval()
		req := &perm.PermissionRequest{ToolName: "Bash", AllowRules: []string{"Bash(ls)", "Bash(pwd)"}}
		p.Show(req, 40, 10)
		if r := approvalKey(&p, tc.key); r != nil || p.pending == nil || p.pending.Persist != tc.persist {
			t.Fatal("scope skipped confirmation")
		}
		view := ansi.Strip(p.Render())
		if !strings.Contains(view, "3. Always allow (project)") || !strings.Contains(view, "c confirm") {
			t.Fatalf("confirmation displaced the choices: %s", view)
		}
		if tc.persist && !strings.Contains(view, "Bash(ls)") {
			t.Fatal(view)
		}
		r := approvalKey(&p, "c")
		if r == nil || !r.Approved || r.Request != req || r.Persist != tc.persist || r.AllowAll == tc.persist {
			t.Fatalf("response %+v", r)
		}
	}
}
func TestApprovalNavigationAndReplacement(t *testing.T) {
	p := NewApproval()
	req := &perm.PermissionRequest{ToolName: "Bash"}
	p.Show(req, 32, 12)
	if _, r := p.handleKeypress(tea.KeyPressMsg{Code: tea.KeyTab}); r != nil || p.selectedIdx != 1 {
		t.Fatal("tab must only move the selection")
	}
	if _, r := p.handleKeypress(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); r != nil || p.selectedIdx != 0 {
		t.Fatal("shift-tab must only move the selection")
	}
	approvalKey(&p, "2")
	replacement := &perm.PermissionRequest{ToolName: "Write", OnceOnly: true, AllowRules: []string{"Write(example.txt)"}}
	p.Show(replacement, 32, 12)
	if p.pending != nil || p.selectedIdx != 0 || len(p.rows) != 2 || approvalKey(&p, "3") != nil || approvalKey(&p, "4") != nil {
		t.Fatal("stale state or ineligible grant")
	}
	if _, r := p.handleKeypress(tea.KeyPressMsg{Code: 'y', Text: "y", IsRepeat: true}); r != nil {
		t.Fatal("repeat grants")
	}
	r := approvalKey(&p, "y")
	if r == nil || r.Request != replacement || r.AllowAll || r.Persist {
		t.Fatal(r)
	}
}
func TestApprovalCommandScrollableAtSmallSizes(t *testing.T) {
	for _, size := range [][2]int{{32, 12}, {40, 10}} {
		p := NewApproval()
		command := "echo " + strings.Repeat("abcdefghij", 30) + "\n    final-command"
		p.Show(&perm.PermissionRequest{ToolName: "Bash", BashMeta: &perm.BashMetadata{Command: command}}, size[0], size[1])
		seen := ""
		for i := 0; i < 30; i++ {
			view := ansi.Strip(p.Render())
			if len(strings.Split(view, "\n")) > size[1] {
				t.Fatal(view)
			}
			for _, line := range strings.Split(view, "\n") {
				if ansi.StringWidth(line) > size[0] {
					t.Fatal(line)
				}
			}
			seen += view
			p.handleKeypress(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
		}
		if !strings.Contains(seen, "final-command") {
			t.Fatal("command tail unreachable")
		}
		full := ansi.Strip(p.bashPreview.render(size[0]))
		if strings.Contains(full, "…") || strings.Contains(full, "...") {
			t.Fatal(full)
		}
	}
}
func TestApprovalCancelAndExactPersistentScope(t *testing.T) {
	p := NewApproval()
	req := &perm.PermissionRequest{ToolName: "Bash", AllowRules: []string{"Bash(ls)", "Bash(pwd)"}}
	p.Show(req, 100, 24)
	approvalKey(&p, "3")
	view := ansi.Strip(p.Render())
	for _, text := range []string{"Always allow: Bash(ls), Bash(pwd)", "This project only · .san/settings.local.json", "Esc cancel"} {
		if !strings.Contains(view, text) {
			t.Fatalf("missing %q: %s", text, view)
		}
	}
	for _, key := range []string{"y", "enter", "4", "2"} {
		if approvalKey(&p, key) != nil || p.pending == nil {
			t.Fatalf("%s resolved a pending confirmation", key)
		}
	}
	if _, r := p.handleKeypress(tea.KeyPressMsg{Code: 'c', Text: "c", IsRepeat: true}); r != nil || p.pending == nil {
		t.Fatal("repeat confirmed a broader grant")
	}
	if approvalKey(&p, "esc") != nil || p.pending != nil {
		t.Fatal("Esc must cancel confirmation without resolving the request")
	}
	if r := approvalKey(&p, "esc"); r == nil || r.Approved || r.Request != req {
		t.Fatal(r)
	}
}

func TestApprovalConfirmationRequiresVisiblePreview(t *testing.T) {
	p := NewApproval()
	p.Show(&perm.PermissionRequest{ToolName: "Bash", AllowRules: []string{"Bash(ls)"}}, 80, 6)
	approvalKey(&p, "3")
	if view := ansi.Strip(p.Render()); !strings.Contains(view, "Resize to review scope") || strings.Contains(view, "c confirm") {
		t.Fatal(view)
	}
	if r := approvalKey(&p, "c"); r != nil {
		t.Fatal("granted without room to show the scope")
	}
	p.Resize(80, 12)
	if r := approvalKey(&p, "c"); r == nil || !r.Persist {
		t.Fatal("could not confirm after resizing")
	}
}

func TestApprovalScopePrecedesLongTitle(t *testing.T) {
	p := NewApproval()
	req := &perm.PermissionRequest{ToolName: "Bash", AllowRules: []string{"Bash(go test ./...)"},
		BashMeta: &perm.BashMetadata{Description: strings.Repeat("Run tests ", 10), Command: "go test ./..."}}
	p.Show(req, 79, 7) // only one preview row
	approvalKey(&p, "3")
	if view := ansi.Strip(p.Render()); !strings.Contains(view, "Always allow: Bash(go test ./...)") || !strings.Contains(view, "c confirm") {
		t.Fatal(view)
	}
	p.TogglePreview()
	if view := ansi.Strip(p.Render()); !strings.Contains(view, "PgUp to review scope") || approvalKey(&p, "c") != nil {
		t.Fatalf("confirmed while scrolled past scope: %s", view)
	}
}

func TestApprovalLongScopeRequiresReview(t *testing.T) {
	p := NewApproval()
	p.Show(&perm.PermissionRequest{ToolName: "Bash", AllowRules: []string{"Bash(go build)", "Bash(go test)"}}, 32, 7)
	approvalKey(&p, "3")
	if view := ansi.Strip(p.Render()); !strings.Contains(view, "PgDn to review scope") || approvalKey(&p, "c") != nil {
		t.Fatalf("confirmed before final rule: %s", view)
	}
	p.TogglePreview()
	if view := ansi.Strip(p.Render()); !strings.Contains(view, "Bash(go test)") || !strings.Contains(view, "c confirm") {
		t.Fatal(view)
	}
	if r := approvalKey(&p, "c"); r == nil || !r.Persist {
		t.Fatal("cannot confirm after reviewing scope")
	}
}

func TestApprovalCommandUsesSharedInsetSurface(t *testing.T) {
	command := "  echo " + strings.Repeat("token-with-spaces ", 30)
	preview := newApprovalBashPreview(&perm.BashMetadata{Command: command})
	for _, width := range []int{32, 40, 80} {
		full := preview.render(width)
		if full != strings.TrimSuffix(widgets.RenderCommandBlock(command, width), "\n") {
			t.Fatalf("width %d differs from the shared lossless command block: %q", width, full)
		}
		if !strings.HasPrefix(ansi.Strip(full), "  $   echo ") {
			t.Fatalf("width %d adds padding before the prompt or loses source indentation: %q", width, full)
		}
		for _, row := range strings.Split(ansi.Strip(full), "\n") {
			if ansi.StringWidth(row) != width-1 || !strings.HasPrefix(row, "  ") {
				t.Fatalf("width %d has ragged or unindented preview: %q", width, row)
			}
		}
	}
}

func TestApprovalDiffRemainsNumberedAndScrollable(t *testing.T) {
	p := NewApproval()
	lines := []perm.DiffLine{{Type: perm.DiffLineRemoved, Content: "old-value", OldLineNo: 7}, {Type: perm.DiffLineAdded, Content: "new-value", NewLineNo: 7}}
	for i := 8; i < 40; i++ {
		lines = append(lines, perm.DiffLine{Type: perm.DiffLineAdded, Content: "tail-value", NewLineNo: i})
	}
	p.Show(&perm.PermissionRequest{ToolName: "Edit", FilePath: "example.go", DiffMeta: &perm.DiffMetadata{Lines: lines, AddedCount: 33, RemovedCount: 1}}, 40, 10)
	first := ansi.Strip(p.Render())
	for _, text := range []string{"old-value", "new-value", "7"} {
		if !strings.Contains(first, text) {
			t.Fatal(first)
		}
	}
	seen := first
	for i := 0; i < 30; i++ {
		p.TogglePreview()
		seen += ansi.Strip(p.Render())
	}
	if !strings.Contains(seen, "39") || !strings.Contains(seen, "tail-value") {
		t.Fatal("diff tail not reachable")
	}
}

func TestBuildApprovalOptionsListsScopeInShortcutOrder(t *testing.T) {
	req := &perm.PermissionRequest{ToolName: "Bash", AllowRules: []string{"Bash(ls)"}}
	got := strings.Join(BuildApprovalOptions(req), "\n")
	want := "Allow once\nAllow for session · Bash\nAlways allow (project) · Bash(ls)\nDeny"
	if got != want {
		t.Fatalf("trace options = %q, want %q", got, want)
	}
}

func TestApprovalShortcutsFollowEligibleChoices(t *testing.T) {
	for _, tc := range []struct {
		name, last string
		onceOnly   bool
		rules      []string
	}{
		{name: "once only", last: "2", onceOnly: true},
		{name: "session", last: "3"},
		{name: "project", last: "4", rules: []string{"Bash(ls)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewApproval()
			req := &perm.PermissionRequest{ToolName: "Bash", OnceOnly: tc.onceOnly, AllowRules: tc.rules}
			for _, key := range []string{tc.last, "esc", "n", "ctrl+c"} {
				p.Show(req, 80, 12)
				if r := approvalKey(&p, key); r == nil || r.Approved || r.AllowAll || r.Persist || r.Request != req {
					t.Fatalf("%s should deny, got %+v", key, r)
				}
			}
			for _, key := range []string{"1", "y"} {
				p.Show(req, 80, 12)
				p.selectedIdx = len(p.rows) - 1
				if r := approvalKey(&p, key); r == nil || !r.Approved || r.AllowAll || r.Persist || r.Request != req {
					t.Fatalf("%s should allow once, got %+v", key, r)
				}
			}
		})
	}
}

func TestApprovalSessionLabelKeepsScopeOnNarrowPanels(t *testing.T) {
	p := NewApproval()
	p.Show(&perm.PermissionRequest{ToolName: "PowerShell"}, 32, 10)
	if view := ansi.Strip(p.Render()); !strings.Contains(view, "2. Allow for session") {
		t.Fatal(view)
	}
	approvalKey(&p, "2")
	if view := ansi.Strip(p.Render()); !strings.Contains(view, "Allow all PowerShell calls") {
		t.Fatal(view)
	}
}

func TestApprovalFlatLayout(t *testing.T) {
	p := NewApproval()
	req := &perm.PermissionRequest{ToolName: "Bash", AllowRules: []string{"Bash(printf approval-preview)"},
		BashMeta: &perm.BashMetadata{ShellLabel: "zsh", Description: "输出测试文本", Command: "printf approval-preview"}}
	p.Show(req, 80, 12)
	view := ansi.Strip(p.Render())
	want := []string{"● 输出测试文本", "  $ printf approval-preview", "▎ 1. Allow once", "  2. Allow for session", "  3. Always allow (project)", "  4. Deny", "  ↑/↓ move · Enter select · Esc deny"}
	next := 0
	for _, line := range strings.Split(view, "\n") {
		if next < len(want) && strings.HasPrefix(line, want[next]) {
			next++
		}
	}
	if next != len(want) || strings.Count(view, req.BashMeta.Description) != 1 || strings.Contains(view, "zsh command") ||
		strings.Contains(view, "More permissions") {
		t.Fatalf("unexpected approval layout:\n%s", view)
	}
	t.Logf("\n%s", view)
}
