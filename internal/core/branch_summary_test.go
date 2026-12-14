package core

import (
	"strings"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestSplitTurnCompaction(t *testing.T) {
	// Single long user turn with multiple assistant exchanges exceeding keepTokens.
	big := strings.Repeat("x", 4000)
	msgs := []Message{
		{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("refactor everything")},
		{ID: "a1", Role: ai.RoleAssistant, Content: ai.TextContent(big)},
		{ID: "a2", Role: ai.RoleAssistant, Content: ai.TextContent(big)},
		{ID: "a3", Role: ai.RoleAssistant, Content: ai.TextContent(big)},
		{ID: "a4", Role: ai.RoleAssistant, Content: ai.TextContent("recent small answer")},
	}
	toSum, kept, splitTurn := SplitTurnCompaction(msgs, 500)
	if !splitTurn {
		t.Fatalf("expected splitTurn=true, got toSum=%d kept=%d", len(toSum), len(kept))
	}
	if len(toSum) < MinMessagesToCompact || len(kept) == 0 || kept[0].Role != ai.RoleAssistant {
		t.Fatalf("unexpected split-turn cut: toSum=%d kept=%+v", len(toSum), kept)
	}
}

func TestPrepareBranchSummaryCollectsFileOpsAndRespectsBudget(t *testing.T) {
	msgs := []Message{
		{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("investigate auth")},
		{
			ID:   "a1",
			Role: ai.RoleAssistant,
			Content: ai.Content{
				{Type: ai.BlockToolCall, ToolCall: &ai.ToolCall{ID: "c1", Name: "Read", Input: `{"path":"auth.go"}`}},
				{Type: ai.BlockToolCall, ToolCall: &ai.ToolCall{ID: "c2", Name: "Edit", Input: `{"path":"token.go"}`}},
			},
		},
		{
			ID:   "tr1",
			Role: ai.RoleUser,
			Content: ai.Content{
				{Type: ai.BlockToolResult, ToolResult: &ai.ToolResult{ToolCallID: "c1", ToolName: "Read", Content: ai.TextContent(strings.Repeat("file body ", 500))}},
			},
		},
		{ID: "a2", Role: ai.RoleAssistant, Content: ai.TextContent("found bug in token.go")},
	}

	input := PrepareBranchSummary(msgs, []string{"prev.go", "token.go"}, []string{"old_mod.go"}, 10_000)
	// Tool result message must be skipped; user + assistant messages retained.
	if len(input.Messages) != 3 {
		t.Fatalf("selected messages = %d, want 3", len(input.Messages))
	}
	// token.go was modified, so it must only appear in ModifiedFiles, not ReadFiles.
	if got := strings.Join(input.ReadFiles, ","); got != "auth.go,prev.go" {
		t.Fatalf("ReadFiles = %v, want [auth.go prev.go]", input.ReadFiles)
	}
	if got := strings.Join(input.ModifiedFiles, ","); got != "old_mod.go,token.go" {
		t.Fatalf("ModifiedFiles = %v, want [old_mod.go token.go]", input.ModifiedFiles)
	}
	formatted := FormatBranchSummary("## Goal\nFix token bug", input.ReadFiles, input.ModifiedFiles)
	if !IsBranchSummary(formatted) || !strings.Contains(formatted, "<modified-files>\nold_mod.go\ntoken.go\n</modified-files>") {
		t.Fatalf("unexpected formatted branch summary:\n%s", formatted)
	}
}
