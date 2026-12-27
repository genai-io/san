package tui

import (
	"slices"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
)

func TestHostUnifiedDeferredColdStartLockAndBuiltinDefer(t *testing.T) {
	h, _ := newTestHost(t, 100, 30)
	h.mcp = mcp.NewServerSetForTest(map[string]mcp.ServerConfig{
		"github": {Command: "noop"},
	})
	zero := 0
	h.settings = setting.New(&setting.Data{
		DeferredTools: map[string]bool{tool.ToolCron: true},
		MCP: &setting.MCPPolicy{
			ToolLoading:      setting.MCPToolLoadingDeferred,
			AutoDeferTools:   &zero,
			AutoDeferPercent: &zero,
		},
	})

	mode := h.lockMCPExposure()
	if mode != mcp.ExposureDeferred {
		t.Fatalf("locked mode = %q, want deferred", mode)
	}

	// Mutating settings mid-session must NOT flip the locked session exposure mode
	// or built-in deferred overrides.
	h.settings = setting.New(&setting.Data{
		DeferredTools: map[string]bool{},
		MCP:           &setting.MCPPolicy{ToolLoading: setting.MCPToolLoadingDirect},
	})
	if got := h.mcpExposureDecision().Mode; got != mcp.ExposureDeferred {
		t.Fatalf("mid-session mode flipped to %q, want locked deferred", got)
	}
	if !h.deferredOverrides()[tool.ToolCron] {
		t.Fatal("mid-session built-in deferred lock was lost")
	}

	// ToolSchemas should omit deferred Cron and include ToolSearch + CallTool.
	schemas := h.promptParams().ToolSchemas()
	names := make([]string, len(schemas))
	for i, s := range schemas {
		names[i] = s.Name
	}
	if slices.Contains(names, tool.ToolCron) {
		t.Fatalf("deferred Cron should not appear directly in req.Tools: %v", names)
	}
	if !slices.Contains(names, tool.ToolToolSearch) || !slices.Contains(names, tool.ToolCallTool) {
		t.Fatalf("expected ToolSearch and CallTool in req.Tools, got %v", names)
	}

	// Cache-boundary invalidation unlocks and schedules runtime reload when policy changed.
	h.invalidateToolExposureOnCacheBoundary()
	if !h.agentReloadPending {
		t.Fatal("expected cache boundary invalidation to mark agentReloadPending=true when policy changed")
	}
	if got := h.mcpExposureDecision().Mode; got != mcp.ExposureDirect {
		t.Fatalf("after cache boundary mode = %q, want direct", got)
	}

	// Verify estimator consistency.
	s := core.ToolSchema{Name: "mcp__github__get_pr", Description: "Fetch a PR"}
	if mcp.EstimateToolTokens(s) != core.EstimateToolSchemaTokens(s) {
		t.Fatal("mcp.EstimateToolTokens drifted from core.EstimateToolSchemaTokens")
	}
}
