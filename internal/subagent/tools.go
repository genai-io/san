package subagent

import (
	"fmt"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
)

// SetParentTools installs the live parent catalogue getter before launching workers.
// Without a getter only worker policy applies. An installed getter returning no names grants none.
func (e *Executor) SetParentTools(get func() []string) { e.parentTools = get }

// SetParentDeferredTools supplies tool names deferred on the parent session.
// Generic workers without an explicit allow_tools list omit these to keep
// subagent context lean; explicit allow_tools or mcp-servers still select them.
func (e *Executor) SetParentDeferredTools(get func() []string) { e.parentDeferredTools = get }

func (e *Executor) parentCeiling() []string {
	if e.parentTools == nil {
		return nil
	}
	names := e.parentTools()
	if names == nil {
		return []string{}
	}
	return names
}

func (e *Executor) parentDeferredSet() map[string]bool {
	if e.parentDeferredTools == nil {
		return nil
	}
	names := e.parentDeferredTools()
	if len(names) == 0 {
		return nil
	}
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[name] = true
	}
	return out
}

func matchToolSelector(selector, name string) bool {
	if strings.HasSuffix(selector, "__*") {
		return tool.MatchToolSelector(selector, name)
	}
	return selector == name
}

func within(selectors []string, name string) bool {
	if selectors == nil {
		return true
	}
	for _, sel := range selectors {
		if matchToolSelector(sel, name) {
			return true
		}
	}
	return false
}

// workerSchemas is shared by preparation and every attempt (initial, fallback or continuation).
func (e *Executor) workerSchemas(config *AgentConfig, mode PermissionMode, ceiling []string) []core.ToolSchema {
	return e.buildWorkerSchemas(config, mode, ceiling, e.disableImages())
}

func (e *Executor) buildWorkerSchemas(config *AgentConfig, mode PermissionMode, ceiling []string, disableImages bool) []core.ToolSchema {
	var mcp func() []core.ToolSchema
	if e.mcpServers != nil {
		mcp = e.mcpServers.ToolSchemas
	}
	set := newAgentToolSet(config.AllowTools.Names(), config.DenyTools.BareNames(), e.disabledToolsSnapshot(), mcp)
	set.DisableImages = disableImages
	schemas := filterSchemasForPermission(set.Tools(), mode, config.AllowTools, e.interactions != nil || e.permissionResolver != nil)
	parent := e.parentCeiling()
	return slices.DeleteFunc(schemas, func(s core.ToolSchema) bool {
		return tool.IsParentOnlyTool(s.Name) || !within(ceiling, s.Name) || !within(parent, s.Name)
	})
}

type toolSelection struct {
	mode       PermissionMode
	definition *AgentConfig
	tools      []string
}

func (e *Executor) selectTools(req tool.AgentExecRequest) (*toolSelection, error) {
	var original []string
	var config *AgentConfig
	previous, pinned := req.ResolvedAgentConfig.(*toolSelection)
	if pinned {
		if previous == nil || previous.definition == nil || previous.tools == nil {
			return nil, fmt.Errorf("incomplete pinned worker policy")
		}
		config, original = previous.definition, previous.tools
	} else {
		var ok bool
		config, ok = e.resolveRequestAgentConfig(req)
		if !ok {
			return nil, fmt.Errorf("unknown or disabled agent: %s", req.Agent)
		}
		config = config.snapshot()
	}
	mode := e.requestPermissionMode(config, req)
	if pinned && previous.mode != mode {
		return nil, fmt.Errorf("worker permission mode changed after policy was pinned")
	}
	schemas := e.workerSchemas(config, mode, original)
	// Generic workers (no explicit allow_tools on request or agent definition)
	// stay lean by omitting MCP tools deferred on the parent session unless
	// explicitly granted via config.McpServers.
	var omitDeferred map[string]bool
	if !pinned && req.AllowTools == nil && len(config.AllowTools) == 0 {
		omitDeferred = e.parentDeferredSet()
	}
	// A pinned policy already validated the requested names. Re-intersect at
	// launch: a denied or subsequently revoked tool must stay absent, not turn
	// a valid worker into an invalid request.
	names := make([]string, 0, len(schemas))
	for _, s := range schemas {
		if omitDeferred[s.Name] && !matchesConfiguredMCPServer(config.McpServers, s.Name) {
			continue
		}
		if within(req.AllowTools, s.Name) {
			names = append(names, s.Name)
		}
	}
	for i, sel := range req.AllowTools {
		if !pinned {
			matched := false
			for _, name := range names {
				if matchToolSelector(sel, name) {
					matched = true
					break
				}
			}
			if !matched {
				return nil, fmt.Errorf("tool %q is not available to this worker", sel)
			}
		}
		if slices.Contains(req.AllowTools[:i], sel) {
			return nil, fmt.Errorf("duplicate worker tool %q", sel)
		}
	}
	denied := make([]string, 0, len(req.DenyTools))
	for i, sel := range req.DenyTools {
		if !tool.IsValidToolSelector(sel) {
			return nil, fmt.Errorf("invalid denied worker tool %q", sel)
		}
		if slices.Contains(req.DenyTools[:i], sel) {
			return nil, fmt.Errorf("duplicate denied worker tool %q", sel)
		}
		denied = append(denied, sel)
	}
	if len(denied) > 0 {
		names = slices.DeleteFunc(names, func(name string) bool {
			return within(denied, name)
		})
	}
	return &toolSelection{mode: mode, definition: config, tools: names}, nil
}

func matchesConfiguredMCPServer(servers []string, toolName string) bool {
	for _, srv := range servers {
		if srv != "" && strings.HasPrefix(toolName, "mcp__"+srv+"__") {
			return true
		}
	}
	return false
}

// Materialize the lazy prompt without copying its sync.Once or retaining its source file.
func (c *AgentConfig) snapshot() *AgentConfig {
	return &AgentConfig{
		Name: c.Name, Description: c.Description, Color: c.Color, WhenToUse: c.WhenToUse,
		Model: c.Model, Effort: c.Effort, PermissionMode: c.PermissionMode, MaxSteps: c.MaxSteps,
		AllowTools: slices.Clone(c.AllowTools), DenyTools: slices.Clone(c.DenyTools),
		Skills: slices.Clone(c.Skills), McpServers: slices.Clone(c.McpServers),
		SystemPrompt: c.GetSystemPrompt(), Source: c.Source, displayOnly: c.displayOnly,
	}
}
