package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/genai-io/san/internal/tool"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestToolOutputPolicyBoundaryAndFailedPersistence(t *testing.T) {
	mainSession := mainSessionFixture(t)
	policy := ToolOutputPolicy{Store: mainSession.Store, SessionID: mainSession.Session.ID()}
	out, err := policy.Filter(context.Background(), sdkagent.PostToolContext{Result: sdkagent.TextResult(strings.Repeat("x", 100_000))})
	if err != nil || out != nil {
		t.Fatal("threshold result was rewritten")
	}
	out, err = policy.Filter(context.Background(), sdkagent.PostToolContext{
		Call:   ai.ToolCall{ID: "../invalid"},
		Result: sdkagent.Result{Content: ai.TextContent(strings.Repeat("界", 40_000)), Details: "kept"},
	})
	if err != nil || out == nil {
		t.Fatalf("filter: %v, %v", out, err)
	}
	text := out.Content.Text()
	if !utf8.ValidString(text) || !strings.HasPrefix(text, strings.Repeat("界", 3333)+"\n\n") ||
		!strings.Contains(text, "Output truncated from 120000 bytes — full content not persisted") || out.Details != "kept" {
		t.Fatal("preview boundary, failure diagnostic or result metadata changed")
	}
}

func TestToolOutputPolicyPersistsUnderNativeOwner(t *testing.T) {
	fixture := mainSessionFixture(t)
	policy := ToolOutputPolicy{Store: fixture.Store, SessionID: fixture.Session.ID()}
	full := strings.Repeat("界", 40_000)
	original := sdkagent.Result{Content: ai.TextContent(full), Details: "raw details"}
	out, err := policy.Filter(t.Context(), sdkagent.PostToolContext{Call: ai.ToolCall{ID: "native-call"}, Result: original})
	if err != nil || out == nil {
		t.Fatalf("filter=%+v err=%v", out, err)
	}
	if out.Details != "raw details" || original.Content.Text() != full || !utf8.ValidString(out.Content.Text()) {
		t.Fatal("preview changed original result or details")
	}
	path := filepath.Join(filepath.Dir(fixture.Session.Path()), "blobs", "tool-result", "native-call")
	marker := "[Full output persisted to " + path + " — use Read to inspect]"
	if !strings.HasSuffix(out.Content.Text(), marker) {
		t.Fatalf("marker mismatch: got %q, want suffix %q", out.Content.Text(), marker)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != full {
		t.Fatalf("native asset=%d err=%v", len(data), err)
	}
}

func TestToolOutputPolicyKeepsTailForShellTools(t *testing.T) {
	fixture := mainSessionFixture(t)
	policy := ToolOutputPolicy{Store: fixture.Store, SessionID: fixture.Session.ID()}
	head := "HEAD_SENTINEL\n" + strings.Repeat("界", 40_000)
	tail := "\nFAIL: TestSomething (0.12s)\n"
	full := head + tail

	for _, toolName := range []string{"Bash", "PowerShell"} {
		t.Run(toolName, func(t *testing.T) {
			callID := "shell-call-" + toolName
			out, err := policy.Filter(t.Context(), sdkagent.PostToolContext{
				Call:   ai.ToolCall{ID: callID, Name: toolName},
				Result: sdkagent.TextResult(full),
			})
			if err != nil || out == nil {
				t.Fatalf("filter=%+v err=%v", out, err)
			}
			got := out.Content.Text()
			if !utf8.ValidString(got) {
				t.Fatal("tail truncation split a UTF-8 rune")
			}
			if !strings.HasPrefix(got, "[Showing last ") {
				t.Fatalf("shell truncation should label tail preview, got %q", got[:min(80, len(got))])
			}
			if !strings.Contains(got, "FAIL: TestSomething (0.12s)") {
				t.Fatalf("shell truncation dropped trailing error: %q", got)
			}
			if strings.Contains(got, "HEAD_SENTINEL") {
				t.Fatal("shell truncation should keep tail, not head")
			}
			wantPath := fixture.Store.ToolResultPath(fixture.Session.ID(), callID)
			if !strings.Contains(got, wantPath) {
				t.Fatalf("missing readable absolute path %q in %q", wantPath, got)
			}
		})
	}
}

func TestAResultThatFitsIsLeftAlone(t *testing.T) {
	policy := ToolOutputPolicy{}
	out, err := policy.Filter(context.Background(), sdkagent.PostToolContext{
		Result: sdkagent.Result{Content: ai.TextContent(strings.Repeat("x", 1000))},
	})
	if err != nil || out != nil {
		t.Fatalf("trimOverflow = (%v, %v), want (nil, nil)", out, err)
	}
}

func TestAResultTooLargeIsReplacedForTheModel(t *testing.T) {
	policy := ToolOutputPolicy{}
	full := strings.Repeat("y", 200_000)
	out, err := policy.Filter(context.Background(), sdkagent.PostToolContext{
		Call:   ai.ToolCall{ID: "tc-1"},
		Result: sdkagent.Result{Content: ai.TextContent(full)},
	})
	if err != nil {
		t.Fatalf("trimOverflow: %v", err)
	}
	if out == nil {
		t.Fatal("a 200KB result was sent to the model whole")
	}
	got := out.Content.Text()
	if len(got) >= len(full) {
		t.Errorf("replacement is %d bytes, no smaller than the %d it replaced", len(got), len(full))
	}
	if !strings.Contains(got, "truncated") && !strings.Contains(got, "persisted") {
		t.Errorf("the model was not told the rest exists: %q", got[max(0, len(got)-120):])
	}
}

func TestToolOutputPolicyMCPThresholdJSONPreviewPrecisionAndImages(t *testing.T) {
	items := make([]map[string]any, 200)
	for i := range items {
		items[i] = map[string]any{
			"id":    json.Number("9007199254740993123"),
			"title": "Pull request #" + strings.Repeat("x", 140),
			"state": "open",
		}
	}
	blob, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	if len(blob) <= mcpOverflowThreshold || len(blob) >= defaultOverflowThreshold {
		t.Fatalf("expected test payload between %d and %d bytes, got %d", mcpOverflowThreshold, defaultOverflowThreshold, len(blob))
	}

	policy := ToolOutputPolicy{}

	// Built-in Read under 100 KB passes through untouched.
	res, err := policy.Filter(context.Background(), sdkagent.PostToolContext{
		Call:   ai.ToolCall{ID: "r1", Name: tool.ToolRead, Input: `{}`},
		Result: sdkagent.Result{Content: ai.TextContent(string(blob))},
	})
	if err != nil || res != nil {
		t.Fatalf("Read under 100 KB should not overflow: res=%v err=%v", res, err)
	}

	// Direct MCP tool over 24 KB triggers lossless structural JSON preview and preserves image blocks.
	imgBlock := ai.Block{Type: ai.BlockImage, Image: &ai.Image{MediaType: "image/png", Data: "cG5n"}}
	res, err = policy.Filter(context.Background(), sdkagent.PostToolContext{
		Call: ai.ToolCall{ID: "m1", Name: "mcp__github__list_prs", Input: `{}`},
		Result: sdkagent.Result{
			Content: ai.Content{
				{Type: ai.BlockText, Text: string(blob)},
				imgBlock,
			},
		},
	})
	if err != nil || res == nil {
		t.Fatalf("expected MCP JSON overflow preview, got res=%v err=%v", res, err)
	}
	text := res.Content.Text()
	for _, want := range []string{"[JSON array: 200 items,", "Item keys: id, state, title", "9007199254740993123", "Sample:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in MCP JSON preview:\n%s", want, text)
		}
	}
	if len(res.Content) != 2 || res.Content[1].Type != ai.BlockImage {
		t.Fatalf("expected image block to be preserved alongside truncated text: %+v", res.Content)
	}

	// Proxy ToolCall targeting an MCP tool gets the same 24 KB threshold & JSON object preview.
	objBlob, _ := json.Marshal(map[string]any{
		"total_count": 200,
		"items":       items,
		"meta":        map[string]any{"page": 1, "per_page": 200},
	})
	res, err = policy.Filter(context.Background(), sdkagent.PostToolContext{
		Call:   ai.ToolCall{ID: "m2", Name: tool.ToolToolCall, Input: `{"tool":"mcp__github__search","arguments":{}}`},
		Result: sdkagent.Result{Content: ai.TextContent(string(objBlob))},
	})
	if err != nil || res == nil {
		t.Fatalf("expected proxied ToolCall MCP overflow preview, got res=%v err=%v", res, err)
	}
	objText := res.Content.Text()
	for _, want := range []string{"[JSON object: 3 keys", "items[200]", "meta{2}"} {
		if !strings.Contains(objText, want) {
			t.Fatalf("missing %q in proxied MCP JSON object preview:\n%s", want, objText)
		}
	}

	// NDJSON (multiple JSON values) must not be mis-summarized as a single JSON object.
	ndjson := strings.Repeat(`{"event":"tick","payload":"`+strings.Repeat("a", 200)+`"}`+"\n", 140)
	res, err = policy.Filter(context.Background(), sdkagent.PostToolContext{
		Call:   ai.ToolCall{ID: "m3", Name: "mcp__logs__stream", Input: `{}`},
		Result: sdkagent.Result{Content: ai.TextContent(ndjson)},
	})
	if err != nil || res == nil {
		t.Fatalf("expected NDJSON overflow truncation, got res=%v err=%v", res, err)
	}
	if strings.Contains(res.Content.Text(), "[JSON object:") {
		t.Fatalf("NDJSON was mis-summarized as a single JSON object:\n%s", res.Content.Text())
	}

	// ToolScript shares the 24 KB threshold and structured JSON preview.
	res, err = policy.Filter(context.Background(), sdkagent.PostToolContext{
		Call:   ai.ToolCall{ID: "ts1", Name: tool.ToolToolScript, Input: `{"code":"return big;"}`},
		Result: sdkagent.Result{Content: ai.TextContent(string(objBlob))},
	})
	if err != nil || res == nil || !strings.Contains(res.Content.Text(), "[JSON object: 3 keys") {
		t.Fatalf("expected ToolScript JSON overflow preview, got res=%v err=%v", res, err)
	}
}
