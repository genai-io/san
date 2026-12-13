package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/tool/perm"
	_ "github.com/genai-io/san/internal/tool/register"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func TestRunPrintJSONStreamsStructuredEvents(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "note.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	driver := aitest.New(
		aitest.Replies(ai.Response{
			Content:    ai.Content{ai.ToolCallBlock(ai.ToolCall{ID: "c1", Name: "Read", Input: `{"file_path":"note.txt"}`})},
			StopReason: ai.StopToolUse,
		}),
		aitest.Replies(ai.Response{
			Content:    ai.TextContent("done reading"),
			StopReason: ai.StopEndTurn,
			Usage:      ai.Usage{Input: 100, Output: 20},
		}),
	)
	params := runtime.BuildParams{
		Provider: staticTestProvider{client: driver.Client()},
		ModelID:  "fake",
		CWD:      cwd,
		PermissionRules: func(string, map[string]any) runtime.PermDecisionResult {
			return runtime.PermDecisionResult{Decision: perm.Permit, By: session.ByConfig}
		},
	}
	var buf bytes.Buffer
	if err := runPrintJSON(context.Background(), params, core.UserMessage("read note.txt", nil), &buf); err != nil {
		t.Fatal(err)
	}

	var events []jsonEvent
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var ev jsonEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid jsonl line %q: %v", line, err)
		}
		events = append(events, ev)
	}
	var sawToolStart, sawToolEnd, sawDelta, sawResult bool
	for _, ev := range events {
		switch ev.Type {
		case "tool_start":
			if ev.ID == "c1" && ev.Name == "Read" {
				sawToolStart = true
			}
		case "tool_end":
			if ev.ID == "c1" && ev.Name == "Read" && strings.Contains(ev.Output, "hello") && !ev.IsError {
				sawToolEnd = true
			}
		case "text_delta":
			if strings.Contains(ev.Text, "done reading") {
				sawDelta = true
			}
		case "result":
			if ev.Content == "done reading" && ev.ToolUses == 1 && ev.Usage != nil && ev.Usage.Input == 100 && ev.Usage.Output == 20 {
				sawResult = true
			}
		}
	}
	if !sawToolStart || !sawToolEnd || !sawDelta || !sawResult {
		t.Fatalf("missing expected jsonl events (start=%v end=%v delta=%v result=%v): %s", sawToolStart, sawToolEnd, sawDelta, sawResult, buf.String())
	}
}
