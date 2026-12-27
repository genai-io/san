package setting

import "testing"

func TestMCPPolicyDefaultsAndEnvOverride(t *testing.T) {
	var p MCPPolicy
	if got := p.ResolvedLoading(); got != MCPToolLoadingAuto {
		t.Fatalf("default loading = %q, want auto", got)
	}
	if got := p.DeferToolsLimit(); got != DefaultMCPAutoDeferTools {
		t.Fatalf("default tools limit = %d, want %d", got, DefaultMCPAutoDeferTools)
	}
	if got := p.DeferPercentLimit(); got != DefaultMCPAutoDeferPercent {
		t.Fatalf("default percent limit = %d, want %d", got, DefaultMCPAutoDeferPercent)
	}

	zero := 0
	p.AutoDeferTools = &zero
	p.AutoDeferPercent = &zero
	if p.DeferToolsLimit() != 0 || p.DeferPercentLimit() != 0 {
		t.Fatalf("explicit zero should disable limits, got tools=%d pct=%d", p.DeferToolsLimit(), p.DeferPercentLimit())
	}

	t.Setenv("SAN_MCP_TOOL_LOADING", "deferred")
	p.ToolLoading = MCPToolLoadingDirect
	if got := p.ResolvedLoading(); got != MCPToolLoadingDeferred {
		t.Fatalf("env override loading = %q, want deferred", got)
	}
}

func TestMergeMCPPolicyAndDeferredTools(t *testing.T) {
	ten, eight := 10, 8
	base := &Data{
		DeferredTools: map[string]bool{"Cron": true, "mcp__a__one": false},
		MCP: &MCPPolicy{
			ToolLoading:      MCPToolLoadingAuto,
			AutoDeferTools:   &ten,
			AutoDeferPercent: &eight,
		},
	}
	twenty := 20
	overlay := &Data{
		DeferredTools: map[string]bool{"GenerateImage": true},
		MCP: &MCPPolicy{
			AutoDeferTools: &twenty,
		},
	}
	got := mergeSettings(base, overlay)
	if got.MCP == nil {
		t.Fatal("merged MCP is nil")
	}
	if got.MCP.ToolLoading != MCPToolLoadingAuto {
		t.Fatalf("ToolLoading = %q, want auto", got.MCP.ToolLoading)
	}
	if got.MCP.DeferToolsLimit() != 20 {
		t.Fatalf("AutoDeferTools = %d, want 20", got.MCP.DeferToolsLimit())
	}
	if got.MCP.DeferPercentLimit() != 8 {
		t.Fatalf("AutoDeferPercent = %d, want 8", got.MCP.DeferPercentLimit())
	}
	if !got.DeferredTools["Cron"] || !got.DeferredTools["GenerateImage"] {
		t.Fatalf("DeferredTools lost deferred entries: %v", got.DeferredTools)
	}
	if pinned, ok := got.DeferredTools["mcp__a__one"]; !ok || pinned {
		t.Fatalf("DeferredTools lost pinned=false entry: %v", got.DeferredTools)
	}
}

func TestDefaultToolPolicy(t *testing.T) {
	def := WithDefaultDeferredTools(nil)
	for _, name := range []string{"WebFetch", "WebSearch", "SendMessage", "GenerateImage"} {
		if !IsDefaultDeferredTool(name) || !def[name] {
			t.Fatalf("%s should default deferred", name)
		}
	}
	for _, name := range []string{"Read", "Edit", "Write", "Bash", "Skill", "AskUserQuestion", "Agent"} {
		if IsDefaultDeferredTool(name) || def[name] {
			t.Fatalf("%s should default direct", name)
		}
	}
	for _, name := range []string{"Cron", "AgentStop"} {
		if !IsDefaultDisabledTool(name) {
			t.Fatalf("%s should default disabled", name)
		}
	}
	overridden := WithDefaultDeferredTools(map[string]bool{"WebSearch": false, "Agent": true})
	if overridden["WebSearch"] {
		t.Fatal("explicit false should override default-deferred WebSearch to direct")
	}
	if !overridden["Agent"] {
		t.Fatal("explicit true should defer Agent")
	}
}
