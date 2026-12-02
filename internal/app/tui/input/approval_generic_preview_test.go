package input

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/tool/perm"
)

func TestGenericApprovalPreviewsArgumentsNotPolicy(t *testing.T) {
	request := &perm.PermissionRequest{
		ToolName: "mcp__codegraph__codegraph_explore", Description: "mode: default requires confirmation",
		WorkingDirectory: "/repo", PermissionMode: "normal",
		Arguments: map[string]any{"projectPath": "/repo", "depth": 2},
	}
	approval := NewApproval()
	approval.Show(request, 100, 24)
	view := ansi.Strip(approval.Render())
	for _, want := range []string{"● codegraph · codegraph_explore (MCP)", "projectPath: /repo", "depth: 2", "▎ 1. Allow once"} {
		if !strings.Contains(view, want) {
			t.Fatalf("approval lost %q:\n%s", want, view)
		}
	}
	for _, noise := range []string{"mcp__", "requires confirmation", "cwd:", "normal"} {
		if strings.Contains(view, noise) {
			t.Fatalf("main-session approval shows %q:\n%s", noise, view)
		}
	}
}

func TestApprovalKeepsSpecificReason(t *testing.T) {
	request := &perm.PermissionRequest{ToolName: "WebFetch", Description: "outside working directory", Arguments: map[string]any{"url": "https://example.com"}}
	approval := NewApproval()
	approval.Show(request, 100, 24)
	if view := ansi.Strip(approval.Render()); !strings.Contains(view, "outside working directory") || !strings.Contains(view, "url: https://example.com") {
		t.Fatalf("approval dropped the reason or arguments:\n%s", view)
	}
}
