package mcp

import (
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/setting"
)

func samplePolicySchemas() []core.ToolSchema {
	return []core.ToolSchema{
		{
			Name:        "mcp__github__list_pull_requests",
			Description: "List open and closed pull requests for a repository.",
			Definition: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"owner": map[string]any{"type": "string"},
					"repo":  map[string]any{"type": "string"},
				},
				"required": []string{"owner", "repo"},
			},
		},
		{
			Name:        "mcp__github__create_issue",
			Description: "Create a new GitHub issue.",
			Definition: map[string]any{
				"type":       "object",
				"properties": map[string]any{"title": map[string]any{"type": "string"}},
			},
		},
		{
			Name:        "mcp__playwright__browser_navigate",
			Description: "Navigate browser to a URL.",
			Definition: map[string]any{
				"type":       "object",
				"properties": map[string]any{"url": map[string]any{"type": "string"}},
			},
		},
		{
			Name:        "mcp__codegraph__explore",
			Description: "Explore symbol definitions and call graph.",
			Definition: map[string]any{
				"type":       "object",
				"properties": map[string]any{"query": map[string]any{"type": "string"}},
			},
		},
	}
}

func TestResolveExposureAutoTriggersAndTriStateOverrides(t *testing.T) {
	schemas := samplePolicySchemas()
	two, zero, ten, five := 2, 0, 10, 5

	// Auto defers on tool count (> 2); false override pins codegraph direct.
	d := ResolveExposure(schemas, setting.MCPPolicy{
		ToolLoading:      setting.MCPToolLoadingAuto,
		AutoDeferTools:   &two,
		AutoDeferPercent: &zero,
	}, map[string]bool{"mcp__codegraph__explore": false}, nil, 200_000)

	if d.Mode != ExposureDeferred {
		t.Fatalf("Mode = %q, want deferred", d.Mode)
	}
	if d.DirectTools != 1 || d.DeferredTools != 3 || d.PinnedCount != 1 {
		t.Fatalf("counts = direct:%d deferred:%d pinned:%d, want 1/3/1", d.DirectTools, d.DeferredTools, d.PinnedCount)
	}

	// Below limits -> direct mode, but true override still defers playwright.
	dDirect := ResolveExposure(schemas, setting.MCPPolicy{
		ToolLoading:      setting.MCPToolLoadingAuto,
		AutoDeferTools:   &ten,
		AutoDeferPercent: &five,
	}, map[string]bool{"mcp__playwright__browser_navigate": true}, nil, 200_000)
	if dDirect.Mode != ExposureDirect {
		t.Fatalf("Mode = %q, want direct", dDirect.Mode)
	}
	if dDirect.DirectTools != 3 || dDirect.DeferredTools != 1 {
		t.Fatalf("direct mode with 1 override = direct:%d deferred:%d, want 3/1", dDirect.DirectTools, dDirect.DeferredTools)
	}

	// Small context window triggers percent threshold.
	dPct := ResolveExposure(schemas, setting.MCPPolicy{
		ToolLoading:      setting.MCPToolLoadingAuto,
		AutoDeferTools:   &ten,
		AutoDeferPercent: &five,
	}, nil, nil, 2000)
	if dPct.Mode != ExposureDeferred {
		t.Fatalf("Mode = %q, want deferred via percent threshold", dPct.Mode)
	}
}
