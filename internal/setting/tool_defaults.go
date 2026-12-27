package setting

import (
	"maps"

	"github.com/genai-io/san/internal/infra/shell"
)

// Factory default tool policy (Pi-inspired minimal core + progressive disclosure):
//
//   - Direct (core tools always in req.Tools):
//     Read, Edit, Write, Bash (or PowerShell), Skill, AskUserQuestion, Agent
//   - Deferred (0 schema tokens at startup; discovered via ToolSearch + ToolCall):
//     WebFetch, WebSearch, Peer, GenerateImage
//     MCP servers default to toolLoading="auto" (>15 tools or >5% context window).
//   - Disabled (rare, opt-in, or platform-redundant; enable via /tools):
//     Cron, ToolScript (Code Mode), secondary Windows shell (e.g. Bash beside PowerShell)

var defaultDisabledTools = map[string]bool{
	"Cron":       true,
	"ToolScript": true,
}

var defaultDeferredTools = map[string]bool{
	"WebFetch":      true,
	"WebSearch":     true,
	"Peer":          true,
	"GenerateImage": true,
}

// IsDefaultDisabledTool reports whether the tool ships disabled.
func IsDefaultDisabledTool(name string) bool {
	return defaultDisabledTools[name] || name == secondShellTool()
}

// IsDefaultDeferredTool reports whether the tool ships deferred behind ToolSearch/ToolCall.
func IsDefaultDeferredTool(name string) bool {
	return defaultDeferredTools[name]
}

// IsDefaultDeferredToolForLoading reports whether name defaults to deferred
// under the active tool loading policy. Direct loading promotes optional
// built-ins (WebFetch, WebSearch, Peer, GenerateImage) to direct unless
// explicitly overridden in deferredTools.
func IsDefaultDeferredToolForLoading(name string, loading MCPToolLoading) bool {
	if loading == MCPToolLoadingDirect {
		return false
	}
	return defaultDeferredTools[name]
}

// secondShellTool names the shell tool offered beside the default one — Bash,
// on a Windows that has Git Bash — which ships disabled. Empty when there is none.
func secondShellTool() string {
	if second, ok := shell.SecondShell(); ok {
		return second.Kind.ToolName()
	}
	return ""
}

// WithDefaultDisabledTools overlays factory disabled defaults onto explicit
// settings entries: an explicit entry (true or false) always wins.
func WithDefaultDisabledTools(explicit map[string]bool) map[string]bool {
	result := make(map[string]bool, len(explicit)+len(defaultDisabledTools)+1)
	maps.Copy(result, defaultDisabledTools)
	if second := secondShellTool(); second != "" {
		result[second] = true
	}
	maps.Copy(result, explicit)
	for name, disabled := range result {
		if !disabled {
			delete(result, name)
		}
	}
	return result
}

// WithDefaultDeferredTools overlays factory deferred defaults onto explicit
// settings entries: explicit true defers a tool, explicit false pins a tool
// direct (both default-deferred built-ins and MCP tools), and absent keys fall
// back to the factory default.
func WithDefaultDeferredTools(explicit map[string]bool) map[string]bool {
	return WithDefaultDeferredToolsForLoading(explicit, MCPToolLoadingAuto)
}

// WithDefaultDeferredToolsForLoading resolves effective per-tool deferred
// overrides for the given tool loading mode. Under MCPToolLoadingDirect,
// optional built-in tools default to direct while explicit overrides still win.
func WithDefaultDeferredToolsForLoading(explicit map[string]bool, loading MCPToolLoading) map[string]bool {
	if loading == MCPToolLoadingDirect {
		if len(explicit) == 0 {
			return map[string]bool{}
		}
		return maps.Clone(explicit)
	}
	result := make(map[string]bool, len(explicit)+len(defaultDeferredTools))
	maps.Copy(result, defaultDeferredTools)
	maps.Copy(result, explicit)
	return result
}
