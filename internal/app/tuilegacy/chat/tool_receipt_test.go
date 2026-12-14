package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

func TestWebSearchCompactResults(t *testing.T) {
	const query = "benchmark leaderboard 多语言长查询"
	input, err := json.Marshal(map[string]string{"query": query})
	if err != nil {
		t.Fatal(err)
	}
	call := core.ToolCall{ID: "search", Name: tool.ToolWebSearch, Input: string(input)}
	for _, tc := range []struct{ header, summary string }{
		{"Found 10 results for: ", "10 results"},
		{"Found 1 result for: ", "1 result"},
		{"No results found for: ", "No results"},
	} {
		t.Run(tc.summary, func(t *testing.T) {
			p := ToolCallsParams{Width: 34, ToolCalls: []core.ToolCall{call}, ResultMap: map[string]ToolResultData{
				call.ID: {ToolName: call.Name, Content: tc.header + query + "\n\nA snippet\nwith more than one line.\n"},
			}}
			got := ansi.Strip(RenderToolCalls(p))
			if strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, " · "+tc.summary+"\n") || ansi.StringWidth(strings.TrimSuffix(got, "\n")) > p.Width {
				t.Fatalf("compact result lost the count or overflowed: %q", got)
			}
			data := p.ResultMap[call.ID]
			data.Decision = &core.JudgeDecision{Approved: true}
			p.ResultMap[call.ID] = data
			if got := ansi.Strip(RenderToolCalls(p)); !strings.Contains(got, "  ↳  autopilot · approved\n  └ "+tc.summary+"\n") {
				t.Fatalf("judge decision must precede the result: %q", got)
			}
			data.Decision = nil
			data.Expanded = true
			p.ResultMap[call.ID] = data
			p.Width = 90
			if got := ansi.Strip(RenderToolCalls(p)); !strings.Contains(got, "query: "+query) || !strings.Contains(got, "with more than one line.") {
				t.Fatalf("expansion lost the query or results: %q", got)
			}
		})
	}
}

func TestSkillCompactReceipt(t *testing.T) {
	call := core.ToolCall{ID: "skill", Name: tool.ToolSkill, Input: `{"skill":"benchmark-review"}`}
	data := ToolResultData{ToolName: call.Name, Content: `<skill-invocation name="benchmark-review">` + "\nCompare published results.\n</skill-invocation>"}
	p := ToolCallsParams{Width: 80, ToolCalls: []core.ToolCall{call}, ResultMap: map[string]ToolResultData{call.ID: data}}
	if got := ansi.Strip(RenderToolCalls(p)); got != "● Skill benchmark-review · Loaded\n" {
		t.Fatalf("unexpected compact receipt: %q", got)
	}
	data.Expanded = true
	p.ResultMap[call.ID] = data
	if got := ansi.Strip(RenderToolCalls(p)); !strings.Contains(got, "skill: benchmark-review") || !strings.Contains(got, "Compare published results.") {
		t.Fatalf("skill expansion lost its input or instructions: %q", got)
	}
	p.ResultMap[call.ID] = ToolResultData{ToolName: call.Name, Content: `<skill-already-loaded name="benchmark-review">` + "\nFollow those instructions directly.\n</skill-already-loaded>"}
	if got := ansi.Strip(RenderToolCalls(p)); got != "● Skill benchmark-review · Already loaded\n" {
		t.Fatalf("redundant load must not claim a fresh load: %q", got)
	}
}

func TestSkillAutoApprovedReceipt(t *testing.T) {
	call := core.ToolCall{ID: "skill", Name: tool.ToolSkill, Input: `{"skill":"benchmark-review"}`}
	for _, tc := range []struct{ status, content string }{
		{"Loaded", `<skill-invocation name="benchmark-review">` + "\nCompare published results.\n</skill-invocation>"},
		{"Already loaded", `<skill-already-loaded name="benchmark-review">` + "\nFollow those instructions directly.\n</skill-already-loaded>"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			data := ToolResultData{ToolName: call.Name, Content: tc.content,
				Decision: &core.JudgeDecision{Approved: true, Reason: "only reads instructions"}}
			p := ToolCallsParams{ToolCalls: []core.ToolCall{call}, ResultMap: map[string]ToolResultData{call.ID: data}}
			want := "● Skill benchmark-review · " + tc.status + "\n  ↳  autopilot · approved\n"
			for _, width := range []int{80, 42} {
				p.Width = width
				if got := ansi.Strip(RenderToolCalls(p)); got != want {
					t.Fatalf("width %d: expected one Skill row and one Autopilot note: %q", width, got)
				}
			}
			data.Decision = &core.JudgeDecision{Reason: "needs your confirmation"}
			p.Width, p.ResultMap[call.ID] = 80, data
			if got := ansi.Strip(RenderToolCalls(p)); got != "● Skill benchmark-review · "+tc.status+"\n  ↳  autopilot · escalated · needs your confirmation\n" {
				t.Fatalf("escalation must keep the reason and load status: %q", got)
			}
			data.Decision = &core.JudgeDecision{Approved: true, Reason: "only reads instructions"}
			data.Expanded = true
			p.ResultMap[call.ID] = data
			if got := ansi.Strip(RenderToolCalls(p)); !strings.Contains(got, "  ↳  autopilot · approved · only reads instructions\n  ⎿  "+tc.status+": benchmark-review\n") {
				t.Fatalf("expanded receipt lost the reason or actual load status: %q", got)
			}
		})
	}
}

func TestBackgroundShellKeepsCommandWhenDescriptionIsLong(t *testing.T) {
	call := core.ToolCall{ID: "launch", Name: tool.ToolBash, Input: `{"command":"pnpm test","description":"Run the full workspace suite with coverage enabled"}`}
	data := ToolResultData{ToolName: call.Name, Details: toolresult.BashDetails{TaskID: "task-a12"}}
	p := ToolCallsParams{Width: 50, ToolCalls: []core.ToolCall{call}, ResultMap: map[string]ToolResultData{call.ID: data}}
	got := ansi.Strip(RenderToolCalls(p))
	if strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "● Bash(pnpm test) (Run") || !strings.HasSuffix(got, " · Background\n") || ansi.StringWidth(strings.TrimSuffix(got, "\n")) > p.Width {
		t.Fatalf("a long description must shorten instead of pushing the command into a block: %q", got)
	}
}

func TestBackgroundLaunchCompactAndExpanded(t *testing.T) {
	const taskID = "task-a12"
	const script = "Get-Content ./results.json -Raw\n  Write-Output 'Keep   spacing'"
	for _, tc := range []struct {
		name, input, content, want string
		details                    any
	}{
		{tool.ToolAgent, `{"name":"reviewer","description":"Verify sources"}`, "", "● reviewer: Verify sources · Background", toolresult.AgentDetails{TaskID: taskID}},
		{tool.ToolAgent, `{"name":"reviewer","description":"Verify sources"}`, "Agent started in background.\nTask ID: " + taskID, "● reviewer: Verify sources · Background", nil},
		{tool.ToolBash, `{"command":"pnpm test"}`, "", "● zsh(pnpm test) · Background", toolresult.BashDetails{TaskID: taskID, ShellLabel: "zsh"}},
		{tool.ToolPowerShell, `{"command":"Get-Content ./results.json -Raw\n  Write-Output 'Keep   spacing'","description":"Export report"}`, "", "● pwsh (Export report) · Background", toolresult.BashDetails{TaskID: taskID, ShellLabel: "pwsh"}},
	} {
		call := core.ToolCall{ID: "launch", Name: tc.name, Input: tc.input}
		data := ToolResultData{ToolName: tc.name, Content: tc.content, Details: tc.details}
		p := ToolCallsParams{Width: 50, ToolCalls: []core.ToolCall{call}, ResultMap: map[string]ToolResultData{call.ID: data}}
		want := tc.want + "\n"
		if tc.name == tool.ToolPowerShell {
			want += ansi.Strip(widgets.RenderCommandBlock(script, p.Width))
		}
		if got := ansi.Strip(RenderToolCalls(p)); got != want {
			t.Errorf("%s: compact launch = %q, want %q", tc.name, got, want)
		}
		data.Expanded = true
		p.ResultMap[call.ID] = data
		if got := ansi.Strip(RenderToolCalls(p)); !strings.Contains(got, taskID) || strings.Contains(got, " · Background\n") {
			t.Errorf("%s: expanded launch must show task ID instead of inline receipt: %q", tc.name, got)
		}
	}
}
