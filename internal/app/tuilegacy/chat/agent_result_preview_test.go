package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestAgentPreviewExcludesGeneratedTaskIDFromBudget(t *testing.T) {
	for _, suffix := range []string{"", "\n\nAgentID: child\n\nTranscript: /tmp/child.jsonl"} {
		for _, width := range []int{32, 80} {
			response := "First finding\n\nSecond finding\n\nThird finding\n\nFourth finding"
			content := response + "\n\nTask ID: task-123" + suffix
			data := ToolResultData{ToolName: "Agent", Content: content, Width: width, AgentPreviewLines: 3,
				Details: toolresult.AgentDetails{Response: &response, Identity: toolresult.AgentIdentity{ID: "task-123"}}}
			got := ansi.Strip(RenderToolResultInline(data, nil))
			if got != "  ┊ … (1)\n  ┊ Second finding\n  ┊ Third finding\n  └ Fourth finding\n" {
				t.Fatalf("metadata consumed the preview budget: %q", got)
			}
			if data.Content != content {
				t.Fatal("preview changed the model's result")
			}
			encoded, err := json.Marshal(data.Details)
			if err != nil {
				t.Fatal(err)
			}
			var restored toolresult.AgentDetails
			if err := json.Unmarshal(encoded, &restored); err != nil {
				t.Fatal(err)
			}
			data.Details = restored
			if resumed := ansi.Strip(RenderToolResultInline(data, nil)); resumed != got {
				t.Fatalf("persisted response changed preview: %q", resumed)
			}
			data.Expanded = true
			expanded := ansi.Strip(RenderToolResultInline(data, nil))
			if !strings.Contains(expanded, "Task ID: task-123") {
				t.Fatalf("expanded result lost its task ID: %q", expanded)
			}
		}
	}
}

func TestAgentPreviewPreservesTaskIDInProse(t *testing.T) {
	for _, content := range []string{
		"Task ID: task-123\nThis is a finding",
		"Finding\n\nTask ID: another-task",
		"Finding mentions Task ID: task-123",
		"Finding\n\nTask ID: task-123",
		"Finding\n\nAgentID: child\n\nTranscript: /tmp/child.jsonl",
	} {
		data := ToolResultData{ToolName: "Agent", Content: content + "\n\nTask ID: task-123", Width: 80, AgentPreviewLines: 5,
			Details: toolresult.AgentDetails{Response: &content}}
		got := ansi.Strip(RenderToolResultInline(data, nil))
		want := ansi.Strip(renderAgentResponsePreview(content, 80, nil, 5))
		if got != want {
			t.Fatalf("changed worker prose: %q, want %q", got, want)
		}
	}
	empty := ""
	data := ToolResultData{ToolName: "Agent", Content: "Task ID: task-123", Width: 80, AgentPreviewLines: 3,
		Details: toolresult.AgentDetails{Response: &empty}}
	if got := ansi.Strip(RenderToolResultInline(data, nil)); got != "" {
		t.Fatalf("metadata-only result should not become prose: %q", got)
	}
}

func TestAgentResultPreviewBudget(t *testing.T) {
	for _, width := range []int{32, 40, 100} {
		for _, structured := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/structured=%t", width, structured), func(t *testing.T) {
				body := "HIDDEN_HEAD_SENTINEL\n\nFirst finding\n\nSecond finding\n\nThird finding\n\nFourth finding\n\nFifth finding"
				data := ToolResultData{AgentPreviewLines: 3, ToolName: "Agent", Content: body + "\n\nAgentID: child\n\nTranscript: /tmp/child.jsonl", Width: width, ToolInput: `{"name":"reviewer","description":"Review security boundaries"}`}
				if structured {
					data.Details = toolresult.AgentDetails{ToolUses: 7, Model: "private-model", Activity: []string{"Read(private.go)"}}
				} else {
					data.Content = "Agent: reviewer\nToolUses: 7\nModel: private-model\nProcess: 0\n\n" + data.Content
				}
				got := ansi.Strip(RenderToolResultInline(data, nil))
				rows := previewNonblankRows(got)
				if len(rows) != 4 {
					t.Fatalf("want omission row and three tail rows, got %d: %q", len(rows), got)
				}
				for _, row := range rows {
					if ansi.StringWidth(row) > width {
						t.Fatalf("overflow at width %d: %q", width, row)
					}
				}
				if strings.Join(rows, "\n") != "  ┊ … (3)\n  ┊ Third finding\n  ┊ Fourth finding\n  └ Fifth finding" {
					t.Fatalf("preview must preserve the last three lines: %q", got)
				}
				for _, absent := range []string{"HIDDEN_HEAD_SENTINEL", "First", "Second", "AgentID:", "Transcript:", "ToolUses:", "private-model", "private.go", "omitted", "Finished", "Done"} {
					if strings.Contains(got, absent) {
						t.Errorf("compact leaked %q: %q", absent, got)
					}
				}
				data.Expanded = true
				expanded := ansi.Strip(RenderToolResultInline(data, NewMDRenderer(width)))
				if !strings.Contains(strings.Join(strings.Fields(strings.ReplaceAll(expanded, "┊", "")), ""), "HIDDEN_HEAD_SENTINEL") {
					t.Fatalf("expanded result lost hidden head: %q", expanded)
				}
			})
		}
	}
}

func TestAgentResultPreviewMarkdownAndColor(t *testing.T) {
	wasDark := widgets.IsDarkBackground()
	t.Cleanup(func() {
		if wasDark {
			widgets.InitTheme("dark")
		} else {
			widgets.InitTheme("light")
		}
	})
	for _, theme := range []string{"light", "dark"} {
		widgets.InitTheme(theme)
		for _, width := range []int{32, 40, 100} {
			t.Run(fmt.Sprintf("%s/%d", theme, width), func(t *testing.T) {
				call := core.ToolCall{ID: "a", Name: "Agent", Input: `{"name":"reviewer","description":"Security review"}`}
				params := ToolCallsParams{AgentPreviewLines: 3, ToolCalls: []core.ToolCall{call}, Width: width, MDRenderer: NewMDRenderer(width), ResultMap: map[string]ToolResultData{"a": {ToolName: "Agent", Content: "Plain finding", Details: toolresult.AgentDetails{}}}}
				raw := RenderToolCalls(params)
				guide := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDisabled).Render(nestedTrailerPrefix)
				if !strings.Contains(raw, guide+toolResultStyle.Render("Plain finding")) || toolResultStyle.Render("Plain finding") == toolCallStyle.Render("Plain finding") {
					t.Errorf("actual preview must use dim result color, not header color: %q", raw)
				}
				if !strings.Contains(raw, toolCallStyle.Render("Agent")) && !strings.Contains(raw, toolCallStyle.Render("reviewer")) {
					// The header can be emitted as one styled row rather than styled fragments.
					first, _, _ := strings.Cut(raw, "\n")
					if !strings.Contains(first, "\x1b[") || strings.Contains(first, toolResultStyle.Render(ansi.Strip(first))) {
						t.Fatalf("header lost distinct ANSI styling: %q", first)
					}
				}
				params.ResultMap["a"] = ToolResultData{AgentPreviewLines: 3, ToolName: "Agent", Content: "## Findings\n\n**Boundary** uses `guard` correctly.\n\n- Safe outcome", Details: toolresult.AgentDetails{}}
				got := ansi.Strip(RenderToolCalls(params))
				for _, marker := range []string{"##", "**", "`"} {
					if strings.Contains(got, marker) {
						t.Errorf("raw markdown %q remains: %q", marker, got)
					}
				}
				if !strings.Contains(got, "Safe outcome") || !strings.Contains(got, "Boundary") {
					t.Fatalf("renderer lost original findings: %q", got)
				}
				_, body, _ := strings.Cut(got, "\n")
				if rows := previewNonblankRows(body); len(rows) > 4 {
					t.Fatalf("rendered markdown exceeds budget: %q", got)
				}
			})
		}
	}
}

func TestAgentResultPreviewIdentityExpansion(t *testing.T) {
	const description = "Review execution and approval consistency across all permission boundaries"
	call := core.ToolCall{ID: "a", Name: "Agent", Input: `{"name":"reviewer","description":"` + description + `"}`}
	for _, width := range []int{32, 40, 100} {
		params := ToolCallsParams{AgentPreviewLines: 3, ToolCalls: []core.ToolCall{call}, Width: width, ResultMap: map[string]ToolResultData{"a": {ToolName: "Agent", Content: "Useful result", Details: toolresult.AgentDetails{}}}}
		got := ansi.Strip(RenderToolCalls(params))
		header, body, _ := strings.Cut(got, "\n")
		if !strings.HasPrefix(header, "● reviewer: Review") || ansi.StringWidth(header) > width || strings.TrimSpace(body) != "└ Useful result" {
			t.Fatalf("completed identity should occupy one bounded row: %q", got)
		}
		if width < 100 && !strings.HasSuffix(header, "… · Finished") {
			t.Fatalf("long identity missing inline truncation: %q", header)
		}
		params.ToolCallsExpanded = true
		data := params.ResultMap[call.ID]
		data.Expanded = true
		params.ResultMap[call.ID] = data
		expanded := ansi.Strip(RenderToolCalls(params))
		if !strings.Contains(strings.Join(strings.Fields(expanded), ""), strings.ReplaceAll(description, " ", "")) || !strings.Contains(expanded, "reviewer") || !strings.Contains(expanded, "Useful result") {
			t.Fatalf("expanded identity or body lost: %q", expanded)
		}
	}
}

func TestParallelAgentResultPreviewOrderAndSpacing(t *testing.T) {
	for _, width := range []int{32, 40, 100} {
		calls := []core.ToolCall{}
		for _, id := range []string{"A", "B", "C"} {
			calls = append(calls, core.ToolCall{ID: id, Name: "Agent", Input: `{"name":"worker` + id + `","description":"Review ` + id + `"}`})
		}
		messages := []core.ChatMessage{{Role: core.ChatAssistant, ToolCalls: calls}}
		for _, id := range []string{"C", "A", "B"} {
			messages = append(messages, core.ChatMessage{Role: core.ChatUser, ToolDetails: toolresult.AgentDetails{}, ToolResult: &core.ToolResult{ToolCallID: id, ToolName: "Agent", Content: ai.TextContent("Finding " + id)}})
		}
		messages = append(messages, core.ChatMessage{Role: core.ChatAssistant, Content: "Parent conclusion"})
		ctx := RenderContext{AgentPreviewLines: 3, Width: width, Messages: messages, MDRenderer: NewMDRenderer(width), InlinedResults: PrecomputeInlinedResults(messages, 0)}
		got := ansi.Strip(RenderMessageRange(ctx, 0, len(messages), false))
		last := -1
		for _, id := range []string{"A", "B", "C"} {
			header := strings.Index(got, "worker"+id+":")
			result := strings.Index(got, "Finding "+id)
			if header <= last || result <= header || strings.Count(got, "Finding "+id) != 1 {
				t.Fatalf("width %d: result must follow original owner once: %q", width, got)
			}
			if last >= 0 && !strings.Contains(got[last:header], "\n\n") {
				t.Fatalf("adjacent Agent blocks need blank separator: %q", got)
			}
			last = result
		}
		if strings.Index(got, "Parent conclusion") <= last {
			t.Fatalf("parent conclusion must follow Agent groups: %q", got)
		}
	}
}

func previewNonblankRows(s string) []string {
	var rows []string
	for _, row := range strings.Split(s, "\n") {
		if strings.TrimSpace(row) != "" {
			rows = append(rows, row)
		}
	}
	return rows
}
