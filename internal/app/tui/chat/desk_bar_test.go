package chat

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

func TestDeskBarRenderGroupingOverflowAndMouse(t *testing.T) {
	var selected []string
	bar := NewDeskBar(func(target string) {
		selected = append(selected, target)
	})
	var _ tui.MouseHandler = bar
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
	bar.AdvanceFrame()
	lines := bar.Render(ctx, 120)
	if len(lines) != 2 {
		t.Fatalf("expected 2 rows (nav + hairline), got %d", len(lines))
	}
	plain := ansi.Strip(lines[0])
	hairline := ansi.Strip(lines[1])
	if !strings.Contains(plain, "⊞ Desk") {
		t.Fatalf("missing Desk tab: %q", plain)
	}
	if strings.Count(hairline, "━") != ansi.Width("⊞ Desk") {
		t.Fatalf("expected hairline active bar width %d matching ⊞ Desk, got %d in %q", ansi.Width("⊞ Desk"), strings.Count(hairline, "━"), hairline)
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
	if strings.Contains(plain, "◌ old") {
		t.Fatalf("offline member old must not clutter DeskBar when online sessions exist: %q", plain)
	}
	if !strings.Contains(plain, "│  ◌ +1") {
		t.Fatalf("expected compact collapsed offline counter tab in DeskBar: %q", plain)
	}
	// Order stays fixed regardless of transient state (grouped online, single online, then offline).
	order := OrderDeskBarMembers(bar.state.Members)
	wantOrder := []string{"api", "web", "db", "docs", "old"}
	if !slices.Equal(order, wantOrder) {
		t.Fatalf("OrderDeskBarMembers = %v, want %v", order, wantOrder)
	}
	for _, g := range []string{"⊞", "■", "□", "◎", "●", "◉", "⊘", "◌"} {
		if w := ansi.Width(g); w != 1 {
			t.Fatalf("glyph %q width = %d, want 1", g, w)
		}
	}

	// Non-left / wrong-Y / release clicks must not be handled.
	if res := bar.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseRight, X: 2, Y: 0}); res.Handled {
		t.Fatal("right click should not be handled")
	}
	if res := bar.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 2, Y: 1}); res.Handled {
		t.Fatal("hairline row click should not be handled")
	}
	if res := bar.HandleMouse(term.MouseEvent{Type: term.MouseRelease, Button: term.MouseLeft, X: 2, Y: 0}); res.Handled {
		t.Fatal("mouse release should not be handled")
	}

	// Click on "api" hit zone (convert byte index to visual column).
	apiByte := strings.Index(plain, "api")
	if apiByte < 0 {
		t.Fatalf("api not found in %q", plain)
	}
	apiX := ansi.Width(plain[:apiByte])
	if res := bar.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: apiX, Y: 0}); !res.Handled {
		t.Fatal("expected mouse hit on api")
	}
	if len(selected) != 1 || selected[0] != "api" {
		t.Fatalf("selected = %v, want [api]", selected)
	}

	// Update must preserve animation frame rather than resetting it.
	bar.AdvanceFrame()
	bar.AdvanceFrame()
	frameBefore := bar.frame
	bar.Update(DeskBarState{
		ActiveTarget: "api",
		Members:      bar.state.Members,
	})
	if bar.frame != frameBefore {
		t.Fatalf("Update reset animation frame from %d to %d", frameBefore, bar.frame)
	}

	// Narrow width folds trailing members into ○ +N.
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
	if res := bar.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: moreX, Y: 0}); !res.Handled {
		t.Fatal("expected mouse hit on overflow pill")
	}
	if selected[len(selected)-1] != DeskTargetOverflow {
		t.Fatalf("selected = %v, want %q", selected, DeskTargetOverflow)
	}
}

func TestDeskBarNarrowWidthsOfflineGroupAndCJK(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	bar := NewDeskBar(nil)
	bar.Update(DeskBarState{
		ActiveTarget: DeskTargetDesk,
		DeskUnread:   true,
		Members: []DeskBarMember{
			{Name: "off1", Group: "legacy", State: desk.Idle, Online: false},
			{Name: "off2", Group: "legacy", State: desk.Idle, Online: false},
			{Name: "网关", State: desk.Approval, Online: true},
		},
	})
	// Offline group must sort AFTER online approval single, with a single divider before offline zone.
	gotOrder := OrderDeskBarMembers(bar.state.Members)
	if !slices.Equal(gotOrder, []string{"网关", "off1", "off2"}) {
		t.Fatalf("offline group sorted before online member: %v", gotOrder)
	}
	wide := ansi.Strip(bar.Render(ctx, 100)[0])
	if !strings.Contains(wide, "◉ 网关") || strings.Contains(wide, "off1") {
		t.Fatalf("expected only active member in DeskBar while offline members stay hidden, got %q", wide)
	}
	// Viewing an offline member explicitly shows its active tab cleanly.
	bar.Update(DeskBarState{
		ActiveTarget: "off1",
		Members:      bar.state.Members,
	})
	wideViewingOff := ansi.Strip(bar.Render(ctx, 100)[0])
	if !strings.Contains(wideViewingOff, "◌ off1") {
		t.Fatalf("expected currently viewed offline member tab in DeskBar, got %q", wideViewingOff)
	}
	bar.Update(DeskBarState{
		ActiveTarget: DeskTargetDesk,
		DeskUnread:   true,
		Members:      bar.state.Members,
	})

	// Width sweep must never overflow cols, never leave dangling │, and keep hits in bounds.
	for _, w := range []int{0, 1, 5, 10, 15, 20, 31, 32, 40, 60, 67, 68} {
		lines := bar.Render(ctx, w)
		if len(lines) != 2 {
			t.Fatalf("width=%d: got %d lines, want 2", w, len(lines))
		}
		if w == 0 {
			if len(bar.hits) != 0 || len(bar.overflow) != 0 {
				t.Fatalf("width=0 must clear hits/overflow")
			}
			continue
		}
		for i, row := range lines {
			if rw := ansi.Width(row); rw > w {
				t.Fatalf("width=%d line[%d] overflowed: rw=%d row=%q", w, i, rw, ansi.Strip(row))
			}
		}
		trimmed := strings.TrimRight(ansi.Strip(lines[0]), " ")
		if strings.HasSuffix(trimmed, "│") {
			t.Fatalf("width=%d left dangling divider: %q", w, trimmed)
		}
		for _, h := range bar.hits {
			if h.start < 0 || h.end > w || h.start >= h.end {
				t.Fatalf("width=%d out-of-bounds hit %+v", w, h)
			}
		}
	}

	// 100+ overflow pill renders cleanly and is clickable.
	many := make([]DeskBarMember, 105)
	for i := range many {
		many[i] = DeskBarMember{Name: fmt.Sprintf("svc-%03d", i), State: desk.Idle, Online: true}
	}
	var clicked string
	bar100 := NewDeskBar(func(target string) { clicked = target })
	bar100.Update(DeskBarState{ActiveTarget: DeskTargetDesk, Members: many})
	out := bar100.Render(ctx, 60)
	p := ansi.Strip(out[0])
	if !strings.Contains(p, "○ +10") {
		t.Fatalf("expected 3-digit overflow pill, got %q", p)
	}
	idx := strings.Index(p, "○ +")
	if res := bar100.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: ansi.Width(p[:idx]), Y: 0}); !res.Handled || clicked != DeskTargetOverflow {
		t.Fatalf("expected click on 3-digit overflow pill, res=%+v clicked=%q", res, clicked)
	}
}

func TestDeskSanitizationAndEnvelopes(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}

	// DeskBar strips ANSI and newlines from malicious names/groups.
	bar := NewDeskBar(nil)
	bar.Update(DeskBarState{
		Members: []DeskBarMember{
			{Name: "api\x1b]52;c;evil\x07\nline2", Group: "g\x1b[31m\n1", Online: true},
			{Name: "web", Group: "g\x1b[31m\n1", Online: true},
		},
	})
	lines := bar.Render(ctx, 100)
	if strings.Contains(lines[0], "\x1b]52;") || strings.Contains(lines[0], "\n") {
		t.Fatalf("DeskBar leaked unsafe escape/newline: %q", lines[0])
	}

	// DeskInbound strips ANSI/newlines, truncates long CJK headers, and uses trailing blank line.
	rep := NewDeskInbound(
		"api\x1b]52;c;evil\x07\n",
		"非常长的标题需要正确截断避免溢出终端宽度\x1b[31m\n第二行",
		"bc-1234",
		"ok \x1b]52;c;body\x07 **done**",
	)
	repLines := rep.Render(ctx, 32)
	if len(repLines) < 2 || repLines[0] == "" || repLines[len(repLines)-1] != "" {
		t.Fatalf("DeskInbound should have non-empty header and trailing blank line, got %q", repLines)
	}
	if ansi.Width(repLines[0]) > 31 {
		t.Fatalf("DeskInbound header overflowed cols-1 (31): width=%d line=%q", ansi.Width(repLines[0]), ansi.Strip(repLines[0]))
	}
	joined := strings.Join(repLines, "\n")
	if strings.Contains(joined, "\x1b]52;") {
		t.Fatalf("DeskInbound leaked OSC sequence: %q", joined)
	}

	// Envelope visually distinguishes direct Desk messages vs broadcasts (and reply-requested broadcasts).
	direct := NewEnvelope(`<desk-message kind="message" from="desk" subject="deploy">check logs</desk-message>`, nil, nil)
	deskAI := NewEnvelope(`<desk-message kind="message" from="desk" origin="desk-ai" subject="deploy">check logs</desk-message>`, nil, nil)
	bcast := NewEnvelope(`<desk-message kind="broadcast" from="desk" subject="freeze" reply="none">code freeze</desk-message>`, nil, nil)
	bcastReply := NewEnvelope(`<desk-message kind="broadcast" from="desk" reply="report">report status</desk-message>`, nil, nil)
	directPlain := ansi.Strip(strings.Join(direct.Render(ctx, 80), "\n"))
	deskAIPlain := ansi.Strip(strings.Join(deskAI.Render(ctx, 80), "\n"))
	bcastPlain := ansi.Strip(strings.Join(bcast.Render(ctx, 80), "\n"))
	bcastReplyPlain := ansi.Strip(strings.Join(bcastReply.Render(ctx, 80), "\n"))
	if !strings.Contains(directPlain, "⊞ deploy") {
		t.Fatalf("direct envelope = %q", directPlain)
	}
	if !strings.Contains(deskAIPlain, "⊞ [AI] · deploy") {
		t.Fatalf("desk-ai envelope = %q", deskAIPlain)
	}
	if !strings.Contains(bcastPlain, "⊞ [broadcast] · freeze") {
		t.Fatalf("broadcast envelope = %q", bcastPlain)
	}
	if !strings.Contains(bcastReplyPlain, "⊞ [broadcast · reply] · report status") {
		t.Fatalf("broadcast reply envelope = %q", bcastReplyPlain)
	}
	// Collapsed Desk envelope hides trailing <system-reminder>; expanding cleanly shows it for troubleshooting without stray </desk-message>.
	withRem := NewEnvelope("<desk-message kind=\"message\" from=\"desk\" origin=\"user\">\n你挺厉害呀\n</desk-message>\n\n<system-reminder source=\"desk\">\n<desk>You are connected to San Desk as milo.</desk>\n</system-reminder>", nil, nil)
	collapsedPlain := ansi.Strip(strings.Join(withRem.Render(ctx, 80), "\n"))
	if !strings.Contains(collapsedPlain, "⊞ 你挺厉害呀") || !strings.Contains(collapsedPlain, "ctrl+o to expand") {
		t.Fatalf("collapsed desk envelope unexpected: %q", collapsedPlain)
	}
	if strings.Contains(collapsedPlain, "system-reminder") || strings.Contains(collapsedPlain, "</desk-message>") {
		t.Fatalf("collapsed desk envelope leaked reminder/tag: %q", collapsedPlain)
	}
	withRem.SetExpanded(true)
	withRemPlain := ansi.Strip(strings.Join(withRem.Render(ctx, 80), "\n"))
	if !strings.Contains(withRemPlain, "⊞ 你挺厉害呀") || !strings.Contains(withRemPlain, "<system-reminder source=\"desk\">") {
		t.Fatalf("expanded desk envelope should include reminder for troubleshooting: %q", withRemPlain)
	}
	if strings.Contains(withRemPlain, "</desk-message>") {
		t.Fatalf("expanded desk envelope leaked stray closing tag: %q", withRemPlain)
	}

	// StatusBar sanitizes DeskSelf.
	sb := NewStatusBar()
	sb.Update(Status{DeskSelf: "api\x1b]52;c;x\x07\nbad", DeskOnline: true})
	sbLines := sb.Render(ctx, 80)
	if strings.Contains(sbLines[0], "\x1b]52;") || strings.Contains(sbLines[0], "\n") {
		t.Fatalf("StatusBar leaked escape/newline: %q", sbLines[0])
	}
}

func TestComposerPromptTarget(t *testing.T) {
	c := NewComposer(ComposerOptions{})
	c.SetPromptTarget("api\x1b[31m\nbad")
	lines := c.Render(tui.RenderContext{Theme: DarkTheme()}, 40)
	if len(lines) == 0 {
		t.Fatal("expected composer output")
	}
	plain := ansi.Strip(lines[0])
	if !strings.HasPrefix(plain, "api bad ❭ ") {
		t.Fatalf("got %q, want sanitized prefix", plain)
	}
}

func TestDeskBarStreamingBreathingGlyph(t *testing.T) {
	th := DarkTheme()
	th.Profile = theme.ProfileTrueColor
	ctx := tui.RenderContext{Theme: th}

	bar := NewDeskBar(nil)
	bar.Update(DeskBarState{ActiveTarget: DeskTargetDesk, DeskStreaming: false})
	idle0 := bar.Render(ctx, 80)[0]
	bar.AdvanceFrame()
	bar.AdvanceFrame()
	bar.AdvanceFrame()
	idle3 := bar.Render(ctx, 80)[0]
	if idle0 != idle3 {
		t.Fatalf("idle Desk tab should stay completely static across frames")
	}

	bar.Update(DeskBarState{ActiveTarget: DeskTargetDesk, DeskStreaming: true})
	run0 := bar.Render(ctx, 80)[0]
	for range 3 {
		bar.AdvanceFrame()
	}
	run3 := bar.Render(ctx, 80)[0]
	if run0 == run3 {
		t.Fatalf("streaming Desk tab ⊞ glyph should breathe across frames")
	}
}

func TestDeskToolHeaderFormatting(t *testing.T) {
	got, ok := formatDeskToolArgs("SessionInspect", `{}`)
	if !ok || got != "all" {
		t.Fatalf("SessionInspect header = %q (ok=%v)", got, ok)
	}
	got, ok = formatDeskToolArgs("SessionSend", `{"to":["backend","frontend"],"message":"line1\n\nline2","report":true}`)
	if !ok || !strings.HasPrefix(got, "→ backend, frontend [report] · line1 line2") {
		t.Fatalf("SessionSend header = %q (ok=%v)", got, ok)
	}
	got, ok = formatDeskToolArgs("SessionControl", `{"action":"UPDATE","names":["backend","frontend"],"mode":"yolo","thinking":"low"}`)
	if !ok || got != "backend, frontend · mode=yolo, think=low" {
		t.Fatalf("SessionControl header = %q (ok=%v)", got, ok)
	}
	got, ok = formatDeskToolArgs("SessionControl", `{"action":"group","names":["api","web"],"group":"shop"}`)
	if !ok || got != "group shop ← api, web" {
		t.Fatalf("SessionControl group header = %q (ok=%v)", got, ok)
	}
	got, ok = formatDeskToolArgs("SessionControl", `{"action":"ungroup","names":["web"]}`)
	if !ok || got != "ungroup web" {
		t.Fatalf("SessionControl ungroup header = %q (ok=%v)", got, ok)
	}
	got, ok = formatDeskToolArgs("SessionHandoff", `{"action":"cancel","id":"h2"}`)
	if !ok || got != "cancel h2" {
		t.Fatalf("SessionHandoff cancel header = %q (ok=%v)", got, ok)
	}
	lbl := compactToolLabel(core.ToolCall{Name: "SessionSend", Input: `{"to":["api"],"message":"hi\x1b]52;c;x\x07\nline2"}`})
	if strings.Contains(lbl, "\x1b]52;") || strings.Contains(lbl, "\n") {
		t.Fatalf("compactToolLabel leaked escape/newline: %q", lbl)
	}
}

func TestDeskInboundRendersSingleIconAndMarkdown(t *testing.T) {
	r := NewDeskInbound("frontend", "联调完成", "bc-1234", "**已完成** `index.html` 联调。")
	lines := r.Render(tui.RenderContext{Theme: LightTheme()}, 80)
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if strings.Contains(plain, "○ ●") {
		t.Fatalf("duplicate icon in DeskInbound:\n%s", plain)
	}
	if !strings.Contains(plain, "● frontend · 联调完成 [bc-1234]") {
		t.Fatalf("unexpected DeskInbound header:\n%s", plain)
	}
	if strings.Contains(plain, "**已完成**") {
		t.Fatalf("Markdown bold should be rendered, not raw asterisks:\n%s", plain)
	}
	if !strings.Contains(plain, "已完成") || !strings.Contains(plain, "index.html") {
		t.Fatalf("expected rendered body text:\n%s", plain)
	}

	// Long DeskInbound collapses to preview lines by default and expands on SetExpanded(true).
	longBody := "line 1\n\nline 2\n\nline 3\n\nline 4\n\nline 5\n\nline 6"
	longRep := NewDeskInbound("mgmt-mcp", "Phase 3", "", longBody)
	collapsed := ansi.Strip(strings.Join(longRep.Render(tui.RenderContext{Theme: DarkTheme()}, 80), "\n"))
	if !strings.Contains(collapsed, "ctrl+e to expand") || strings.Contains(collapsed, "line 6") {
		t.Fatalf("expected long DeskInbound collapsed by default:\n%s", collapsed)
	}
	longRep.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(longRep.Render(tui.RenderContext{Theme: DarkTheme()}, 80), "\n"))
	if strings.Contains(expanded, "ctrl+e to expand") || !strings.Contains(expanded, "line 6") {
		t.Fatalf("expected expanded DeskInbound to show full body:\n%s", expanded)
	}

	// DeskOutbound renders clean colored outbound message with optional status tag.
	out := NewDeskOutbound("mgmt-mcp", "check status", "queued · hold")
	outPlain := ansi.Strip(strings.Join(out.Render(tui.RenderContext{Theme: DarkTheme()}, 80), "\n"))
	if !strings.Contains(outPlain, "→ mgmt-mcp: check status (queued · hold)") {
		t.Fatalf("unexpected DeskOutbound render: %q", outPlain)
	}
}

func TestOrderDeskBarMembersFixedAcrossStateTransitionsAndRename(t *testing.T) {
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	members := []DeskBarMember{
		{Name: "web", State: desk.Idle, Online: true, SortAt: base},
		{Name: "api", State: desk.Idle, Online: true, SortAt: base.Add(time.Second)},
		{Name: "db", State: desk.Idle, Online: true, SortAt: base.Add(2 * time.Second)},
		{Name: "off", State: desk.Idle, Online: false, SortAt: base.Add(-time.Hour)},
	}
	want := []string{"web", "api", "db", "off"}
	if got := OrderDeskBarMembers(members); !slices.Equal(got, want) {
		t.Fatalf("initial order = %v, want %v", got, want)
	}

	members[2].State = desk.Approval
	members[1].State = desk.Working
	members[0].LastOutcome = desk.OutcomeError
	members[0].Unread = true
	if got := OrderDeskBarMembers(members); !slices.Equal(got, want) {
		t.Fatalf("order jumped after state changes: got %v, want %v", got, want)
	}

	members[1].Name = "zebra"
	wantRenamed := []string{"web", "zebra", "db", "off"}
	if got := OrderDeskBarMembers(members); !slices.Equal(got, wantRenamed) {
		t.Fatalf("order jumped after rename preserving SortAt: got %v, want %v", got, wantRenamed)
	}

	members = append(members, DeskBarMember{Name: "aaa", State: desk.Working, Online: true, SortAt: base.Add(3 * time.Second)})
	wantAppended := []string{"web", "zebra", "db", "aaa", "off"}
	if got := OrderDeskBarMembers(members); !slices.Equal(got, wantAppended) {
		t.Fatalf("new session shifted existing cards: got %v, want %v", got, wantAppended)
	}
}

func TestOrderDeskBarMembersOfflineRecency(t *testing.T) {
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	members := []DeskBarMember{
		{Name: "legacy", Online: true},
		{Name: "new-svc", Online: true, SortAt: base},
		{Name: "off-old", Online: false, SortAt: base.Add(-30 * time.Minute)},
		{Name: "off-recent", Online: false, SortAt: base.Add(-2 * time.Minute)},
		{Name: "off-unknown", Online: false},
	}
	want := []string{"legacy", "new-svc", "off-recent", "off-old", "off-unknown"}
	if got := OrderDeskBarMembers(members); !slices.Equal(got, want) {
		t.Fatalf("OrderDeskBarMembers = %v, want %v", got, want)
	}
}
