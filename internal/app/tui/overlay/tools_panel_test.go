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
	var connectedID, disconnectedID, removedID string
	var addedReq MCPAddRequest
	var cancelled bool
	data := MCPData{
		Tagline: "1/2 connected · 2 tools · 1 skill",
		Servers: []MCPServerEntry{
			{
				ID: "demo", Name: "demo", Scope: "project", Meta: "2 tools · 1 skill · ~320",
				Endpoint: "stdio · python3 mock_mcp.py", Detail: "Tools: ping, audit  ·  Skills: deploy-check",
				Connected: true, Removable: true,
				Capabilities: []MCPCapabilityItem{
					{Kind: "Tools", Name: "ping", Meta: "direct · ~80", Description: "Ping the demo server.", Glyph: "●", State: ToolStateDirect},
					{Kind: "Skills", Name: "deploy-check", Meta: "/demo:deploy-check · 1 file", Description: "Verify release checklist.", Glyph: "◆"},
					{Kind: "Prompts", Name: "check-release", Meta: "/mcp__demo__check-release", Description: "Generate release audit prompt.", Glyph: "⌘"},
				},
			},
			{ID: "github", Name: "github", Scope: "user", Meta: "disconnected", Endpoint: "http · https://api.github.com/mcp", Detail: "Not connected — press Enter to connect", Removable: true},
		},
	}
	panel := NewMCPPanel(data, MCPCallbacks{
		OnConnect:    func(s MCPServerEntry) { connectedID = s.ID },
		OnDisconnect: func(s MCPServerEntry) { disconnectedID = s.ID },
		OnRemove:     func(s MCPServerEntry) { removedID = s.ID },
		OnAdd:        func(req MCPAddRequest) error { addedReq = req; return nil },
		OnCancel:     func() { cancelled = true },
	})

	ctx := tui.RenderContext{Viewport: tui.Size{Width: 110, Height: 30}}
	serversRows := panel.Render(ctx, 100)
	rendered := ansi.Strip(strings.Join(serversRows, "\n"))
	for _, want := range []string{"MCP Servers", "SERVERS", "ADD", "demo", "project", "2 tools · 1 skill", "github", "Enter inspect", "Ctrl+R reconnect", "Ctrl+X remove"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("MCPPanel missing %q:\n%s", want, rendered)
		}
	}

	// Typing filters servers and Esc clears the filter before closing.
	for _, r := range "git" {
		panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	filtered := ansi.Strip(strings.Join(panel.Render(ctx, 100), "\n"))
	if strings.Contains(filtered, "demo") || !strings.Contains(filtered, "github") {
		t.Fatalf("expected filter 'git' to show only github:\n%s", filtered)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if cancelled {
		t.Fatal("Esc with active filter should clear filter instead of closing panel")
	}

	// Enter on a connected server opens the detail drill-down view with identical outer height.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !panel.InDetail() {
		t.Fatal("Enter on connected server should open detail view")
	}
	detailRows := panel.Render(ctx, 100)
	if len(detailRows) != len(serversRows) {
		t.Fatalf("Servers and Detail card heights differ: Servers=%d Detail=%d", len(serversRows), len(detailRows))
	}
	detailOut := ansi.Strip(strings.Join(detailRows, "\n"))
	for _, want := range []string{"MCP Servers  ›  demo", "TOOLS (1)", "ping", "SKILLS (1)", "deploy-check", "PROMPTS (1)", "check-release", "Ping the demo server."} {
		if !strings.Contains(detailOut, want) {
			t.Fatalf("detail view missing %q:\n%s", want, detailOut)
		}
	}
	// Down moves to Skill item and updates footer description.
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})
	detailSkill := ansi.Strip(strings.Join(panel.Render(ctx, 100), "\n"))
	if !strings.Contains(detailSkill, "Verify release checklist.") {
		t.Fatalf("expected skill description in footer after Down:\n%s", detailSkill)
	}
	// Ctrl+R inside detail view reconnects.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'r', Mod: term.ModCtrl})
	if connectedID != "demo" {
		t.Fatalf("Ctrl+R in detail view connectedID = %q, want demo", connectedID)
	}
	// Esc exits detail view back to Servers list without closing panel.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if cancelled || panel.InDetail() {
		t.Fatalf("Esc in detail view should return to Servers list (cancelled=%v, inDetail=%v)", cancelled, panel.InDetail())
	}

	// Ctrl+D confirmation prompt renders, cannot be wiped by an older statusGen, and Esc cancels confirmation first.
	panel.SetStatus("Connected demo", false)
	oldGen := panel.StatusGen()
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	panel.ClearStatusIfGen(oldGen)
	confirmRendered := ansi.Strip(strings.Join(panel.Render(ctx, 100), "\n"))
	if !strings.Contains(confirmRendered, "Press Ctrl+D again to disconnect demo") {
		t.Fatalf("MCPPanel missing Ctrl+D confirm status:\n%s", confirmRendered)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if cancelled || panel.confirmID != "" {
		t.Fatalf("Esc while confirm armed should cancel confirmation, not close panel (cancelled=%v, id=%q)", cancelled, panel.confirmID)
	}

	// Arm + second Ctrl+D executes disconnect.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if disconnectedID != "demo" {
		t.Fatalf("disconnectedID = %q, want demo", disconnectedID)
	}

	// Double Ctrl+X removes a removable server.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'x', Mod: term.ModCtrl})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'x', Mod: term.ModCtrl})
	if removedID != "demo" {
		t.Fatalf("removedID = %q, want demo", removedID)
	}

	// Ctrl+D on a disconnected server reports "not connected" instead of prompting.
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // github (disconnected)
	disconnectedID = ""
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if panel.confirmID != "" || disconnectedID != "" {
		t.Fatalf("Ctrl+D on disconnected server should not arm confirm or disconnect")
	}
	if !strings.Contains(ansi.Strip(strings.Join(panel.Render(ctx, 100), "\n")), "github is not connected") {
		t.Fatalf("expected 'github is not connected' status")
	}

	// Tab switches to Add tab with identical outer height and submits a stdio server cleanly.
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if panel.ActiveTab() != 1 {
		t.Fatalf("ActiveTab = %d, want 1", panel.ActiveTab())
	}
	addRows := panel.Render(ctx, 100)
	if len(addRows) != len(serversRows) {
		t.Fatalf("Servers and Add card heights differ: Servers=%d Add=%d", len(serversRows), len(addRows))
	}
	for _, r := range "fs" {
		panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter}) // jumps to Command
	for _, r := range `npx -y "@modelcontextprotocol/server-filesystem" .` {
		panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter}) // jumps to Save & Connect
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter}) // submits
	if addedReq.Name != "fs" || addedReq.Transport != "stdio" || addedReq.Command != "npx" || len(addedReq.Args) != 3 || addedReq.Scope != "project" {
		t.Fatalf("unexpected addedReq: %+v", addedReq)
	}
	if panel.ActiveTab() != 0 {
		t.Fatalf("expected Add submit to switch back to Servers tab, got %d", panel.ActiveTab())
	}

	// Empty state shows setup guidance and Tab Add + Esc hints.
	empty := NewMCPPanel(MCPData{Tagline: "no servers configured"}, MCPCallbacks{})
	emptyRendered := ansi.Strip(strings.Join(empty.Render(ctx, 100), "\n"))
	if !strings.Contains(emptyRendered, "san mcp add") || strings.Contains(emptyRendered, "Ctrl+D disconnect") {
		t.Fatalf("empty MCPPanel should show setup hint without disconnect hint:\n%s", emptyRendered)
	}

	// External SetStatus disarms an armed confirmation so a stale single Ctrl+X cannot silently remove.
	panel.SelectServer("demo")
	removedID = ""
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'x', Mod: term.ModCtrl})
	if panel.confirmID != "demo" {
		t.Fatalf("expected confirmID=demo, got %q", panel.confirmID)
	}
	panel.SetStatus("Connected github", false)
	if panel.confirmID != "" || panel.confirmAction != "" {
		t.Fatalf("external SetStatus must disarm pending confirmation, got action=%q id=%q", panel.confirmAction, panel.confirmID)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'x', Mod: term.ModCtrl})
	if removedID != "" {
		t.Fatalf("single Ctrl+X after SetStatus should re-arm, not immediately remove")
	}

	// Paste works in Servers search and Add form, and Add validates server names, quotes, and URLs.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape}) // cancel confirm
	panel.HandlePaste(term.PasteEvent{Text: "git\n"})
	if !strings.Contains(ansi.Strip(strings.Join(panel.Render(ctx, 100), "\n")), "github") {
		t.Fatal("HandlePaste on Servers tab did not filter to github")
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab}) // Add tab
	addedReq = MCPAddRequest{}
	panel.HandlePaste(term.PasteEvent{Text: "bad__name"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if addedReq.Name != "" || !strings.Contains(panel.statusText, "no '__'") {
		t.Fatalf("expected __ server name rejection, got req=%+v status=%q", addedReq, panel.statusText)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	panel.HandlePaste(term.PasteEvent{Text: "remote-api"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})  // Transport
	panel.HandleKey(term.KeyEvent{Code: term.KeyRight}) // http
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})  // URL
	panel.HandlePaste(term.PasteEvent{Text: "not-a-url"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if addedReq.Name != "" || !strings.Contains(panel.statusText, "http://") {
		t.Fatalf("expected URL validation failure, got req=%+v status=%q", addedReq, panel.statusText)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	panel.HandlePaste(term.PasteEvent{Text: "https://example.com/mcp"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if addedReq.Name != "remote-api" || addedReq.Transport != "http" || addedReq.URL != "https://example.com/mcp" {
		t.Fatalf("unexpected HTTP addedReq: %+v", addedReq)
	}

	// ToolsPanel also supports HandlePaste for filtering.
	tp := NewToolsPanel(ToolsData{Tools: []ToolEntry{{ID: "Read", Name: "Read"}, {ID: "WebSearch", Name: "WebSearch"}}}, ToolsCallbacks{})
	tp.HandlePaste(term.PasteEvent{Text: "Web\n"})
	tpOut := ansi.Strip(strings.Join(tp.Render(ctx, 100), "\n"))
	if strings.Contains(tpOut, "Read") || !strings.Contains(tpOut, "WebSearch") {
		t.Fatalf("ToolsPanel HandlePaste failed to filter:\n%s", tpOut)
	}
}

func TestMCPPanelEnvHeadersAndEdit(t *testing.T) {
	var addedReq, editedReq MCPAddRequest
	var cancelled bool
	data := MCPData{
		Tagline: "1/2 connected",
		Servers: []MCPServerEntry{
			{
				ID: "api", Name: "api", Scope: "local", Meta: "connected",
				Endpoint: "http · https://api.example.com/mcp", Connected: true, Removable: true,
				Transport: "http", URL: "https://api.example.com/mcp",
				Headers: map[string]string{"Authorization": "Bearer super-secret", "X-Org": "acme"},
			},
			{
				ID: "plug", Name: "plug", Scope: "plugin", Meta: "connected",
				Endpoint: "stdio · plug-bin", Connected: true, Removable: false,
				Transport: "stdio", Command: "plug-bin",
			},
		},
	}
	panel := NewMCPPanel(data, MCPCallbacks{
		OnAdd:    func(req MCPAddRequest) error { addedReq = req; return nil },
		OnEdit:   func(req MCPAddRequest) error { editedReq = req; return nil },
		OnCancel: func() { cancelled = true },
	})
	ctx := tui.RenderContext{Viewport: tui.Size{Width: 110, Height: 30}}
	serversRows := panel.Render(ctx, 100)

	// Detail view shows header keys without exposing secret values, keeping card height identical.
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	detailRows := panel.Render(ctx, 100)
	if len(detailRows) != len(serversRows) {
		t.Fatalf("Detail height mismatch: got %d, want %d", len(detailRows), len(serversRows))
	}
	detailOut := ansi.Strip(strings.Join(detailRows, "\n"))
	if !strings.Contains(detailOut, "Headers: Authorization, X-Org") || strings.Contains(detailOut, "super-secret") {
		t.Fatalf("Detail view should list header keys without raw values:\n%s", detailOut)
	}
	if !strings.Contains(detailOut, "Ctrl+E edit") {
		t.Fatalf("Detail view missing Ctrl+E edit hint:\n%s", detailOut)
	}
	// Pasting inside Detail view must not mutate the hidden Servers search query.
	panel.HandlePaste(term.PasteEvent{Text: "should-not-filter"})
	if len(panel.query) != 0 {
		t.Fatalf("HandlePaste in Detail view mutated search query: %q", string(panel.query))
	}

	// Ctrl+E from Detail view opens pre-filled Edit form with breadcrumb (no tab strip) and identical card height;
	// Esc cancels edit back to Servers without closing.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'e', Mod: term.ModCtrl})
	if !panel.IsEditing() || panel.ActiveTab() != 1 {
		t.Fatalf("expected editing mode on Add tab, editing=%v tab=%d", panel.IsEditing(), panel.ActiveTab())
	}
	editRows := panel.Render(ctx, 100)
	if len(editRows) != len(serversRows) {
		t.Fatalf("Edit height mismatch: got %d, want %d", len(editRows), len(serversRows))
	}
	editOut := ansi.Strip(strings.Join(editRows, "\n"))
	for _, want := range []string{"MCP Servers  ›  edit api", "● http", "HEADERS (2)", "Authorization: Bearer super-secret", "X-Org: acme", "● local", ".san/mcp.local.json", "Save & Reconnect"} {
		if !strings.Contains(editOut, want) {
			t.Fatalf("Edit form missing %q:\n%s", want, editOut)
		}
	}
	if strings.Contains(editOut, "SERVERS") {
		t.Fatalf("Edit breadcrumb view should hide tab strip:\n%s", editOut)
	}
	// Tab in Edit breadcrumb mode navigates form fields without discarding edits.
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if !panel.IsEditing() || panel.addSel != 1 {
		t.Fatalf("Tab in edit mode should advance field without leaving edit (editing=%v addSel=%d)", panel.IsEditing(), panel.addSel)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab, Mod: term.ModShift})
	if !panel.IsEditing() || panel.addSel != 0 {
		t.Fatalf("Shift+Tab in edit mode should move back (editing=%v addSel=%d)", panel.IsEditing(), panel.addSel)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if cancelled || panel.IsEditing() || panel.ActiveTab() != 0 {
		t.Fatalf("Esc in edit mode should return to Servers tab (cancelled=%v editing=%v tab=%d)", cancelled, panel.IsEditing(), panel.ActiveTab())
	}

	// Re-open Edit from Servers tab, add a third header via Enter, and save with Ctrl+S.
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'e', Mod: term.ModCtrl})
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})  // Transport
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})  // URL
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})  // Header 0 (Authorization)
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})  // Header 1 (X-Org)
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter}) // Appends Header 2
	for _, r := range "X-Trace: abc:123" {
		panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if editedReq.OriginalName != "api" || editedReq.OriginalScope != "local" || editedReq.Name != "api" {
		t.Fatalf("unexpected editedReq identity: %+v", editedReq)
	}
	if editedReq.Headers["Authorization"] != "Bearer super-secret" || editedReq.Headers["X-Org"] != "acme" || editedReq.Headers["X-Trace"] != "abc:123" {
		t.Fatalf("unexpected editedReq headers: %#v", editedReq.Headers)
	}

	// Plugin-managed server rejects Ctrl+E.
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // plug
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'e', Mod: term.ModCtrl})
	if panel.IsEditing() || !strings.Contains(panel.statusText, "managed by a plugin") {
		t.Fatalf("expected plugin edit rejection, editing=%v status=%q", panel.IsEditing(), panel.statusText)
	}

	// Add tab supports multi-line paste for Env vars and validates bad entries before saving.
	panel.OpenAdd()
	panel.HandlePaste(term.PasteEvent{Text: "local-tool"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // Transport (stdio)
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // Command
	panel.HandlePaste(term.PasteEvent{Text: "python3 server.py"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // Env row 0
	panel.HandlePaste(term.PasteEvent{Text: "BAD_NO_EQUALS"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if addedReq.Name != "" || !strings.Contains(panel.statusText, "KEY=value") {
		t.Fatalf("expected invalid env rejection, req=%+v status=%q", addedReq, panel.statusText)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	panel.HandlePaste(term.PasteEvent{Text: "API_KEY=tok=1\nDEBUG=true\n"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})     // appends empty row 2
	panel.HandleKey(term.KeyEvent{Code: term.KeyBackspace}) // removes empty row 2
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if addedReq.Name != "local-tool" || addedReq.Transport != "stdio" || addedReq.Env["API_KEY"] != "tok=1" || addedReq.Env["DEBUG"] != "true" {
		t.Fatalf("unexpected stdio addedReq: %+v", addedReq)
	}

	// Add tab supports multi-line paste for HTTP headers and preserves transport-specific Command/URL and KV rows.
	panel.OpenAdd()
	panel.HandlePaste(term.PasteEvent{Text: "remote-sse"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // Transport (stdio)
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // Command
	panel.HandlePaste(term.PasteEvent{Text: "echo local"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyUp})    // Transport
	panel.HandleKey(term.KeyEvent{Code: term.KeyRight}) // http
	panel.HandleKey(term.KeyEvent{Code: term.KeyRight}) // sse
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})  // URL (must be empty, not "echo local")
	panel.HandlePaste(term.PasteEvent{Text: "https://mcp.example.com/sse"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown}) // Headers row 0
	panel.HandlePaste(term.PasteEvent{Text: "Authorization: Bearer ${API_TOKEN}\nX-Tenant: team-a\n"})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if addedReq.Name != "remote-sse" || addedReq.Transport != "sse" || addedReq.URL != "https://mcp.example.com/sse" || addedReq.Headers["Authorization"] != "Bearer ${API_TOKEN}" || addedReq.Headers["X-Tenant"] != "team-a" {
		t.Fatalf("unexpected sse addedReq: %+v", addedReq)
	}
}
