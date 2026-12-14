package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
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
	rows := tc.Render(ctx, 60).Rows
	// Expect 3 card rows + 1 trailing blank separator row.
	if len(rows) != 4 {
		t.Fatalf("expected 4 rows (3 card + 1 spacer), got %d:\n%s", len(rows), ansi.Strip(strings.Join(rows, "\n")))
	}
	for i := 0; i < 3; i++ {
		plain := ansi.Strip(rows[i])
		if !strings.HasPrefix(plain, "▎ ") {
			t.Fatalf("row %d missing col-0 accent bar: %q", i, plain)
		}
		if w := ansi.Width(plain); w != 59 {
			t.Fatalf("row %d width = %d, want 59 (%q)", i, w, plain)
		}
	}
	first := ansi.Strip(rows[0])
	if !strings.HasPrefix(first, "▎ $ git status -sb") || !strings.HasSuffix(first, "84ms ") {
		t.Fatalf("first row = %q, want col-0 bar, $ prompt, and right-aligned 84ms", first)
	}
	if strings.Contains(first, "Bash(") || strings.Contains(first, "Check git status") {
		t.Fatalf("shell card should omit legacy Bash() wrapper and noisy description: %q", first)
	}

	// Zero-output command collapses to a single card row (+ 1 spacer).
	zero := NewToolCall("2", tool.ToolBash, `{"command":"rm -f san"}`, 4, 4)
	zero.now = func() time.Time { return now }
	zero.startedAt = base
	now = base.Add(12 * time.Millisecond)
	zero.SetResult("", false, toolresult.BashDetails{LineCount: 0})
	zeroRows := zero.Render(ctx, 60).Rows
	if len(zeroRows) != 2 {
		t.Fatalf("zero-output collapsed shell should be 1 card row + spacer, got %d:\n%s", len(zeroRows), ansi.Strip(strings.Join(zeroRows, "\n")))
	}
	if plain := ansi.Strip(zeroRows[0]); strings.Contains(plain, "no output") {
		t.Fatalf("collapsed zero-output shell should omit 'no output': %q", plain)
	}
}

func TestShellCardMultiLineDividerTruncationAndExpand(t *testing.T) {
	tc := NewToolCall("3", tool.ToolBash, `{"command":"go test ./...\ngo vet ./..."}`, 2, 4)
	tc.SetResult("l1\nl2\nl3\nl4\n", false, toolresult.BashDetails{LineCount: 4})

	ctx := tui.RenderContext{Theme: DarkTheme()}
	collapsed := ansi.Strip(strings.Join(tc.Render(ctx, 60).Rows, "\n"))
	if !strings.Contains(collapsed, "▎ ───") {
		t.Fatalf("multi-line command with output should render hairline divider:\n%s", collapsed)
	}
	if !strings.Contains(collapsed, "… +2 lines") || strings.Contains(collapsed, "l1") {
		t.Fatalf("collapsed output should omit first 2 lines:\n%s", collapsed)
	}

	tc.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(tc.Render(ctx, 60).Rows, "\n"))
	if !strings.Contains(expanded, "l1") || !strings.Contains(expanded, "l4") {
		t.Fatalf("expanded shell card should include all output lines:\n%s", expanded)
	}
	if strings.Contains(expanded, "… +") {
		t.Fatalf("expanded shell card should not show omission marker:\n%s", expanded)
	}
}

func TestShellCardPowerShellAndErrorBadge(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}

	ps := NewToolCall("4", tool.ToolPowerShell, `{"command":"Get-ChildItem"}`, 4, 4)
	ps.SetResult("go.mod\n", false, toolresult.BashDetails{LineCount: 1})
	psText := ansi.Strip(strings.Join(ps.Render(ctx, 60).Rows, "\n"))
	if !strings.Contains(psText, "▎ > Get-ChildItem") {
		t.Fatalf("PowerShell card should use > prompt:\n%s", psText)
	}

	failed := NewToolCall("5", tool.ToolBash, `{"command":"go build ./cmd/san"}`, 4, 4)
	failed.SetResult("host.go:42: undefined: foo\nError: exit status 1", true, toolresult.BashDetails{
		LineCount: 1,
		Error:     "exit status 1",
	})
	failText := ansi.Strip(strings.Join(failed.Render(ctx, 60).Rows, "\n"))
	if !strings.Contains(failText, "exit 1") {
		t.Fatalf("failed shell card missing compact exit badge:\n%s", failText)
	}
	if !strings.Contains(failText, "host.go:42: undefined: foo") {
		t.Fatalf("failed shell card missing error diagnostic:\n%s", failText)
	}
	if strings.Contains(failText, "Error: exit status 1") {
		t.Fatalf("failed shell card should strip duplicate Error footer:\n%s", failText)
	}
}

func TestShellCardMaxWidthLongCommandFoldDescriptionAndErrorFallback(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}

	// Ultrawide terminal caps card width at shellCardMaxWidth (108).
	wide := NewToolCall("6", tool.ToolBash, `{"command":"rm -f san"}`, 4, 4)
	wide.SetResult("", false, toolresult.BashDetails{LineCount: 0})
	wideRows := wide.Render(ctx, 180).Rows
	if w := ansi.Width(ansi.Strip(wideRows[0])); w != shellCardMaxWidth {
		t.Fatalf("ultrawide card width = %d, want %d", w, shellCardMaxWidth)
	}

	// Tall multi-line script shows quiet description comment and folds beyond 3 command lines.
	script := `{"command":"line1\nline2\nline3\nline4\nline5","description":"Run multi-step check"}`
	tall := NewToolCall("7", tool.ToolBash, script, 4, 4)
	tall.SetResult("ok\n", false, toolresult.BashDetails{LineCount: 1})
	collapsed := ansi.Strip(strings.Join(tall.Render(ctx, 80).Rows, "\n"))
	if !strings.Contains(collapsed, "# Run multi-step check") {
		t.Fatalf("multi-line script missing quiet description header:\n%s", collapsed)
	}
	if !strings.Contains(collapsed, "… +2 command lines") || strings.Contains(collapsed, "line5") {
		t.Fatalf("collapsed tall script should fold command lines beyond 3:\n%s", collapsed)
	}
	tall.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(tall.Render(ctx, 80).Rows, "\n"))
	if !strings.Contains(expanded, "line5") || strings.Contains(expanded, "command lines") {
		t.Fatalf("expanded tall script should show all command lines:\n%s", expanded)
	}

	// Long failing command that fills full row width must still display its exit badge.
	longFail := NewToolCall("8", tool.ToolBash, `{"command":"go test -race -count=1 ./internal/app/tui/chat/very/long/path"}`, 4, 4)
	longFail.SetResult("boom\nError: exit status 2", true, toolresult.BashDetails{
		LineCount: 1,
		Error:     "exit status 2",
	})
	failRendered := ansi.Strip(strings.Join(longFail.Render(ctx, 40).Rows, "\n"))
	if !strings.Contains(failRendered, "exit 2") {
		t.Fatalf("long failing command dropped exit badge on narrow terminal:\n%s", failRendered)
	}
}
