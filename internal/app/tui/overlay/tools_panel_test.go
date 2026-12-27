package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestToolsPanelThreeStateAndPolicyTab(t *testing.T) {
	var steppedToolID, steppedPolicyID string
	var steppedToolDir, steppedPolicyDir int

	data := ToolsData{
		ToolsTagline:  "1 direct · 2 deferred",
		PolicyTagline: "Loading: auto (MCP deferred) · Proxy · Code Mode on",
		Tools: []ToolEntry{
			{ID: "Read", Name: "Read", Source: "built-in", StateLabel: "direct", Tokens: "310", State: ToolStateDirect},
			{ID: "Cron", Name: "Cron", Source: "built-in", StateLabel: "deferred", Tokens: "480", State: ToolStateDeferred},
			{ID: "mcp__codegraph__explore", Name: "mcp__codegraph__explore", Source: "mcp", StateLabel: "deferred", Tokens: "340", State: ToolStateDeferred, IsMCP: true},
		},
		Policy: []ToolPolicyItem{
			{ID: "tool_loading", Label: "Tool loading", Value: "auto"},
			{ID: "defer_tools", Label: "MCP tools limit", Value: "15 tools", Indented: true},
			{ID: "defer_percent", Label: "MCP context limit", Value: "5% (~10.0k)", Indented: true},
			{ID: "tool_search", Label: "ToolSearch", Value: "proxy"},
			{ID: "tool_script", Label: "ToolScript (Code Mode)", Value: "on"},
		},
	}

	panel := NewToolsPanel(data, ToolsCallbacks{
		OnStepTool:   func(e ToolEntry, dir int) { steppedToolID, steppedToolDir = e.ID, dir },
		OnStepPolicy: func(id string, dir int) { steppedPolicyID, steppedPolicyDir = id, dir },
	})

	ctx := tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 30}}
	rows := panel.Render(ctx, 90)
	renderedTools := ansi.Strip(strings.Join(rows, "\n"))
	for _, want := range []string{"Tools", "Policy", "●", "◐"} {
		if !strings.Contains(renderedTools, want) {
			t.Fatalf("Tools tab missing %q:\n%s", want, renderedTools)
		}
	}

	// Source column aligns across built-in rows.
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
		t.Fatalf("source column misaligned: Read=%d Cron=%d\n%s", readCol, cronCol, renderedTools)
	}

	// Tab 0: Left/Right/Enter step tools.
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

	// Switch to Tab 1 (Policy) and verify loading + execution rows and identical outer card height.
	toolsHeight := len(rows)
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if panel.ActiveTab() != 1 {
		t.Fatalf("ActiveTab = %d, want 1", panel.ActiveTab())
	}
	policyRows := panel.Render(ctx, 90)
	if len(policyRows) != toolsHeight {
		t.Fatalf("Tools and Policy card heights differ: Tools=%d Policy=%d", toolsHeight, len(policyRows))
	}
	renderedPolicy := ansi.Strip(strings.Join(policyRows, "\n"))
	for _, want := range []string{"▎ ", "Tool loading", "MCP tools limit", "MCP context limit", "ToolSearch", "ToolScript (Code Mode)"} {
		if !strings.Contains(renderedPolicy, want) {
			t.Fatalf("Policy tab missing %q:\n%s", want, renderedPolicy)
		}
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if steppedPolicyID != "tool_loading" || steppedPolicyDir != 1 {
		t.Fatalf("step = (%q, %d), want (tool_loading, 1)", steppedPolicyID, steppedPolicyDir)
	}

	// Collapse auto rows when switching to deferred; remaining policy rows stay visible.
	deferredData := data
	deferredData.Policy = []ToolPolicyItem{
		{ID: "tool_loading", Label: "Tool loading", Value: "deferred"},
		{ID: "tool_search", Label: "ToolSearch", Value: "proxy"},
		{ID: "tool_script", Label: "ToolScript (Code Mode)", Value: "on"},
	}
	panel.Reload(deferredData)
	renderedDeferred := ansi.Strip(strings.Join(panel.Render(ctx, 90), "\n"))
	if strings.Contains(renderedDeferred, "MCP tools limit") || strings.Contains(renderedDeferred, "MCP context limit") {
		t.Fatalf("auto-only rows should collapse when deferred:\n%s", renderedDeferred)
	}
	if !strings.Contains(renderedDeferred, "ToolSearch") || !strings.Contains(renderedDeferred, "ToolScript (Code Mode)") {
		t.Fatalf("execution policy rows should stay visible:\n%s", renderedDeferred)
	}

	// Status renders on Policy tab and clears on tab switch / mouse wheel.
	panel.SetStatus("Saved · applied to current session", false)
	if !strings.Contains(ansi.Strip(strings.Join(panel.Render(ctx, 90), "\n")), "Saved · applied to current session") {
		t.Fatal("Policy tab did not render status text")
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if panel.statusText != "" {
		t.Fatalf("switching tabs left stale statusText: %q", panel.statusText)
	}
	panel.SetStatus("wheel-clear", false)
	panel.HandleMouse(term.MouseEvent{Type: term.MouseWheel, WheelDelta: 1})
	if panel.statusText != "" {
		t.Fatalf("mouse wheel left stale statusText: %q", panel.statusText)
	}
}

func TestMCPPanelConnectConfirmDisconnectAndStatusGen(t *testing.T) {
	var connectedID, disconnectedID string
	var cancelled bool
	data := MCPData{
		Tagline: "1/2 connected · 2 tools · 1 skill",
		Servers: []MCPServerEntry{
			{ID: "demo", Name: "demo", Meta: "2 tools · 1 skill · ~320", Description: "python3 mock_mcp.py", Connected: true},
			{ID: "github", Name: "github", Meta: "disconnected", Description: "https://api.github.com/mcp"},
		},
	}
	panel := NewMCPPanel(data, MCPCallbacks{
		OnConnect:    func(s MCPServerEntry) { connectedID = s.ID },
		OnDisconnect: func(s MCPServerEntry) { disconnectedID = s.ID },
		OnCancel:     func() { cancelled = true },
	})

	ctx := tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 24}}
	rendered := ansi.Strip(strings.Join(panel.Render(ctx, 90), "\n"))
	for _, want := range []string{"⬡ MCP", "demo", "2 tools · 1 skill", "github", "reconnect"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("MCPPanel missing %q:\n%s", want, rendered)
		}
	}

	// Enter connects/reconnects selected server.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if connectedID != "demo" {
		t.Fatalf("connectedID = %q, want demo", connectedID)
	}

	// Ctrl+D confirmation prompt renders, cannot be wiped by an older statusGen, and Esc cancels confirmation first.
	panel.SetStatus("Connected demo", false)
	oldGen := panel.StatusGen()
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	panel.ClearStatusIfGen(oldGen)
	confirmRendered := ansi.Strip(strings.Join(panel.Render(ctx, 90), "\n"))
	if !strings.Contains(confirmRendered, "Press Ctrl+D again to disconnect demo") {
		t.Fatalf("MCPPanel missing Ctrl+D confirm status:\n%s", confirmRendered)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if cancelled || panel.confirmDisconnectID != "" {
		t.Fatalf("Esc while confirm armed should cancel confirmation, not close panel (cancelled=%v, id=%q)", cancelled, panel.confirmDisconnectID)
	}

	// Arm + second Ctrl+D executes disconnect.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if disconnectedID != "demo" {
		t.Fatalf("disconnectedID = %q, want demo", disconnectedID)
	}

	// Ctrl+D on a disconnected server reports "not connected" instead of prompting.
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // github (disconnected)
	disconnectedID = ""
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if panel.confirmDisconnectID != "" || disconnectedID != "" {
		t.Fatalf("Ctrl+D on disconnected server should not arm confirm or disconnect")
	}
	if !strings.Contains(ansi.Strip(strings.Join(panel.Render(ctx, 90), "\n")), "github is not connected") {
		t.Fatalf("expected 'github is not connected' status")
	}

	// Empty state shows setup guidance and Esc-only hints.
	empty := NewMCPPanel(MCPData{Tagline: "no servers configured"}, MCPCallbacks{})
	emptyRendered := ansi.Strip(strings.Join(empty.Render(ctx, 90), "\n"))
	if !strings.Contains(emptyRendered, "san mcp add") || strings.Contains(emptyRendered, "Ctrl+D disconnect") {
		t.Fatalf("empty MCPPanel should show setup hint and Esc-only footer:\n%s", emptyRendered)
	}
}
