package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestToolsMCPPanelThreeStateAndProgressiveCollapse(t *testing.T) {
	var steppedToolID, steppedID string
	var steppedToolDir, steppedDir int

	autoData := ToolsMCPData{
		ToolsTagline: "1 direct · 2 deferred",
		MCPTagline:   "Session: Deferred (auto)",
		Tools: []ToolEntry{
			{ID: "Read", Name: "Read", Source: "built-in", StateLabel: "direct", Tokens: "310", State: ToolStateDirect},
			{ID: "Cron", Name: "Cron", Source: "built-in", StateLabel: "deferred", Tokens: "480", State: ToolStateDeferred},
			{ID: "mcp__codegraph__explore", Name: "mcp__codegraph__explore", Source: "mcp", StateLabel: "deferred", Tokens: "340", State: ToolStateDeferred, IsMCP: true},
			{ID: "ToolSearch", Name: "ToolSearch", Source: "system", StateLabel: "active", Tokens: "190", State: ToolStateDirect, Managed: true},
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
		OnStepTool:   func(e ToolEntry, dir int) { steppedToolID, steppedToolDir = e.ID, dir },
		OnStepPolicy: func(id string, dir int) { steppedID, steppedDir = id, dir },
	})

	ctx := tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 30}}
	rows := panel.Render(ctx, 90)
	renderedTools := strings.Join(rows, "\n")
	if !strings.Contains(renderedTools, "●") || !strings.Contains(renderedTools, "◐") || !strings.Contains(renderedTools, "◆") {
		t.Fatalf("expected ● direct, ◐ deferred, and ◆ managed glyphs:\n%s", renderedTools)
	}

	// Columns (source and state) must align visually across rows without jitter.
	var readCol, cronCol int
	for _, r := range rows {
		plain := ansi.Strip(r)
		if idx := strings.Index(plain, "built-in"); idx >= 0 {
			col := ansi.Width(plain[:idx])
			if strings.Contains(plain, "Read") {
				readCol = col
			}
			if strings.Contains(plain, "Cron") {
				cronCol = col
			}
		}
	}
	if readCol == 0 || readCol != cronCol {
		t.Fatalf("source column misaligned: Read=%d Cron=%d\n%s", readCol, cronCol, ansi.Strip(renderedTools))
	}

	// Tab 0: Left/Right and Enter step states with direction.
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // Cron
	panel.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if steppedToolID != "Cron" || steppedToolDir != 1 {
		t.Fatalf("Right key stepped = (%q, %d), want (Cron, 1)", steppedToolID, steppedToolDir)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyLeft})
	if steppedToolID != "Cron" || steppedToolDir != -1 {
		t.Fatalf("Left key stepped = (%q, %d), want (Cron, -1)", steppedToolID, steppedToolDir)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if steppedToolID != "Cron" || steppedToolDir != 1 {
		t.Fatalf("Enter key stepped = (%q, %d), want (Cron, 1)", steppedToolID, steppedToolDir)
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

	// Status text must render on MCP tab (including errors & Ctrl+D confirm) without clipping policy rows.
	panel.Reload(autoData)
	panel.SetStatus("Saved · applies on next session", false)
	gen1 := panel.StatusGen()
	renderedWithStatus := ansi.Strip(strings.Join(panel.Render(tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 22}}, 90), "\n"))
	if !strings.Contains(renderedWithStatus, "Saved · applies on next session") {
		t.Fatalf("MCP tab failed to render status text:\n%s", renderedWithStatus)
	}
	if !strings.Contains(renderedWithStatus, "Above context") {
		t.Fatalf("status line clipped bottom policy row:\n%s", renderedWithStatus)
	}

	// Ctrl+D confirmation prompt bumps statusGen so an older timer cannot clear it.
	panel.HandleKey(term.KeyEvent{Code: term.KeyUp}) // back to server 0
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	panel.ClearStatusIfGen(gen1) // stale timer must be ignored
	renderedConfirm := ansi.Strip(strings.Join(panel.Render(ctx, 90), "\n"))
	if !strings.Contains(renderedConfirm, "Press Ctrl+D again to disconnect codegraph") {
		t.Fatalf("MCP tab lost Ctrl+D confirm status:\n%s", renderedConfirm)
	}
	panel.ClearStatusIfGen(panel.StatusGen())
	if panel.statusText != "" {
		t.Fatalf("ClearStatusIfGen with matching gen did not clear statusText: %q", panel.statusText)
	}

	// Switching tabs and mouse wheel clear stale status.
	panel.SetStatus("stale", false)
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if panel.statusText != "" {
		t.Fatalf("switching tabs left stale statusText: %q", panel.statusText)
	}
	panel.SetStatus("stale-wheel", false)
	panel.HandleMouse(term.MouseEvent{Type: term.MouseWheel, WheelDelta: 1})
	if panel.statusText != "" {
		t.Fatalf("mouse wheel left stale statusText: %q", panel.statusText)
	}
}
