package subagent

import (
	"slices"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/tool"
	_ "github.com/genai-io/san/internal/tool/register"
)

func TestSubagentDeferredMCPCeilingAndServerGlob(t *testing.T) {
	servers := mcp.NewServerSetForTestWithTools(map[string][]mcp.MCPTool{
		"github": {
			{Name: "get_pr", Description: "Fetch PR"},
			{Name: "list_issues", Description: "List issues"},
		},
		"slack": {
			{Name: "post_message", Description: "Post message"},
		},
	})
	defer servers.Close()

	e := NewExecutor(nil, t.TempDir(), "test-model", nil)
	e.SetMCPDependencies(servers)
	e.SetParentPermissionMode(func() PermissionMode { return PermissionBypass })
	e.SetParentTools(func() []string {
		return []string{
			"Read", "Edit", "Bash", "WebSearch",
			"mcp__github__get_pr", "mcp__github__list_issues", "mcp__slack__post_message",
		}
	})
	e.SetParentDeferredTools(func() []string {
		return []string{"mcp__github__get_pr", "mcp__github__list_issues", "mcp__slack__post_message"}
	})

	// 1. Generic worker without allow_tools omits parent-deferred MCP tools to stay lean.
	generic, err := e.selectTools(tool.AgentExecRequest{Prompt: "inspect repo"})
	if err != nil {
		t.Fatalf("generic selectTools error: %v", err)
	}
	for _, mcpName := range []string{"mcp__github__get_pr", "mcp__github__list_issues", "mcp__slack__post_message"} {
		if slices.Contains(generic.tools, mcpName) {
			t.Fatalf("generic worker unexpectedly inherited deferred MCP tool %s: %v", mcpName, generic.tools)
		}
	}
	if !slices.Contains(generic.tools, "Read") {
		t.Fatalf("generic worker missing core Read tool: %v", generic.tools)
	}

	// 2. Explicit allow_tools with mcp__github__* server wildcard grants github tools only.
	scoped, err := e.selectTools(tool.AgentExecRequest{
		Prompt:     "check PR",
		AllowTools: []string{"Read", "mcp__github__*"},
	})
	if err != nil {
		t.Fatalf("wildcard allow_tools error: %v", err)
	}
	wantScoped := []string{"Read", "mcp__github__get_pr", "mcp__github__list_issues"}
	for _, w := range wantScoped {
		if !slices.Contains(scoped.tools, w) {
			t.Fatalf("scoped worker missing %s: %v", w, scoped.tools)
		}
	}
	if slices.Contains(scoped.tools, "mcp__slack__post_message") {
		t.Fatalf("scoped worker should not include slack: %v", scoped.tools)
	}

	// 3. deny_tools with server wildcard overrides allow_tools.
	denied, err := e.selectTools(tool.AgentExecRequest{
		Prompt:     "read only",
		AllowTools: []string{"Read", "mcp__github__*"},
		DenyTools:  []string{"mcp__github__*"},
	})
	if err != nil {
		t.Fatalf("wildcard deny_tools error: %v", err)
	}
	if len(denied.tools) != 1 || denied.tools[0] != "Read" {
		t.Fatalf("expected only [Read] after deny wildcard, got %v", denied.tools)
	}

	// 4. Unknown server wildcard and embedded "__" wildcard fail fast.
	for _, bad := range []string{"mcp__missing__*", "mcp__github__pr__*", "mcp______*"} {
		if _, err := e.selectTools(tool.AgentExecRequest{
			Prompt:     "bad",
			AllowTools: []string{bad},
		}); err == nil {
			t.Fatalf("expected invalid/unknown wildcard %q to fail", bad)
		}
	}

	// 5. Custom predefined AgentConfig with mcp__<server>__* in allow_tools and deny_tools works end-to-end.
	custom := &AgentConfig{
		Name:       "gh-worker",
		AllowTools: ToolList{{Name: "Read"}, {Name: "mcp__github__*"}, {Name: "mcp__slack__*"}},
		DenyTools:  ToolList{{Name: "mcp__slack__*"}},
	}
	customSel, err := e.selectTools(tool.AgentExecRequest{
		Prompt:              "custom",
		ResolvedAgentConfig: custom,
	})
	if err != nil {
		t.Fatalf("custom agent wildcard selectTools error: %v", err)
	}
	for _, want := range []string{"Read", "mcp__github__get_pr", "mcp__github__list_issues"} {
		if !slices.Contains(customSel.tools, want) {
			t.Fatalf("custom agent missing %s: %v", want, customSel.tools)
		}
	}
	if slices.Contains(customSel.tools, "mcp__slack__post_message") {
		t.Fatalf("custom agent deny_tools wildcard failed to exclude slack: %v", customSel.tools)
	}

	_ = core.ToolSchema{}
}
