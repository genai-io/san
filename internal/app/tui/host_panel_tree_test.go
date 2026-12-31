package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestTreeOverlayToolSummaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, _ := newTestHost(t, 100, 24)
	ctx := context.Background()
	sess := h.session

	appendUser := func(msg ai.Message) uint64 {
		t.Helper()
		msg.ID = core.NewMessageID()
		if err := sess.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{msg}}}); err != nil {
			t.Fatalf("append user: %v", err)
		}
		return sess.Head()
	}
	appendAssistant := func(turnID string, content ai.Content, stop ai.StopReason) uint64 {
		t.Helper()
		snap := sess.Snapshot()
		inf, err := sess.StartInference(ctx, session.InferenceOptions{
			Purpose:  session.PurposeTurn,
			TurnID:   turnID,
			Provider: "test",
			Model:    ai.Model{ID: "test-model"},
			Request:  &ai.Request{Messages: snap.Messages()},
		})
		if err != nil {
			t.Fatalf("StartInference: %v", err)
		}
		msg := ai.Message{ID: core.NewMessageID(), Role: ai.RoleAssistant, Content: content}
		if err := inf.Finish(ctx, &ai.Response{Content: content, StopReason: stop}, nil,
			session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{msg}}},
		); err != nil {
			t.Fatalf("Finish: %v", err)
		}
		return sess.Head()
	}

	appendUser(ai.UserMessage("check files"))

	appendAssistant("turn-1", ai.Content{
		ai.ToolCallBlock(ai.ToolCall{
			ID:    "call_read",
			Name:  tool.ToolRead,
			Input: `{"file_path":"internal/tool/fs/read.go"}`,
		}),
		ai.ToolCallBlock(ai.ToolCall{
			ID:    "call_proxy",
			Name:  tool.ToolToolCall,
			Input: `{"tool":"mcp__github__get_pr","arguments":{"query":"pr-123"}}`,
		}),
	}, ai.StopToolUse)

	resSeq := appendUser(ai.ToolResultsMessage(
		ai.ToolResult{
			ToolCallID: "call_read",
			ToolName:   tool.ToolRead,
			Content:    ai.TextContent("package fs"),
		},
		ai.ToolResult{
			ToolCallID: "call_proxy",
			IsError:    true,
			Content:    ai.TextContent("permission denied"),
		},
	))

	appendAssistant("turn-1", ai.Content{
		{Type: ai.BlockThinking, Text: "analyzing the permission failure"},
	}, ai.StopEndTurn)

	tree := sess.Tree()
	items := buildTreeOverlayItems(tree, overlay.TreeFilterAll)

	var aiCallItem, toolResItem, thinkItem *overlay.TreeNodeItem
	for i := range items {
		it := &items[i]
		switch {
		case it.Kind == "ai" && strings.Contains(it.Preview, "Read internal/tool/fs/read.go"):
			aiCallItem = it
		case it.Kind == "tool" && it.Seq == resSeq:
			toolResItem = it
		case it.Kind == "ai" && strings.Contains(it.Preview, "[thinking]"):
			thinkItem = it
		}
		if strings.Contains(it.Preview, "tool call(s)") || strings.Contains(it.Preview, "tool result(s)") {
			t.Fatalf("tree node #%d (%s) still uses generic placeholder preview: %q", it.Seq, it.Kind, it.Preview)
		}
	}

	if aiCallItem == nil || !strings.Contains(aiCallItem.Preview, "github · get_pr pr-123") || !aiCallItem.IsToolCall {
		t.Fatalf("unexpected ai tool-call node: %+v", aiCallItem)
	}
	if toolResItem == nil || !toolResItem.HasError || !strings.Contains(toolResItem.Preview, "Read internal/tool/fs/read.go") || !strings.Contains(toolResItem.Preview, "github · get_pr pr-123 [err]") {
		t.Fatalf("unexpected tool result node: %+v", toolResItem)
	}
	if thinkItem == nil || !strings.Contains(thinkItem.Preview, "[thinking] analyzing the permission failure") {
		t.Fatalf("unexpected thinking-only ai node: %+v", thinkItem)
	}

	resNode, ok := tree.Node(resSeq)
	if !ok {
		t.Fatalf("missing tool result node #%d", resSeq)
	}
	detail := formatTreeNodeDetail(tree, resNode, false, true, "", nil)
	var titles []string
	for _, sec := range detail {
		titles = append(titles, sec.Title)
	}
	joined := strings.Join(titles, "\n")
	if !strings.Contains(joined, "tool_result · Read internal/tool/fs/read.go (call_read)") {
		t.Fatalf("expected resolved tool name and path in detail titles:\n%s", joined)
	}
	if !strings.Contains(joined, "tool_result · github · get_pr pr-123 (call_proxy) [ERROR]") {
		t.Fatalf("expected unwrapped MCP tool name and error tag in detail titles:\n%s", joined)
	}
}

func TestHostImageInputPolicy(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(imgPath, []byte("not-even-read"), 0o644); err != nil {
		t.Fatal(err)
	}

	off := false
	h := &Host{
		cwd:      dir,
		settings: setting.New(&setting.Data{AllowImageInput: &off}),
	}
	if h.imagesAllowed() {
		t.Fatal("imagesAllowed should be false when disabled in settings")
	}
	if h.pasteImageFromPath(imgPath) {
		t.Fatal("pasteImageFromPath must not attach images when allowImageInput is false")
	}
	content, display, atts, ok := h.resolveUserImages("inspect @shot.png")
	if !ok || len(atts) != 0 || content != "inspect @shot.png" || display != "inspect @shot.png" {
		t.Fatalf("resolveUserImages with disabled policy = (%q, %q, %d, %v)", content, display, len(atts), ok)
	}
}
