package chat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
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

func TestToolCallMemoryReadAndSendMessageAndAskUser(t *testing.T) {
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

	smTC := NewToolCall("s1", tool.ToolSendMessage, `{"to":"@api","subject":"Ready","message":"Check PR"}`, 4, 4)
	smTC.SetMemberColors(map[string]int{"api": 0})
	smTC.SetResult("Queued · awaiting next turn; stored", false, nil)
	gotSM := ansi.Strip(strings.Join(smTC.Render(ctx, 90), "\n"))
	if !strings.Contains(gotSM, "To @api: Ready · Queued") {
		t.Fatalf("unexpected SendMessage render:\n%s", gotSM)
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
	tc := NewToolCall("a1", tool.ToolAgent, `{"name":"auditor","description":"Audit deps","prompt":"Inspect go.mod"}`, 4, 4)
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
