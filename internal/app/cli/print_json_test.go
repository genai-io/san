package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

func TestParsePrintFormat(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    PrintFormat
		wantErr bool
	}{
		{"", PrintFormatText, false},
		{"text", PrintFormatText, false},
		{"json", PrintFormatJSON, false},
		{"xml", "", true},
	} {
		got, err := ParsePrintFormat(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("ParsePrintFormat(%q) = (%q, %v), want (%q, err=%v)", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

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
			Content:    ai.Content{ai.ToolCallBlock(ai.ToolCall{ID: "c2", Name: "Read", Input: `{"file_path":"missing.txt"}`})},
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
	if err := runPrintJSON(context.Background(), params, core.UserMessage("read note.txt", nil), false, &buf); err != nil {
		t.Fatal(err)
	}

	var events []printJSONEvent
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var ev printJSONEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid jsonl line %q: %v", line, err)
		}
		events = append(events, ev)
	}
	var sawToolStart, sawToolEnd, sawToolErr, sawDelta, sawResult bool
	for _, ev := range events {
		switch ev.Type {
		case "tool_start":
			if ev.ID == "c1" && ev.Name == "Read" {
				sawToolStart = true
			}
		case "tool_end":
			if ev.ID == "c1" && ev.Name == "Read" && strings.Contains(ev.Output, "hello") && !ev.IsError && ev.Error == "" {
				sawToolEnd = true
			}
			if ev.ID == "c2" && ev.Name == "Read" && ev.IsError && ev.Error != "" {
				sawToolErr = true
			}
		case "text_delta":
			if strings.Contains(ev.Text, "done reading") {
				sawDelta = true
			}
		case "result":
			if ev.SessionID != "" && ev.Content == "done reading" && ev.ToolUses == 2 && ev.Usage != nil && ev.Usage.Input == 100 && ev.Usage.Output == 20 {
				sawResult = true
			}
		}
	}
	if !sawToolStart || !sawToolEnd || !sawToolErr || !sawDelta || !sawResult {
		t.Fatalf("missing expected jsonl events (start=%v end=%v err=%v delta=%v result=%v): %s", sawToolStart, sawToolEnd, sawToolErr, sawDelta, sawResult, buf.String())
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestRunPrintJSONReturnsWriteError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	driver := aitest.New(aitest.Replies(ai.Response{
		Content:    ai.TextContent("hello"),
		StopReason: ai.StopEndTurn,
	}))
	params := runtime.BuildParams{
		Provider: staticTestProvider{client: driver.Client()},
		ModelID:  "fake",
		CWD:      cwd,
		PermissionRules: func(string, map[string]any) runtime.PermDecisionResult {
			return runtime.PermDecisionResult{Decision: perm.Permit, By: session.ByConfig}
		},
	}
	writeErr := errors.New("broken pipe")
	err := runPrintJSON(context.Background(), params, core.UserMessage("hi", nil), false, failingWriter{err: writeErr})
	if !errors.Is(err, writeErr) {
		t.Fatalf("err = %v, want %v", err, writeErr)
	}
}

func TestRunPrintNoSessionWritesNothingToDisk(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()
	driver := aitest.New(aitest.Replies(ai.Response{
		Content:    ai.TextContent("ephemeral reply"),
		StopReason: ai.StopEndTurn,
	}))
	params := runtime.BuildParams{
		Provider: staticTestProvider{client: driver.Client()},
		ModelID:  "fake",
		CWD:      cwd,
		PermissionRules: func(string, map[string]any) runtime.PermDecisionResult {
			return runtime.PermDecisionResult{Decision: perm.Permit, By: session.ByConfig}
		},
	}
	var buf bytes.Buffer
	if err := runPrintJSON(context.Background(), params, core.UserMessage("hi", nil), true, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "ephemeral reply") {
		t.Fatalf("unexpected JSON output: %s", buf.String())
	}
	if entries, err := os.ReadDir(filepath.Join(home, ".san", "projects")); err == nil && len(entries) > 0 {
		t.Fatalf("expected no session files on disk with --no-session, found %v", entries)
	}
}
