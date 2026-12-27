package mcp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/setting"
)

type ExposureMode string

const (
	ExposureDirect   ExposureMode = "direct"
	ExposureDeferred ExposureMode = "deferred"
)

type ExposureDecision struct {
	Mode                ExposureMode
	Configured          setting.MCPToolLoading
	TotalTools          int
	TotalTokens         int
	DirectTools         int
	DirectTokens        int
	DeferredTools       int
	DeferredTokens      int
	PinnedCount         int
	WindowTokens        int
	PercentBudgetTokens int
	TriggerReason       string
}

func EstimateToolTokens(schema core.ToolSchema) int {
	return core.EstimateToolSchemaTokens(schema)
}

func EstimateServerTokens(serverName string, tools []MCPTool) int {
	total := 0
	for _, t := range tools {
		total += EstimateToolTokens(core.ToolSchema{
			Name:        fmt.Sprintf("mcp__%s__%s", serverName, t.Name),
			Description: t.Description,
			Definition:  schemaOrEmpty(t.InputSchema),
		})
	}
	return total
}

func PercentTokenBudget(contextWindow, percent int) int {
	if percent <= 0 {
		return 0
	}
	if contextWindow > 0 {
		return contextWindow * percent / 100
	}
	return setting.DefaultMCPFallbackDeferTokens
}

// isDeferredTool resolves one MCP tool's effective direct-vs-deferred state.
// Per-tool overrides in deferredOverrides take precedence: true defers the
// tool even in direct mode; false pins it direct even in deferred mode.
func isDeferredTool(name string, mode ExposureMode, deferredOverrides map[string]bool) (deferred bool, pinned bool) {
	if override, ok := deferredOverrides[name]; ok {
		return override, !override
	}
	return mode == ExposureDeferred, false
}

// ResolveExposure computes the effective MCP exposure mode and token breakdown.
// Callers lock the resulting Mode at session cold start so mid-session updates
// never flip between direct and deferred modes.
func ResolveExposure(schemas []core.ToolSchema, policy setting.MCPPolicy, deferredOverrides, disabled map[string]bool, contextWindow int) ExposureDecision {
	configured := policy.ResolvedLoading()

	enabled := make([]core.ToolSchema, 0, len(schemas))
	totalTokens := 0
	for _, s := range schemas {
		if !IsMCPTool(s.Name) || disabled[s.Name] {
			continue
		}
		enabled = append(enabled, s)
		totalTokens += EstimateToolTokens(s)
	}

	toolsLimit := policy.DeferToolsLimit()
	pctLimit := policy.DeferPercentLimit()
	pctBudget := PercentTokenBudget(contextWindow, pctLimit)

	decision := ExposureDecision{
		Mode:                ExposureDirect,
		Configured:          configured,
		TotalTools:          len(enabled),
		TotalTokens:         totalTokens,
		WindowTokens:        contextWindow,
		PercentBudgetTokens: pctBudget,
	}

	switch configured {
	case setting.MCPToolLoadingDirect:
		decision.Mode = ExposureDirect
	case setting.MCPToolLoadingDeferred:
		decision.Mode = ExposureDeferred
		decision.TriggerReason = "deferred"
	default:
		var reasons []string
		if toolsLimit > 0 && len(enabled) > toolsLimit {
			reasons = append(reasons, fmt.Sprintf("%d tools > %d", len(enabled), toolsLimit))
		}
		if pctBudget > 0 && totalTokens > pctBudget {
			if contextWindow > 0 {
				reasons = append(reasons, fmt.Sprintf("%s > %d%% (%s)", formatCompactTokens(totalTokens), pctLimit, formatCompactTokens(pctBudget)))
			} else {
				reasons = append(reasons, fmt.Sprintf("%s > %s", formatCompactTokens(totalTokens), formatCompactTokens(pctBudget)))
			}
		}
		if len(reasons) > 0 {
			decision.Mode = ExposureDeferred
			decision.TriggerReason = strings.Join(reasons, ", ")
		}
	}

	populateCounts(&decision, enabled, decision.Mode, deferredOverrides)
	return decision
}

// EvaluateWithLockedMode computes live counts and token savings while keeping
// an already-locked session exposure mode fixed.
func EvaluateWithLockedMode(schemas []core.ToolSchema, locked ExposureMode, policy setting.MCPPolicy, deferredOverrides, disabled map[string]bool, contextWindow int) ExposureDecision {
	decision := ResolveExposure(schemas, policy, deferredOverrides, disabled, contextWindow)
	if locked == "" || decision.Mode == locked {
		return decision
	}
	decision.Mode = locked
	enabled := make([]core.ToolSchema, 0, len(schemas))
	for _, s := range schemas {
		if !IsMCPTool(s.Name) || disabled[s.Name] {
			continue
		}
		enabled = append(enabled, s)
	}
	populateCounts(&decision, enabled, locked, deferredOverrides)
	return decision
}

func populateCounts(decision *ExposureDecision, enabled []core.ToolSchema, mode ExposureMode, deferredOverrides map[string]bool) {
	decision.DirectTools, decision.DirectTokens = 0, 0
	decision.DeferredTools, decision.DeferredTokens = 0, 0
	decision.PinnedCount = 0
	for _, s := range enabled {
		tok := EstimateToolTokens(s)
		deferred, pinned := isDeferredTool(s.Name, mode, deferredOverrides)
		if deferred {
			decision.DeferredTools++
			decision.DeferredTokens += tok
		} else {
			decision.DirectTools++
			decision.DirectTokens += tok
			if pinned {
				decision.PinnedCount++
			}
		}
	}
}

// PartitionTools splits enabled MCP schemas into direct and deferred sets,
// sorted deterministically by tool name.
func PartitionTools(schemas []core.ToolSchema, mode ExposureMode, deferredOverrides, disabled map[string]bool) (direct, deferred []core.ToolSchema) {
	sorted := make([]core.ToolSchema, 0, len(schemas))
	for _, s := range schemas {
		if !IsMCPTool(s.Name) || disabled[s.Name] {
			continue
		}
		sorted = append(sorted, s)
	}
	slices.SortFunc(sorted, func(a, b core.ToolSchema) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, s := range sorted {
		if isDef, _ := isDeferredTool(s.Name, mode, deferredOverrides); isDef {
			deferred = append(deferred, s)
		} else {
			direct = append(direct, s)
		}
	}
	return direct, deferred
}

func formatCompactTokens(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprintf("%d", n)
}
