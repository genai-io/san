package tui

import (
	"os"
	"path/filepath"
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

	for _, want := range []string{"● Read", "◐ WebFetch", "○ Cron"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("/tools screen missing %q:\n%s", want, screen)
		}
	}
	for _, unexpected := range []string{"ToolSearch", "ToolCall", "ToolScript"} {
		if strings.Contains(screen, unexpected) {
			t.Fatalf("/tools Tools tab should not list system control %q:\n%s", unexpected, screen)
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

	// Clear filter, switch to Policy tab, and verify unified Tool loading + ToolScript controls.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	for _, want := range []string{"Tool loading", "MCP tools limit", "MCP context limit", "ToolSearch", "proxy (+ ToolCall)", "ToolScript (Code Mode)"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("Policy tab missing %q:\n%s", want, screen)
		}
	}

	// Step Tool loading: auto -> deferred -> direct (Left steps auto -> direct directly).
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyLeft})
	h.Engine().RenderNow()
	if h.liveDeferredOverrides()[tool.ToolWebFetch] || h.liveDeferredOverrides()[tool.ToolWebSearch] {
		t.Fatalf("direct Tool loading should promote WebFetch/WebSearch to direct: %v", h.liveDeferredOverrides())
	}
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "proxy (+ ToolCall · idle)") {
		t.Fatalf("expected ToolSearch value to show idle when no tools are deferred:\n%s", screen)
	}

	// Navigate to ToolScript (Code Mode) (row 2 when auto limits are collapsed) and toggle off -> on.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyDown})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyDown})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRight})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "ToolScript (Code Mode) → on") {
		t.Fatalf("expected ToolScript to toggle on in Policy tab:\n%s", screen)
	}
	if h.effectiveDisabledTools()[tool.ToolToolScript] {
		t.Fatal("expected ToolScript to be enabled after toggling on in Policy tab")
	}

	// Switch back to Tools tab and confirm WebFetch now renders as direct.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "● WebFetch") {
		t.Fatalf("expected WebFetch to appear direct under direct Tool loading:\n%s", screen)
	}
}

func TestHostMCPPanelUntrustedHintDisconnectConnectingAndDuplicateAdd(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	projectDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectDir, ".san"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, ".san", "mcp.json"), []byte(`{"mcpServers":{"demo":{"command":"echo"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	h, ht := newTestHost(t, 120, 34)
	h.cwd = projectDir
	h.mcp = mcp.NewServerSetForTest(map[string]mcp.ServerConfig{})

	// Untrusted workspace with .san/mcp.json shows explicit /trust hint in /mcp.
	h.Submit("/mcp")
	h.Engine().RenderNow()
	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "Run /trust") {
		t.Fatalf("expected untrusted workspace /trust hint in /mcp:\n%s", screen)
	}

	// Adding a project-scoped server in an untrusted workspace is blocked with a clear error.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	for _, r := range "newdemo" {
		h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	for _, r := range "echo hi" {
		h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "untrusted") {
		t.Fatalf("expected untrusted project scope guard in Add tab:\n%s", screen)
	}

	// Ctrl+D on a connecting server clears its connecting status immediately.
	h.dismissOverlay()
	h.mcp = mcp.NewServerSetForTest(map[string]mcp.ServerConfig{
		"slow": {Name: "slow", URL: "http://127.0.0.1:1/mcp"},
	})
	h.mcp.SetConnecting("slow", true)
	h.Submit("/mcp")
	h.Engine().RenderNow()
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	h.Engine().RenderNow()
	for _, s := range h.mcp.List() {
		if s.Config.Name == "slow" && s.Status == mcp.StatusConnecting {
			t.Fatal("expected Ctrl+D on connecting server to clear connecting state immediately")
		}
	}

	// Duplicate server name is rejected in Add tab.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	for _, r := range "slow" {
		h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	for _, r := range "echo hi" {
		h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyDown})  // Env
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyDown})  // Scope
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRight}) // local
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "already exists") {
		t.Fatalf("expected duplicate server name rejection in Add tab:\n%s", screen)
	}
}

func TestHostMCPSlashAddEditAndGet(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	projectDir := t.TempDir()

	h, ht := newTestHost(t, 120, 34)
	h.cwd = projectDir
	serverSet, err := mcp.NewServerSet(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	// Retire before testing /mcp add so async Connect returns immediately without
	// dialing network sockets or spawning subprocesses inside t.TempDir().
	_ = serverSet.Close()
	h.mcp = serverSet

	// /mcp add with HTTP headers saves full config to local scope.
	h.Submit(`/mcp add github -t http -s local -H "Authorization: Bearer tok123" -H "X-Org: acme" http://127.0.0.1:1/mcp`)
	cfg, ok := h.mcp.Config("github")
	if !ok {
		t.Fatal("expected github server to be saved via /mcp add")
	}
	if cfg.Type != mcp.TransportHTTP || cfg.URL != "http://127.0.0.1:1/mcp" {
		t.Fatalf("unexpected github config: %+v", cfg)
	}
	if cfg.Headers["Authorization"] != "Bearer tok123" || cfg.Headers["X-Org"] != "acme" {
		t.Fatalf("unexpected github headers: %#v", cfg.Headers)
	}

	// /mcp get reports transport, scope, URL, and header keys without exposing secret values.
	h.Submit("/mcp get github")
	h.Engine().RenderNow()
	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "headers=[Authorization, X-Org]") || strings.Contains(screen, "tok123") {
		t.Fatalf("unexpected /mcp get output:\n%s", screen)
	}

	// /mcp edit opens the panel in edit mode pre-filled with the server config.
	h.Submit("/mcp edit github")
	h.Engine().RenderNow()
	screen = strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "edit github") || !strings.Contains(screen, "Authorization: Bearer tok123") {
		t.Fatalf("expected /mcp edit to open pre-filled edit form:\n%s", screen)
	}
	h.dismissOverlay()

	// /mcp add with stdio env vars saves env map cleanly.
	h.Submit(`/mcp add local-fs -s local -e API_KEY=secret=1 -e DEBUG=true -- echo hello world`)
	stdioCfg, ok := h.mcp.Config("local-fs")
	if !ok {
		t.Fatal("expected local-fs server to be saved via /mcp add")
	}
	if stdioCfg.Command != "echo" || len(stdioCfg.Args) != 2 || stdioCfg.Env["API_KEY"] != "secret=1" || stdioCfg.Env["DEBUG"] != "true" {
		t.Fatalf("unexpected local-fs config: %+v", stdioCfg)
	}
}
