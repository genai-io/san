package chat

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

// The turn's first committed thinking block leads with the "✦" marker;
// progressively-committed blocks after it align under a blank continuation
// gutter so the glyph appears once, not on every block.
func TestRenderCommittedThinkingBlockGutter(t *testing.T) {
	first := RenderCommittedThinkingBlock("first reasoning block", true, 80, nil)
	if !strings.Contains(first, "✦") {
		t.Fatalf("first thinking block should lead with the ✦ marker, got %q", first)
	}
	cont := RenderCommittedThinkingBlock("continuation reasoning block", false, 80, nil)
	if strings.Contains(cont, "✦") {
		t.Fatalf("continuation thinking block should not repeat the ✦ marker, got %q", cont)
	}
}

// Committed reasoning lays out as markdown — headings and emphasis render rather
// than showing raw "###" / "**" — but flattened to the single muted tone so it
// reads as de-emphasized reasoning.
func TestRenderCommittedThinkingBlockRendersMarkdown(t *testing.T) {
	out := stripANSI(RenderCommittedThinkingBlock("### CoreDNS\n\nDNS service with **bold** text.", true, 80, NewMDRenderer(80)))
	if strings.Contains(out, "###") || strings.Contains(out, "**") {
		t.Errorf("reasoning should render markdown, not raw markers:\n%s", out)
	}
	for _, want := range []string{"CoreDNS", "bold"} {
		if !strings.Contains(out, want) {
			t.Errorf("reasoning text %q should survive:\n%s", want, out)
		}
	}
}

func Test_extractIntField(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		prefix   string
		expected int
	}{
		{
			name:     "valid turns",
			content:  "Agent: Explore\nStatus: completed\nTurns: 12\nTokens: 1500",
			prefix:   "Turns: ",
			expected: 12,
		},
		{
			name:     "turns at start",
			content:  "Turns: 5\nOther info",
			prefix:   "Turns: ",
			expected: 5,
		},
		{
			name:     "large turns number",
			content:  "Some text\nTurns: 999\nMore text",
			prefix:   "Turns: ",
			expected: 999,
		},
		{
			name:     "no turns field",
			content:  "Agent: Explore\nStatus: completed",
			prefix:   "Turns: ",
			expected: 0,
		},
		{
			name:     "empty content",
			content:  "",
			prefix:   "Turns: ",
			expected: 0,
		},
		{
			name:     "turns with zero",
			content:  "Turns: 0\n",
			prefix:   "Turns: ",
			expected: 0,
		},
		{
			name:     "single digit",
			content:  "Turns: 1",
			prefix:   "Turns: ",
			expected: 1,
		},
		{
			name:     "turns followed by text",
			content:  "Turns: 42abc",
			prefix:   "Turns: ",
			expected: 42,
		},
		{
			name:     "extract tokens",
			content:  "Turns: 10\nTokens: 1500",
			prefix:   "Tokens: ",
			expected: 1500,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractIntField(tt.content, tt.prefix)
			if result != tt.expected {
				t.Errorf("extractIntField(%q, %q) = %d, want %d", tt.content, tt.prefix, result, tt.expected)
			}
		})
	}
}

func Test_extractToolArgsPreservesFullCommand(t *testing.T) {
	input := `{"command":"cd /Users/myan/Workspace/ideas/san && git describe --tags --abbrev=0 2>/dev/null"}`
	got := extractToolArgs(input)
	if !strings.Contains(got, "git describe --tags --abbrev=0") {
		t.Fatalf("extractToolArgs() = %q, want full command", got)
	}
}

func Test_renderBashToolCallSingleLineStylesDescriptionAsDimmed(t *testing.T) {
	raw := renderShellToolCall("Bash", `{"command":"git status","description":"inspect\nrepository"}`, 100, "●", "")
	out := stripANSI(raw)
	if out != "● Bash(git status) (inspect repository)\n" {
		t.Fatalf("single-line command should render as one preview row, got %q", out)
	}
	if raw != lipgloss.JoinHorizontal(lipgloss.Top,
		toolIconStyle.Width(2).Render("●"),
		toolCallStyle.Render("Bash(git status)"),
		toolResultStyle.Render(" (inspect repository)"),
	)+"\n" {
		t.Fatalf("single-line preview should dim only its description, got %q", raw)
	}
}

func Test_renderBashToolCallEmptyCommandUsesCommandBlock(t *testing.T) {
	out := stripANSI(renderShellToolCall("Bash", `{}`, 100, "●", ""))
	if strings.Contains(out, "Bash(") || !strings.Contains(out, "Bash\n"+stripANSI(widgets.RenderCommandBlock("(no command)", 100))) {
		t.Fatalf("empty command should retain the Bash command block, got %q", out)
	}
}

func Test_renderBashToolCallMultiLineShowsEveryLine(t *testing.T) {
	input := `{"command":"for f in a b; do\n  echo \"$f\"\ndone","description":"loop over files"}`
	out := renderShellToolCall("Bash", input, 100, "●", "")

	// Every command line renders in the block, not folded away behind ctrl+o.
	for _, want := range []string{"for f in a b; do", `echo "$f"`, "done"} {
		if !strings.Contains(out, want) {
			t.Fatalf("multi-line command should show %q in place, got %q", want, out)
		}
	}
	plain := stripANSI(out)
	// Only the first row has a prompt; continuation rows preserve indentation.
	if !strings.Contains(plain, stripANSI(widgets.RenderCommandBlock("for f in a b; do\n  echo \"$f\"\ndone", 100))) {
		t.Fatalf("multi-line command should align its later lines under the first, got %q", plain)
	}
	// The description stays on the header in normal text, separated by a dash.
	if !strings.Contains(stripANSI(out), "Bash (loop over files)") {
		t.Fatalf("multi-line command should show its description on the header, got %q", out)
	}
	// The raw command is never crammed into the Bash(...) one-line label.
	if strings.Contains(out, "Bash(for f") {
		t.Fatalf("multi-line command should not be crammed into a one-line label, got %q", out)
	}
}

func Test_renderBashToolCallShowsShellPrompt(t *testing.T) {
	// Wrapped commands have a prompt once and a blank continuation gutter.
	long := `{"command":"git log --oneline --graph --all --decorate --abbrev-commit --since='2 weeks ago' | head -50\necho done"}`
	raw := renderShellToolCall("Bash", long, 70, "●", "")
	if strings.ContainsAny(raw, "│┊") || !strings.Contains(raw, "48;2;") {
		t.Fatalf("command block should have CommandBg and no rail, got %q", raw)
	}
	if header := strings.Split(raw, "\n")[0]; strings.Contains(header, "48;2;") {
		t.Fatalf("command background must not extend onto the header: %q", header)
	}
	rows := strings.Split(strings.TrimRight(stripANSI(raw), "\n"), "\n")[1:]
	if len(rows) < 2 || !strings.HasPrefix(rows[0], "  $ git log") {
		t.Fatalf("expected a prompted, wrapped command, got %q", raw)
	}
	for _, row := range rows[1:] {
		if !strings.HasPrefix(row, "    ") || strings.Contains(row, "$ ") {
			t.Fatalf("continuation row should have a blank gutter: %q", row)
		}
	}
	if last := rows[len(rows)-1]; strings.TrimRight(last, " ") != "    echo done" {
		t.Fatalf("next command line should use the continuation gutter: %q", last)
	}
}

func Test_renderBashToolCallMarksBlankCommandLines(t *testing.T) {
	for _, input := range []string{
		`{"command":"first\n\nthird"}`,
		`{"command":"first\n   \nthird"}`,
	} {
		out := stripANSI(renderShellToolCall("Bash", input, 100, "●", ""))
		rows := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if len(rows) != 4 || strings.TrimRight(rows[1], " ") != "  $ first" || strings.TrimSpace(rows[2]) != "" || !strings.HasPrefix(rows[2], "    ") || strings.TrimRight(rows[3], " ") != "    third" {
			t.Fatalf("a blank command line should retain its blank continuation gutter, got %q", out)
		}
	}

	if out := stripANSI(renderShellToolCall("Bash", `{"command":"first\n"}`, 100, "●", "")); !strings.HasSuffix(out, "Bash\n"+stripANSI(widgets.RenderCommandBlock("first\n", 100))) {
		t.Fatalf("trailing blank command lines should retain a blank continuation gutter, got %q", out)
	}
	if out := stripANSI(renderShellToolCall("Bash", `{"command":"\nfirst"}`, 100, "●", "")); !strings.HasSuffix(out, "Bash\n"+stripANSI(widgets.RenderCommandBlock("\nfirst", 100))) {
		t.Fatalf("leading blank command lines should preserve the first-row prompt and continuation gutter, got %q", out)
	}
	if out := stripANSI(renderShellToolCall("Bash", `{"command":"   "}`, 100, "●", "")); !strings.Contains(out, stripANSI(widgets.RenderCommandBlock("(no command)", 100))) {
		t.Fatalf("whitespace-only command should use the empty-command fallback, got %q", out)
	}
}

func Test_renderBashToolCallMovesOversizedSingleLineCommandToFullBlock(t *testing.T) {
	command := "gh pr view 414 --repo genai-io/san --json number,title,state,url,author,baseRefName,headRefName,headRepositoryOwner,body,comments,reviews,reviewRequests,statusCheckRollup"
	input := `{"command":` + strconv.Quote(command) + `,"description":"Inspect pull request details and review status"}`
	const width = 80

	rendered := stripANSI(renderShellToolCall("Bash", input, width, "●", ""))
	if !strings.HasPrefix(rendered, "● Bash (Inspect pull request details and review status)\n") {
		t.Fatalf("oversized command should use a Bash header, got %q", rendered)
	}
	if strings.Contains(rendered, "...") || strings.Contains(rendered, "…") {
		t.Fatalf("oversized command must not be abbreviated, got %q", rendered)
	}
	var reconstructed strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(rendered, "\n"), "\n")[1:] {
		switch {
		case strings.HasPrefix(line, "  $ "):
			reconstructed.WriteString(strings.TrimRight(strings.TrimPrefix(line, "  $ "), " "))
		case strings.HasPrefix(line, "    "):
			reconstructed.WriteString(strings.TrimRight(strings.TrimPrefix(line, "    "), " "))
		default:
			t.Fatalf("unexpected command block row %q", line)
		}
		if w := lipgloss.Width(line); w > width {
			t.Fatalf("command row width %d exceeds terminal width %d: %q", w, width, line)
		}
	}
	if got := strings.ReplaceAll(reconstructed.String(), " ", ""); got != strings.ReplaceAll(command, " ", "") {
		t.Fatalf("wrapped command lost content: got %q, want %q", reconstructed.String(), command)
	}
}

func TestRenderModeStatusShowsTokenUsageWithModel(t *testing.T) {
	rendered := RenderModeStatus(OperationModeParams{
		ModelName:           "claude-sonnet-4-6",
		ContextTokens:       142000,
		ContextWindow:       200000,
		CompactionThreshold: 200000,
		ConversationCost:    llm.NewCostTotal(llm.Money{Amount: 0.04, Currency: llm.CurrencyUSD}),
		ShowContextBar:      true,
		Width:               120,
	})
	visible := stripANSI(rendered)
	if !strings.Contains(visible, "claude-sonnet-4-6") {
		t.Fatalf("RenderModeStatus() = %q, want model name", visible)
	}
	if !strings.Contains(visible, "[") || !strings.Contains(visible, "] 71%") {
		t.Fatalf("RenderModeStatus() = %q, want bar with percent", visible)
	}
	// The numeric label rides alongside the bar.
	if !strings.Contains(visible, "142.0k/200.0k") {
		t.Fatalf("RenderModeStatus() = %q, want numeric ctx label", visible)
	}
	// Cost segment must still render.
	if !strings.Contains(visible, "$0.04") {
		t.Fatalf("RenderModeStatus() = %q, want cost segment", visible)
	}
}

// TestRenderModeStatusHidesBarByDefault confirms the visual bar is opt-in:
// with ShowContextBar unset the [██░░] bar and its percent are gone, but the
// numeric "X/Y" context label still shows.
func TestRenderModeStatusHidesBarByDefault(t *testing.T) {
	rendered := RenderModeStatus(OperationModeParams{
		ModelName:           "claude-sonnet-4-6",
		ContextTokens:       142000,
		ContextWindow:       200000,
		CompactionThreshold: 200000,
		Width:               120,
	})
	visible := stripANSI(rendered)
	if !strings.Contains(visible, "142.0k/200.0k") {
		t.Fatalf("numeric ctx label should still show when bar is off; got %q", visible)
	}
	if strings.Contains(visible, "█") || strings.Contains(visible, "71%") {
		t.Fatalf("visual bar should be hidden by default; got %q", visible)
	}
}

func TestRenderModeStatusShowsBarWhenEnabled(t *testing.T) {
	rendered := RenderModeStatus(OperationModeParams{
		ModelName:           "claude-sonnet-4-6",
		ContextTokens:       190000,
		ContextWindow:       200000,
		CompactionThreshold: 200000,
		ShowContextBar:      true,
		Width:               120,
	})
	visible := stripANSI(rendered)
	if !strings.Contains(visible, "claude-sonnet-4-6") {
		t.Fatalf("want model name in %q", visible)
	}
	// Bar should appear exactly once: fail if EITHER count is wrong.
	if strings.Count(visible, "] ") != 1 || strings.Count(visible, "%") != 1 {
		t.Fatalf("want unified context display (single bar + percent) in %q", visible)
	}
	if !strings.Contains(visible, "compact at") && !strings.Contains(visible, "auto-compact") {
		t.Fatalf("want auto-compact hint in %q", visible)
	}
}

func TestRenderModeStatusShowsCompressionsBadgeWhenNonZero(t *testing.T) {
	rendered := RenderModeStatus(OperationModeParams{
		ModelName:           "claude-sonnet-4-6",
		ContextTokens:       1000,
		ContextWindow:       200000,
		CompactionThreshold: 200000,
		Compressions:        3,
		Width:               120,
	})
	visible := stripANSI(rendered)
	if !strings.Contains(visible, "compacted ×3") {
		t.Fatalf("want 'compacted ×3' badge in %q", visible)
	}
}

func TestRenderModeStatusHidesBadgeWhenZero(t *testing.T) {
	rendered := RenderModeStatus(OperationModeParams{
		ModelName:           "claude-sonnet-4-6",
		ContextTokens:       1000,
		ContextWindow:       200000,
		CompactionThreshold: 200000,
		Compressions:        0,
		Width:               120,
	})
	visible := stripANSI(rendered)
	if strings.Contains(visible, "compacted") {
		t.Fatalf("badge should be hidden when zero; got %q", visible)
	}
}

func TestRenderModeStatusShowsPlaceholderWhenLimitUnknown(t *testing.T) {
	// When CompactionThreshold == 0 (limit unknown), the bar must still render with
	// a placeholder so the gap stays visible and actionable, instead of
	// silently hiding the entire context segment.
	rendered := RenderModeStatus(OperationModeParams{
		ModelName:           "some-model",
		ContextTokens:       5000,
		ContextWindow:       0,
		CompactionThreshold: 0,
		ShowContextBar:      true,
		Width:               120,
	})
	visible := stripANSI(rendered)
	if !strings.Contains(visible, "[----------]") {
		t.Errorf("want placeholder bar [----------] when limit unknown; got %q", visible)
	}
	if !strings.Contains(visible, "--") {
		t.Errorf("want '--' percent label when limit unknown; got %q", visible)
	}
}

func TestRenderModeStatusShowsTemporaryStatusMessage(t *testing.T) {
	rendered := RenderModeStatus(OperationModeParams{
		ModelName:     "kimi-k2.6",
		StatusMessage: "compacted",
		Width:         80,
	})
	for _, want := range []string{"kimi-k2.6", "compacted"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("RenderModeStatus() = %q, want %q", rendered, want)
		}
	}
}

// The bottom status line must carry the ctx readout but never the old
// per-turn "↑… ↓…" usage summary (removed to avoid a second, confusingly
// scoped token figure above the input area).
func TestRenderModeStatusShowsCtxWithoutTurnUsageArrows(t *testing.T) {
	visible := stripANSI(RenderModeStatus(OperationModeParams{
		ModelName:           "gpt-test",
		ContextTokens:       164600,
		ContextWindow:       272000,
		CompactionThreshold: 272000,
		Width:               120,
	}))
	if !strings.Contains(visible, "164.6k/272.0k") {
		t.Fatalf("RenderModeStatus() = %q, want the context label", visible)
	}
	if strings.ContainsAny(visible, "↑↓") {
		t.Fatalf("RenderModeStatus() = %q, must not render per-turn usage arrows", visible)
	}
}

func TestRenderQueuePreviewShowsShadowPromptAndEditHint(t *testing.T) {
	rendered := stripANSI(RenderQueuePreview([]QueuePreviewItem{{
		Content: "Codex review 建议如何运行?",
	}}, -1, 80))

	for _, want := range []string{"❭ Codex review", "↑ edit"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("RenderQueuePreview() = %q, want %q", rendered, want)
		}
	}
	if strings.Contains(rendered, "1.") {
		t.Fatalf("RenderQueuePreview() = %q, should not number items", rendered)
	}
}

func TestRenderQueuePreviewEditingShowsFocusBarAndKeys(t *testing.T) {
	rendered := stripANSI(RenderQueuePreview([]QueuePreviewItem{
		{Content: "first queued"},
		{Content: "second queued"},
	}, 0, 80))

	for _, want := range []string{"▎", "enter done · ctrl+c delete"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("RenderQueuePreview() = %q, want %q", rendered, want)
		}
	}
	if strings.Contains(rendered, "↑ edit") {
		t.Fatalf("RenderQueuePreview() = %q, idle hint should be replaced while editing", rendered)
	}
}

func TestRenderToolCallsWrapsLongSingleLineBashCommandWithoutTruncating(t *testing.T) {
	const width = 100
	params := ToolCallsParams{
		ToolCalls: []core.ToolCall{{
			ID:    "tc-1",
			Name:  "Bash",
			Input: `{"command":"cd /Users/myan/Workspace/ideas/san && git describe --tags --abbrev=0 2>/dev/null","description":"inspect the latest repository tag and ignore command errors"}`,
		}},
		ResultMap: map[string]ToolResultData{},
		Width:     width,
	}

	rendered := stripANSI(RenderToolCalls(params))
	fullCommand := "Bash(cd /Users/myan/Workspace/ideas/san && git describe --tags --abbrev=0 2>/dev/null)"
	if !strings.HasPrefix(rendered, "● "+fullCommand) {
		t.Fatalf("RenderToolCalls() = %q, want the complete Bash command", rendered)
	}
	if strings.Count(strings.TrimSuffix(rendered, "\n"), "\n") != 0 {
		t.Fatalf("a command that fits should remain on one row, got %q", rendered)
	}
	if !strings.Contains(rendered, "...") {
		t.Fatalf("RenderToolCalls() = %q, long description may be abbreviated", rendered)
	}
	if strings.Contains(rendered, "abbrev=0...") || strings.Contains(rendered, "abbrev=0…") {
		t.Fatalf("RenderToolCalls() = %q, command itself was abbreviated", rendered)
	}
	if lineWidth := lipgloss.Width(strings.TrimSuffix(rendered, "\n")); lineWidth > width {
		t.Fatalf("rendered line width %d exceeds terminal width %d", lineWidth, width)
	}
}

func Test_renderBashToolCallKeepsFullCommandWhenRunningDetailNeedsSpace(t *testing.T) {
	const width = 70
	detail := toolResultStyle.Render(" · 12s · 1.2k lines")
	rendered := stripANSI(renderShellToolCall("Bash",
		`{"command":"git log --oneline --graph --all --decorate --abbrev-commit","description":"inspect repository history"}`,
		width, "⋯", detail,
	))

	if !strings.HasPrefix(rendered, "⋯ Bash (inspect repository history) · 12s · 1.2k lines\n") {
		t.Fatalf("running command should move to a block when the full label does not fit, got %q", rendered)
	}
	if !strings.Contains(rendered, "  $ git log --oneline --graph --all --decorate --abbrev-commit") {
		t.Fatalf("running command was truncated instead of rendered in full, got %q", rendered)
	}
	if strings.Contains(rendered, "...") || strings.Contains(rendered, "…") {
		t.Fatalf("running command must not be abbreviated, got %q", rendered)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(rendered, "\n"), "\n") {
		if w := lipgloss.Width(line); w > width {
			t.Fatalf("running command line width %d exceeds terminal width %d: %q", w, width, line)
		}
	}
}

func TestRenderToolCallsShowsRunningStateForPendingBash(t *testing.T) {
	params := ToolCallsParams{
		ToolCalls: []core.ToolCall{{
			ID:    "tc-1",
			Name:  "Bash",
			Input: `{"command":"find /Users/myan -name test"}`,
		}},
		ResultMap: map[string]ToolResultData{},
		PendingCalls: []core.ToolCall{{
			ID:    "tc-1",
			Name:  "Bash",
			Input: `{"command":"find /Users/myan -name test"}`,
		}},
		CurrentIdx:  0,
		SpinnerView: "⋯",
		Width:       100,
	}

	rendered := stripANSI(RenderToolCalls(params))
	if !strings.Contains(rendered, "⋯ "+shellCallTitle(params.ToolCalls[0], params)+"(find /Users/myan -name test)\n") {
		t.Fatalf("RenderToolCalls() = %q, want spinner on the Bash preview", rendered)
	}
	if strings.Contains(rendered, "running...") {
		t.Fatalf("RenderToolCalls() = %q, should not add extra running text", rendered)
	}
}

func TestRenderToolCallsShowsElapsedTimerOnRunningBash(t *testing.T) {
	call := core.ToolCall{ID: "tc-1", Name: "Bash", Input: `{"command":"npm test"}`}
	params := ToolCallsParams{
		ToolCalls:     []core.ToolCall{call},
		ResultMap:     map[string]ToolResultData{},
		PendingCalls:  []core.ToolCall{call},
		CurrentIdx:    0,
		SpinnerView:   "⋯",
		Width:         100,
		ToolStartedAt: map[string]time.Time{"tc-1": time.Now().Add(-12 * time.Second)},
	}

	rendered := stripANSI(RenderToolCalls(params))
	if !strings.Contains(rendered, "⋯ "+shellCallTitle(call, params)+"(npm test) · 12s\n") {
		t.Fatalf("RenderToolCalls() = %q, want spinner and timer on the Bash preview", rendered)
	}
	if !strings.Contains(rendered, "· 12s") {
		t.Fatalf("RenderToolCalls() = %q, want an elapsed timer on the running row", rendered)
	}
}

func TestRenderToolCallsShowsRunningShellCommand(t *testing.T) {
	command := "monitor " + strings.Repeat("transfer ", 50)
	call := core.ToolCall{ID: "transfer", Name: "Bash", Input: `{"command":"` + command + `","description":"Monitor upload progress"}`}
	params := ToolCallsParams{
		ToolCalls: []core.ToolCall{call}, PendingCalls: []core.ToolCall{call},
		CurrentIdx: 0, SpinnerView: "⋯", Width: 100,
		ToolStartedAt: map[string]time.Time{call.ID: time.Now().Add(-28 * time.Second)},
	}
	live := stripANSI(RenderToolCalls(params))
	if !strings.Contains(live, "$ monitor transfer") {
		t.Fatalf("running shell should show its command, got %q", live)
	}
	if !strings.Contains(live, "Monitor upload progress") || !strings.Contains(live, "· 28s") {
		t.Fatalf("running shell lost its purpose or timer: %q", live)
	}
	params.ToolCallsExpanded = true
	if expanded := stripANSI(RenderToolCalls(params)); !strings.Contains(expanded, "monitor transfer") {
		t.Fatalf("expanded shell lost its command: %q", expanded)
	}
	params.ToolCallsExpanded = false
	params.ResultMap = map[string]ToolResultData{call.ID: {ToolName: "Bash", Content: "done"}}
	done := stripANSI(RenderToolCalls(params))
	if !strings.Contains(done, "monitor transfer") || !strings.Contains(done, "└ completed") || strings.Contains(done, "28s") {
		t.Fatalf("completed shell lost its command/result or retained its timer: %q", done)
	}
}

func TestRenderToolCallsExpandedCommandPreservesSpaces(t *testing.T) {
	for _, command := range []string{
		"printf '%s' 'AAAAAAAAAAAAAAAAAAAA     BBBBBBBBBBBBBBBBBBBB'",
		"printf '%s' '你好世界你好     你好'",
	} {
		out := stripANSI(RenderToolCalls(ToolCallsParams{
			ToolCalls:         []core.ToolCall{{Name: "Bash", Input: `{"command":` + strconv.Quote(command) + `}`}},
			ToolCallsExpanded: true, Width: 30,
		}))
		_, body, ok := strings.Cut(out, "\n")
		if !ok {
			t.Fatalf("expanded command has no body: %q", out)
		}
		if body != stripANSI(widgets.RenderCommandBlock(command, 30)) || strings.Contains(out, "command:") {
			t.Fatalf("expanded shell must use the lossless dollar-prompt block: %q", out)
		}
		for line := range strings.SplitSeq(out, "\n") {
			if lipgloss.Width(line) > 30 {
				t.Fatalf("expanded command exceeds terminal width: %q", line)
			}
		}
	}
}

func TestRenderToolCallsCompletedCommandPreservesSpaces(t *testing.T) {
	command := "printf '%s' 'AAAAAAAAAAAAAAAAAAAA     BBBBBBBBBBBBBBBBBBBB'"
	out := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{{ID: "cmd", Name: "Bash", Input: `{"command":` + strconv.Quote(command) + `}`}},
		ResultMap: map[string]ToolResultData{"cmd": {ToolName: "Bash", Content: "done"}}, Width: 30,
	}))
	if !strings.Contains(out, stripANSI(widgets.RenderCommandBlock(command, 30))) {
		t.Fatalf("completed command did not retain the full shared command block: %q", out)
	}
}

func TestRenderToolCallsFitsNarrowTerminal(t *testing.T) {
	calls := []core.ToolCall{
		{ID: "shell", Name: "PowerShell", Input: `{"command":"monitor transfer progress repeatedly","description":"Monitor a long running upload"}`},
		{ID: "fetch", Name: "WebFetch", Input: `{"url":"https://example.com/"}`},
		{ID: "agent", Name: "Agent", Input: `{"name":"Explore","description":"Inspect the upload status"}`},
	}
	for _, call := range calls {
		for _, width := range []int{10, 20, 40, 60} {
			for _, expanded := range []bool{false, true} {
				t.Run(call.Name+"/"+strconv.Itoa(width)+"/"+strconv.FormatBool(expanded), func(t *testing.T) {
					out := RenderToolCalls(ToolCallsParams{
						ToolCalls: []core.ToolCall{call}, PendingCalls: []core.ToolCall{call},
						SpinnerView: "⋯", Width: width, ToolCallsExpanded: expanded, Interactive: true,
						ToolStartedAt: map[string]time.Time{call.ID: time.Now().Add(-28 * time.Second)},
						ToolProgress:  map[string]ToolProgress{call.ID: {Counter: "123.4k lines"}},
					})
					for line := range strings.SplitSeq(out, "\n") {
						if got := lipgloss.Width(line); got > width {
							t.Fatalf("row width %d exceeds terminal width %d: %q", got, width, stripANSI(line))
						}
					}
				})
			}
		}
	}
}

func TestRenderToolCallsOmitsAgentExpandHintWhenItDoesNotFit(t *testing.T) {
	params := ToolCallsParams{
		ToolCalls: []core.ToolCall{{Name: tool.ToolAgent, Input: `{"agent":"explorer","description":"检查上传状态和输出结果"}`}},
		Width:     100, Interactive: true,
	}
	if got := RenderToolCalls(params); strings.Contains(got, "ctrl+o") {
		t.Fatalf("default agent row should not offer an inline expansion hint: %q", stripANSI(got))
	}
	params.Width = 30
	if got := RenderToolCalls(params); strings.Contains(got, "ctrl+o") {
		t.Fatalf("narrow agent row should omit the hint: %q", stripANSI(got))
	}
}

func TestRenderToolCallsShowsOutputCounterNextToTimer(t *testing.T) {
	call := core.ToolCall{ID: "tc-1", Name: "Bash", Input: `{"command":"npm test"}`}
	params := ToolCallsParams{
		ToolCalls:     []core.ToolCall{call},
		ResultMap:     map[string]ToolResultData{},
		PendingCalls:  []core.ToolCall{call},
		CurrentIdx:    0,
		SpinnerView:   "⋯",
		Width:         100,
		ToolStartedAt: map[string]time.Time{"tc-1": time.Now().Add(-8 * time.Second)},
		ToolProgress:  map[string]ToolProgress{"tc-1": {Counter: "1.2k lines"}},
	}

	rendered := stripANSI(RenderToolCalls(params))
	if !strings.Contains(rendered, "· 8s · 1.2k lines") {
		t.Fatalf("RenderToolCalls() = %q, want the timer and output counter together", rendered)
	}
}

func TestRenderToolCallsHidesCounterWithoutTimer(t *testing.T) {
	call := core.ToolCall{ID: "tc-1", Name: "Bash", Input: `{"command":"npm test"}`}
	// Output has arrived but the call is under a second old: no timer, so no
	// counter either — a sub-second row stays clean.
	params := ToolCallsParams{
		ToolCalls:     []core.ToolCall{call},
		ResultMap:     map[string]ToolResultData{},
		PendingCalls:  []core.ToolCall{call},
		CurrentIdx:    0,
		SpinnerView:   "⋯",
		Width:         100,
		ToolStartedAt: map[string]time.Time{"tc-1": time.Now()},
		ToolProgress:  map[string]ToolProgress{"tc-1": {Counter: "42 lines"}},
	}

	if got := stripANSI(RenderToolCalls(params)); strings.Contains(got, "42 lines") {
		t.Fatalf("RenderToolCalls() = %q, want no counter before the one-second timer appears", got)
	}
}

func TestRenderToolCallsHidesTimerForSubSecondAndCompletedCalls(t *testing.T) {
	call := core.ToolCall{ID: "tc-1", Name: "Bash", Input: `{"command":"npm test"}`}
	base := ToolCallsParams{
		ToolCalls:    []core.ToolCall{call},
		PendingCalls: []core.ToolCall{call},
		CurrentIdx:   0,
		SpinnerView:  "⋯",
		Width:        100,
	}

	// Under a second old: too brief to be worth a timer.
	fresh := base
	fresh.ResultMap = map[string]ToolResultData{}
	fresh.ToolStartedAt = map[string]time.Time{"tc-1": time.Now()}
	if got := stripANSI(RenderToolCalls(fresh)); strings.Contains(got, "·") {
		t.Fatalf("RenderToolCalls() = %q, want no timer under a second", got)
	}

	// Finished: the result is in, so the row is static with no timer.
	done := base
	done.ResultMap = map[string]ToolResultData{"tc-1": {ToolName: "Bash", Content: "ok"}}
	done.ToolStartedAt = map[string]time.Time{"tc-1": time.Now().Add(-time.Minute)}
	if got := stripANSI(RenderToolCalls(done)); strings.Contains(got, "·") {
		t.Fatalf("RenderToolCalls() = %q, want no timer once the call has completed", got)
	}
}

func TestRenderToolCallsPutsTimerOnBashHeaderForMultilineCommand(t *testing.T) {
	call := core.ToolCall{ID: "tc-1", Name: "Bash", Input: `{"command":"line one\nline two\nline three"}`}
	params := ToolCallsParams{
		ToolCalls:     []core.ToolCall{call},
		ResultMap:     map[string]ToolResultData{},
		PendingCalls:  []core.ToolCall{call},
		CurrentIdx:    0,
		SpinnerView:   "⋯",
		Width:         100,
		ToolStartedAt: map[string]time.Time{"tc-1": time.Now().Add(-90 * time.Second)},
	}

	rendered := stripANSI(RenderToolCalls(params))
	header, _, _ := strings.Cut(rendered, "\n")
	if !strings.Contains(header, "· 1m 30s") {
		t.Fatalf("RenderToolCalls() header = %q, want the timer on the Bash header line", header)
	}
	if strings.Contains(rendered, "$  line one · 1m 30s") {
		t.Fatalf("RenderToolCalls() = %q, timer must not land on the command line", rendered)
	}
}

func TestRenderActiveContentShowsRunningStateForPendingWebFetch(t *testing.T) {
	call := core.ToolCall{
		ID:    "tc-1",
		Name:  "WebFetch",
		Input: `{"url":"https://github.com/features/copilot/plans"}`,
	}
	params := RenderContext{
		Messages: []core.ChatMessage{{
			Role:      core.ChatAssistant,
			ToolCalls: []core.ToolCall{call},
		}},
		PendingCalls: []core.ToolCall{call},
		CurrentIdx:   0,
		SpinnerView:  "⋯",
		Width:        100,
	}
	params.InlinedResults = PrecomputeInlinedResults(params.Messages, 0)

	rendered := stripANSI(RenderActiveContent(params))
	if !strings.Contains(rendered, "⋯ WebFetch github.com/features/copilot/plans") {
		t.Fatalf("RenderActiveContent() = %q, want pending WebFetch spinner", rendered)
	}
}

// A live thinking title reads as it will once settled: no bold markers.
func TestLiveThinkingDropsBoldMarkers(t *testing.T) {
	if got := strings.TrimSpace(stripANSI(renderThinkingBlock("**Saving memory**", true, 80, nil))); got != "✦ Saving memory" {
		t.Errorf("live thinking = %q", got)
	}
}

// Between steps, with one committed and the next not yet streaming, the live
// area still shows the turn's waiting row.
func TestRenderActiveContentKeepsSpinnerBetweenSteps(t *testing.T) {
	msgs := []core.ChatMessage{
		{Role: core.ChatAssistant, ToolCalls: []core.ToolCall{{ID: "a", Name: "Bash"}}},
		{Role: core.ChatUser, ToolResult: &core.ToolResult{ToolCallID: "a", ToolName: "Bash"}},
	}
	p := RenderContext{Messages: msgs, CommittedCount: len(msgs), StreamActive: true, SpinnerView: "*", Width: 80}
	if got := strings.TrimSpace(stripANSI(RenderActiveContent(p))); got != "✦ On it" {
		t.Errorf("between steps = %q, want the spinner", got)
	}
	p.StreamActive = false
	if got := RenderActiveContent(p); strings.TrimSpace(got) != "" {
		t.Errorf("idle = %q, want nothing", got)
	}
}

func TestPrecomputeInlinedResultsFromScopesToActiveRange(t *testing.T) {
	// assistant(0) with a tool call, then its result(1), then a fresh
	// assistant(2) with a call and its result(3).
	msgs := []core.ChatMessage{
		{Role: core.ChatAssistant, ToolCalls: []core.ToolCall{{ID: "a", Name: "Bash"}}},
		{Role: core.ChatUser, ToolResult: &core.ToolResult{ToolCallID: "a", ToolName: "Bash"}},
		{Role: core.ChatAssistant, ToolCalls: []core.ToolCall{{ID: "b", Name: "Bash"}}},
		{Role: core.ChatUser, ToolResult: &core.ToolResult{ToolCallID: "b", ToolName: "Bash"}},
	}

	// from=0 inlines both results with their owners.
	all := PrecomputeInlinedResults(msgs, 0)
	if !all.IsResultInlined(1) || !all.IsResultInlined(3) {
		t.Fatalf("from=0 should inline both results, got %+v", all.resultOwner)
	}

	// from=2 (first turn committed) scans only the active tail: result(3)
	// still inlines under assistant(2); the committed result(1) is skipped.
	active := PrecomputeInlinedResults(msgs, 2)
	if active.IsResultInlined(1) {
		t.Errorf("from=2 should not scan the committed result at index 1")
	}
	if !active.IsResultInlined(3) || active.ownerOf(3) != 2 {
		t.Errorf("from=2 should still inline the active result at index 3 under assistant 2")
	}
}

func TestRenderToolCallsShowsCompletedIconForResultEvenWhenPending(t *testing.T) {
	call := core.ToolCall{
		ID:    "tc-1",
		Name:  "WebFetch",
		Input: `{"url":"https://github.com/features/copilot/plans"}`,
	}
	params := ToolCallsParams{
		ToolCalls:    []core.ToolCall{call},
		PendingCalls: []core.ToolCall{call},
		CurrentIdx:   0,
		SpinnerView:  "⋯",
		Width:        100,
		ResultMap: map[string]ToolResultData{
			"tc-1": {ToolName: "WebFetch", Content: "done"},
		},
	}

	rendered := stripANSI(RenderToolCalls(params))
	if rendered != "● WebFetch github.com/features/copilot/plans · 4 B\n" {
		t.Fatalf("RenderToolCalls() = %q, want the settled fetch on one line", rendered)
	}
}

func TestRenderToolCallsNestsGenericFailureWithoutRepeatingToolName(t *testing.T) {
	call := core.ToolCall{ID: "tc-1", Name: "WebSearch", Input: `{"query":"test"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "WebSearch", Content: "Error: request failed\n   \nretry later\n\n", IsError: true, Expanded: true},
		},
		Width: 100,
	}))

	if strings.Count(rendered, "WebSearch") != 1 {
		t.Fatalf("WebSearch should be named only in its call header, got %q", rendered)
	}
	if !strings.Contains(rendered, "  ┊ request failed\n  ┊\n  ┊ retry later\n  └ failed\n") {
		t.Fatalf("generic failure should keep a continuous vertical rail across blank lines, got %q", rendered)
	}
	if strings.Contains(rendered, "  ┊ \n") || strings.Contains(rendered, "    \n") {
		t.Fatalf("blank output lines should render continuous rail without trailing spaces or gaps, got %q", rendered)
	}
}

func TestRenderToolCallsShowsGapForPendingAgent(t *testing.T) {
	params := ToolCallsParams{
		ToolCalls: []core.ToolCall{{
			ID:    "tc-1",
			Name:  "Agent",
			Input: `{"name":"Explore","description":"HA code structure","prompt":"Inspect the codebase"}`,
		}},
		ResultMap: map[string]ToolResultData{},
		PendingCalls: []core.ToolCall{{
			ID:    "tc-1",
			Name:  "Agent",
			Input: `{"name":"Explore","description":"HA code structure","prompt":"Inspect the codebase"}`,
		}},
		CurrentIdx:  0,
		Frame:       0,
		SpinnerView: "◓",
		Width:       100,
	}

	rendered := stripANSI(RenderToolCalls(params))
	want := "● Explore: HA code structure"
	if !strings.Contains(rendered, want) {
		t.Fatalf("RenderToolCalls() = %q, want a single visible gap before explicit agent label", rendered)
	}
}

func TestRenderToolCallsPreservesAgentName(t *testing.T) {
	call := core.ToolCall{
		ID:    "tc-1",
		Name:  "Agent",
		Input: `{"name":"general-purpose","description":"audit git changes","mode":"explore"}`,
	}
	params := ToolCallsParams{
		ToolCalls:    []core.ToolCall{call},
		ResultMap:    map[string]ToolResultData{},
		PendingCalls: []core.ToolCall{call},
		CurrentIdx:   0,
		Frame:        0,
		SpinnerView:  "◓",
		Width:        100,
	}

	rendered := stripANSI(RenderToolCalls(params))
	want := "● general-purpose: audit git changes"
	if !strings.Contains(rendered, want) {
		t.Fatalf("RenderToolCalls() = %q, want named agent label", rendered)
	}
}

func TestRenderToolCallsShowsSingleAgentRuntimeActivity(t *testing.T) {
	call := core.ToolCall{
		ID:    "tc-1",
		Name:  "Agent",
		Input: `{"name":"Explore","description":"audit git changes before review","prompt":"Inspect the codebase","mode":"explore"}`,
	}
	params := ToolCallsParams{
		ToolCalls:         []core.ToolCall{call},
		ResultMap:         map[string]ToolResultData{},
		PendingCalls:      []core.ToolCall{call},
		CurrentIdx:        0,
		AgentPreviewLines: 1,
		ToolStartedAt:     map[string]time.Time{"tc-1": time.Now()},
		TaskActivity: map[int][]string{
			0: {
				"Mode: explore · max 100 turns",
				"Thinking...",
				"Read(internal/tool/schema_agent.go)",
				"Grep(ContinueAgent)",
				"Read(internal/app/tui/chat/message.go)",
				"Grep(renderAgentActivityInline)",
			},
		},
		ModelName:    "gpt-5.4-mini",
		InputTokens:  18500,
		OutputTokens: 467,
		Frame:        0,
		SpinnerView:  "◓",
		Width:        120,
	}

	rendered := stripANSI(RenderToolCalls(params))
	want := "● Explore: audit git changes before review"
	if !strings.Contains(rendered, want) {
		t.Fatalf("RenderToolCalls() = %q, want agent header", rendered)
	}
	if strings.Contains(rendered, "gpt-5.4-mini") || strings.Contains(rendered, "tokens:") || strings.Contains(rendered, "mode:") {
		t.Fatalf("RenderToolCalls() = %q, default should omit runtime metadata", rendered)
	}
	if strings.Contains(rendered, "Read(internal/tool/schema_agent.go)") {
		t.Fatalf("RenderToolCalls() = %q, want only the latest tool call", rendered)
	}
	for _, want := range []string{"Grep(renderAgentActivityInline)"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("RenderToolCalls() = %q, missing recent tool call %q", rendered, want)
		}
	}
}

func TestRenderToolCallsShowsAgentStatusBeforeToolCalls(t *testing.T) {
	call := core.ToolCall{
		ID:    "tc-1",
		Name:  "Agent",
		Input: `{"name":"Explore","description":"audit git changes","prompt":"Inspect the codebase","mode":"explore"}`,
	}
	params := ToolCallsParams{
		ToolCalls:         []core.ToolCall{call},
		ResultMap:         map[string]ToolResultData{},
		PendingCalls:      []core.ToolCall{call},
		CurrentIdx:        0,
		AgentPreviewLines: 1,
		ToolStartedAt:     map[string]time.Time{"tc-1": time.Now()},
		TaskActivity: map[int][]string{
			0: {
				"Mode: explore · max 100 turns",
				"Thinking...",
			},
		},
		ModelName:   "gpt-5.4-mini",
		SpinnerView: "◓",
		Width:       120,
	}

	rendered := stripANSI(RenderToolCalls(params))
	if strings.Contains(rendered, "gpt-5.4-mini") || strings.Contains(rendered, "mode: explore") {
		t.Fatalf("RenderToolCalls() = %q, want only known worker metadata before tool calls", rendered)
	}
	if !strings.Contains(rendered, "Thinking...") {
		t.Fatalf("RenderToolCalls() = %q, want status before tool calls", rendered)
	}
}

func TestRenderToolCallsRetainsActivityModelForExpansion(t *testing.T) {
	call := core.ToolCall{
		ID:    "tc-1",
		Name:  "Agent",
		Input: `{"name":"Explore","description":"audit git changes","prompt":"Inspect the codebase","mode":"explore","model":"sonnet"}`,
	}
	params := ToolCallsParams{
		ToolCalls:         []core.ToolCall{call},
		ResultMap:         map[string]ToolResultData{},
		PendingCalls:      []core.ToolCall{call},
		CurrentIdx:        0,
		AgentPreviewLines: 1,
		ToolStartedAt:     map[string]time.Time{"tc-1": time.Now()},
		TaskActivity: map[int][]string{
			0: {
				"Model: gpt-5.5",
				"Mode: explore · max 100 turns",
				"Thinking...",
			},
		},
		ModelName:   "gpt-5.4-mini",
		SpinnerView: "◓",
		Width:       120,
	}

	rendered := stripANSI(RenderToolCalls(params))
	if strings.Contains(rendered, "gpt-5.5") || !slices.Contains(params.TaskActivity[0], "Model: gpt-5.5") {
		t.Fatalf("RenderToolCalls() = %q, worker model should be retained but not shown by default", rendered)
	}
	params.ToolCallsExpanded = true
	if expanded := stripANSI(RenderToolCalls(params)); !strings.Contains(expanded, "Model: gpt-5.5") {
		t.Fatalf("expansion lost worker model: %q", expanded)
	}
	if strings.Contains(rendered, "model: sonnet") {
		t.Fatalf("RenderToolCalls() = %q, should not use raw tool input model", rendered)
	}
}

func TestRenderToolCallsRetainsActivityUsageForExpansion(t *testing.T) {
	call := core.ToolCall{
		ID:    "tc-1",
		Name:  "Agent",
		Input: `{"name":"general-purpose","description":"audit git changes","mode":"explore"}`,
	}
	params := ToolCallsParams{
		ToolCalls:         []core.ToolCall{call},
		ResultMap:         map[string]ToolResultData{},
		PendingCalls:      []core.ToolCall{call},
		CurrentIdx:        0,
		AgentPreviewLines: 1,
		ToolStartedAt:     map[string]time.Time{"tc-1": time.Now()},
		TaskActivity: map[int][]string{
			0: {
				"Model: kimi-k2.6",
				"Mode: explore · max 100 turns",
				"Usage: input=8300 output=272",
				"Read(README.md)",
				"Usage: input=9200 output=410",
			},
		},
		ModelName:    "gpt-5.4-mini",
		InputTokens:  100,
		OutputTokens: 10,
		SpinnerView:  "◓",
		Width:        120,
	}

	rendered := stripANSI(RenderToolCalls(params))
	if strings.Contains(rendered, "tokens:") || !slices.Contains(params.TaskActivity[0], "Usage: input=9200 output=410") || !strings.Contains(rendered, "Read(README.md)") {
		t.Fatalf("RenderToolCalls() = %q, want latest activity with usage retained off the default row", rendered)
	}
	params.ToolCallsExpanded = true
	if expanded := stripANSI(RenderToolCalls(params)); !strings.Contains(expanded, "Usage: input=9200 output=410") {
		t.Fatalf("expansion lost worker usage: %q", expanded)
	}
	if strings.Contains(rendered, "tools: 3") {
		t.Fatalf("RenderToolCalls() = %q, usage lines should not count as tools", rendered)
	}
}

func Test_formatToolResultSizeUsesNoOutputForEmptyContent(t *testing.T) {
	if got := formatToolResultSize("Bash", ""); got != "no output" {
		t.Fatalf("formatToolResultSize() = %q, want %q", got, "no output")
	}
}

func TestRenderToolResultInlineShowsEditSummary(t *testing.T) {
	details := toolresult.FileChangeDetails{
		Path:         "internal/app/view.go",
		EditCount:    2,
		AddedLines:   3,
		RemovedLines: 1,
		UnifiedDiff:  "@@ -1 +1 @@\n-old\n+new",
	}
	result := stripANSI(RenderToolResultInline(ToolResultData{ToolName: "Edit", Details: details}, nil))
	if !strings.Contains(result, "+3 -1") {
		t.Fatalf("successful Edit summary = %q", result)
	}
	// The diff now shows by default, in gutter-and-marker form.
	if !strings.Contains(result, "1 - old") || !strings.Contains(result, "1 + new") {
		t.Fatalf("Edit result should show the diff rows, got %q", result)
	}

	errResult := stripANSI(RenderToolResultInline(ToolResultData{ToolName: "Edit", Content: "Error: edits[0]: oldText was not found", IsError: true}, nil))
	if !strings.Contains(errResult, "Edit → failed") {
		t.Fatalf("Edit error summary should show failure, got %q", errResult)
	}
	if strings.Contains(errResult, "Edit → Error:") || strings.Contains(errResult, "Error: edits") {
		t.Fatalf("Edit error should not repeat the error prefix, got %q", errResult)
	}
	if !strings.Contains(errResult, "\n     edits[0]: oldText was not found\n") {
		t.Fatalf("Edit error reason should align with Edit, got %q", errResult)
	}

	bashErrResult := stripANSI(RenderToolResultInline(ToolResultData{ToolName: "Bash", Content: "command failed", IsError: true}, nil))
	if !strings.Contains(bashErrResult, "Bash → failed") {
		t.Fatalf("standalone Bash error should retain its tool label, got %q", bashErrResult)
	}
}

func TestRenderToolCallsNestsBashResultUnderCommand(t *testing.T) {
	call := core.ToolCall{ID: "bash-1", Name: "Bash", Input: `{"command":"git status"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Bash", Content: "on main\nnothing to commit", Expanded: true},
		},
		Width: 100,
	}))

	if strings.Count(rendered, "Bash") != 1 {
		t.Fatalf("Bash should be named only in its call header, got %q", rendered)
	}
	if !strings.Contains(rendered, "Bash(git status)\n  │ on main\n  └ nothing to commit\n") {
		t.Fatalf("Bash result should hang its expanded output on the solid rail above its summary, got %q", rendered)
	}
}

func TestRenderToolCallsNestsBashFailureUnderCommand(t *testing.T) {
	call := core.ToolCall{ID: "bash-1", Name: "Bash", Input: `{"command":"false"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {
				ToolName: "Bash",
				Content:  "test output\nstderr detail\nError: exit code 1",
				Expanded: true,
				IsError:  true,
				Details:  toolresult.BashDetails{Error: "exit code 1", LineCount: 2},
			},
		},
		Width: 100,
	}))

	if strings.Count(rendered, "Bash") != 1 {
		t.Fatalf("Bash should be named only in its call header, got %q", rendered)
	}
	if !strings.Contains(rendered, "  │ test output\n  │ stderr detail\n  └ failed · exit code 1\n") {
		t.Fatalf("Bash failure should move its error into the summary without counting it as output, got %q", rendered)
	}
	if strings.Contains(rendered, "Error: exit code 1") {
		t.Fatalf("Bash failure should not repeat its model-facing error line in the output body, got %q", rendered)
	}
}

func TestRenderToolCallsKeepsBashOutputConnectorAcrossBlankLines(t *testing.T) {
	call := core.ToolCall{ID: "bash-1", Name: "Bash", Input: `{"command":"printf output; exit 1"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {
				ToolName: "Bash",
				Content:  "first\n\nthird\nError: exit code 1",
				Expanded: true,
				IsError:  true,
				Details:  toolresult.BashDetails{Error: "exit code 1", LineCount: 3},
			},
		},
		Width: 100,
	}))

	if !strings.Contains(rendered, "  │ first\n  │ \n  │ third\n  └ failed · exit code 1\n") {
		t.Fatalf("blank Bash output lines should retain the connector, got %q", rendered)
	}
}

func TestRenderToolCallsRestoresLegacyBashFailureSummary(t *testing.T) {
	call := core.ToolCall{ID: "bash-1", Name: "Bash", Input: `{"command":"false"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {
				ToolName: "Bash",
				Content:  "first\n\nthird\nError: exit code 1",
				Expanded: true,
				IsError:  true,
			},
		},
		Width: 100,
	}))

	if !strings.Contains(rendered, "  │ first\n  │ \n  │ third\n  └ failed · exit code 1\n") {
		t.Fatalf("legacy Bash failures without details should retain the concise summary, got %q", rendered)
	}
	if strings.Contains(rendered, "Error: exit code 1") {
		t.Fatalf("legacy Bash failure should not repeat its model-facing error line, got %q", rendered)
	}
}

func TestRenderToolCallsNestsBashFailureWithoutOutput(t *testing.T) {
	call := core.ToolCall{ID: "bash-1", Name: "Bash", Input: `{"command":"false"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {
				ToolName: "Bash",
				Content:  "Error: exit code 1",
				IsError:  true,
				Details:  toolresult.BashDetails{Error: "exit code 1"},
			},
		},
		Width: 100,
	}))

	if !strings.Contains(rendered, "Bash(false)\n  └ failed · exit code 1\n") {
		t.Fatalf("Bash failure without output should show only its reason in the summary, got %q", rendered)
	}
	if strings.Contains(rendered, "Error:") || strings.Contains(rendered, "no output") {
		t.Fatalf("Bash failure without output should not add a body or no-output suffix, got %q", rendered)
	}
}

func TestRenderToolCallsSummarizesBashTimeout(t *testing.T) {
	const reason = "command timed out after 2s — if it was waiting for interactive input, re-run with a non-interactive flag"
	call := core.ToolCall{ID: "bash-1", Name: "Bash", Input: `{"command":"sleep 10"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {
				ToolName: "Bash",
				Content:  "started\nError: " + reason,
				Expanded: true,
				IsError:  true,
				Details:  toolresult.BashDetails{Error: reason, LineCount: 1},
			},
		},
		Width: 100,
	}))

	if !strings.Contains(rendered, "  │ started\n  └ failed · timed out after 2s\n") {
		t.Fatalf("Bash timeout should use a concise reason and preserve output count, got %q", rendered)
	}
	if strings.Contains(rendered, "Error:") || strings.Contains(rendered, "non-interactive") {
		t.Fatalf("Bash timeout should not repeat its long model-facing diagnostic, got %q", rendered)
	}
}

func TestRenderToolCallsKeepsBashConnectorWhenOutputIsCollapsed(t *testing.T) {
	call := core.ToolCall{ID: "bash-1", Name: "Bash", Input: `{"command":"git status"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Bash", Content: "on main\nnothing to commit"},
		},
		Width: 100,
	}))
	if !strings.Contains(rendered, "Bash(git status)\n  └ completed\n") {
		t.Fatalf("collapsed Bash output should retain its connector, got %q", rendered)
	}
}

func TestRenderToolCallsDoesNotAddBashBodyForEmptyOutput(t *testing.T) {
	call := core.ToolCall{ID: "bash-1", Name: "Bash", Input: `{"command":"true"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Bash", Expanded: true},
		},
		Width: 100,
	}))
	if strings.Contains(rendered, "└ no output\n  \n") {
		t.Fatalf("empty Bash output should not add a blank body row, got %q", rendered)
	}
}

func TestRenderToolCallsNestsEditResultUnderPath(t *testing.T) {
	call := core.ToolCall{
		ID:    "edit-1",
		Name:  "Edit",
		Input: `{"path":"internal/app/view.go","edits":[{"oldText":"old","newText":"new"}]}`,
	}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Edit", Content: "Edited internal/app/view.go", Details: toolresult.FileChangeDetails{
				Path: "internal/app/view.go", EditCount: 1, AddedLines: 1, RemovedLines: 1,
				UnifiedDiff: "@@ -1 +1 @@\n-old\n+new",
			}},
		},
		Width: 100,
	}))

	if strings.Count(rendered, "Edit") != 1 {
		t.Fatalf("Edit should be named only in its call header, got %q", rendered)
	}
	if strings.Contains(rendered, "┊") {
		t.Fatalf("Edit diff should not have an outer dotted rail: %q", rendered)
	}
	if !strings.Contains(rendered, "     1 - old") || !strings.Contains(rendered, "     1 + new") {
		t.Fatalf("Edit diff rows should retain inline line numbers and +/- markers, got %q", rendered)
	}
	if !strings.Contains(rendered, "1 - old") || !strings.Contains(rendered, "1 + new") {
		t.Fatalf("Edit result should retain its rendered diff, got %q", rendered)
	}
	if !strings.HasPrefix(rendered, "● Edit internal/app/view.go · +1 -1\n") || strings.Contains(rendered, "└") {
		t.Fatalf("Edit summary should share the call heading, got %q", rendered)
	}
	if strings.Contains(rendered, "Edited internal/app/view.go") {
		t.Fatalf("Edit result should not duplicate its call path, got %q", rendered)
	}
}

func TestRenderToolCallsNestsWriteResultUnderPath(t *testing.T) {
	call := core.ToolCall{ID: "write-1", Name: "Write", Input: `{"path":"internal/app/new.go","content":"package app"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Write", Content: "Wrote internal/app/new.go", Details: toolresult.FileChangeDetails{
				Path: "internal/app/new.go", IsNewFile: true, AddedLines: 1,
				UnifiedDiff: "@@ -0,0 +1 @@\n+package app",
			}},
		},
		Width: 100,
	}))

	if strings.Count(rendered, "Write") != 1 {
		t.Fatalf("Write should be named only in its call header, got %q", rendered)
	}
	if strings.Contains(rendered, "┊") {
		t.Fatalf("Write diff should not have an outer dotted rail: %q", rendered)
	}
	if !strings.Contains(rendered, "     1 + package app") {
		t.Fatalf("Write diff rows should retain inline line numbers and + markers, got %q", rendered)
	}
	if !strings.Contains(rendered, "+ package app") {
		t.Fatalf("Write result should retain its rendered diff, got %q", rendered)
	}
	if !strings.HasPrefix(rendered, "● Write internal/app/new.go · new file · +1 line\n") || strings.Contains(rendered, "└") {
		t.Fatalf("Write summary should share the call heading, got %q", rendered)
	}
}

func TestRenderToolCallsNestsFileChangeResultWithoutDetails(t *testing.T) {
	call := core.ToolCall{ID: "edit-1", Name: "Edit", Input: `{"path":"internal/app/view.go","edits":[]}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Edit", Content: "Edited internal/app/view.go (1 replacement(s), +1 -1)"},
		},
		Width: 100,
	}))

	if strings.Count(rendered, "Edit") != 1 {
		t.Fatalf("Edit should be named only in its call header, got %q", rendered)
	}
	if !strings.Contains(rendered, "Edit(internal/app/view.go)\n  └ 1 replacement(s), +1 -1\n") {
		t.Fatalf("Edit fallback result should retain its summary, got %q", rendered)
	}
}

func TestRenderToolCallsExtractsFallbackAfterParenthesizedPath(t *testing.T) {
	call := core.ToolCall{ID: "edit-1", Name: "Edit", Input: `{"path":"dir/foo(bar).go","edits":[]}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Edit", Content: "Edited dir/foo(bar).go (1 replacement(s), +1 -1)"},
		},
		Width: 100,
	}))

	if !strings.Contains(rendered, "  └ 1 replacement(s), +1 -1\n") {
		t.Fatalf("Edit fallback should use the trailing summary, got %q", rendered)
	}
	if strings.Contains(rendered, "  └ bar\n") {
		t.Fatalf("Edit fallback should not mistake path parentheses for its summary, got %q", rendered)
	}
	if got := extractTrailingParenContent("Edited dir/foo.go (1 replacement(s), +1 -1); current", "completed"); got != "1 replacement(s), +1 -1" {
		t.Fatalf("extractTrailingParenContent() = %q, want the recognized summary", got)
	}
	if got := extractTrailingParenContent("Wrote dir/foo(bar).go", "completed"); got != "completed" {
		t.Fatalf("extractTrailingParenContent() = %q, want fallback for parenthesized path", got)
	}
}

func TestRenderToolCallsNestsFileChangeFailureUnderPath(t *testing.T) {
	call := core.ToolCall{ID: "edit-1", Name: "Edit", Input: `{"path":"internal/app/view.go","edits":[{"oldText":"old","newText":"new"}]}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Edit", Content: "Error: oldText was not found\nmatching lines:\n     1\tactual", IsError: true},
		},
		Width: 100,
	}))

	if strings.Count(rendered, "Edit") != 1 {
		t.Fatalf("Edit should be named only in its call header, got %q", rendered)
	}
	if !strings.Contains(rendered, "  - old") || !strings.Contains(rendered, "  └ failed\n") || !strings.Contains(rendered, "  ┊ oldText was not found") {
		t.Fatalf("Edit failure should show requested input, terminal failure, and diagnostic, got %q", rendered)
	}
}

func TestRenderToolCallsCollapsesReadResultByDefault(t *testing.T) {
	call := core.ToolCall{ID: "read-1", Name: "Read", Input: `{"file_path":"internal/app/tui/chat/message.go","offset":510,"limit":2}`}
	content := "   510\ttype ToolResultData struct {\n   511\t\tToolName string"
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Read", Content: content},
		},
		Width: 100,
	}))

	if rendered != "● Read internal/app/tui/chat/message.go:510-511 · 2 lines\n" {
		t.Fatalf("compact Read should show its path, range, and line count, got %q", rendered)
	}
}

func TestFormatReadRange(t *testing.T) {
	tests := map[string]string{
		`{"file_path":"a.go"}`:                            "",
		`{"file_path":"a.go","offset":510,"limit":2}`:     ":510-511",
		`{"file_path":"a.go","offset":510.0,"limit":2.0}`: ":510-511",
		`{"file_path":"a.go","offset":510,"limit":1}`:     ":510",
		`{"file_path":"a.go","offset":510}`:               ":510+",
		`{"file_path":"a.go","offset":510,"limit":0}`:     "",
		`{"file_path":"a.go","limit":50}`:                 ":1-50",
		`{"file_path":"a.go","limit":1}`:                  ":1",
		`{"file_path":"a.go","offset":0,"limit":0}`:       "",
	}
	for input, want := range tests {
		if got := formatReadRange(input); got != want {
			t.Errorf("formatReadRange(%s) = %q, want %q", input, got, want)
		}
	}
}

func TestRenderToolCallsExpandsReadResultAlignedWithSummary(t *testing.T) {
	call := core.ToolCall{ID: "read-1", Name: "Read", Input: `{"file_path":"internal/app/tui/chat/message.go","offset":510,"limit":2}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{
			call.ID: {ToolName: "Read", Content: "   510\ttype ToolResultData struct {\n   511\t\tToolName string", Expanded: true},
		},
		Width: 100,
	}))

	if !strings.Contains(rendered, "● Read(internal/app/tui/chat/message.go:510-511)\n") {
		t.Fatalf("expanded Read header should show its path and range, got %q", rendered)
	}
	if !strings.Contains(rendered, "  ┊    510    type ToolResultData struct {\n  ┊    511        ToolName string\n  └ 2 lines\n") {
		t.Fatalf("expanded Read rows should align with the nested result summary, got %q", rendered)
	}
}

func TestFormatReadResultSummaryCountsNumberedRows(t *testing.T) {
	content := "     1\tpackage app\n     2\t\n(output truncated at line 2; continue with offset=3)"
	if got := formatReadResultSummary(content); got != "2 lines" {
		t.Fatalf("formatReadResultSummary() = %q, want %q", got, "2 lines")
	}
}

func TestFormatReadResultSummaryDescribesAdvisoryOutput(t *testing.T) {
	tests := map[string]string{
		"Binary file detected: fixture.bin":                                "binary file",
		"image file: fixture.png (1.2 KB). Read cannot display images yet": "image file",
	}
	for content, want := range tests {
		if got := formatReadResultSummary(content); got != want {
			t.Fatalf("formatReadResultSummary(%q) = %q, want %q", content, got, want)
		}
	}
}

func TestFormatReadResultSummaryUsesSingularLine(t *testing.T) {
	if got := formatReadResultSummary("     1\tpackage app"); got != "1 line" {
		t.Fatalf("formatReadResultSummary() = %q, want %q", got, "1 line")
	}
}

func TestRenderFileChangeInputPreviewUsesFailedLegacyEdit(t *testing.T) {
	input := `{"edits":[{"oldText":"first old","newText":"first new"},{"oldText":"second old","newText":"second new"}]}`
	preview := stripANSI(renderFileChangeInputPreview(input, "Error: edits[1]: oldText was not found", 80))
	if !strings.Contains(preview, "- second old") || !strings.Contains(preview, "+ second new") {
		t.Fatalf("preview should show the failed edit, got %q", preview)
	}
	if strings.Contains(preview, "first old") || strings.Contains(preview, "first new") {
		t.Fatalf("preview should not show an unrelated edit, got %q", preview)
	}
}

func TestRenderFileChangeInputPreviewWrapsLongContent(t *testing.T) {
	preview := stripANSI(renderFileChangeInputPreview(`{"content":"`+strings.Repeat("x", 100)+`"}`, "", 40))
	for line := range strings.SplitSeq(strings.TrimSuffix(preview, "\n"), "\n") {
		if width := lipgloss.Width(line); width > 40 {
			t.Fatalf("preview line width = %d, want at most 40: %q", width, line)
		}
	}
}

func TestRenderFileChangeInputPreviewHonorsNarrowWidth(t *testing.T) {
	if preview := stripANSI(renderFileChangeInputPreview(`{"content":"long"}`, "", 4)); preview != "" {
		t.Fatalf("narrow preview = %q, want no overflowing preview", preview)
	}
	preview := stripANSI(renderFileChangeInputPreview(`{"content":"long"}`, "", 6))
	if preview != "  + lo\n  + ng\n" {
		t.Fatalf("inset preview should use the reclaimed rail width: %q", preview)
	}
}

func TestRenderToolCallsNestsReadFailure(t *testing.T) {
	call := core.ToolCall{ID: "read-1", Name: "Read", Input: `{"file_path":"missing"}`}
	rendered := stripANSI(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{call.ID: {ToolName: "Read", Content: "Error: file not found: missing", IsError: true}},
		Width:     100,
	}))
	if rendered != "● Read missing · Failed: file not found: missing\n" {
		t.Fatalf("Read failure should fit on its heading, got %q", rendered)
	}
}

func TestAutopilotContinuationMark(t *testing.T) {
	p := RenderContext{Width: 80, Messages: []core.ChatMessage{{
		Role: core.ChatUser, Content: "Check the next page", AutopilotNote: "2/5",
	}}}
	if got := stripANSI(RenderSingleMessage(p, 0)); !strings.HasSuffix(got, "Check the next page\n  ↳  autopilot · 2/5") {
		t.Fatalf("continuation should use the same mark directly below the prompt: %q", got)
	}
}

func TestRenderDecision(t *testing.T) {
	if got := renderDecision(nil, true); got != "" {
		t.Errorf("nil decision should render nothing, got %q", got)
	}
	for _, tc := range []struct {
		decision   core.JudgeDecision
		showReason bool
		want       string
	}{
		{core.JudgeDecision{Approved: true, Reason: "only reads instructions"}, true, "approved · only reads instructions"},
		{core.JudgeDecision{Approved: true}, true, "approved"},
		{core.JudgeDecision{Reason: "needs your confirmation"}, false, "escalated · needs your confirmation"},
	} {
		if got := stripANSI(renderDecision(&tc.decision, tc.showReason)); got != "  ↳  autopilot · "+tc.want+"\n" {
			t.Errorf("decision should use the shared mark: %q", got)
		}
	}
}

// An Agent call waiting on its permission prompt must hold its glyph instead
// of blinking ●/○ off the frame counter — a blink reads as a subagent working
// while the user is still deciding whether to let it spawn.
func TestRenderToolCallsFreezesAgentRowAwaitingApproval(t *testing.T) {
	call := core.ToolCall{ID: "tc-1", Name: tool.ToolAgent, Input: `{"agent":"reviewer","prompt":"review it"}`}
	params := ToolCallsParams{
		ToolCalls:    []core.ToolCall{call},
		ResultMap:    map[string]ToolResultData{},
		PendingCalls: []core.ToolCall{call},
		CurrentIdx:   0,
		SpinnerView:  "⋯",
		Width:        100,
		Interactive:  true,
	}

	// The live dot is on at frame 0 and blinks out at frame 3; both phases
	// must render the same static bullet once the prompt is up.
	for _, blink := range []int{0, 3} {
		params.Frame = blink
		live := stripANSI(RenderToolCalls(params))
		if !strings.Contains(live, stripANSI(widgets.LiveDot(blink))+" Agent") {
			t.Fatalf("blink %d: RenderToolCalls() = %q, want the blinking icon while the call runs unprompted", blink, live)
		}

		params.AwaitingApprovalID = call.ID
		frozen := stripANSI(RenderToolCalls(params))
		params.AwaitingApprovalID = ""

		if !strings.Contains(frozen, "●") {
			t.Fatalf("blink %d: RenderToolCalls() = %q, want a static bullet while the call waits on approval", blink, frozen)
		}
		if !strings.Contains(frozen, "● Agent") {
			t.Fatalf("blink %d: RenderToolCalls() = %q, agent row still blinks while it waits on approval", blink, frozen)
		}
	}
}

// The ctrl+o affordance is dead while a docked modal owns the keyboard: every
// key goes to the overlay, so the hint points at a shortcut that cannot reach
// the row offering it. That freeze is about keyboard ownership, not about which
// call is waiting, so it stays on the modal flag.
func TestRenderToolCallsDropsExpandHintUnderDockedModal(t *testing.T) {
	call := core.ToolCall{ID: "tc-1", Name: tool.ToolAgent, Input: `{"agent":"reviewer","prompt":"review it"}`}
	params := ToolCallsParams{
		ToolCalls:         []core.ToolCall{call},
		ResultMap:         map[string]ToolResultData{},
		PendingCalls:      []core.ToolCall{call},
		SpinnerView:       "⋯",
		Width:             100,
		Interactive:       true,
		DockedModalActive: true,
	}

	if got := stripANSI(RenderToolCalls(params)); strings.Contains(got, "ctrl+o") {
		t.Fatalf("RenderToolCalls() = %q, ctrl+o hint is dead while the modal owns the keyboard", got)
	}
}

// A permission prompt stops the call it is asking about, not the batch. The
// gated row says what it is waiting for; the sibling that was allowed to run
// keeps its spinner and its timer, because it really is executing.
func TestRenderToolCallsSeparatesAwaitingCallFromRunningSibling(t *testing.T) {
	gated := core.ToolCall{ID: "tc-1", Name: "Bash", Input: `{"command":"rm -rf build"}`}
	running := core.ToolCall{ID: "tc-2", Name: "Bash", Input: `{"command":"npm test"}`}
	batch := []core.ToolCall{gated, running}
	params := ToolCallsParams{
		ToolCalls:    batch,
		ResultMap:    map[string]ToolResultData{},
		ParallelMode: true,
		PendingCalls: batch,
		SpinnerView:  "⋯",
		Width:        100,
		// Both were stamped by their PreToolEvent before the prompt went out.
		ToolStartedAt: map[string]time.Time{
			"tc-1": time.Now().Add(-9 * time.Second),
			"tc-2": time.Now().Add(-9 * time.Second),
		},
		AwaitingApprovalID: gated.ID,
	}

	rendered := stripANSI(RenderToolCalls(params))
	gatedLabel := shellCallTitle(gated, params) + "(rm -rf build)"
	if !strings.Contains(rendered, "● "+gatedLabel+" · waiting for approval") {
		t.Fatalf("RenderToolCalls() = %q, want the gated row to report waiting instead of running", rendered)
	}
	if strings.Contains(rendered, gatedLabel+" · 9s") {
		t.Fatalf("RenderToolCalls() = %q, gated row is timing the user's deliberation", rendered)
	}
	if !strings.Contains(rendered, "⋯ "+shellCallTitle(running, params)+"(npm test) · 9s") {
		t.Fatalf("RenderToolCalls() = %q, want the sibling that was allowed to run to keep spinning and ticking", rendered)
	}
}

// Not every docked modal names a call: an AskUserQuestion prompt parks the call
// that asked it just as hard as a permission request does, but carries no tool
// call ID. With nothing to name, the rows keep the blunt freeze — otherwise the
// asked call spins and ticks the user's answer time, which is #440 by another
// route.
func TestRenderToolCallsFreezesEveryRowUnderModalNamingNoCall(t *testing.T) {
	asking := core.ToolCall{ID: "tc-1", Name: "AskUserQuestion", Input: `{"questions":[]}`}
	agentCall := core.ToolCall{ID: "tc-2", Name: tool.ToolAgent, Input: `{"agent":"reviewer","prompt":"review it"}`}
	batch := []core.ToolCall{asking, agentCall}
	params := ToolCallsParams{
		ToolCalls:    batch,
		ResultMap:    map[string]ToolResultData{},
		ParallelMode: true,
		PendingCalls: batch,
		SpinnerView:  "⋯",
		Width:        100,
		ToolStartedAt: map[string]time.Time{
			"tc-1": time.Now().Add(-9 * time.Second),
			"tc-2": time.Now().Add(-9 * time.Second),
		},
		// The question modal owns the screen, and no permission request named
		// a call.
		DockedModalActive: true,
	}

	for _, blink := range []int{0, 3} {
		params.Frame = blink
		rendered := stripANSI(RenderToolCalls(params))
		if strings.Contains(rendered, "⋯") {
			t.Fatalf("blink %d: RenderToolCalls() = %q, a row spins while the modal owns the screen", blink, rendered)
		}
		if strings.Contains(rendered, "· 9s") {
			t.Fatalf("blink %d: RenderToolCalls() = %q, a row is timing the user's answer", blink, rendered)
		}
		if strings.Contains(rendered, "waiting for approval") {
			t.Fatalf("blink %d: RenderToolCalls() = %q, no approval was asked for", blink, rendered)
		}
		if !strings.Contains(rendered, "● Agent") {
			t.Fatalf("blink %d: RenderToolCalls() = %q, agent row still blinks under the modal", blink, rendered)
		}
	}
}

// Waiting on the reply is reasoning's live mark, not the reply's ●: it never
// turns into the reply, and once the reply streams the bullet rests.
func TestRenderAssistantMessageWaitsOnTheReasoningMark(t *testing.T) {
	p := AssistantParams{StreamActive: true, IsLast: true, Width: 80}
	if out := stripANSI(RenderAssistantMessage(p)); strings.TrimSpace(out) != "✦ On it" {
		t.Fatalf("waiting on the first token should show the reasoning mark:\n%s", out)
	}
	for p.Frame = range 6 {
		if out := stripANSI(RenderAssistantMessage(p)); strings.TrimSpace(out) != "✦ On it" {
			t.Fatalf("frame %d: the waiting mark should breathe, not blink out:\n%s", p.Frame, out)
		}
	}
	p.Thinking, p.ThinkingDisplay = "Inspecting repository docs", setting.ThinkingDisplayFull
	p.Frame = 0
	if out := stripANSI(RenderAssistantMessage(p)); !strings.Contains(out, "Inspecting repository docs") || !strings.HasSuffix(strings.TrimSpace(out), "\n✦ On it") {
		t.Fatalf("the wait should hold below streaming reasoning:\n%s", out)
	}
	p.Content = "streaming reply"
	if out := stripANSI(RenderAssistantMessage(p)); strings.Contains(out, "Thinking") || strings.Count(out, "✦") != 1 || !strings.Contains(out, "● streaming reply") {
		t.Fatalf("a streaming reply should end the wait and rest on a plain bullet:\n%s", out)
	}
}

// A wait for the model is timed the way a running tool row is, so a long one
// reads as long rather than as stuck.
func TestRenderAssistantMessageTimesTheWait(t *testing.T) {
	p := AssistantParams{StreamActive: true, IsLast: true, Width: 80}
	if out := stripANSI(RenderAssistantMessage(p)); strings.TrimSpace(out) != "✦ On it" {
		t.Fatalf("an unstamped wait should show no timer:\n%s", out)
	}
	p.WaitStartedAt = time.Now().Add(-12 * time.Second)
	if out := stripANSI(RenderAssistantMessage(p)); strings.TrimSpace(out) != "✦ On it · 12s" {
		t.Fatalf("a 12s wait should be timed:\n%s", out)
	}
}

func TestRenderSideAnswerWrapsWithoutPadding(t *testing.T) {
	out := RenderSideAnswer(strings.Repeat("问题", 20), "answer\n\n"+strings.Repeat("回复", 18), 30, nil)
	lines := strings.Split(strings.TrimSuffix(xansi.Strip(out), "\n"), "\n")
	if len(lines) < 6 || !strings.HasPrefix(lines[0], "○ btw · 问题") || !strings.HasPrefix(lines[1], "        问题") {
		t.Fatalf("question must wrap under its first row:\n%s", strings.Join(lines, "\n"))
	}
	for _, l := range lines {
		if l != strings.TrimRight(l, " ") || lipgloss.Width(l) >= 30 || strings.HasPrefix(l, "│") {
			t.Fatalf("misaligned or overflowing btw row: %q", l)
		}
	}
	if !slices.Contains(lines, "  answer") || !slices.Contains(lines, "") {
		t.Fatalf("answer should be indented with a clean paragraph break: %q", lines)
	}
}

func TestRenderSidePendingAnimatesOnlyTheQuestionMarker(t *testing.T) {
	for frame, mark := range []string{"○", "●", "○"} {
		if got := xansi.Strip(RenderSidePending("Quick question?", frame, 60)); got != mark+" btw · Quick question?\n" {
			t.Fatalf("frame %d: got %q", frame, got)
		}
	}
	if got := xansi.Strip(RenderSideAnswer("Quick question?", "A short answer.", 60, nil)); got != "○ btw · Quick question?\n  A short answer.\n" {
		t.Fatalf("settled answer layout: %q", got)
	}
}

// A recap drawn live is cut at the screen edge, so it wraps itself, every
// line inside the width and under the gutter.
func TestRenderRecapWraps(t *testing.T) {
	out := RenderRecap("※", strings.Repeat("plan ", 12), strings.Repeat("word ", 20)+"\nNext action", 30)
	lines := strings.Split(strings.TrimRight(xansi.Strip(out), "\n"), "\n")
	if len(lines) < 5 || !strings.HasPrefix(lines[0], "※ ") {
		t.Fatalf("recap did not wrap into paragraph and facts: %q", lines)
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > 30 {
			t.Fatalf("line %q is %d wide, want <= 30", line, w)
		}
		if i > 0 && !strings.HasPrefix(line, continuationGutter) {
			t.Fatalf("continuation line %q lost the recap gutter", line)
		}
	}
}

func TestRenderRecapItalicBody(t *testing.T) {
	out := RenderRecap("※", "plan 1/2", "Next step", 80)
	if !strings.Contains(out, "\x1b[3;") {
		t.Fatalf("recap body should be italic: %q", out)
	}
	if strings.Contains(out, "\n  \x1b[3;") {
		t.Fatalf("recap facts should stay upright: %q", out)
	}
	if plain := xansi.Strip(out); plain != "※ Next step\n  plan 1/2\n" {
		t.Fatalf("recap layout = %q", plain)
	}
}

// A running shell row keeps an open guide over its last N output lines. A
// settled success closes its last line; failures retain a wrapped diagnostic
// tail and close on their truthful error status.
func TestRenderToolCallsShellOutputPreview(t *testing.T) {
	call := core.ToolCall{ID: "cmd", Name: "Bash", Input: `{"command":"make"}`}
	output := "one\ntwo\nthree\nfour\n"
	preview := func(p ToolCallsParams) []string {
		var rows []string
		for line := range strings.SplitSeq(stripANSI(RenderToolCalls(p)), "\n") {
			for _, prefix := range []string{"  │ ", "  └ "} {
				if text, ok := strings.CutPrefix(line, prefix); ok && !strings.HasPrefix(text, "…") && !strings.HasPrefix(text, "failed") {
					rows = append(rows, text)
				}
			}
		}
		return rows
	}
	running := ToolCallsParams{
		ToolCalls: []core.ToolCall{call}, Width: 80, BashPreviewLines: 3,
		ToolStartedAt: map[string]time.Time{"cmd": time.Now().Add(-2 * time.Second)},
		ToolProgress:  map[string]ToolProgress{"cmd": {Counter: "4 lines", Tail: output, LineCount: 4}},
	}
	failed := ToolCallsParams{
		ToolCalls: []core.ToolCall{call}, Width: 80, BashPreviewLines: 3,
		ResultMap: map[string]ToolResultData{"cmd": {ToolName: "Bash", Content: output, IsError: true, Details: toolresult.BashDetails{Error: "exit code 2", LineCount: 4, Tail: output}}},
	}
	if got := preview(running); strings.Join(got, ",") != "two,three,four" {
		t.Errorf("running: preview = %q, want the last 3 lines", got)
	}
	running.BashPreviewLines = 10
	if got := preview(running); len(got) != 4 {
		t.Errorf("running: preview of 4 lines with room for 10 = %q, want 4 rows", got)
	}
	running.BashPreviewLines = 0
	if got := preview(running); len(got) != 0 {
		t.Errorf("running: preview with 0 lines = %q, want none", got)
	}
	running.BashPreviewLines = 3
	for _, n := range []int{0, 3} {
		failed.BashPreviewLines = n
		if got := preview(failed); strings.Join(got, ",") != "one,two,three,four" {
			t.Errorf("failed with %d preview lines = %q, want every line", n, got)
		}
	}
	long := strings.Repeat("word ", 30)
	failed.ResultMap["cmd"] = ToolResultData{ToolName: "Bash", Content: long, IsError: true, Details: toolresult.BashDetails{Error: "exit code 2", LineCount: 1, Tail: long}}
	if got := preview(failed); len(got) < 2 || strings.Count(strings.Join(got, ""), "word") != 30 {
		t.Errorf("a failure's long line should wrap whole, got %q", got)
	}
	if out := stripANSI(RenderToolCalls(running)); !strings.Contains(out, "· 4 lines") || strings.Contains(out, "lines\none") {
		t.Errorf("the running row should carry only the counter beside its timer:\n%s", out)
	}
	succeeded := ToolCallsParams{
		ToolCalls: []core.ToolCall{call}, Width: 80, BashPreviewLines: 3,
		ResultMap: map[string]ToolResultData{"cmd": {ToolName: "Bash", Content: output, Details: toolresult.BashDetails{LineCount: 4}}},
	}
	if got, out := preview(succeeded), stripANSI(RenderToolCalls(succeeded)); strings.Join(got, ",") != "two,three,four" || !strings.Contains(out, "  │ … 1 earlier line\n") || strings.Contains(out, "last 3 of") {
		t.Errorf("a successful command should show its bounded tail and real count:\n%s", out)
	}
	succeeded.BashPreviewLines = 4
	succeeded.ResultMap["cmd"] = ToolResultData{ToolName: "Bash", Content: output, Details: toolresult.BashDetails{LineCount: 4, Tail: output}}
	if out := stripANSI(RenderToolCalls(succeeded)); !strings.HasSuffix(out, "  │ one\n  │ two\n  │ three\n  └ four\n") {
		t.Errorf("a success that fits the preview should stay shown, closed by its last line:\n%s", out)
	}
}

// The finished row counts the real output from its details, and a failed one
// previews its real end: the text can be cut short, list stderr after stdout,
// or be the "(no output)" placeholder.
func TestRenderBashResultUsesDetailsForCountAndEnd(t *testing.T) {
	render := func(content string, d toolresult.BashDetails) string {
		return stripANSI(renderBashToolResultInline(ToolResultData{ToolName: "Bash", Content: content, Details: d, Width: 80}))
	}
	if cut := render("line 1\nline 2\n... (output truncated)", toolresult.BashDetails{LineCount: 8000}); strings.Contains(cut, "│") || !strings.Contains(cut, "└ completed") {
		t.Errorf("cut output that succeeded should fold to its real count:\n%s", cut)
	}
	failed := stripANSI(renderBashToolResultInline(ToolResultData{ToolName: "Bash", IsError: true, Width: 80,
		Content: "a\nb\nerr", Details: toolresult.BashDetails{Error: "exit code 1", LineCount: 3, Tail: "a\nerr\nb\n"}}))
	if !strings.Contains(failed, "│ err\n  │ b\n") || !strings.Contains(failed, "exit code 1") {
		t.Errorf("a failure should keep its end as it interleaved:\n%s", failed)
	}
	if none := render("(no output)", toolresult.BashDetails{}); strings.Contains(none, "│") || !strings.Contains(none, "└ no output") {
		t.Errorf("no output should show no rows:\n%s", none)
	}
	if bg := render("Task started in background.\nkill -TERM -- -1", toolresult.BashDetails{TaskID: "bash-1"}); strings.Contains(bg, "│") || !strings.Contains(bg, "└ started in background · bash-1") {
		t.Errorf("a background start is not output to preview:\n%s", bg)
	}
}

// A preview line is cut to the width, never wrapped, so the preview is never
// taller than its line count.
func TestRenderOutputPreviewIsPlainText(t *testing.T) {
	out := renderOutputPreview("\x1b[31mFAIL\x1b[0m rest", 3, 40, toolresult.BashDetails{}, false)
	if strings.Contains(out, "[31m") || strings.Contains(out, "[0m rest") {
		t.Fatalf("the output's own escapes should not reach the preview: %q", out)
	}
}

func TestRenderOutputPreviewCutsLongLines(t *testing.T) {
	out := stripANSI(renderOutputPreview(strings.Repeat("x", 200), 3, 40, toolresult.BashDetails{}, false))
	if rows := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); len(rows) != 1 || lipgloss.Width(rows[0]) > 40 || !strings.HasSuffix(rows[0], "…") {
		t.Fatalf("a long line should be one cut row: %q", out)
	}
}

func TestStreamingTailLaysOutOnlyViewportRows(t *testing.T) {
	long := "The quick-brown fox jumps over https://example.com/a/very/long/path/that/keeps/going/and/going and well-known words"
	for name, content := range map[string]string{
		"code":    "```go\n" + strings.Repeat("\tx := compute(a, b) // comment\n", 300),
		"unicode": "中文开头\n" + strings.Repeat(long+"\n", 80),
	} {
		t.Run(name, func(t *testing.T) {
			p := AssistantParams{Content: content, StreamActive: true, IsLast: true, Width: 60}
			full := strings.Split(strings.TrimRight(RenderAssistantMessage(p), "\n"), "\n")
			p.ViewportRows = 20
			bounded := strings.Split(strings.TrimRight(RenderAssistantMessage(p), "\n"), "\n")
			if len(bounded) <= p.ViewportRows || len(bounded) >= len(full) {
				t.Fatalf("bounded tail has %d rows, full %d", len(bounded), len(full))
			}
			if got, want := strings.Join(bounded[len(bounded)-p.ViewportRows:], "\n"), strings.Join(full[len(full)-p.ViewportRows:], "\n"); got != want {
				t.Fatalf("visible rows changed:\ngot  %q\nwant %q", got, want)
			}
			if strings.Contains(bounded[0], "●") {
				t.Fatalf("a cut tail must not restart the bullet: %q", bounded[0])
			}
		})
	}
}
