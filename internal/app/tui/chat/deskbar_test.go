package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestDeskBarRenderGroupingOverflowAndMouse(t *testing.T) {
	var selected []string
	bar := NewDeskBar(func(target string) {
		selected = append(selected, target)
	})
	bar.Update(DeskBarState{
		ActiveTarget: DeskTargetDesk,
		Members: []DeskBarMember{
			{Name: "api", Group: "auth", State: desk.Working, Online: true},
			{Name: "web", Group: "auth", State: desk.Working, Online: true},
			{Name: "db", State: desk.Approval, Online: true},
			{Name: "docs", State: desk.Idle, Online: true, Unread: true},
			{Name: "old", State: desk.Idle, Online: false},
		},
	})

	ctx := tui.RenderContext{Theme: DarkTheme()}
	lines := bar.Render(ctx, 120)
	if len(lines) != 2 {
		t.Fatalf("expected 2 rows (nav + hairline), got %d", len(lines))
	}
	plain := ansi.Strip(lines[0])
	if !strings.Contains(plain, "◎ Desk") {
		t.Fatalf("missing Desk tab: %q", plain)
	}
	if strings.Contains(plain, "@") {
		t.Fatalf("DeskBar must not render @ prefixes: %q", plain)
	}
	if !strings.Contains(plain, "[ ") || !strings.Contains(plain, "api") || !strings.Contains(plain, "web") {
		t.Fatalf("expected inline group pill for api & web: %q", plain)
	}
	if !strings.Contains(plain, "◉ db") {
		t.Fatalf("expected approval glyph for db: %q", plain)
	}
	if !strings.Contains(plain, "● docs") {
		t.Fatalf("expected online/unread solid dot for docs: %q", plain)
	}
	if !strings.Contains(plain, "│  ◌ old") {
		t.Fatalf("expected offline zone divider and dotted circle for old: %q", plain)
	}
	for _, g := range append([]string{"◎", "●", "◉", "⊘", "◌"}, deskSpinGlyphs[:]...) {
		if w := ansi.Width(g); w != 1 {
			t.Fatalf("glyph %q width = %d, want 1", g, w)
		}
	}

	// Click on "api" hit zone (convert byte index to visual column).
	apiByte := strings.Index(plain, "api")
	if apiByte < 0 {
		t.Fatalf("api not found in %q", plain)
	}
	apiX := ansi.Width(plain[:apiByte])
	if !bar.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: apiX, Y: 0}) {
		t.Fatal("expected mouse hit on api")
	}
	if len(selected) != 1 || selected[0] != "api" {
		t.Fatalf("selected = %v, want [api]", selected)
	}

	// Narrow width folds lower-priority members into ○ +N.
	narrow := bar.Render(ctx, 42)
	narrowPlain := ansi.Strip(narrow[0])
	if !strings.Contains(narrowPlain, "○ +") {
		t.Fatalf("expected overflow indicator on narrow width, got %q", narrowPlain)
	}
	if len(bar.OverflowMembers()) == 0 {
		t.Fatal("expected OverflowMembers to be populated")
	}
	moreByte := strings.Index(narrowPlain, "○ +")
	moreX := ansi.Width(narrowPlain[:moreByte])
	if !bar.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: moreX, Y: 0}) {
		t.Fatal("expected mouse hit on overflow pill")
	}
	if selected[len(selected)-1] != DeskTargetOverflow {
		t.Fatalf("selected = %v, want %q", selected, DeskTargetOverflow)
	}
}

func TestComposerPromptTarget(t *testing.T) {
	c := NewComposer(ComposerOptions{})
	c.SetPromptTarget("api")
	lines := c.Render(tui.RenderContext{Theme: DarkTheme()}, 40)
	if len(lines) == 0 {
		t.Fatal("expected composer output")
	}
	plain := ansi.Strip(lines[0])
	if !strings.HasPrefix(plain, "api ❭ ") {
		t.Fatalf("got %q, want prefix %q", plain, "api ❭ ")
	}
}

func TestDeskToolHeaderFormatting(t *testing.T) {
	got, ok := formatDeskToolArgs("DeskGroup", `{"action":"link","group":"pomodoro","members":["backend","frontend"]}`)
	if !ok || got != "link pomodoro · backend, frontend" {
		t.Fatalf("DeskGroup header = %q (ok=%v)", got, ok)
	}
	got, ok = formatDeskToolArgs("DeskMessage", `{"to":["backend","frontend"],"message":"line1\n\nline2"}`)
	if !ok || !strings.HasPrefix(got, "→ backend, frontend · line1 line2") {
		t.Fatalf("DeskMessage header = %q (ok=%v)", got, ok)
	}
	got, ok = formatDeskToolArgs("DeskSession", `{"action":"update","member":"backend","mode":"yolo","thinking":"low"}`)
	if !ok || got != "backend · mode=yolo, think=low" {
		t.Fatalf("DeskSession header = %q (ok=%v)", got, ok)
	}
}

func TestDeskReportRendersSingleIconAndMarkdown(t *testing.T) {
	r := NewDeskReport("frontend", "联调完成", "bc-1234", "**已完成** `index.html` 联调。")
	lines := r.Render(tui.RenderContext{Theme: LightTheme()}, 80)
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if strings.Contains(plain, "○ ●") {
		t.Fatalf("duplicate icon in DeskReport:\n%s", plain)
	}
	if !strings.Contains(plain, "● frontend · 联调完成 [bc-1234]") {
		t.Fatalf("unexpected DeskReport header:\n%s", plain)
	}
	if strings.Contains(plain, "**已完成**") {
		t.Fatalf("Markdown bold should be rendered, not raw asterisks:\n%s", plain)
	}
	if !strings.Contains(plain, "已完成") || !strings.Contains(plain, "index.html") {
		t.Fatalf("expected rendered body text:\n%s", plain)
	}
}
