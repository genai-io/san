package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestDeskBoardLayoutClickAndSpotlight(t *testing.T) {
	var opened []string
	var contexted []string
	var actions []DeskBoardAction
	board := NewDeskBoard(func(name string) {
		opened = append(opened, name)
	}, func(name string) {
		contexted = append(contexted, name)
	}, func(act DeskBoardAction) {
		actions = append(actions, act)
	})

	now := time.Now()
	board.Update(DeskBoardState{
		Spotlight: &DeskBoardSpotlight{
			Kind:               "ERROR",
			Severity:           "error",
			Member:             "api",
			Meta:               "pay · accept · auto",
			Elapsed:            "5s ago",
			Detail:             "go test failed",
			RootCause:          "REDIS_URL unset",
			NextAction:         "Use miniredis stub",
			HasSuggestedPrompt: true,
			CanDiagnose:        true,
		},
		Sessions: []DeskBoardSession{
			{
				Name:       "api",
				Role:       "Go HTTP API",
				Group:      "pay",
				Mode:       "accept edits",
				Model:      "auto",
				State:      desk.Working,
				Online:     true,
				StateSince: now.Add(-18 * time.Second),
				Live:       &desk.Live{Tool: "Bash", Detail: "go test ./...", Snippet: "running coupon tests", StartedAt: now.Add(-18 * time.Second)},
			},
			{
				Name:        "web",
				Role:        "Next.js checkout",
				Group:       "pay",
				Mode:        "normal",
				Model:       "auto (Gemini 4 Helium)",
				Cwd:         "~/shop-web",
				Branch:      "feat/coupons",
				EditedFiles: 3,
				State:       desk.Idle,
				Online:      true,
				Unread:      true,
				StateSince:  now.Add(-2 * time.Minute),
				Recap:       &desk.Recap{Summary: "UI ready for coupon endpoint"},
			},
			{
				Name:       "infra",
				Role:       "Terraform",
				Cwd:        "~/work/infra",
				Online:     false,
				StateSince: now.Add(-2 * time.Hour),
			},
		},
		Selected:        "api",
		OfflineExpanded: false,
		Now:             now,
	})

	ctx := tui.RenderContext{Theme: DarkTheme()}
	lines := board.Render(ctx, 120)
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = ansi.Strip(l)
	}
	joined := strings.Join(plain, "\n")

	if board.Columns() != 2 {
		t.Fatalf("expected 2 columns at width 120, got %d", board.Columns())
	}
	for _, want := range []string{"api", "ERROR", "REDIS_URL unset", "Use miniredis stub", "$ go test ./...", "UI ready for coupon endpoint", "feat/coupons", "3 files", "auto · Helium", "right-click to edit", "■ ACTIVE  2", "□ OFFLINE  1", "show"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("DeskBoard missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "◌ infra") {
		t.Fatalf("expected collapsed offline section to hide infra card:\n%s", joined)
	}
	if x1, y1, x2, y2, ok := board.CardRect("web"); !ok || x2 <= x1 || y2 <= y1 {
		t.Fatalf("CardRect(web) = (%d,%d,%d,%d,%v), want valid non-empty rect", x1, y1, x2, y2, ok)
	}

	// Clicking the collapsed Offline row triggers BoardActionToggleOffline.
	offY, offX := -1, -1
	for y, line := range plain {
		if idx := strings.Index(line, "OFFLINE  1"); idx >= 0 {
			offY = y
			offX = ansi.Width(line[:idx])
			break
		}
	}
	if offY < 0 {
		t.Fatalf("collapsed Offline row not found:\n%s", joined)
	}
	if !board.HandleClick(tui.MouseEvent{X: offX, Y: offY}) {
		t.Fatal("expected click on collapsed Offline row to be handled")
	}
	if len(actions) != 1 || actions[0] != BoardActionToggleOffline {
		t.Fatalf("actions = %v, want [toggle_offline]", actions)
	}

	// Left-click Spotlight Apply button triggers BoardActionApply.
	btnY, btnX := -1, -1
	for y, line := range plain {
		if idx := strings.Index(line, "Apply & send"); idx >= 0 {
			btnY = y
			btnX = ansi.Width(line[:idx])
			break
		}
	}
	if btnY < 0 {
		t.Fatalf("Apply & send button not rendered:\n%s", joined)
	}
	if !board.HandleClick(tui.MouseEvent{X: btnX, Y: btnY}) {
		t.Fatal("expected click on Apply & send button to be handled")
	}
	if len(actions) != 2 || actions[1] != BoardActionApply {
		t.Fatalf("actions = %v, want [toggle_offline apply]", actions)
	}

	// Left-click "web" tile directly opens "web".
	webY, webX := -1, -1
	for y, line := range plain {
		if idx := strings.Index(line, "UI ready for coupon endpoint"); idx >= 0 {
			webY = y
			webX = ansi.Width(line[:idx])
			break
		}
	}
	if webY < 0 {
		t.Fatalf("web tile not rendered:\n%s", joined)
	}
	if !board.HandleClick(tui.MouseEvent{X: webX, Y: webY}) {
		t.Fatal("expected click on web tile to be handled")
	}
	if len(opened) != 1 || opened[0] != "web" {
		t.Fatalf("opened = %v, want [web]", opened)
	}
	// Right-click on "web" tile opens its context menu.
	if !board.HandleRightClick(webX, webY) {
		t.Fatal("expected right-click on web tile to be handled")
	}
	if len(contexted) != 1 || contexted[0] != "web" {
		t.Fatalf("contexted = %v, want [web]", contexted)
	}

	// Expanding Offline renders the OFFLINE header and compact offline card.
	board.state.OfflineExpanded = true
	board.Changed()
	narrow := board.Render(ctx, 72)
	if board.Columns() != 1 || len(narrow) == 0 {
		t.Fatalf("expected 1 column at width 72, got %d", board.Columns())
	}
	wide := board.Render(ctx, 144)
	if board.Columns() != 3 || len(wide) == 0 {
		t.Fatalf("expected 3 columns at width 144, got %d", board.Columns())
	}
	widePlain := ansi.Strip(strings.Join(wide, "\n"))
	if !strings.Contains(widePlain, "□ OFFLINE  1") || !strings.Contains(widePlain, "hide") || !strings.Contains(widePlain, "◌ infra") {
		t.Fatalf("expected expanded OFFLINE section with card tile:\n%s", widePlain)
	}
	// Light theme renders distinct status surface backgrounds cleanly.
	lightLines := board.Render(tui.RenderContext{Theme: LightTheme()}, 110)
	if len(lightLines) == 0 {
		t.Fatal("expected light theme DeskBoard output")
	}
}

func TestDeskLiveFooterRender(t *testing.T) {
	now := time.Now()
	f := NewDeskLiveFooter("api", &desk.Live{
		Phase:     "tool",
		Tool:      "Bash",
		Detail:    "go test ./...",
		Snippet:   "PASS ok 0.2s",
		StartedAt: now.Add(-12 * time.Second),
	}, now)
	f.AdvanceFrame()
	lines := f.Render(tui.RenderContext{Theme: DarkTheme()}, 80)
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "●") || !strings.Contains(plain, "go test ./...") || !strings.Contains(plain, "PASS ok 0.2s") {
		t.Fatalf("unexpected native shell DeskLiveFooter output:\n%s", plain)
	}
	if strings.Contains(plain, "running Bash:") {
		t.Fatalf("DeskLiveFooter must reuse native ToolCall card instead of custom 'running Bash:' text:\n%s", plain)
	}

	// Thinking state uses San's native LiveStar breathing indicator.
	f.Update(&desk.Live{Phase: "thinking", StartedAt: now.Add(-4 * time.Second)}, now)
	thinkPlain := ansi.Strip(strings.Join(f.Render(tui.RenderContext{Theme: DarkTheme()}, 80), "\n"))
	if !strings.Contains(thinkPlain, "Thinking") {
		t.Fatalf("unexpected thinking DeskLiveFooter output:\n%s", thinkPlain)
	}
}

func TestDeskChatToggleAndFooter(t *testing.T) {
	toggled := 0
	toggle := NewDeskChatToggle(func() { toggled++ })
	footer := NewDeskChatFooter(func() { toggled++ })
	ctx := tui.RenderContext{Theme: LightTheme()}

	// Collapsed state shows a minimal non-intrusive prompt preview without a section title or divider lines.
	toggle.Update(false, 2, "summarize all sessions", true)
	collapsed := ansi.Strip(strings.Join(toggle.Render(ctx, 90), "\n"))
	for _, want := range []string{"❭ summarize all sessions…", "click to expand"} {
		if !strings.Contains(collapsed, want) {
			t.Fatalf("collapsed DeskChatToggle missing %q:\n%s", want, collapsed)
		}
	}
	if strings.Contains(collapsed, "DESK CHAT") || strings.Contains(collapsed, "─") {
		t.Fatalf("collapsed DeskChatToggle must stay minimal without heading/rules:\n%s", collapsed)
	}
	if !toggle.HandleClick(tui.MouseEvent{X: 10, Y: 0}) || toggled != 1 {
		t.Fatalf("expected collapsed DeskChatToggle click to toggle, toggled=%d", toggled)
	}

	// Expanded state hides the top toggle entirely and renders a minimal line-free collapse footer when idle.
	toggle.Update(true, 2, "summarize all sessions", false)
	if lines := toggle.Render(ctx, 90); len(lines) != 0 {
		t.Fatalf("expected no top toggle header while chat is expanded, got %q", lines)
	}
	footer.Update(false)
	if lines := footer.Render(ctx, 90); len(lines) != 0 {
		t.Fatalf("expected hidden footer while streaming, got %q", lines)
	}
	footer.Update(true)
	fPlain := ansi.Strip(strings.Join(footer.Render(ctx, 90), "\n"))
	if !strings.HasPrefix(fPlain, "  ↳ click or Esc to collapse") || strings.Contains(fPlain, "─") {
		t.Fatalf("expected left-aligned col-2 collapse hint in DeskChatFooter, got %q", fPlain)
	}
	if footer.HandleClick(tui.MouseEvent{X: 60, Y: 0}) || toggled != 1 {
		t.Fatalf("clicking empty whitespace to the right should not collapse, toggled=%d", toggled)
	}
	if !footer.HandleClick(tui.MouseEvent{X: 10, Y: 0}) || toggled != 2 {
		t.Fatalf("expected DeskChatFooter label click to collapse, toggled=%d", toggled)
	}
}

func TestDeskBoardRendersExternalAgentBadge(t *testing.T) {
	board := NewDeskBoard(nil, nil, nil)
	now := time.Now()
	board.Update(DeskBoardState{
		Now: now,
		Sessions: []DeskBoardSession{
			{
				Name:      "ag-web",
				Agent:     "antigravity",
				Transport: desk.TransportMCP,
				Role:      "Checkout UI refactor",
				Cwd:       "~/work/web",
				State:     desk.Working,
				Online:    true,
			},
		},
	})
	plain := ansi.Strip(strings.Join(board.Render(tui.RenderContext{Theme: DarkTheme()}, 100), "\n"))
	if !strings.Contains(plain, "ag-web") || !strings.Contains(plain, "antigravity") {
		t.Fatalf("expected external agent badge on board card:\n%s", plain)
	}
}
