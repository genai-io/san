package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go/term"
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

	// ToolSchemas should omit deferred Cron and include ToolSearch + ToolCall.
	schemas := h.promptParams().ToolSchemas()
	names := make([]string, len(schemas))
	for i, s := range schemas {
		names[i] = s.Name
	}
	if slices.Contains(names, tool.ToolCron) {
		t.Fatalf("deferred Cron should not appear directly in req.Tools: %v", names)
	}
	if !slices.Contains(names, tool.ToolToolSearch) || !slices.Contains(names, tool.ToolToolCall) {
		t.Fatalf("expected ToolSearch and ToolCall in req.Tools, got %v", names)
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

func TestHostToolsPanelCanonicalNamesAndDefaultDisabledToggle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, ht := newTestHost(t, 120, 40)
	h.settings = setting.New(&setting.Data{})

	h.Submit("/tools")
	h.Engine().RenderNow()
	screen := strings.Join(ht.ScreenLines(), "\n")

	for _, want := range []string{"● Read", "◐ WebFetch", "○ Cron", "◆ ToolSearch", "● ToolCall"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("/tools screen missing %q:\n%s", want, screen)
		}
	}

	// Filter to Cron and cycle through all 3 states: off -> direct -> deferred -> off.
	for _, r := range "Cron" {
		h.Engine().DispatchEvent(term.KeyEvent{Rune: r})
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "● Cron") || !strings.Contains(screen, "Cron → direct") {
		t.Fatalf("expected Cron to step from off to direct:\n%s", screen)
	}
	if h.effectiveDisabledTools()[tool.ToolCron] {
		t.Fatal("expected Cron to be enabled in effectiveDisabledTools")
	}

	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "◐ Cron") || !strings.Contains(screen, "Cron → deferred") {
		t.Fatalf("expected Cron to step from direct to deferred:\n%s", screen)
	}

	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "○ Cron") || !strings.Contains(screen, "Cron → off") {
		t.Fatalf("expected Cron to step back to off:\n%s", screen)
	}
	if !h.effectiveDisabledTools()[tool.ToolCron] {
		t.Fatal("expected Cron to be disabled again in effectiveDisabledTools")
	}

	// Filter to ToolScript and verify 2-state toggle (off -> codemode -> off) with Left/Right.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	for _, r := range "ToolScript" {
		h.Engine().DispatchEvent(term.KeyEvent{Rune: r})
	}
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "○ ToolScript") {
		t.Fatalf("expected ToolScript default off:\n%s", screen)
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRight})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "● ToolScript") || !strings.Contains(screen, "codemode") {
		t.Fatalf("expected ToolScript to toggle to codemode:\n%s", screen)
	}
}
