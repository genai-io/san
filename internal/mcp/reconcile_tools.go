package mcp

import (
	"github.com/genai-io/san/internal/core"
)

// ReconcileTools syncs the MCP tools in a tool set with the live direct catalog,
// minus disabled tools. Built-in tools (including ToolSearch/CallTool) are untouched.
func ReconcileTools(tools *core.Tools, catalog []core.Tool, disabled map[string]bool) {
	live := make(map[string]bool)
	for _, t := range catalog {
		name := t.Schema().Name
		if disabled[name] {
			continue
		}
		live[name] = true
		tools.Add(t, "mcp:"+name)
	}
	for _, schema := range tools.Schemas() {
		if (IsMCPTool(schema.Name) || IsMCPResourceTool(schema.Name)) && !live[schema.Name] {
			tools.Remove(schema.Name, "mcp:"+schema.Name)
		}
	}
}

// DirectTools returns the enabled MCP core.Tools that should be placed directly
// in req.Tools for the given exposure mode and per-tool deferred overrides.
func DirectTools(servers *ServerSet, mode ExposureMode, deferredOverrides, disabled map[string]bool) []core.Tool {
	if servers == nil {
		return nil
	}
	direct, _ := PartitionTools(servers.ToolSchemas(), mode, deferredOverrides, disabled)
	return AsCoreTools(direct, servers)
}

// DeferredTools returns the enabled MCP core.Tools served through ToolSearch/CallTool.
func DeferredTools(servers *ServerSet, mode ExposureMode, deferredOverrides, disabled map[string]bool) []core.Tool {
	if servers == nil {
		return nil
	}
	_, deferred := PartitionTools(servers.ToolSchemas(), mode, deferredOverrides, disabled)
	return asServerTools(deferred, servers)
}
