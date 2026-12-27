package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
)

func TestToolsMCPPanelThreeStateAndProgressiveCollapse(t *testing.T) {
	var deferredID, steppedID string
	var steppedDir int

	autoData := ToolsMCPData{
		ToolsTagline: "1 direct · 2 deferred",
		MCPTagline:   "Session: Deferred (auto)",
		Tools: []ToolEntry{
			{ID: "Read", Name: "Read", Meta: "built-in · direct · 310", State: ToolStateDirect},
			{ID: "Cron", Name: "Cron", Meta: "built-in · deferred · 480", State: ToolStateDeferred},
			{ID: "mcp__codegraph__explore", Name: "mcp__codegraph__explore", Meta: "mcp · deferred · 340", State: ToolStateDeferred, IsMCP: true},
			{ID: "ToolSearch", Name: "ToolSearch", Meta: "system · active · 190", State: ToolStateDirect, Managed: true},
		},
		Servers: []MCPServerEntry{
			{ID: "codegraph", Name: "codegraph", Meta: "connected · 1 tool · ~340", Connected: true},
		},
		Policy: []MCPPolicyItem{
			{ID: "tool_loading", Label: "Tool loading", Value: "auto"},
			{ID: "defer_tools", Label: "Above tools", Value: "15 tools", Indented: true},
			{ID: "defer_percent", Label: "Above context", Value: "5% (~10.0k)", Indented: true},
		},
	}

	panel := NewToolsMCPPanel(autoData, 0, ToolsMCPCallbacks{
		OnToggleDefer: func(e ToolEntry) { deferredID = e.ID },
		OnStepPolicy:  func(id string, dir int) { steppedID, steppedDir = id, dir },
	})

	ctx := tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 30}}
	renderedTools := strings.Join(panel.Render(ctx, 90), "\n")
	if !strings.Contains(renderedTools, "●") || !strings.Contains(renderedTools, "◐") || !strings.Contains(renderedTools, "◆") {
		t.Fatalf("expected ● direct, ◐ deferred, and ◆ managed glyphs:\n%s", renderedTools)
	}

	// Tab 0: Left/Right toggles direct/deferred on built-in tools too.
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // Cron
	panel.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if deferredID != "Cron" {
		t.Fatalf("Right key toggled defer on = %q, want Cron", deferredID)
	}

	// Switch to Tab 1 (MCP) and verify progressive auto rows.
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if panel.ActiveTab() != 1 {
		t.Fatalf("ActiveTab = %d, want 1", panel.ActiveTab())
	}
	rendered := strings.Join(panel.Render(ctx, 90), "\n")
	for _, want := range []string{"codegraph", "Tool loading", "Above tools", "Above context"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("MCP tab missing %q:\n%s", want, rendered)
		}
	}

	// Step Tool loading.
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if steppedID != "tool_loading" || steppedDir != 1 {
		t.Fatalf("step = (%q, %d), want (tool_loading, 1)", steppedID, steppedDir)
	}

	// Collapse auto rows when switching to deferred; cursor remains on tool_loading.
	deferredData := autoData
	deferredData.Policy = []MCPPolicyItem{
		{ID: "tool_loading", Label: "Tool loading", Value: "deferred"},
	}
	panel.Reload(deferredData)
	renderedDeferred := strings.Join(panel.Render(ctx, 90), "\n")
	if strings.Contains(renderedDeferred, "Above tools") || strings.Contains(renderedDeferred, "Above context") {
		t.Fatalf("auto-only rows should collapse when deferred:\n%s", renderedDeferred)
	}
	if panel.mcpSel != 1 {
		t.Fatalf("cursor jumped after collapse: got %d, want 1", panel.mcpSel)
	}

	// Status text must not clip bottom policy rows, and switching tabs clears stale status.
	panel.Reload(autoData)
	panel.SetStatus("Saved · applies on next session", false)
	renderedWithStatus := strings.Join(panel.Render(tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 20}}, 90), "\n")
	if !strings.Contains(renderedWithStatus, "Above context") {
		t.Fatalf("status line clipped bottom policy row:\n%s", renderedWithStatus)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if panel.statusText != "" {
		t.Fatalf("switching tabs left stale statusText: %q", panel.statusText)
	}
}
