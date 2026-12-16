package chat

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestReadSourceInTranscript(t *testing.T) {
	const content = "     1\tleft\rright\n     2\t\nMore lines available."
	result := core.ChatMessage{Role: core.ChatUser, Expanded: true, ToolResult: &core.ToolResult{ToolCallID: "read", ToolName: "Read", Content: ai.TextContent(content)}}
	for _, paired := range []bool{false, true} {
		msgs := []core.ChatMessage{result}
		if paired {
			msgs = append([]core.ChatMessage{{Role: core.ChatAssistant, ToolCalls: []core.ToolCall{{ID: "read", Name: "Read", Input: `{"file_path":"sample.txt"}`}}}}, msgs...)
		}
		p := RenderContext{Messages: msgs, Width: 32, InlinedResults: PrecomputeInlinedResults(msgs, 0)}
		got := xansi.Strip(RenderMessageRange(p, 0, len(msgs), false))
		if !strings.Contains(got, "2 lines") || !strings.Contains(got, "left␍right") || !strings.Contains(got, "     2") || !strings.Contains(got, "More lines available.") || strings.Contains(got, "\r") {
			t.Errorf("paired %t: %q", paired, got)
		}
	}
}

func TestFailedEditTabPreview(t *testing.T) {
	profile, dark := lipgloss.Writer.Profile, widgets.IsDarkBackground()
	lipgloss.Writer.Profile = colorprofile.TrueColor
	t.Cleanup(func() {
		lipgloss.Writer.Profile = profile
		if dark {
			widgets.InitTheme("dark")
		} else {
			widgets.InitTheme("light")
		}
	})
	data := ToolResultData{IsError: true, Width: 12, Content: "Error: miss", ToolInput: `{"old_string":"\tabcdef","new_string":"\tuvwxyz"}`}
	for _, theme := range []string{"dark", "light"} {
		widgets.InitTheme(theme)
		got := renderNestedFileChangeResultInline(data)
		want := ""
		for _, row := range []string{"  -     abcd", "  - ef", "  +     uvwx", "  + yz", "  ┊ miss"} {
			want += toolResultStyle.Render(row) + "\n"
		}
		want += errorStyle.Render("  └ failed") + "\n"
		if got != want {
			t.Errorf("%s: got %q, want %q", theme, xansi.Strip(got), xansi.Strip(want))
		}
	}
}

func TestNestedGenericSizeIncludesTerminator(t *testing.T) {
	for _, tc := range []struct{ tool, content, want string }{{"WebFetch", "é\n", "3 B"}, {"Grep", "match\n\n", "2 lines"}} {
		data := ToolResultData{ToolName: tc.tool, Content: tc.content, Width: 12}
		got := renderNestedGenericToolResultInline(data)
		if want := toolResultStyle.Render("  └ "+tc.want) + "\n"; got != want {
			t.Errorf("%s: got %q, want %q", tc.tool, got, want)
		}
	}
}

func TestStandalonePlainEditSummary(t *testing.T) {
	data := ToolResultData{ToolName: "Edit", Content: "Edited src/copy(old).go (1 replacement(s), +1 -1)"}
	got := xansi.Strip(renderFileChangeResultInline(data))
	want := "  " + toolResultIcon(false) + "  Edit → 1 replacement(s), +1 -1\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestReadBodyShowsLiteralCarriageReturn(t *testing.T) {
	data := ToolResultData{Content: "     2\tleft\rright\n", Width: 40}
	compact := xansi.Strip(renderNestedReadResultInline(data))
	data.Expanded = true
	expanded := xansi.Strip(renderNestedReadResultInline(data))
	if strings.Contains(compact, "left") || !strings.Contains(compact, "1 line") || !strings.HasSuffix(expanded, compact) || !strings.Contains(expanded, "  ┊      2    left␍right") {
		t.Fatalf("compact %q, expanded %q", compact, expanded)
	}
}

// A carriage return left in the line lands inside the "┊" gutter, and the
// terminal restarts the row at column 0. git rebase is where people see it.
func TestNestedToolBodyDropsOverwrittenProgress(t *testing.T) {
	body := renderNestedToolBody("Rebasing (1/1)\rAuto-merging f.txt\nCONFLICT (content): Merge conflict", 80)

	if strings.Contains(body, "\r") {
		t.Fatalf("a carriage return reached the frame: %q", body)
	}
	if strings.Contains(body, "Rebasing (1/1)") {
		t.Errorf("overwritten progress was rendered: %q", body)
	}
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		if !strings.HasPrefix(xansi.Strip(line), "  ┊ ") && strings.TrimSpace(xansi.Strip(line)) != "" {
			t.Errorf("line escaped the gutter: %q", line)
		}
	}
	for _, want := range []string{"Auto-merging f.txt", "CONFLICT (content): Merge conflict"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lost %q: %q", want, body)
		}
	}
}

// CRLF is a line ending, not an overwrite: the text before it is what was shown.
func TestNestedToolBodyKeepsCRLFContent(t *testing.T) {
	body := renderNestedToolBody("first line\r\nsecond line\r", 80)
	for _, want := range []string{"first line", "second line"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lost %q: %q", want, body)
		}
	}
}

// A row wider than the terminal is wrapped here, gutter and all: left to the
// terminal, the continuation restarts at column 0 outside the "┊" connector.
func TestNestedToolBodyWrapsLongRowsInsideGutter(t *testing.T) {
	const width = 40
	long := "test\tpending\t0\thttps://github.com/genai-io/san/actions/runs/34793367902/job/103821690303"
	body := renderNestedToolBody(long, width)

	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("long row was not wrapped: %q", body)
	}
	var joined strings.Builder
	for _, line := range lines {
		plain := xansi.Strip(line)
		if !strings.HasPrefix(plain, "  ┊ ") {
			t.Errorf("continuation escaped the gutter: %q", plain)
		}
		if w := lipgloss.Width(plain); w > width {
			t.Errorf("row is %d cells wide, terminal is %d: %q", w, width, plain)
		}
		joined.WriteString(strings.TrimPrefix(plain, "  ┊ "))
	}
	// A break eats the whitespace it lands on, so compare everything else.
	if got, want := strings.Join(strings.Fields(joined.String()), ""), strings.Join(strings.Fields(long), ""); got != want {
		t.Errorf("wrapped rows lost content:\n got %q\nwant %q", got, want)
	}
}

func TestNestedToolBodyKeepsContinuousRailAndNormalizesBlankLines(t *testing.T) {
	// Leading/trailing blanks, whitespace-only rows, ANSI-styled blank rows,
	// zero-width-only rows, and consecutive blank runs all normalize to at most
	// one clean continuous "  ┊" separator row.
	raw := "\n  \n\u200b\n" +
		"Found 2 results for: test\n\n\n\x1b[38;5;240m   \x1b[0m\n\ufeff\n" +
		"- [First](https://example.com/1)\n  Snippet one\n\n\n" +
		"- [Second](https://example.com/2)\n  Snippet two\n\n   \n\u200b\n"
	got := xansi.Strip(renderNestedToolBody(raw, 80))
	want := strings.Join([]string{
		"  ┊ Found 2 results for: test",
		"  ┊",
		"  ┊ - [First](https://example.com/1)",
		"  ┊   Snippet one",
		"  ┊",
		"  ┊ - [Second](https://example.com/2)",
		"  ┊   Snippet two",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("normalized nested body:\ngot:\n%q\nwant:\n%q", got, want)
	}

	// Whitespace/zero-width/ANSI-only content adds no decorative rail row.
	for _, empty := range []string{"", "   \n\t\n", "\u200b\n\x1b[0m  \x1b[0m\n"} {
		if b := renderNestedToolBody(empty, 80); b != "" {
			t.Errorf("visually empty content %q rendered %q, want empty", empty, b)
		}
	}

	// Right-padded lines must not spill a phantom blank rail row on wrap.
	padded := strings.Repeat("a", 20) + strings.Repeat(" ", 20)
	wrapped := xansi.Strip(renderNestedToolBody(padded, 24))
	if lines := strings.Split(strings.TrimSuffix(wrapped, "\n"), "\n"); len(lines) != 1 {
		t.Fatalf("right-padded line spilled extra blank row: %q", wrapped)
	}

	// Narrow widths must not overflow or emit whitespace-only rows on blank separators.
	for _, w := range []int{1, 2, 3, 4} {
		narrow := xansi.Strip(renderNestedToolBody("a\n\nb", w))
		rows := strings.Split(strings.TrimSuffix(narrow, "\n"), "\n")
		if len(rows) != 3 {
			t.Fatalf("width %d: got %d rows: %q", w, len(rows), narrow)
		}
		if rw := lipgloss.Width(rows[1]); rw > w {
			t.Errorf("width %d: blank rail row %q overflowed (%d > %d)", w, rows[1], rw, w)
		}
		if w < lipgloss.Width(nestedBodyBlankPrefix) && rows[1] != "" {
			t.Errorf("width %d: blank separator = %q, want empty row without trailing spaces", w, rows[1])
		}
		if w >= lipgloss.Width(nestedBodyBlankPrefix) && rows[1] != nestedBodyBlankPrefix {
			t.Errorf("width %d: blank separator = %q, want %q", w, rows[1], nestedBodyBlankPrefix)
		}
	}
}

func TestExpandedWebAndAgentResultsKeepContinuousRail(t *testing.T) {
	// WebFetch expanded output with consecutive blank lines and sorted args.
	fetchCall := core.ToolCall{ID: "f1", Name: "WebFetch", Input: `{"url":"https://example.com/doc","format":"markdown"}`}
	fetchRendered := xansi.Strip(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{fetchCall},
		Width:     80,
		ResultMap: map[string]ToolResultData{
			fetchCall.ID: {
				ToolName: "WebFetch",
				Content:  "\n\nTitle\n\n\n\nBody paragraph\n\n",
				Expanded: true,
			},
		},
	}))
	wantFetch := "● WebFetch\n    format: markdown\n    url: https://example.com/doc\n  ┊ Title\n  ┊\n  ┊ Body paragraph\n  └ "
	if !strings.HasPrefix(fetchRendered, wantFetch) {
		t.Fatalf("expanded WebFetch:\ngot:\n%q\nwant prefix:\n%q", fetchRendered, wantFetch)
	}

	// Agent expanded result with Markdown paragraphs keeps continuous "  ┊" down to "  └ Finished".
	agentCall := core.ToolCall{ID: "a1", Name: "Agent", Input: `{"name":"reviewer","description":"Check docs","prompt":"\n\nInspect\n\n\nVerify\n\n"}`}
	agentRendered := xansi.Strip(RenderToolCalls(ToolCallsParams{
		ToolCalls:         []core.ToolCall{agentCall},
		ToolCallsExpanded: true,
		Width:             80,
		MDRenderer:        NewMDRenderer(80),
		ResultMap: map[string]ToolResultData{
			agentCall.ID: {
				ToolName: "Agent",
				Content:  "First paragraph\n\n\nSecond paragraph\n",
				Expanded: true,
				Details:  toolresult.AgentDetails{Activity: []string{"Read(doc.md)"}},
				RenderMarkdown: func(s string, _ int) string {
					return "\x1b[0m\nFirst paragraph\n\n\x1b[38;5;240m   \x1b[0m\nSecond paragraph\n\n"
				},
			},
		},
	}))
	for _, line := range strings.Split(strings.TrimSuffix(agentRendered, "\n"), "\n") {
		if strings.TrimSpace(line) == "" && line != "" {
			t.Errorf("expanded Agent emitted whitespace-only row: %q", line)
		}
	}
	if !strings.Contains(agentRendered, "        Inspect\n\n        Verify\n") {
		t.Errorf("expanded Agent prompt did not normalize consecutive blank lines:\n%q", agentRendered)
	}
	if !strings.Contains(agentRendered, "  ┊ Read(doc.md)\n  ┊ First paragraph\n  ┊\n  ┊ Second paragraph\n  └ Finished") {
		t.Errorf("expanded Agent result broke rail or failed to collapse blank lines:\n%q", agentRendered)
	}

	// AgentEnvelope expanded multi-paragraph body keeps continuous "  ┊".
	envContent := `<task-notification task-id="t1" status="completed" description="Review">Line 1` + "\n\n\n\nLine 2\n\n</task-notification>"
	envRendered := xansi.Strip(RenderAgentEnvelope(envContent, RenderContext{Width: 80}, true))
	if !strings.Contains(envRendered, "  ┊ Task ID: t1\n  ┊ Line 1\n  ┊\n  ┊ Line 2\n") {
		t.Errorf("expanded AgentEnvelope broke rail or failed to normalize blanks:\n%q", envRendered)
	}

	// SendMessage expanded multi-paragraph body keeps continuous "  ┊".
	msgCall := core.ToolCall{ID: "m1", Name: "SendMessage", Input: `{"to":"@web","subject":"API","message":"\n\nPart 1\n\n\nPart 2\n\n"}`}
	msgRendered := xansi.Strip(RenderToolCalls(ToolCallsParams{
		ToolCalls:         []core.ToolCall{msgCall},
		ToolCallsExpanded: true,
		Width:             80,
		ResultMap: map[string]ToolResultData{
			msgCall.ID: {ToolName: "SendMessage", Content: "Queued · delivery next turn", Expanded: true},
		},
	}))
	if !strings.Contains(msgRendered, "  ┊ Subject: API\n  ┊ Part 1\n  ┊\n  ┊ Part 2\n") {
		t.Errorf("expanded SendMessage broke rail or failed to normalize blanks:\n%q", msgRendered)
	}
}
