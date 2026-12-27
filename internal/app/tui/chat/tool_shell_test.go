package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

func TestShellCardSingleLineAndZeroOutput(t *testing.T) {
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	now := base

	// Single-line command with short output.
	tc := NewToolCall("1", tool.ToolBash, `{"command":"git status -sb","description":"Check git status"}`, 4, 4)
	tc.now = func() time.Time { return now }
	tc.startedAt = base
	now = base.Add(84 * time.Millisecond)
	tc.SetResult("## main\n M host.go\n", false, toolresult.BashDetails{LineCount: 2})

	ctx := tui.RenderContext{Theme: LightTheme()}
	rows := tc.Render(ctx, 60)
	// Expect 1 command row + 2 output rows + 1 trailing blank spacer row.
	if len(rows) != 4 {
		t.Fatalf("expected 4 rows (1 cmd + 2 out + 1 spacer), got %d:\n%s", len(rows), ansi.Strip(strings.Join(rows, "\n")))
	}
	first := ansi.Strip(rows[0])
	if !strings.HasPrefix(first, "●  git status -sb · 84ms") {
		t.Fatalf("first row = %q, want prefix %q", first, "●  git status -sb · 84ms")
	}
	if w := ansi.Width(first); w != 58 {
		t.Fatalf("first row width = %d, want 58 (symmetric 2-col right margin on 60-col screen)", w)
	}
	if out0 := ansi.Strip(rows[1]); out0 != "  │ ## main" {
		t.Fatalf("first output row = %q, want %q", out0, "  │ ## main")
	}
	if out1 := ansi.Strip(rows[2]); out1 != "  └  M host.go" {
		t.Fatalf("second output row = %q, want %q", out1, "  └  M host.go")
	}

	// Zero-output command collapses to a single row (+ 1 spacer).
	zero := NewToolCall("2", tool.ToolBash, `{"command":"rm -f san"}`, 4, 4)
	zero.now = func() time.Time { return now }
	zero.startedAt = base
	now = base.Add(12 * time.Millisecond)
	zero.SetResult("", false, toolresult.BashDetails{LineCount: 0})
	zeroRows := zero.Render(ctx, 60)
	if len(zeroRows) != 2 {
		t.Fatalf("zero-output collapsed shell should be 1 row + spacer, got %d:\n%s", len(zeroRows), ansi.Strip(strings.Join(zeroRows, "\n")))
	}
	if plain := ansi.Strip(zeroRows[0]); strings.Contains(plain, "no output") {
		t.Fatalf("collapsed zero-output shell should omit 'no output': %q", plain)
	}
}

func TestShellCardMultiLineTruncationAndExpand(t *testing.T) {
	tc := NewToolCall("3", tool.ToolBash, `{"command":"go test ./...\ngo vet ./..."}`, 2, 4)
	tc.SetResult("l1\nl2\nl3\nl4\n", false, toolresult.BashDetails{LineCount: 4})

	ctx := tui.RenderContext{Theme: DarkTheme()}
	collapsed := ansi.Strip(strings.Join(tc.Render(ctx, 60), "\n"))
	if !strings.Contains(collapsed, "  │ … +2 lines (ctrl+o to expand)") || !strings.Contains(collapsed, "  └ l4") || strings.Contains(collapsed, "l1") {
		t.Fatalf("collapsed output should use │/└ rail, expand hint, and omit first 2 lines:\n%s", collapsed)
	}
	tc.SetDockedModalActive(true)
	if modalCollapsed := ansi.Strip(strings.Join(tc.Render(ctx, 60), "\n")); strings.Contains(modalCollapsed, "ctrl+o") {
		t.Fatalf("docked modal should hide ctrl+o expand hint:\n%s", modalCollapsed)
	}
	tc.SetDockedModalActive(false)

	tc.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(tc.Render(ctx, 60), "\n"))
	if !strings.Contains(expanded, "  │ l1") || !strings.Contains(expanded, "  └ l4") {
		t.Fatalf("expanded shell output should include all output lines with │/└ rail:\n%s", expanded)
	}
	if strings.Contains(expanded, "… +") || strings.Contains(expanded, "ctrl+o") {
		t.Fatalf("expanded shell output should not show omission marker or expand hint:\n%s", expanded)
	}
}

func TestShellCardPowerShellAndErrorBadge(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}

	ps := NewToolCall("4", tool.ToolPowerShell, `{"command":"Get-ChildItem"}`, 4, 4)
	ps.SetResult("go.mod\n", false, toolresult.BashDetails{LineCount: 1})
	psText := ansi.Strip(strings.Join(ps.Render(ctx, 60), "\n"))
	if !strings.Contains(psText, "●  Get-ChildItem ") {
		t.Fatalf("PowerShell row should use unified ● anchor:\n%s", psText)
	}

	failed := NewToolCall("5", tool.ToolBash, `{"command":"go build ./cmd/san"}`, 4, 4)
	failed.SetResult("host.go:42: undefined: foo\nError: exit status 1", true, toolresult.BashDetails{
		LineCount: 1,
		Error:     "exit status 1",
	})
	failText := ansi.Strip(strings.Join(failed.Render(ctx, 60), "\n"))
	if !strings.Contains(failText, "●  go build ./cmd/san · exit 1") {
		t.Fatalf("failed shell row missing inline exit badge:\n%s", failText)
	}
	if !strings.Contains(failText, "  └ host.go:42: undefined: foo") {
		t.Fatalf("failed shell row missing error diagnostic:\n%s", failText)
	}
	if strings.Contains(failText, "Error: exit status 1") {
		t.Fatalf("failed shell row should strip duplicate Error footer:\n%s", failText)
	}
}

func TestShellCardLongCommandFoldDescriptionAndErrorFallback(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}

	// Tall multi-line script shows quiet # description inside the command block and folds beyond 3 lines.
	script := `{"command":"line1\nline2\nline3\nline4\nline5","description":"Run multi-step check"}`
	tall := NewToolCall("7", tool.ToolBash, script, 4, 4)
	tall.SetResult("ok\n", false, toolresult.BashDetails{LineCount: 1})
	collapsedRows := tall.Render(ctx, 80)
	collapsed := ansi.Strip(strings.Join(collapsedRows, "\n"))
	if !strings.HasPrefix(ansi.Strip(collapsedRows[0]), "●  # Run multi-step check") {
		t.Fatalf("row 0 of multi-line script should anchor ● on the # description row:\n%s", collapsed)
	}
	if !strings.Contains(collapsed, "… +2 command lines") || strings.Contains(collapsed, "line5") {
		t.Fatalf("collapsed tall script should fold command lines beyond 3:\n%s", collapsed)
	}
	// Every command block row (including folded-line count) shares the full symmetric width (cols-2 = 78).
	for i := 0; i < 5; i++ {
		if w := ansi.Width(ansi.Strip(collapsedRows[i])); w != 78 {
			t.Fatalf("command block row %d width = %d, want 78 (%q)", i, w, ansi.Strip(collapsedRows[i]))
		}
	}
	tall.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(tall.Render(ctx, 80), "\n"))
	if !strings.Contains(expanded, "# Run multi-step check") || !strings.Contains(expanded, "line5") || strings.Contains(expanded, "command lines") {
		t.Fatalf("expanded tall script should show description and all command lines:\n%s", expanded)
	}

	// Long failing command that fills full row width must still display its exit badge.
	longFail := NewToolCall("8", tool.ToolBash, `{"command":"go test -race -count=1 ./internal/app/tui/chat/very/long/path"}`, 4, 4)
	longFail.SetResult("boom\nError: exit status 2", true, toolresult.BashDetails{
		LineCount: 1,
		Error:     "exit status 2",
	})
	failRendered := ansi.Strip(strings.Join(longFail.Render(ctx, 40), "\n"))
	if !strings.Contains(failRendered, "exit 2") {
		t.Fatalf("long failing command dropped exit badge on narrow terminal:\n%s", failRendered)
	}
}

func TestShellCardExitCodeProgressSanitizationExpandedErrorAndNarrowWidth(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}

	// ShellTool formats exit failures as "exit code N"; compact to "exit N".
	exitCodeFail := NewToolCall("9", tool.ToolBash, `{"command":"false"}`, 4, 4)
	exitCodeFail.SetResult("bad input\nError: exit code 127", true, toolresult.BashDetails{
		LineCount: 1,
		Error:     "exit code 127",
	})
	exitCodeText := ansi.Strip(strings.Join(exitCodeFail.Render(ctx, 60), "\n"))
	if !strings.Contains(exitCodeText, "exit 127") || strings.Contains(exitCodeText, "exit code 127") {
		t.Fatalf("expected compact 'exit 127' badge, got:\n%s", exitCodeText)
	}

	// Carriage-return progress updates collapse onto one output row instead of splitting lines.
	prog := NewToolCall("10", tool.ToolBash, `{"command":"curl -O https://example.com/file"}`, 4, 4)
	prog.SetResult("10%\r50%\r100%\r\n", false, toolresult.BashDetails{LineCount: 1})
	progRows := prog.Render(ctx, 60)
	// Expect 1 command row + 1 output row + 1 spacer = 3 rows.
	if len(progRows) != 3 {
		t.Fatalf("CR progress should stay 1 output row (+ cmd + spacer = 3), got %d:\n%s", len(progRows), ansi.Strip(strings.Join(progRows, "\n")))
	}
	progText := ansi.Strip(strings.Join(progRows, "\n"))
	if !strings.Contains(progText, "100%") || strings.Contains(progText, "10%") || strings.Contains(progText, "50%") {
		t.Fatalf("CR progress should keep final overwrite only:\n%s", progText)
	}

	// Multi-line error reasons and embedded ANSI escapes in commands/descriptions must stay single-row and sanitized.
	dirty := NewToolCall("11", tool.ToolBash, `{"command":"echo \u001b[0mhi\nnext","description":"desc \u001b[31mred"}`, 4, 4)
	dirty.SetResult("Error: first line reason\nsecond line detail", true, toolresult.BashDetails{
		Error: "first line reason\nsecond line detail",
	})
	dirtyRows := dirty.Render(ctx, 70)
	for i, r := range dirtyRows[:len(dirtyRows)-1] {
		if strings.Contains(r, "\n") {
			t.Fatalf("row %d contains embedded newline: %q", i, r)
		}
	}

	// Long single-line Error without stdout reveals full diagnostic text when expanded.
	fullMsg := "command blocked by security policy: rm -rf / is forbidden"
	blocked := NewToolCall("12", tool.ToolBash, `{"command":"rm -rf /"}`, 4, 4)
	blocked.SetResult("Error: "+fullMsg, true, nil)
	collapsed := ansi.Strip(strings.Join(blocked.Render(ctx, 70), "\n"))
	if strings.Contains(collapsed, "rm -rf / is forbidden") {
		t.Fatalf("collapsed badge should remain compact:\n%s", collapsed)
	}
	blocked.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(blocked.Render(ctx, 70), "\n"))
	if !strings.Contains(expanded, "rm -rf / is forbidden") {
		t.Fatalf("expanded error card should reveal full error text:\n%s", expanded)
	}

	// Very narrow terminal widths must never overflow cols.
	narrow := NewToolCall("13", tool.ToolBash, `{"command":"echo hello"}`, 4, 4)
	narrow.SetResult("hello\n", false, toolresult.BashDetails{LineCount: 1})
	for cols := 1; cols <= 6; cols++ {
		for i, r := range narrow.Render(ctx, cols) {
			if w := ansi.Width(ansi.Strip(r)); w > cols {
				t.Fatalf("cols=%d row %d width=%d exceeds cols (%q)", cols, i, w, ansi.Strip(r))
			}
		}
	}
}

func TestShellSyntaxHighlighting(t *testing.T) {
	lines := tokenizeShellCommand("# demo\nfor i in 1 2; do\n  echo \"line $i\" --flag | wc -l\ndone", false)
	if len(lines) != 4 {
		t.Fatalf("expected 4 tokenized lines, got %d", len(lines))
	}
	if len(lines[0]) != 1 || lines[0][0].kind != tokComment {
		t.Fatalf("line 0 should be comment, got %+v", lines[0])
	}
	// Verify line 1 has keywords for, in, do and operator ;
	wantLine1 := map[string]shellTokenKind{"for": tokKeyword, "in": tokKeyword, ";": tokOperator, "do": tokKeyword}
	for _, sp := range lines[1] {
		if want, ok := wantLine1[sp.text]; ok && sp.kind != want {
			t.Fatalf("token %q kind = %v, want %v", sp.text, sp.kind, want)
		}
	}
	// Verify line 2 highlights echo (command), string, $i (var inside double quotes), --flag (flag), | (operator), wc (command after pipe)
	foundVar, foundStr, foundFlag, foundPipeCmd := false, false, false, false
	for _, sp := range lines[2] {
		switch {
		case sp.text == "$i" && sp.kind == tokVar:
			foundVar = true
		case strings.Contains(sp.text, "line ") && sp.kind == tokString:
			foundStr = true
		case sp.text == "--flag" && sp.kind == tokFlag:
			foundFlag = true
		case sp.text == "wc" && sp.kind == tokCommand:
			foundPipeCmd = true
		}
	}
	if !foundVar || !foundStr || !foundFlag || !foundPipeCmd {
		t.Fatalf("missing expected syntax tokens in %+v (var=%v str=%v flag=%v pipeCmd=%v)", lines[2], foundVar, foundStr, foundFlag, foundPipeCmd)
	}

	// Mid-word "2>" must not split word foo2, while standalone "2>&1" remains an operator.
	redir := tokenizeShellCommand("echo foo2>out.txt 2>&1", false)[0]
	foundFoo2, foundGT, found2To1 := false, false, false
	for _, sp := range redir {
		switch {
		case strings.TrimSpace(sp.text) == "foo2" && sp.kind == tokPlain:
			foundFoo2 = true
		case sp.text == ">" && sp.kind == tokOperator:
			foundGT = true
		case sp.text == "2>&1" && sp.kind == tokOperator:
			found2To1 = true
		}
	}
	if !foundFoo2 || !foundGT || !found2To1 {
		t.Fatalf("unexpected redirection tokenization %+v (foo2=%v >%v 2>&1=%v)", redir, foundFoo2, foundGT, found2To1)
	}

	// Env assignments with $VAR or quoted values preserve tokCommand for the following command.
	envCmd := tokenizeShellCommand(`FOO=$BAR BAR="baz" go test ./...`, false)[0]
	foundGoCmd := false
	for _, sp := range envCmd {
		if sp.text == "go" && sp.kind == tokCommand {
			foundGoCmd = true
		}
	}
	if !foundGoCmd {
		t.Fatalf("expected 'go' after env assignments to be tokCommand, got %+v", envCmd)
	}

	// stripShellErrorFooter normalizes CRLF in details.Error as well as content.
	if got := stripShellErrorFooter("line1\r\nError: exit code 1\r\n", "exit code 1\r\n"); got != "line1" {
		t.Fatalf("stripShellErrorFooter CRLF = %q, want %q", got, "line1")
	}
}

func TestShellCardBackgroundEchoesDotAndKeepsBadgeCalm(t *testing.T) {
	for _, th := range []*theme.Theme{LightTheme(), DarkTheme()} {
		tc := NewToolCall("bg-1", tool.ToolBash, `{"command":"sleep 10 && echo ok","description":"Sleep 10 then echo ok"}`, 4, 4)
		tc.SetResult("Started in background", false, toolresult.BashDetails{TaskID: "7dfa9a11"})

		th.Profile = theme.ProfileTrueColor
		ctx := tui.RenderContext{Theme: th}
		rows := tc.Render(ctx, 70)
		if len(rows) != 2 {
			t.Fatalf("%s: expected 1 command row + spacer for collapsed background shell, got %d:\n%s", th.Name, len(rows), ansi.Strip(strings.Join(rows, "\n")))
		}
		row0 := rows[0]
		plain := ansi.Strip(row0)
		if !strings.Contains(plain, "sleep 10 && echo ok · bg · 7dfa9a11") {
			t.Fatalf("%s: background shell row missing command or badge: %q", th.Name, plain)
		}
		wantBadge := th.Style().Fg(th.Dim).Bg(th.SurfaceBg).Render("bg · 7dfa9a11")
		if !strings.Contains(row0, wantBadge) {
			t.Fatalf("%s: background shell badge should use calm Dim foreground, got %q", th.Name, row0)
		}
		// Launch ● dot must carry the exact background task identity color.
		wantDot := th.Fg(theme.Hex(BackgroundIdentityHex(th, "7dfa9a11")), "● ")
		if !strings.HasPrefix(row0, wantDot) {
			t.Fatalf("%s: background shell ● dot = %q, want identity prefix %q", th.Name, row0, wantDot)
		}
	}
}

func TestShellSyntaxFlagsStayCalmAcrossThemes(t *testing.T) {
	for _, th := range []*theme.Theme{DarkTheme(), LightTheme()} {
		th.Profile = theme.ProfileTrueColor
		tc := NewToolCall("syn-1", tool.ToolBash, `{"command":"for f in a b; do ls -la; done"}`, 4, 4)
		tc.SetResult("ok\n", false, toolresult.BashDetails{LineCount: 1})

		rows := tc.Render(tui.RenderContext{Theme: th}, 80)
		if len(rows) == 0 {
			t.Fatalf("%s: expected rendered shell rows", th.Name)
		}
		row := rows[0]
		wantFlag := th.Style().Fg(th.Muted).Bg(th.SurfaceBg).Render("-la")
		wantKw := th.Style().Fg(th.Focus).Bg(th.SurfaceBg).Render("for")
		wantOp := th.Style().Fg(th.Dim).Bg(th.SurfaceBg).Render(";")
		if !strings.Contains(row, wantFlag) {
			t.Fatalf("%s: shell flag should use Muted foreground, got %q", th.Name, row)
		}
		if !strings.Contains(row, wantKw) {
			t.Fatalf("%s: shell keyword should use Focus foreground, got %q", th.Name, row)
		}
		if !strings.Contains(row, wantOp) {
			t.Fatalf("%s: shell operator should use Dim foreground, got %q", th.Name, row)
		}
	}
}

func TestReplayedToolCallsSettleWithoutResultOrElapsed(t *testing.T) {
	th := DarkTheme()
	th.Profile = theme.ProfileTrueColor
	ctx := tui.RenderContext{Theme: th}
	settledDot := th.Fg(th.Dim, "● ")
	liveDot0 := LiveDot(th, 0)

	sh := NewToolCall("sh-replayed", tool.ToolBash, `{"command":"echo hi"}`, 4, 4)
	sh.startedAt = time.Now().Add(-2 * time.Second)
	sh.SetReplayed()
	shRows := sh.Render(ctx, 80)
	if !strings.HasPrefix(shRows[0], settledDot) {
		t.Fatalf("replayed unmatched shell should use settled Dim dot, got %q", shRows[0])
	}
	if strings.Contains(shRows[0], liveDot0) {
		t.Fatalf("replayed unmatched shell must not freeze on LiveDot frame 0, got %q", shRows[0])
	}
	if strings.Contains(ansi.Strip(shRows[0]), "·") {
		t.Fatalf("replayed unmatched shell must not render synthetic elapsed badge, got %q", ansi.Strip(shRows[0]))
	}
	sh.SetExpanded(true)
	expandedSh := ansi.Strip(strings.Join(sh.Render(ctx, 80), "\n"))
	if strings.Contains(expandedSh, "no output") {
		t.Fatalf("expanded replayed unmatched shell must not render fake 'no output', got %q", expandedSh)
	}

	rd := NewToolCall("rd-replayed", tool.ToolRead, `{"file_path":"README.md"}`, 4, 4)
	rd.startedAt = time.Now().Add(-5 * time.Second)
	rd.SetReplayed()
	rdRows := rd.Render(ctx, 80)
	if strings.Contains(rdRows[0], liveDot0) {
		t.Fatalf("replayed unmatched Read must not freeze on LiveDot frame 0, got %q", rdRows[0])
	}
	if !strings.HasPrefix(rdRows[0], th.Fg(th.Dim, "●")+" ") {
		t.Fatalf("replayed unmatched Read should use settled Dim dot, got %q", rdRows[0])
	}
	if strings.Contains(ansi.Strip(rdRows[0]), "·") {
		t.Fatalf("replayed unmatched Read must not render synthetic elapsed badge, got %q", ansi.Strip(rdRows[0]))
	}

	ag := NewToolCall("ag-replayed", tool.ToolSubagent, `{"name":"auditor","description":"Inspect logs","prompt":"check"}`, 4, 4)
	ag.startedAt = time.Now().Add(-5 * time.Second)
	ag.SetReplayed()
	agRaw := strings.Join(ag.Render(ctx, 80), "\n")
	if strings.Contains(agRaw, liveDot0) {
		t.Fatalf("replayed unmatched Agent must not freeze on LiveDot frame 0, got %q", agRaw)
	}
	if strings.Contains(ansi.Strip(agRaw), "Starting...") {
		t.Fatalf("replayed unmatched Agent must not render 'Starting...', got %q", ansi.Strip(agRaw))
	}
}
