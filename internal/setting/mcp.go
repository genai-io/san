package setting

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type MCPToolLoading string

const (
	MCPToolLoadingAuto     MCPToolLoading = "auto"
	MCPToolLoadingDeferred MCPToolLoading = "deferred"
	MCPToolLoadingDirect   MCPToolLoading = "direct"

	DefaultMCPAutoDeferTools      = 15
	DefaultMCPAutoDeferPercent    = 5
	DefaultMCPFallbackDeferTokens = 8000
)

// MCPPolicy configures how San surfaces MCP tools while keeping mcp.json
// strictly standard.
type MCPPolicy struct {
	ToolLoading      MCPToolLoading `json:"toolLoading,omitempty"`
	AutoDeferTools   *int           `json:"autoDeferTools,omitempty"`
	AutoDeferPercent *int           `json:"autoDeferPercent,omitempty"`
}

func (p MCPPolicy) Clone() MCPPolicy {
	out := p
	out.AutoDeferTools = clonePtr(p.AutoDeferTools)
	out.AutoDeferPercent = clonePtr(p.AutoDeferPercent)
	return out
}

func cloneMCPPolicy(p *MCPPolicy) *MCPPolicy {
	if p == nil {
		return nil
	}
	cp := p.Clone()
	return &cp
}

func mergeMCPPolicy(base, overlay *MCPPolicy) *MCPPolicy {
	if base == nil {
		return cloneMCPPolicy(overlay)
	}
	if overlay == nil {
		return cloneMCPPolicy(base)
	}
	out := base.Clone()
	if overlay.ToolLoading != "" {
		out.ToolLoading = overlay.ToolLoading
	}
	if overlay.AutoDeferTools != nil {
		out.AutoDeferTools = clonePtr(overlay.AutoDeferTools)
	}
	if overlay.AutoDeferPercent != nil {
		out.AutoDeferPercent = clonePtr(overlay.AutoDeferPercent)
	}
	return &out
}

func ParseMCPToolLoading(raw string) (MCPToolLoading, bool) {
	switch MCPToolLoading(strings.ToLower(strings.TrimSpace(raw))) {
	case MCPToolLoadingAuto:
		return MCPToolLoadingAuto, true
	case MCPToolLoadingDeferred:
		return MCPToolLoadingDeferred, true
	case MCPToolLoadingDirect:
		return MCPToolLoadingDirect, true
	default:
		return "", false
	}
}

func (p MCPPolicy) ResolvedLoading() MCPToolLoading {
	if raw := strings.TrimSpace(Getenv("MCP_TOOL_LOADING")); raw != "" {
		if mode, ok := ParseMCPToolLoading(raw); ok {
			return mode
		}
	}
	if mode, ok := ParseMCPToolLoading(string(p.ToolLoading)); ok {
		return mode
	}
	return MCPToolLoadingAuto
}

func (p MCPPolicy) DeferToolsLimit() int {
	if p.AutoDeferTools == nil {
		return DefaultMCPAutoDeferTools
	}
	if *p.AutoDeferTools < 0 {
		return 0
	}
	return *p.AutoDeferTools
}

func (p MCPPolicy) DeferPercentLimit() int {
	if p.AutoDeferPercent == nil {
		return DefaultMCPAutoDeferPercent
	}
	if *p.AutoDeferPercent < 0 {
		return 0
	}
	if *p.AutoDeferPercent > 100 {
		return 100
	}
	return *p.AutoDeferPercent
}

func (p MCPPolicy) Validate() error {
	if p.ToolLoading != "" {
		if _, ok := ParseMCPToolLoading(string(p.ToolLoading)); !ok {
			return fmt.Errorf("invalid mcp.toolLoading %q", p.ToolLoading)
		}
	}
	if p.AutoDeferTools != nil && *p.AutoDeferTools < 0 {
		return fmt.Errorf("mcp.autoDeferTools must be >= 0")
	}
	if p.AutoDeferPercent != nil && (*p.AutoDeferPercent < 0 || *p.AutoDeferPercent > 100) {
		return fmt.Errorf("mcp.autoDeferPercent must be between 0 and 100")
	}
	return nil
}

func (s *Settings) MCP() MCPPolicy {
	if s != nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.data != nil && s.data.MCP != nil {
			return s.data.MCP.Clone()
		}
	}
	return MCPPolicy{}
}

// DeferredTools returns effective per-tool deferred overrides with factory
// defaults applied for the active tool loading policy: true = deferred,
// false = explicitly pinned direct.
func (s *Settings) DeferredTools() map[string]bool {
	if s != nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.data != nil {
			var policy MCPPolicy
			if s.data.MCP != nil {
				policy = *s.data.MCP
			}
			return WithDefaultDeferredToolsForLoading(s.data.DeferredTools, policy.ResolvedLoading())
		}
	}
	return WithDefaultDeferredToolsForLoading(nil, MCPPolicy{}.ResolvedLoading())
}

func SaveMCPPolicy(policy MCPPolicy) error {
	policy = policy.Clone()
	if err := policy.Validate(); err != nil {
		return err
	}
	dir := NewLoader().dir(ScopeUser)
	if dir == "" {
		return os.ErrNotExist
	}
	return mutateSettingsPath(filepath.Join(dir, "settings.json"), func(d *Data) {
		d.MCP = &policy
	})
}

// UpdateDeferredToolAt sets a tri-state per-tool deferred override:
// nil removes the override (back to default policy), true defers the tool,
// and false pins it direct.
func (s *Settings) UpdateDeferredToolAt(name string, deferred *bool, scope Scope) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	return updateSettingsFile(scope, func(d *Data) {
		if deferred == nil {
			delete(d.DeferredTools, name)
			return
		}
		if d.DeferredTools == nil {
			d.DeferredTools = make(map[string]bool)
		}
		d.DeferredTools[name] = *deferred
	})
}
