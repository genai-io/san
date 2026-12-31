package tool

import "github.com/genai-io/san/internal/core"

// Tool name constants used in runtime comparisons across the codebase.
const (
	ToolRead      = "Read"
	ToolWebFetch  = "WebFetch"
	ToolWebSearch = "WebSearch"
	ToolEdit      = "Edit"
	ToolWrite     = "Write"

	ToolBash       = "Bash"
	ToolPowerShell = "PowerShell"
	ToolSubagent   = "Subagent"
	ToolPeer       = "Peer"

	ToolSkill           = "Skill"
	ToolCron            = "Cron"
	ToolAskUserQuestion = "AskUserQuestion"
	ToolGenerateImage   = "GenerateImage"
)

// IsShellTool reports whether name is a tool that runs shell commands: Bash
// or PowerShell. Most platforms register one; a Windows with both may
// register both.
func IsShellTool(name string) bool {
	return name == ToolBash || name == ToolPowerShell
}

// IsAgentToolName reports whether the tool name represents an agent-like worker tool.
func IsAgentToolName(name string) bool {
	return name == ToolSubagent || name == ToolPeer
}

// SchemaOptions configures dynamic content embedded in tool schemas.
//
// Getters are evaluated at schema build time and may be nil.
type SchemaOptions struct {
	MCPTools      func() []core.ToolSchema
	AgentCatalog  func() string // summaries of enabled predefined agents
	ShellDirHelp  string        // host-specific cwd persistence guidance
	DisableImages bool          // omit image-reading capability from tool schemas
}

// builtinToolOrder is the canonical order the built-in tools are presented to
// the model. Each entry is resolved against the registry and described by the
// tool's own Schema, so this list controls ordering only — a tool's wire
// contract lives with its implementation. Every name here must resolve to a
// registered tool (guarded by TestBuiltinToolsAllRegistered); tools that are
// intentionally never exposed (e.g. TaskOutput) are simply left out of this
// list rather than skipped at runtime. TestBuiltinOrderCoversEveryRegisteredTool
// guards the reverse: a registered tool must not be missing from this order.
// Bash and PowerShell share a slot; whichever the platform lacks is skipped.
var builtinToolOrder = []string{
	ToolRead, ToolWebFetch, ToolWebSearch, ToolEdit, ToolWrite, ToolBash, ToolPowerShell, ToolAskUserQuestion,
	ToolSkill,
	ToolSubagent, ToolPeer,
	ToolCron,
	ToolGenerateImage,
}

// GetToolSchemasWith returns tool schemas with dynamic content from opts.
// Built-in schemas are sourced from each registered tool's Schema (the single
// source of truth), in builtinToolOrder.
func GetToolSchemasWith(opts SchemaOptions) []core.ToolSchema {
	var agentCatalog string
	if opts.AgentCatalog != nil {
		agentCatalog = opts.AgentCatalog()
	}
	tools := make([]core.ToolSchema, 0, len(builtinToolOrder)+8)
	for _, name := range builtinToolOrder {
		t, ok := Get(name)
		if !ok {
			// The shell slot's other tool; otherwise unreachable in a
			// correctly wired binary (TestBuiltinToolsAllRegistered).
			continue
		}
		if agentCatalog != "" {
			if aware, ok := t.(AgentCatalogAwareTool); ok {
				tools = append(tools, aware.SchemaWithAgentCatalog(agentCatalog))
				continue
			}
		}
		if opts.ShellDirHelp != "" {
			if aware, ok := t.(ShellDirectoryAwareTool); ok {
				tools = append(tools, aware.SchemaWithDirectoryHelp(opts.ShellDirHelp))
				continue
			}
		}
		if opts.DisableImages {
			if aware, ok := t.(ImageAwareTool); ok {
				tools = append(tools, aware.SchemaWithImages(false))
				continue
			}
		}
		tools = append(tools, t.Schema())
	}

	if opts.MCPTools != nil {
		tools = append(tools, opts.MCPTools()...)
	}

	return tools
}
