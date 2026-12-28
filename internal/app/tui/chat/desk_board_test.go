package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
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
	// Collapsed by default: SessionInspect() folds to a single summary line.
	collapsedLines := tc.Render(ctx, 100)
	if len(collapsedLines) != 2 {
		t.Fatalf("expected collapsed SessionInspect list to take 1 content row + blank margin, got %d:\n%s", len(collapsedLines), ansi.Strip(strings.Join(collapsedLines, "\n")))
	}
	collapsedPlain := ansi.Strip(collapsedLines[0])
	for _, want := range []string{"Sessions · 2 active", "1 running", "1 overlap", "1 handoff", "2 offline"} {
		if !strings.Contains(collapsedPlain, want) {
			t.Fatalf("collapsed SessionInspect list missing %q: %q", want, collapsedPlain)
		}
	}

	// Clicking trailing blank margin row must not expand.
	if tc.HandleClick(tui.MouseEvent{X: 4, Y: len(collapsedLines) - 1, Height: len(collapsedLines)}) {
		t.Fatal("expected click on trailing blank margin row to be ignored")
	}

	// Clicking the header expands to full semantic session cards.
	if !tc.HandleClick(tui.MouseEvent{X: 4, Y: 0, Height: len(collapsedLines)}) {
		t.Fatal("expected click on collapsed SessionInspect header to expand")
	}
	lines := tc.Render(ctx, 100)
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = ansi.Strip(l)
	}
	joined := strings.Join(plain, "\n")

	for _, want := range []string{
		"Sessions",
		"api",
		"RUNNING",
		"$ go test ./internal/desk/...",
		"docs",
		"READY",
		"Rewrote desk guide",
		"2 offline",
		"! overlap:",
		"→ h1: after [api]",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expanded SessionInspect list card missing %q:\n%s", want, joined)
		}
	}

	// Clicking an expanded session card opens that member page directly.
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

	// Clicking header again collapses back to 1 line.
	if !tc.HandleClick(tui.MouseEvent{X: 4, Y: 0, Height: len(lines)}) {
		t.Fatal("expected click on expanded header to collapse")
	}
	if got := len(tc.Render(ctx, 100)); got != 2 {
		t.Fatalf("expected re-collapsed SessionInspect to be 2 rows, got %d", got)
	}

	// Single-session inspect folds to 1 line by default and expands to ERROR card + full tail.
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
	oneCollapsed := one.Render(ctx, 100)
	if len(oneCollapsed) != 2 {
		t.Fatalf("expected collapsed SessionInspect(one) to be 1 row + margin, got %d:\n%s", len(oneCollapsed), ansi.Strip(strings.Join(oneCollapsed, "\n")))
	}
	oneCollapsedPlain := ansi.Strip(oneCollapsed[0])
	for _, want := range []string{"Inspect api", "⊘ error", "5 lines"} {
		if !strings.Contains(oneCollapsedPlain, want) {
			t.Fatalf("collapsed SessionInspect(one) missing %q: %q", want, oneCollapsedPlain)
		}
	}
	one.SetExpanded(true)
	onePlain := ansi.Strip(strings.Join(one.Render(ctx, 100), "\n"))
	for _, want := range []string{"Inspect api", "ERROR", "Redis test failed", "User: run tests", "Tool error: REDIS_URL unset"} {
		if !strings.Contains(onePlain, want) {
			t.Fatalf("expanded SessionInspect(one) missing %q:\n%s", want, onePlain)
		}
	}

	// Replay fallback without Details folds cleanly to 1 line and expands to structured cards.
	replay := NewToolCall("call-3", "SessionInspect", `{}`, 4, 4)
	replay.SetResult("Live Desk sessions:\n- api · working · accept-edits · auto · running tests [live: Bash(go test ./...)]\n- docs · idle · normal · auto — recap: updated docs\n\nOffline sessions: 1", false, nil)
	replayCollapsed := replay.Render(ctx, 100)
	if len(replayCollapsed) != 2 {
		t.Fatalf("expected collapsed replay SessionInspect to be 2 rows, got %d", len(replayCollapsed))
	}
	if p := ansi.Strip(replayCollapsed[0]); !strings.Contains(p, "Sessions · 2 active") || !strings.Contains(p, "1 running") || !strings.Contains(p, "1 offline") {
		t.Fatalf("unexpected collapsed replay summary: %q", p)
	}
	replay.SetExpanded(true)
	replayPlain := ansi.Strip(strings.Join(replay.Render(ctx, 100), "\n"))
	for _, want := range []string{"RUNNING", "$ go test ./...", "READY", "1 offline"} {
		if !strings.Contains(replayPlain, want) {
			t.Fatalf("expanded SessionInspect replay fallback missing %q:\n%s", want, replayPlain)
		}
	}

	// SessionSend / SessionControl / SessionHandoff use direct action verbs and color distinct session names.
	sendTC := NewToolCall("call-4", "SessionSend", `{"to":["api"],"message":"run tests"}`, 4, 4)
	sendTC.SetResult("Sent to: api (online · working)", false, nil)
	sendCollapsed := sendTC.Render(ctx, 100)
	if len(sendCollapsed) != 2 {
		t.Fatalf("expected collapsed SessionSend to be 2 rows, got %d", len(sendCollapsed))
	}
	if p := ansi.Strip(sendCollapsed[0]); !strings.Contains(p, "Send → api · run tests") || strings.Contains(p, "· sent") {
		t.Fatalf("unexpected collapsed SessionSend: %q", p)
	}
	sendTC.SetExpanded(true)
	if p := ansi.Strip(strings.Join(sendTC.Render(ctx, 100), "\n")); !strings.Contains(p, "Sent to: api (online · working)") {
		t.Fatalf("expected expanded SessionSend to show full result:\n%s", p)
	}

	ctrlTC := NewToolCall("call-5", "SessionControl", `{"action":"update","names":["api"],"mode":"accept-edits"}`, 4, 4)
	ctrlTC.SetResult("Updated: api (applies within 1s)", false, nil)
	if p := ansi.Strip(ctrlTC.Render(ctx, 100)[0]); !strings.Contains(p, "Update api · mode=accept-edits") {
		t.Fatalf("unexpected collapsed SessionControl(update): %q", p)
	}

	renameTC := NewToolCall("call-5b", "SessionControl", `{"action":"update","names":["api"],"new_name":"backend"}`, 4, 4)
	renameTC.SetResult("Updated: api → backend", false, nil)
	if p := ansi.Strip(renameTC.Render(ctx, 100)[0]); !strings.Contains(p, "Rename api → backend") {
		t.Fatalf("unexpected collapsed SessionControl(rename): %q", p)
	}

	groupTC := NewToolCall("call-5c", "SessionControl", `{"action":"group","names":["api","web"],"group":"shop"}`, 4, 4)
	groupTC.SetResult("Grouped into shop: api, web", false, nil)
	if p := ansi.Strip(groupTC.Render(ctx, 100)[0]); !strings.Contains(p, "Group shop + api, web") {
		t.Fatalf("unexpected collapsed SessionControl(group): %q", p)
	}

	ungroupTC := NewToolCall("call-5u", "SessionControl", `{"action":"ungroup","names":["web"]}`, 4, 4)
	ungroupTC.SetResult("Removed from group shop: web (applies within 1s)", false, nil)
	if p := ansi.Strip(ungroupTC.Render(ctx, 100)[0]); !strings.Contains(p, "Group shop - web") {
		t.Fatalf("unexpected collapsed SessionControl(ungroup): %q", p)
	}

	stopTC := NewToolCall("call-5d", "SessionControl", `{"action":"stop","names":["api"]}`, 4, 4)
	stopTC.SetResult("Sent interrupt to: api.", false, nil)
	if p := ansi.Strip(stopTC.Render(ctx, 100)[0]); !strings.Contains(p, "Stop api") {
		t.Fatalf("unexpected collapsed SessionControl(stop): %q", p)
	}

	dropTC := NewToolCall("call-5e", "SessionControl", `{"action":"remove","names":["old"]}`, 4, 4)
	dropTC.SetResult("Removed from Desk: old.", false, nil)
	if p := ansi.Strip(dropTC.Render(ctx, 100)[0]); !strings.Contains(p, "Drop old") {
		t.Fatalf("unexpected collapsed SessionControl(remove): %q", p)
	}

	hoffTC := NewToolCall("call-6", "SessionHandoff", `{"action":"add","after":["api"],"to":"web","message":"run e2e"}`, 4, 4)
	hoffTC.SetResult("Handoff h2 registered: after [api] finish (ok) → web.", false, nil)
	if p := ansi.Strip(hoffTC.Render(ctx, 100)[0]); !strings.Contains(p, "Handoff api → web · h2") {
		t.Fatalf("unexpected collapsed SessionHandoff: %q", p)
	}

	// Distinct session names receive distinct identity colors under TrueColor.
	thTC := DarkTheme()
	thTC.Profile = theme.ProfileTrueColor
	coloredApi := renderStyledSessionName(thTC, "api", nil)
	coloredWeb := renderStyledSessionName(thTC, "web", nil)
	if coloredApi == "api" || coloredWeb == "web" {
		t.Fatalf("expected session names to be color-styled, got api=%q web=%q", coloredApi, coloredWeb)
	}
}

func TestDeskToolGroupBatchesConsecutiveCallsIntoSingleLine(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	now := time.Now()
	var opened []string

	// Multiple SessionControl updates collapse to 1 single line with a single col-0 dot (no double icon).
	c1 := NewToolCall("g1", "SessionControl", `{"action":"update","names":["api"],"mode":"accept-edits"}`, 0, 0)
	c2 := NewToolCall("g2", "SessionControl", `{"action":"update","names":["web"],"role":"Checkout UI"}`, 0, 0)
	c3 := NewToolCall("g3", "SessionControl", `{"action":"update","names":["docs"],"thinking":"low"}`, 0, 0)
	c1.SetResult("Updated: api", false, nil)
	c2.SetResult("Updated: web", false, nil)
	c3.SetResult("Updated: docs", false, nil)

	ctrlGrp := NewDeskToolGroup(c1, c2, c3)
	ctrlLines := ctrlGrp.Render(ctx, 100)
	if len(ctrlLines) != 2 {
		t.Fatalf("expected 3 grouped SessionControl calls to collapse to 1 row + margin, got %d:\n%s", len(ctrlLines), ansi.Strip(strings.Join(ctrlLines, "\n")))
	}
	if p := ansi.Strip(ctrlLines[0]); !strings.HasPrefix(p, "● Update ×3 · api, web, docs") || strings.Contains(p, "▸") || strings.Contains(p, "▾") {
		t.Fatalf("unexpected grouped SessionControl line: %q", p)
	}

	// Mixed Sessions + Update + Send batch collapses to 1 line and expands with clickable cards.
	insp := NewToolCall("m1", "SessionInspect", `{}`, 0, 0)
	insp.now = func() time.Time { return now }
	insp.SetOnDeskOpen(func(name string) { opened = append(opened, name) })
	insp.SetResult("raw", false, DeskInspectListDetails{
		Sessions: []DeskInspectSession{{
			Name:       "api",
			State:      desk.Working,
			LiveTool:   "Bash",
			LiveDetail: "go test ./...",
			Online:     true,
			StateSince: now.Add(-5 * time.Second),
		}},
	})
	send := NewToolCall("m2", "SessionSend", `{"to":["api"],"message":"keep going"}`, 0, 0)
	send.SetResult("Sent to: api", false, nil)

	mixed := NewDeskToolGroup(insp, c1, send)
	mixedCollapsed := mixed.Render(ctx, 100)
	if len(mixedCollapsed) != 2 {
		t.Fatalf("expected mixed DeskToolGroup collapsed to 2 rows, got %d", len(mixedCollapsed))
	}
	if p := ansi.Strip(mixedCollapsed[0]); !strings.HasPrefix(p, "● Sessions · Update api · Send api") {
		t.Fatalf("unexpected mixed DeskToolGroup summary: %q", p)
	}

	// Click row 0 to expand, then click expanded SessionInspect card to open member page.
	if !mixed.HandleClick(tui.MouseEvent{X: 3, Y: 0, Height: len(mixedCollapsed)}) {
		t.Fatal("expected click on DeskToolGroup row 0 to expand")
	}
	expanded := mixed.Render(ctx, 100)
	apiY := -1
	for y, line := range expanded {
		if strings.Contains(ansi.Strip(line), "$ go test ./...") {
			apiY = y
			break
		}
	}
	if apiY < 0 || !mixed.HandleClick(tui.MouseEvent{X: 10, Y: apiY, Height: len(expanded)}) {
		t.Fatalf("expected click on expanded card inside DeskToolGroup (apiY=%d)", apiY)
	}
	if len(opened) != 1 || opened[0] != "api" {
		t.Fatalf("opened = %v, want [api]", opened)
	}

	// Click row 0 again to collapse back to 1 line.
	if !mixed.HandleClick(tui.MouseEvent{X: 3, Y: 0, Height: len(expanded)}) {
		t.Fatal("expected click on expanded DeskToolGroup header to collapse")
	}
	if got := len(mixed.Render(ctx, 100)); got != 2 {
		t.Fatalf("expected re-collapsed DeskToolGroup to be 2 rows, got %d", got)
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

	// Expand so overlap members and session cards render; verify ANSI sanitization and trailing click guard.
	tc.SetExpanded(true)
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

	// Narrow width sweep must never exceed cols (both collapsed and expanded).
	for _, expanded := range []bool{false, true} {
		tc.SetExpanded(expanded)
		for _, cols := range []int{24, 20, 14, 8} {
			narrow := tc.Render(ctx, cols)
			for i, line := range narrow {
				if w := ansi.Width(line); w > cols {
					t.Fatalf("expanded=%v cols=%d line[%d] overflowed: width=%d line=%q", expanded, cols, i, w, ansi.Strip(line))
				}
			}
		}
	}

	// parseSummaryLineFallback handles "bypass permissions" and mixed-case model names.
	parsed := parseSummaryLineFallback("api · working · bypass permissions · Gemini 4 Carbon · running")
	if parsed.Mode != "bypass permissions" || parsed.Model != "Gemini 4 Carbon" || parsed.StatusText != "running" {
		t.Fatalf("parseSummaryLineFallback = %+v", parsed)
	}
}
