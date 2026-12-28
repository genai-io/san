package chat

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/agent/toolscript"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestToolCallEditDiffAndEmphasis(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	tc := NewToolCall("e1", tool.ToolEdit, `{"file_path":"main.go","old_string":"hello world","new_string":"hello san"}`, 4, 4)
	tc.SetResult("edited main.go", false, toolresult.FileChangeDetails{
		AddedLines:   1,
		RemovedLines: 1,
		UnifiedDiff:  "@@ -1,3 +1,3 @@\n package main\n-hello world\n+hello san\n // end\n",
	})
	plain := ansi.Strip(strings.Join(tc.Render(ctx, 90), "\n"))
	for _, want := range []string{"Edit main.go", "+1", "-1", "- hello world", "+ hello san"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in diff output:\n%s", want, plain)
		}
	}
}

func TestToolCallReadAndFailureDiagnostic(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}

	readTC := NewToolCall("r1", tool.ToolRead, `{"file_path":"README.md","offset":10,"limit":5}`, 4, 4)
	readTC.SetResult("10\tline a\n11\tline b\n", false, nil)
	gotRead := ansi.Strip(strings.Join(readTC.Render(ctx, 90), "\n"))
	if !strings.Contains(gotRead, "Read README.md:10-14 · 2 lines") {
		t.Fatalf("unexpected read compact heading:\n%s", gotRead)
	}

	failTC := NewToolCall("f1", "Grep", `{"pattern":"foo"}`, 4, 4)
	failTC.SetResult("Error: regex syntax error\nline 2 detail", true, nil)
	gotFail := ansi.Strip(strings.Join(failTC.Render(ctx, 90), "\n"))
	if !strings.Contains(gotFail, "Grep foo · Failed") || !strings.Contains(gotFail, "regex syntax error") {
		t.Fatalf("unexpected failure heading/preview:\n%s", gotFail)
	}
}

func TestToolCallMemoryReadAndPeerAndAskUser(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}

	memDir := t.TempDir()
	memFile := filepath.Join(memDir, "conventions.md")
	if err := os.WriteFile(memFile, []byte("---\ndescription: Repo conventions\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	memTC := NewToolCall("m1", tool.ToolRead, `{"file_path":"`+memFile+`"}`, 4, 4)
	memTC.SetAutoMemoryStore(system.MemoryStore(memDir))
	memTC.SetResult("body", false, nil)
	gotMem := ansi.Strip(strings.Join(memTC.Render(ctx, 90), "\n"))
	if !strings.Contains(gotMem, MemoryMark) || !strings.Contains(gotMem, "Memory · read: Repo conventions") {
		t.Fatalf("unexpected memory read render:\n%s", gotMem)
	}

	peerTC := NewToolCall("s1", tool.ToolPeer, `{"action":"send","to":"@api","subject":"Ready","message":"Check PR"}`, 4, 4)
	peerTC.SetMemberColors(map[string]int{"api": 0})
	peerTC.SetResult("Queued · awaiting next turn; stored", false, nil)
	gotPeer := ansi.Strip(strings.Join(peerTC.Render(ctx, 90), "\n"))
	if !strings.Contains(gotPeer, "To @api: Ready · Queued") {
		t.Fatalf("unexpected Peer send render:\n%s", gotPeer)
	}
	peerList := NewToolCall("s2", tool.ToolPeer, `{"action":"list"}`, 4, 4)
	peerList.SetResult("You: @web\nDesk: offline\nPeers (1 online):\n- @api [idle]", false, nil)
	gotList := ansi.Strip(strings.Join(peerList.Render(ctx, 90), "\n"))
	if !strings.Contains(gotList, "Peers") || !strings.Contains(gotList, "1 online") {
		t.Fatalf("unexpected Peer list render:\n%s", gotList)
	}
	peerInsp := NewToolCall("s3", tool.ToolPeer, `{"action":"inspect","name":"api"}`, 4, 4)
	peerInsp.SetResult("Peer: @api\nStatus: online · working", false, nil)
	gotInsp := ansi.Strip(strings.Join(peerInsp.Render(ctx, 90), "\n"))
	if !strings.Contains(gotInsp, "Inspect @api") || !strings.Contains(gotInsp, "working") {
		t.Fatalf("unexpected Peer inspect render:\n%s", gotInsp)
	}

	askTC := NewToolCall("q1", tool.ToolAskUserQuestion, `{"question":"Proceed?"}`, 4, 4)
	askTC.SetResult("User responses:\nProceed? → Yes", false, nil)
	gotAsk := ansi.Strip(strings.Join(askTC.Render(ctx, 90), "\n"))
	if !strings.Contains(gotAsk, "Proceed?") || !strings.Contains(gotAsk, "↳ Yes") {
		t.Fatalf("unexpected AskUserQuestion render:\n%s", gotAsk)
	}
}

func TestToolCallAgentExpandedAndDecision(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	resp := "All checks passed."
	tc := NewToolCall("a1", tool.ToolSubagent, `{"name":"auditor","description":"Audit deps","prompt":"Inspect go.mod"}`, 4, 4)
	tc.SetAgentContext(map[string]AgentDisplay{"a1": {ID: "a1", Name: "auditor", ColorKey: 1}}, nil)
	tc.SetDecision(&core.JudgeDecision{Approved: true, Reason: "safe read-only audit"})
	tc.SetResult(resp, false, toolresult.AgentDetails{
		Response:     &resp,
		ToolUses:     2,
		InputTokens:  800,
		OutputTokens: 200,
		Duration:     3 * time.Second,
		Model:        "claude-sonnet",
		Activity:     []string{"Read go.mod"},
	})
	tc.SetExpanded(true)
	plain := ansi.Strip(strings.Join(tc.Render(ctx, 100), "\n"))
	for _, want := range []string{"auditor", "↳  autopilot · approved · safe read-only audit", "Read go.mod", "All checks passed.", "2 tool uses", "1.0k tokens", "claude-sonnet"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in expanded agent render:\n%s", want, plain)
		}
	}
}

func TestToolCallRegressionsRecallRoutingNewlinesAndMemory(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}

	// 1. Agent(action="kill"|"inspect"|"list"|"continue") render calm action-specific rows.
	killTC := NewToolCall("as1", tool.ToolSubagent, `{"action":"kill","name":"reviewer"}`, 4, 4)
	killTC.SetResult("Agent killed.\nAgent: reviewer", false, nil)
	killCollapsed := ansi.Strip(strings.Join(killTC.Render(ctx, 80), "\n"))
	if !strings.Contains(killCollapsed, "Kill") || !strings.Contains(killCollapsed, "Killed") {
		t.Fatalf("collapsed Agent kill row unexpected:\n%s", killCollapsed)
	}
	killTC.SetExpanded(true)
	gotKill := ansi.Strip(strings.Join(killTC.Render(ctx, 80), "\n"))
	if !strings.Contains(gotKill, "Agent killed.") || !strings.Contains(gotKill, "Agent: reviewer") {
		t.Fatalf("Agent kill lost summary:\n%s", gotKill)
	}
	inspectTC := NewToolCall("ast1", tool.ToolSubagent, `{"action":"inspect","name":"reviewer"}`, 4, 4)
	inspectTC.SetResult("Agent: reviewer\nStatus: running\nSteps: 3", false, nil)
	gotInspect := ansi.Strip(strings.Join(inspectTC.Render(ctx, 80), "\n"))
	if !strings.Contains(gotInspect, "Inspect") || !strings.Contains(gotInspect, "running") {
		t.Fatalf("Agent inspect row unexpected:\n%s", gotInspect)
	}
	listTC := NewToolCall("al1", tool.ToolSubagent, `{"action":"list"}`, 4, 4)
	listTC.SetResult("reviewer [running] — Review PR", false, nil)
	gotList := ansi.Strip(strings.Join(listTC.Render(ctx, 80), "\n"))
	if !strings.Contains(gotList, "Agents") || !strings.Contains(gotList, "1 agent") {
		t.Fatalf("Agent list row unexpected:\n%s", gotList)
	}
	msgTC := NewToolCall("am1", tool.ToolSubagent, `{"action":"continue","name":"reviewer","description":"Check tests","prompt":"Run go test"}`, 4, 4)
	msgTC.SetResult(toolresult.SendMessageQueuedPrefix+"reviewer; queued.", false, nil)
	gotMsg := ansi.Strip(strings.Join(msgTC.Render(ctx, 80), "\n"))
	if !strings.Contains(gotMsg, "To") || !strings.Contains(gotMsg, "Queued") {
		t.Fatalf("Agent continue row unexpected:\n%s", gotMsg)
	}

	// 2. Empty/streaming Peer must not render as "● Agent / Starting..." or "Inspect @".
	emptyPeer := NewToolCall("sm-empty", tool.ToolPeer, `{}`, 4, 4)
	gotEmptyPeer := ansi.Strip(strings.Join(emptyPeer.Render(ctx, 80), "\n"))
	if strings.Contains(gotEmptyPeer, "Starting...") || strings.Contains(gotEmptyPeer, "● Agent") {
		t.Fatalf("empty Peer misrouted as Agent:\n%s", gotEmptyPeer)
	}
	partialInspect := NewToolCall("p-insp-empty", tool.ToolPeer, `{"action":"inspect"}`, 4, 4)
	if got := ansi.Strip(strings.Join(partialInspect.Render(ctx, 80), "\n")); strings.Contains(got, "Inspect @") {
		t.Fatalf("partial Peer inspect must not render bare @:\n%s", got)
	}
	peerList := NewToolCall("p-list", tool.ToolPeer, `{"action":"list"}`, 4, 4)
	peerList.SetResult("You: @api\nDesk: offline\nPeers (2 online):\n- @web [idle]\n- @db [working]", false, nil)
	if got := ansi.Strip(strings.Join(peerList.Render(ctx, 80), "\n")); !strings.Contains(got, "Peers · 2 online") || strings.Contains(got, "Peers  ·") {
		t.Fatalf("unexpected Peer list rendering:\n%s", got)
	}
	deskSend := NewToolCall("p-desk", tool.ToolPeer, `{"action":"send","to":"desk","subject":"done","message":"ok"}`, 4, 4)
	deskSend.SetResult("Queued · Desk is online and will see it shortly.", false, nil)
	if got := ansi.Strip(strings.Join(deskSend.Render(ctx, 80), "\n")); !strings.Contains(got, "To desk") || strings.Contains(got, "@desk") || !strings.Contains(got, "Desk online") {
		t.Fatalf("unexpected Peer send to desk rendering:\n%s", got)
	}

	// 3. Private memory-recall blocks must be stripped from Agent, Peer, AskUserQuestion, and Bash.
	recallBlock := "\n" + reminder.WrapWithSource("SECRET_RECALL_NOTE", reminder.ProviderMemoryRecall)
	for _, tc := range []*ToolCall{
		func() *ToolCall {
			c := NewToolCall("r-ag", tool.ToolSubagent, `{"name":"w","prompt":"hi"}`, 4, 4)
			c.SetResult("Visible answer"+recallBlock, false, nil)
			return c
		}(),
		func() *ToolCall {
			c := NewToolCall("r-sm", tool.ToolPeer, `{"action":"send","to":"@api","subject":"Sync","message":"ok"}`, 4, 4)
			c.SetResult("Queued · awaiting next turn"+recallBlock, false, nil)
			return c
		}(),
		func() *ToolCall {
			c := NewToolCall("r-aq", tool.ToolAskUserQuestion, `{"question":"OK?"}`, 4, 4)
			c.SetResult("User responses:\nOK? → Yes"+recallBlock, false, nil)
			return c
		}(),
		func() *ToolCall {
			c := NewToolCall("r-sh", tool.ToolBash, `{"command":"echo hi"}`, 4, 4)
			c.SetResult("hi"+recallBlock, false, nil)
			return c
		}(),
	} {
		out := ansi.Strip(strings.Join(tc.Render(ctx, 80), "\n"))
		if strings.Contains(out, "SECRET_RECALL_NOTE") {
			t.Fatalf("tool %s leaked memory_recall block:\n%s", tc.call.Name, out)
		}
	}

	// 4. No ToolCall.Render row may contain an embedded newline.
	multilineTC := NewToolCall("ml-1", tool.ToolSubagent, `{"name":"w","prompt":"p"}`, 4, 4)
	multilineTC.AppendActivity("step 1\nstep 2")
	multilineTC.SetDecision(&core.JudgeDecision{Approved: false, Reason: "line A\nline B"})
	multilineTC.SetExpanded(true)
	for i, row := range multilineTC.Render(ctx, 80) {
		if strings.Contains(row, "\n") {
			t.Fatalf("expanded running Agent row %d contains embedded newline: %q", i, row)
		}
	}
	skillErr := NewToolCall("sk-err", tool.ToolSkill, `{"skill":"demo"}`, 4, 4)
	skillErr.SetResult("Error: first\nsecond", true, nil)
	skillErr.SetExpanded(true)
	for i, row := range skillErr.Render(ctx, 80) {
		if strings.Contains(row, "\n") {
			t.Fatalf("Skill error row %d contains embedded newline: %q", i, row)
		}
	}

	// 5. Memory Bash rm is suppressed; memory Read awaiting approval keeps "reading".
	memDir := t.TempDir()
	memFile := filepath.Join(memDir, "note.md")
	_ = os.WriteFile(memFile, []byte("# Note\n"), 0o644)
	rmTC := NewToolCall("m-rm", tool.ToolBash, `{"command":"rm `+memFile+`"}`, 4, 4)
	rmTC.SetAutoMemoryStore(system.MemoryStore(memDir))
	if rows := rmTC.Render(ctx, 80); len(rows) != 0 {
		t.Fatalf("expected memory rm bookkeeping suppressed, got %#v", rows)
	}
	memWait := NewToolCall("m-wait", tool.ToolRead, `{"file_path":"`+memFile+`"}`, 4, 4)
	memWait.SetAutoMemoryStore(system.MemoryStore(memDir))
	memWait.SetAwaitingApproval(true)
	gotMemWait := ansi.Strip(strings.Join(memWait.Render(ctx, 80), "\n"))
	if !strings.Contains(gotMemWait, "Memory · reading:") {
		t.Fatalf("memory read awaiting approval should stay present-tense:\n%s", gotMemWait)
	}

	// 6. Shell counter-only progress works and ToolError with LineCount==0 still shows output.
	runSh := NewToolCall("sh-cnt", tool.ToolBash, `{"command":"make"}`, 4, 4)
	runSh.SetProgress(ToolProgress{Counter: "42 lines"})
	if got := ansi.Strip(strings.Join(runSh.Render(ctx, 80), "\n")); !strings.Contains(got, "42 lines") {
		t.Fatalf("shell counter-only progress missing:\n%s", got)
	}
	errSh := NewToolCall("sh-err", tool.ToolBash, `{"command":"false"}`, 4, 4)
	errSh.SetResult("fatal stderr detail\nError: exit status 1", true, toolresult.BashDetails{Error: "exit status 1", LineCount: 0})
	if got := ansi.Strip(strings.Join(errSh.Render(ctx, 80), "\n")); !strings.Contains(got, "fatal stderr detail") {
		t.Fatalf("shell error with LineCount==0 hid output:\n%s", got)
	}

	// 7. Diff sanitizes ANSI escapes cleanly and cols<=0 does not collapse to 1-col wrap.
	diffTC := NewToolCall("d-ansi", tool.ToolEdit, `{"file_path":"a.txt"}`, 4, 4)
	diffTC.SetResult("ok", false, toolresult.FileChangeDetails{
		AddedLines:   1,
		RemovedLines: 1,
		UnifiedDiff:  "@@ -1,1 +1,1 @@\n-\x1b[31mold value\x1b[0m\n+\x1b[32mnew value\x1b[0m\n",
	})
	diffPlain := ansi.Strip(strings.Join(diffTC.Render(ctx, 0), "\n"))
	if !strings.Contains(diffPlain, "- old value") || !strings.Contains(diffPlain, "+ new value") {
		t.Fatalf("diff with ANSI / cols<=0 rendered unexpectedly:\n%s", diffPlain)
	}
}

func TestToolCallAgentActivityScalesWithWidth(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	tc := NewToolCall("ag-wide", tool.ToolSubagent, `{"name":"worker","description":"Sync config vars","prompt":"sync"}`, 4, 3)
	tc.AppendActivity("Read(services/example-api/staging/values.yaml)")
	tc.AppendActivity("Bash(set -e repo=repos/example-service-deploy-workspace; svc=example-backend-api; cfg=$svc/staging/values.yaml; ./scripts/lint-config.sh --strict $repo/$svc -f $repo/$cfg && git -C $repo status)")

	narrow := ansi.Strip(strings.Join(tc.Render(ctx, 80), "\n"))
	wide := ansi.Strip(strings.Join(tc.Render(ctx, 200), "\n"))

	if !strings.Contains(narrow, "Read(services/example-api/staging/values.yaml)") {
		t.Fatalf("long Bash activity displaced earlier Read activity in preview:\n%s", narrow)
	}
	if !strings.Contains(narrow, "…)") || !strings.Contains(wide, "…)") {
		t.Fatalf("expected width-truncated agent Bash activity to preserve closing paren:\nnarrow:\n%s\nwide:\n%s", narrow, wide)
	}
	if !strings.Contains(wide, "lint-config.sh --strict") {
		t.Fatalf("wide agent preview should show command past old 60-char cutoff:\n%s", wide)
	}
	if strings.Contains(narrow, "lint-config.sh --strict") {
		t.Fatalf("narrow agent preview should truncate before wide portion:\n%s", narrow)
	}

	tc.SetExpanded(true)
	expandedRows := tc.Render(ctx, 50)
	wrappedContinuation := false
	for _, r := range expandedRows {
		plain := ansi.Strip(r)
		if ansi.Width(plain) > 50 {
			t.Fatalf("expanded agent activity exceeded width 50 (%d): %q", ansi.Width(plain), plain)
		}
		if strings.HasPrefix(plain, "     ") && strings.Contains(plain, "values.yaml") {
			wrappedContinuation = true
		}
	}
	if !wrappedContinuation {
		t.Fatalf("expected expanded agent activity to wrap with 5-space continuation gutter:\n%s", ansi.Strip(strings.Join(expandedRows, "\n")))
	}

	ansiOnly := NewToolCall("ag-ansi", tool.ToolSubagent, `{"name":"worker","prompt":"sync"}`, 4, 1)
	ansiOnly.AppendActivity("\x1b[0m")
	if got := ansi.Strip(strings.Join(ansiOnly.Render(ctx, 80), "\n")); !strings.Contains(got, "Starting...") {
		t.Fatalf("expected previewLines==1 with ANSI-only activity to fall back to Starting...:\n%s", got)
	}
}

func TestToolScriptHeaderAndSummaryRendering(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	code := "const files = ['a.txt', 'b.txt'];\nconst res = await Promise.all(files.map(f => tools.call('Read', { file_path: f })));\nconst counts = res.map(s => s.length);\nreturn { counts };"
	tc := NewToolCall("ts-1", tool.ToolToolScript, fmt.Sprintf(`{"code":%q}`, code), 4, 4)
	tc.SetResult(`{"counts":[10,20]}`, false, &toolscript.RunResult{
		Value: `{"counts":[10,20]}`,
		Calls: []toolscript.CallSummary{
			{Name: "mcp__github__list_prs", DurationMs: 120},
			{Name: "mcp__github__get_checks", DurationMs: 200},
			{Name: "mcp__github__get_checks", DurationMs: 180},
			{Name: tool.ToolWrite, DurationMs: 1, Error: "blocked: deny rule"},
		},
		Elapsed: 1200 * time.Millisecond,
	})

	// Collapsed view foregrounds sandboxed tool orchestration, not raw JS code.
	collapsedRows := tc.Render(ctx, 100)
	plain := ansi.Strip(strings.Join(collapsedRows, "\n"))
	for _, want := range []string{
		"ToolScript · js sandbox · 4 calls · 1.2s",
		"ctrl+e for script",
		"✓ github · list_prs",
		"✓ github · get_checks ×2",
		"✗ Write",
		`{"counts":[10,20]}`,
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("ToolScript collapsed card missing %q:\n%s", want, plain)
		}
	}
	for _, hidden := range []string{"const files", "return { counts };"} {
		if strings.Contains(plain, hidden) {
			t.Fatalf("collapsed ToolScript card should hide raw JS %q:\n%s", hidden, plain)
		}
	}

	// Expanded view reveals the syntax-highlighted JS sandbox inspector + per-call breakdown.
	tc.SetExpanded(true)
	rawExpanded := strings.Join(tc.Render(ctx, 100), "\n")
	expanded := ansi.Strip(rawExpanded)
	if !strings.Contains(rawExpanded, "\x1b[") {
		t.Fatalf("expected syntax highlighting ANSI escapes in expanded ToolScript card:\n%q", rawExpanded)
	}
	for _, want := range []string{
		"// js · 4 lines",
		"const files",
		"return { counts };",
		"✓ github · list_prs · 120ms",
		"✓ github · get_checks · 200ms",
		"✗ Write · 1ms · blocked: deny rule",
		`{"counts":[10,20]}`,
	} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded ToolScript card missing %q:\n%s", want, expanded)
		}
	}

	// Running view shows live sandbox child call progress without JS code clutter.
	runningTC := NewToolCall("ts-run", tool.ToolToolScript, fmt.Sprintf(`{"code":%q}`, code), 4, 4)
	runningTC.SetProgress(ToolProgress{
		Counter: "2 calls",
		Tail:    "✓ github · list_prs\n◐ github · get_checks",
	})
	runningPlain := ansi.Strip(strings.Join(runningTC.Render(ctx, 100), "\n"))
	for _, want := range []string{"ToolScript · js sandbox", "2 calls", "✓ github · list_prs", "◐ github · get_checks"} {
		if !strings.Contains(runningPlain, want) {
			t.Fatalf("running ToolScript card missing %q:\n%s", want, runningPlain)
		}
	}
	if strings.Contains(runningPlain, "const files") {
		t.Fatalf("running collapsed ToolScript card should hide raw JS:\n%s", runningPlain)
	}

	// Error view keeps orchestration summary + concise failure reason.
	errTC := NewToolCall("ts-err", tool.ToolToolScript, fmt.Sprintf(`{"code":%q}`, code), 4, 4)
	errTC.SetResult("Error: toolscript: blocked: deny rule", true, &toolscript.RunResult{
		Calls:   []toolscript.CallSummary{{Name: tool.ToolWrite, DurationMs: 1, Error: "blocked: deny rule"}},
		Elapsed: 18 * time.Millisecond,
	})
	errPlain := ansi.Strip(strings.Join(errTC.Render(ctx, 100), "\n"))
	for _, want := range []string{"ToolScript · js sandbox · failed · 1 call · 18ms", "✗ Write", "toolscript: blocked: deny rule"} {
		if !strings.Contains(errPlain, want) {
			t.Fatalf("error ToolScript card missing %q:\n%s", want, errPlain)
		}
	}

	// Edge cases: rr == nil replay with "(no output)", embedded newlines/tabs/ANSI, narrow width, and click toggle.
	replayTC := NewToolCall("ts-replay", tool.ToolToolScript, `{"code":"return;"}`, 4, 4)
	replayTC.SetResult("(no output)", false, nil)
	replayPlain := ansi.Strip(strings.Join(replayTC.Render(ctx, 80), "\n"))
	if !strings.Contains(replayPlain, "ToolScript · js sandbox · done") || strings.Contains(replayPlain, "1 line") {
		t.Fatalf("replay (no output) header unexpected:\n%s", replayPlain)
	}

	dirtyTC := NewToolCall("ts-dirty", tool.ToolToolScript, `{"code":"const x = 1;\nreturn x;"}`, 4, 4)
	dirtyTC.SetDecision(&core.JudgeDecision{Approved: true, Reason: "safe"})
	dirtyTC.SetResult("line1\tcol2\nline2\nline3", false, &toolscript.RunResult{
		Calls: []toolscript.CallSummary{{Name: "bad\nname", DurationMs: 5}},
	})
	for _, w := range []int{16, 80} {
		for i, row := range dirtyTC.Render(ctx, w) {
			if strings.Contains(row, "\n") {
				t.Fatalf("ToolScript row %d at width %d contains embedded newline: %q", i, w, row)
			}
			if strings.Contains(ansi.Strip(row), "\t") {
				t.Fatalf("ToolScript row %d at width %d contains unexpanded tab: %q", i, w, row)
			}
			if ansi.Width(row) > w {
				t.Fatalf("ToolScript row %d exceeded width %d (%d): %q", i, w, ansi.Width(row), ansi.Strip(row))
			}
		}
	}
	if !strings.Contains(ansi.Strip(strings.Join(dirtyTC.Render(ctx, 80), "\n")), "ctrl+e to expand") {
		t.Fatalf("expected ctrl+e hint on omitted output")
	}
	if !dirtyTC.HandleClick(tui.MouseEvent{Y: 0, Height: 6}) || !dirtyTC.expanded {
		t.Fatalf("expected click on collapsed ToolScript card to expand")
	}
	if !dirtyTC.HandleClick(tui.MouseEvent{Y: 0, Height: 10}) || dirtyTC.expanded {
		t.Fatalf("expected click on expanded ToolScript header to collapse")
	}
}

func TestToolSearchRendering(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}

	running := NewToolCall("ts-run", tool.ToolToolSearch, `{"select":["WebSearch","mcp__github__get_pr"]}`, 4, 4)
	runningPlain := ansi.Strip(strings.Join(running.Render(ctx, 100), "\n"))
	if !strings.Contains(runningPlain, "ToolSearch WebSearch, github/get_pr") || strings.Contains(runningPlain, "ToolSearch()") {
		t.Fatalf("unexpected running ToolSearch render:\n%s", runningPlain)
	}

	singleSelect := NewToolCall("ts-1", tool.ToolToolSearch, `{"select":["WebSearch"]}`, 4, 4)
	singleSelect.SetResult(`{"tools":[{"name":"WebSearch"}],"loaded":["WebSearch"],"mode":"promote"}`, false, nil)
	if got := ansi.Strip(strings.Join(singleSelect.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch WebSearch · Loaded") {
		t.Fatalf("unexpected single-select promote render:\n%s", got)
	}

	multiSelect := NewToolCall("ts-2", tool.ToolToolSearch, `{"select":["WebSearch","Cron"],"server":"built-in","limit":5}`, 4, 4)
	multiSelect.SetResult(`{"tools":[{"name":"WebSearch"},{"name":"Cron"}],"loaded":["WebSearch","Cron"],"mode":"promote"}`, false, nil)
	if got := ansi.Strip(strings.Join(multiSelect.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch WebSearch, Cron (server: built-in, limit: 5) · Loaded 2 tools") {
		t.Fatalf("unexpected multi-select promote render:\n%s", got)
	}

	// Expanded view renders all parameter types (arrays, ints, strings) and summary trailer.
	multiSelect.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(multiSelect.Render(ctx, 100), "\n"))
	for _, want := range []string{"select: WebSearch, Cron", "server: built-in", "limit: 5", "Loaded 2 tools"} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded ToolSearch missing %q:\n%s", want, expanded)
		}
	}

	partialMiss := NewToolCall("ts-3", tool.ToolToolSearch, `{"select":["WebSearch","Missing"]}`, 4, 4)
	partialMiss.SetResult(`{"tools":[{"name":"WebSearch"}],"loaded":["WebSearch"],"not_found":["Missing"],"mode":"promote"}`, false, nil)
	if got := ansi.Strip(strings.Join(partialMiss.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch WebSearch, Missing · Loaded 1 tool (1 not found)") {
		t.Fatalf("unexpected partial-miss render:\n%s", got)
	}

	queryPromote := NewToolCall("ts-4", tool.ToolToolSearch, `{"query":"cron"}`, 4, 4)
	queryPromote.SetResult(`{"tools":[{"name":"Cron"}],"loaded":["Cron"],"mode":"promote"}`, false, nil)
	if got := ansi.Strip(strings.Join(queryPromote.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch cron · Loaded Cron") {
		t.Fatalf("unexpected query promote render:\n%s", got)
	}

	queryProxy := NewToolCall("ts-5", tool.ToolToolSearch, `{"query":"pr","server":"github","limit":5}`, 4, 4)
	queryProxy.SetResult(`{"tools":[{"name":"mcp__github__get_pr"},{"name":"mcp__github__list_prs"}]}`, false, nil)
	if got := ansi.Strip(strings.Join(queryProxy.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch pr (server: github, limit: 5) · 2 tools") {
		t.Fatalf("unexpected query proxy render:\n%s", got)
	}

	noMatch := NewToolCall("ts-6", tool.ToolToolSearch, `{"query":"nope"}`, 4, 4)
	noMatch.SetResult(`{"tools":[],"deferred_total":4}`, false, nil)
	if got := ansi.Strip(strings.Join(noMatch.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch nope · No matches") {
		t.Fatalf("unexpected no-match render:\n%s", got)
	}

	notFound := NewToolCall("ts-7", tool.ToolToolSearch, `{"select":["Ghost"]}`, 4, 4)
	notFound.SetResult(`{"tools":[],"not_found":["Ghost"]}`, false, nil)
	if got := ansi.Strip(strings.Join(notFound.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch Ghost · Not found") {
		t.Fatalf("unexpected not-found render:\n%s", got)
	}

	browseAll := NewToolCall("ts-8", tool.ToolToolSearch, `{}`, 4, 4)
	browseAll.SetResult(`{"tools":[{"name":"WebFetch"},{"name":"WebSearch"}]}`, false, nil)
	if got := ansi.Strip(strings.Join(browseAll.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch all · 2 tools") {
		t.Fatalf("unexpected browse-all render:\n%s", got)
	}

	// Single-match proxy query shows Found <name>; single-select proxy shows 1 tool.
	singleProxyQuery := NewToolCall("ts-9", tool.ToolToolSearch, `{"query":"cron"}`, 4, 4)
	singleProxyQuery.SetResult(`{"tools":[{"name":"Cron"}]}`, false, nil)
	if got := ansi.Strip(strings.Join(singleProxyQuery.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch cron · Found Cron") {
		t.Fatalf("unexpected single-match proxy query render:\n%s", got)
	}
	singleProxySelect := NewToolCall("ts-10", tool.ToolToolSearch, `{"select":["Cron",123]}`, 4, 4)
	singleProxySelect.SetResult(`{"tools":[{"name":"Cron"}]}`, false, nil)
	if got := ansi.Strip(strings.Join(singleProxySelect.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch Cron · 1 tool") {
		t.Fatalf("unexpected single-select mixed-array proxy render:\n%s", got)
	}

	// Null / unrelated JSON does not misclassify as "all" or "No matches".
	if got := formatToolSearchArgs("null"); got != "" {
		t.Fatalf("formatToolSearchArgs(null) = %q, want empty", got)
	}
	for _, bogus := range []string{"null", "{}", `{"other":1}`} {
		if got := toolSearchSummary("", bogus); got != "" {
			t.Fatalf("toolSearchSummary(%q) = %q, want empty", bogus, got)
		}
	}

	// Dirty names / narrow widths produce no embedded newlines or width overflows.
	dirty := NewToolCall("ts-dirty", tool.ToolToolSearch, `{"query":"a\nb\x1b[31m"}`, 4, 4)
	dirty.SetResult(`{"tools":[{"name":"mcp__gh__bad\n\x1b[31mname"}],"loaded":["mcp__gh__bad\n\x1b[31mname"]}`, false, nil)
	for _, w := range []int{16, 80} {
		for i, row := range dirty.Render(ctx, w) {
			if strings.Contains(row, "\n") {
				t.Fatalf("ToolSearch row %d at width %d contains embedded newline: %q", i, w, row)
			}
			if ansi.Width(row) > w {
				t.Fatalf("ToolSearch row %d exceeded width %d (%d): %q", i, w, ansi.Width(row), ansi.Strip(row))
			}
		}
	}

	// Error rendering includes args and failure diagnostic.
	errSearch := NewToolCall("ts-err", tool.ToolToolSearch, `{"select":["Bad"]}`, 4, 4)
	errSearch.SetResult("Error: invalid ToolSearch input", true, nil)
	if got := ansi.Strip(strings.Join(errSearch.Render(ctx, 100), "\n")); !strings.Contains(got, "ToolSearch Bad · Failed: invalid ToolSearch input") {
		t.Fatalf("unexpected ToolSearch error render:\n%s", got)
	}

	// extractToolArgs skips empty string keys and falls back to non-empty string or string array.
	if got := extractToolArgs(`{"query":"","table":"users"}`); got != "users" {
		t.Fatalf("extractToolArgs empty priority key = %q, want users", got)
	}
	if got := extractToolArgs(`{"a":"","ids":["x","y"]}`); got != "x, y" {
		t.Fatalf("extractToolArgs empty string shadowing array = %q, want x, y", got)
	}

	// Expanded input rendering handles bool, nil, empty array, mixed array, nested object, and \r.
	expandedInputs := ansi.Strip(strings.Join(renderExpandedToolInputLines(DarkTheme(), `{"flag":true,"nilVal":null,"empty":[],"mixed":["a",1],"obj":{"k":"v"},"cr":["a\rb"]}`, 80), "\n"))
	for _, want := range []string{"flag: true", "empty: []", `mixed: ["a",1]`, `obj: {"k":"v"}`} {
		if !strings.Contains(expandedInputs, want) {
			t.Fatalf("expanded inputs missing %q:\n%s", want, expandedInputs)
		}
	}
	if strings.Contains(expandedInputs, "nilVal") {
		t.Fatalf("expanded inputs should omit nil value:\n%s", expandedInputs)
	}
	if strings.Contains(expandedInputs, "\r") {
		t.Fatalf("expanded inputs leaked raw CR:\n%q", expandedInputs)
	}
}
