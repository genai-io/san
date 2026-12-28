package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestDeskLandingRenderAndModeClick(t *testing.T) {
	cycled := 0
	landing := NewDeskLanding(func() { cycled++ })
	landing.Update(DeskLandingState{
		Autonomy:     "auto",
		ActiveCount:  3,
		OfflineCount: 2,
	})

	ctx := tui.RenderContext{Theme: DarkTheme()}
	lines := landing.Render(ctx, 100)
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = ansi.Strip(l)
	}
	joined := strings.Join(plain, "\n")
	for _, want := range []string{"⊞ San Desk", "⏵⏵ auto", "3 active · 2 offline", "Shift+Tab"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("DeskLanding missing %q:\n%s", want, joined)
		}
	}

	// Clicking the mode pill cycles autonomy.
	pillY, pillX := -1, -1
	for y, line := range plain {
		if idx := strings.Index(line, "⏵⏵ auto"); idx >= 0 {
			pillY = y
			pillX = ansi.Width(line[:idx])
			break
		}
	}
	if pillY < 0 {
		t.Fatalf("mode pill not found:\n%s", joined)
	}
	if !landing.HandleClick(tui.MouseEvent{X: pillX, Y: pillY}) || cycled != 1 {
		t.Fatalf("expected click on mode pill to cycle autonomy, cycled=%d", cycled)
	}
	if light := landing.Render(tui.RenderContext{Theme: LightTheme()}, 100); len(light) == 0 {
		t.Fatal("expected non-empty LightTheme DeskLanding")
	}
}

func TestDeskToolCardsListInspectClickAndReplay(t *testing.T) {
	now := time.Now()
	var opened []string
	tc := NewToolCall("call-1", "SessionInspect", `{}`, 4, 4)
	tc.now = func() time.Time { return now }
	tc.SetOnDeskOpen(func(name string) { opened = append(opened, name) })
	tc.SetResult("Live Desk sessions:\n- api\n- docs", false, DeskInspectListDetails{
		Sessions: []DeskInspectSession{
			{
				Name:        "api",
				Group:       "proto",
				Cwd:         "~/work/san",
				Branch:      "main",
				Mode:        "accept-edits",
				Model:       "auto (Gemini 4 Carbon)",
				State:       desk.Working,
				LiveTool:    "Bash",
				LiveDetail:  "go test ./internal/desk/...",
				EditedFiles: 3,
				Online:      true,
				StateSince:  now.Add(-18 * time.Second),
			},
			{
				Name:       "docs",
				Cwd:        "~/work/docs",
				Branch:     "main",
				State:      desk.Idle,
				Recap:      "Rewrote desk guide",
				Online:     true,
				StateSince: now.Add(-12 * time.Minute),
			},
		},
		OfflineCount: 2,
		Overlaps:     []desk.FileOverlap{{Path: "/work/san/schema.go", Members: []string{"api", "web"}}},
		Handoffs:     []string{"h1: after [api] (ok, 0/1 done) → web: run integration"},
	})

	ctx := tui.RenderContext{Theme: DarkTheme()}
	lines := tc.Render(ctx, 100)
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = ansi.Strip(l)
	}
	joined := strings.Join(plain, "\n")

	for _, want := range []string{
		"SessionInspect  all",
		"api",
		"RUNNING",
		"$ go test ./internal/desk/...",
		"▸ ● docs",
		"Rewrote desk guide",
		"1 folded · ctrl+e to expand",
		"2 offline",
		"! overlap:",
		"→ h1: after [api]",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("SessionInspect list card missing %q:\n%s", want, joined)
		}
	}

	// Clicking a session card opens that member page directly.
	apiY := -1
	for y, line := range plain {
		if strings.Contains(line, "$ go test ./internal/desk/...") {
			apiY = y
			break
		}
	}
	if apiY < 0 || !tc.HandleClick(tui.MouseEvent{X: 10, Y: apiY, Height: len(lines)}) {
		t.Fatalf("expected click on api card to be handled (apiY=%d)", apiY)
	}
	if len(opened) != 1 || opened[0] != "api" {
		t.Fatalf("opened = %v, want [api]", opened)
	}

	// Clicking header expands folded idle sessions into full cards.
	if !tc.HandleClick(tui.MouseEvent{X: 4, Y: 0, Height: len(lines)}) {
		t.Fatal("expected click on header to expand folded idle sessions")
	}
	expandedPlain := ansi.Strip(strings.Join(tc.Render(ctx, 100), "\n"))
	if !strings.Contains(expandedPlain, "READY") || strings.Contains(expandedPlain, "▸ ● docs") {
		t.Fatalf("expected expanded SessionInspect to render docs as full READY card:\n%s", expandedPlain)
	}

	// Single-session inspect card renders semantic ERROR card + collapsible tail.
	one := NewToolCall("call-2", "SessionInspect", `{"name":"api"}`, 4, 4)
	one.now = func() time.Time { return now }
	one.SetResult("raw", false, DeskInspectOneDetails{
		Session: DeskInspectSession{
			Name:        "api",
			Cwd:         "~/work/san",
			Branch:      "feat/fix",
			Mode:        "normal",
			Model:       "auto (Gemini 4 Carbon)",
			State:       desk.Idle,
			LastOutcome: desk.OutcomeError,
			Recap:       "Redis test failed",
			Online:      true,
			StateSince:  now.Add(-2 * time.Minute),
		},
		Tail: "User: run tests\nTools: Bash\nTool error: REDIS_URL unset\nAssistant: tests failed\nUser: retry",
	})
	onePlain := ansi.Strip(strings.Join(one.Render(ctx, 100), "\n"))
	for _, want := range []string{"SessionInspect  api", "ERROR", "Redis test failed", "2 earlier lines", "Tool error: REDIS_URL unset"} {
		if !strings.Contains(onePlain, want) {
			t.Fatalf("SessionInspect(one) missing %q:\n%s", want, onePlain)
		}
	}

	// Replay fallback without Details still renders structured cards cleanly.
	replay := NewToolCall("call-3", "SessionInspect", `{}`, 4, 4)
	replay.SetResult("Live Desk sessions:\n- api · working · accept-edits · auto · running tests [live: Bash(go test ./...)]\n- docs · idle · normal · auto — recap: updated docs\n\nOffline sessions: 1", false, nil)
	replayPlain := ansi.Strip(strings.Join(replay.Render(ctx, 100), "\n"))
	for _, want := range []string{"RUNNING", "$ go test ./...", "▸ ● docs", "1 offline"} {
		if !strings.Contains(replayPlain, want) {
			t.Fatalf("SessionInspect replay fallback missing %q:\n%s", want, replayPlain)
		}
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

	f.Update(&desk.Live{Phase: "thinking", StartedAt: now.Add(-4 * time.Second)}, now)
	thinkPlain := ansi.Strip(strings.Join(f.Render(tui.RenderContext{Theme: DarkTheme()}, 80), "\n"))
	if !strings.Contains(thinkPlain, "Thinking") {
		t.Fatalf("unexpected thinking DeskLiveFooter output:\n%s", thinkPlain)
	}
}

func TestDeskLandingNarrowWidthPendingAndHitGuard(t *testing.T) {
	cycled := 0
	landing := NewDeskLanding(func() { cycled++ })
	landing.Update(DeskLandingState{
		Autonomy:     "assist",
		ActiveCount:  2,
		OfflineCount: 1,
		PendingCount: 3,
	})
	ctx := tui.RenderContext{Theme: DarkTheme()}
	wide := ansi.Strip(strings.Join(landing.Render(ctx, 100), "\n"))
	if !strings.Contains(wide, "◉ 3 pending") {
		t.Fatalf("expected pending count in DeskLanding:\n%s", wide)
	}

	for _, cols := range []int{40, 24, 18, 10, 4} {
		lines := landing.Render(ctx, cols)
		for i, line := range lines {
			if w := ansi.Width(line); w > cols {
				t.Fatalf("cols=%d line[%d] overflowed: width=%d line=%q", cols, i, w, ansi.Strip(line))
			}
		}
	}

	// At narrow width where leftHead is truncated by composeSplitLineBg, clicking row 2 must not falsely trigger onCycleMode.
	landing.Render(ctx, 18)
	for x := range 18 {
		if landing.HandleClick(tui.MouseEvent{X: x, Y: 2}) {
			t.Fatalf("expected truncated DeskLanding click at x=%d to be ignored", x)
		}
	}
	if cycled != 0 {
		t.Fatalf("cycled = %d, want 0", cycled)
	}
}

func TestDeskToolCardsNarrowSanitizeTrailingClickAndFoldable(t *testing.T) {
	now := time.Now()
	ctx := tui.RenderContext{Theme: DarkTheme()}
	var opened []string
	tc := NewToolCall("call-narrow", "SessionInspect", `{}`, 4, 4)
	tc.now = func() time.Time { return now }
	tc.SetOnDeskOpen(func(name string) { opened = append(opened, name) })
	tc.SetResult("raw", false, DeskInspectListDetails{
		Sessions: []DeskInspectSession{
			{
				Name:       "api",
				Mode:       "custom\x1b[31m\nmode",
				State:      desk.Working,
				LiveTool:   "Bash",
				LiveDetail: "go test ./...",
				Online:     true,
				StateSince: now.Add(-5 * time.Second),
			},
		},
		Overlaps: []desk.FileOverlap{{Path: "/work/a.go", Members: []string{"api\x1b]52;c;evil\x07\n", "web"}}},
	})

	lines := tc.Render(ctx, 90)
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "\x1b]52;") {
		t.Fatalf("SessionInspect leaked OSC escape in overlap members: %q", joined)
	}
	// Clicking trailing blank margin row must not be handled.
	if tc.HandleClick(tui.MouseEvent{X: 4, Y: len(lines) - 1, Height: len(lines)}) {
		t.Fatal("expected click on trailing blank margin row to be ignored")
	}
	if len(opened) != 0 {
		t.Fatalf("opened = %v, want empty", opened)
	}
	// All sessions are high-signal, so foldable stays false even when globally expanded.
	tc.SetExpanded(true)
	tc.Render(ctx, 90)
	if tc.foldable {
		t.Fatal("expected non-foldable SessionInspect list to keep foldable=false when expanded")
	}

	// Narrow width sweep must never exceed cols.
	for _, cols := range []int{24, 20, 14, 8} {
		narrow := tc.Render(ctx, cols)
		for i, line := range narrow {
			if w := ansi.Width(line); w > cols {
				t.Fatalf("cols=%d line[%d] overflowed: width=%d line=%q", cols, i, w, ansi.Strip(line))
			}
		}
	}

	// parseSummaryLineFallback handles "bypass permissions" and mixed-case model names.
	parsed := parseSummaryLineFallback("api · working · bypass permissions · Gemini 4 Carbon · running")
	if parsed.Mode != "bypass permissions" || parsed.Model != "Gemini 4 Carbon" || parsed.StatusText != "running" {
		t.Fatalf("parseSummaryLineFallback = %+v", parsed)
	}
}
