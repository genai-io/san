package deskmcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/desk"
)

func TestSetupAntigravityUserInstallIdempotentAndCleanRemove(t *testing.T) {
	home := isolateDeskHome(t)
	work := t.TempDir()

	// Seed existing Antigravity config with another MCP server that must be preserved.
	agyDir := filepath.Join(home, ".gemini", "antigravity")
	if err := os.MkdirAll(agyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(agyDir, "mcp_config.json")
	seed := `{"mcpServers":{"codegraph":{"command":"/usr/local/bin/codegraph","args":["serve"]}}}`
	if err := os.WriteFile(mcpPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := SetupOptions{
		HomeDir:    home,
		WorkDir:    work,
		BinaryPath: "/opt/bin/san",
		Scope:      ScopeUser,
	}

	// 1. Auto-detect finds Antigravity.
	detected, err := DetectInstalledClients(opts)
	if err != nil || len(detected) != 1 || detected[0] != ClientAntigravity {
		t.Fatalf("DetectInstalledClients = %v, err=%v", detected, err)
	}

	// 2. Dry-run does not mutate files.
	dryOpts := opts
	dryOpts.DryRun = true
	dryRes, err := InstallClient(ClientAntigravity, dryOpts)
	if err != nil {
		t.Fatalf("dry-run InstallClient: %v", err)
	}
	if len(dryRes.Changes) != 2 {
		t.Fatalf("expected 2 planned changes, got %+v", dryRes.Changes)
	}
	if mcpEntryInstalled(mcpPath, formatJSONMCPServers) {
		t.Fatal("dry-run should not have modified mcp_config.json")
	}

	// 3. Real install adds san-desk while preserving codegraph + writes SKILL.md.
	res, err := InstallClient(ClientAntigravity, opts)
	if err != nil {
		t.Fatalf("InstallClient: %v", err)
	}
	if res.Changes[0].Action != "updated" || res.Changes[1].Action != "created" {
		t.Fatalf("unexpected install actions: %+v", res.Changes)
	}

	var cfg map[string]map[string]any
	raw, err := os.ReadFile(mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg["mcpServers"]["codegraph"]; !ok {
		t.Fatal("existing codegraph entry was lost")
	}
	entry, ok := cfg["mcpServers"]["san-desk"].(map[string]any)
	if !ok || entry["command"] != "/opt/bin/san" {
		t.Fatalf("unexpected san-desk entry: %+v", entry)
	}
	skillPath := filepath.Join(agyDir, "skills", "san-desk", "SKILL.md")
	if !fileExists(skillPath) {
		t.Fatalf("expected managed skill at %s", skillPath)
	}

	// 4. Re-running install is strictly idempotent.
	res2, err := InstallClient(ClientAntigravity, opts)
	if err != nil {
		t.Fatalf("second InstallClient: %v", err)
	}
	for _, ch := range res2.Changes {
		if ch.Action != "unchanged" {
			t.Fatalf("expected unchanged on second install, got %+v", ch)
		}
	}

	// 5. Seed an offline Antigravity session in Desk to verify uninstall prunes it.
	offlineDir := filepath.Join(home, ".san", "desk", "sessions", "ag-stale")
	if err := os.MkdirAll(offlineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(offlineDir, "state.json"),
		[]byte(`{"name":"ag-stale","agent":"antigravity","transport":"mcp","sessionID":"s1"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 6. Uninstall removes san-desk entry, removes SKILL.md & empty dir, prunes offline session, preserves codegraph!
	remRes, err := RemoveClient(ClientAntigravity, opts)
	if err != nil {
		t.Fatalf("RemoveClient: %v", err)
	}
	var actions []string
	for _, ch := range remRes.Changes {
		actions = append(actions, ch.Action)
	}
	if !strings.Contains(strings.Join(actions, ","), "removed") || !strings.Contains(strings.Join(actions, ","), "pruned") {
		t.Fatalf("expected removed + pruned in uninstall changes: %+v", remRes.Changes)
	}

	rawAfter, _ := os.ReadFile(mcpPath)
	var cfgAfter map[string]map[string]any
	_ = json.Unmarshal(rawAfter, &cfgAfter)
	if _, ok := cfgAfter["mcpServers"]["codegraph"]; !ok {
		t.Fatal("uninstall accidentally removed codegraph entry")
	}
	if _, ok := cfgAfter["mcpServers"]["san-desk"]; ok {
		t.Fatal("uninstall left san-desk entry behind")
	}
	if fileExists(skillPath) || dirExists(filepath.Dir(skillPath)) {
		t.Fatal("uninstall left managed skill file or directory behind")
	}
	if dirExists(offlineDir) {
		t.Fatal("uninstall left offline antigravity Desk session behind")
	}
}

func TestSetupProjectScopePortabilityAndAntigravityWarning(t *testing.T) {
	home := isolateDeskHome(t)
	work := t.TempDir()

	// Antigravity project scope: does NOT touch user mcp_config.json, installs project skill + emits note.
	agRes, err := InstallClient(ClientAntigravity, SetupOptions{
		HomeDir: home,
		WorkDir: work,
		Scope:   ScopeProject,
	})
	if err != nil {
		t.Fatalf("Antigravity project install: %v", err)
	}
	if fileExists(filepath.Join(home, ".gemini", "antigravity", "mcp_config.json")) {
		t.Fatal("project scope must not silently mutate user-global mcp_config.json")
	}
	if !fileExists(filepath.Join(work, ".agent", "skills", "san-desk", "SKILL.md")) {
		t.Fatal("expected project-level .agent/skills/san-desk/SKILL.md")
	}
	if agRes.Changes[0].Action != "note" {
		t.Fatalf("expected advisory note when user MCP not yet installed, got %+v", agRes.Changes)
	}

	// Antigravity project scope with --no-skill fails loudly.
	if _, err := InstallClient(ClientAntigravity, SetupOptions{
		HomeDir: home,
		WorkDir: work,
		Scope:   ScopeProject,
		NoSkill: true,
	}); err == nil {
		t.Fatal("expected error for Antigravity project scope with --no-skill")
	}

	// Claude project scope writes portable "san" command (never personal absolute path).
	if _, err := InstallClient(ClientClaude, SetupOptions{
		HomeDir: home,
		WorkDir: work,
		Scope:   ScopeProject,
	}); err != nil {
		t.Fatalf("Claude project install: %v", err)
	}
	claudeProj := filepath.Join(work, ".mcp.json")
	data, err := os.ReadFile(claudeProj)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"command": "san"`) {
		t.Fatalf("expected portable command \"san\" in project .mcp.json, got: %s", string(data))
	}

	// Copilot project scope uses VS Code "servers" schema with "type": "stdio".
	if _, err := InstallClient(ClientCopilot, SetupOptions{
		HomeDir: home,
		WorkDir: work,
		Scope:   ScopeProject,
	}); err != nil {
		t.Fatalf("Copilot project install: %v", err)
	}
	vsData, err := os.ReadFile(filepath.Join(work, ".vscode", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(vsData), `"servers"`) || !strings.Contains(string(vsData), `"type": "stdio"`) {
		t.Fatalf("unexpected VS Code mcp.json: %s", string(vsData))
	}
}

func TestSetupCodexTOMLPreserveAndRemove(t *testing.T) {
	home := isolateDeskHome(t)
	work := t.TempDir()

	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tomlPath := filepath.Join(codexDir, "config.toml")
	original := "model = \"o3\"\n\n[mcp_servers.other]\ncommand = \"other-mcp\"\n"
	if err := os.WriteFile(tomlPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := SetupOptions{
		HomeDir:    home,
		WorkDir:    work,
		BinaryPath: "/usr/local/bin/san",
		Scope:      ScopeUser,
	}
	if _, err := InstallClient(ClientCodex, opts); err != nil {
		t.Fatalf("Codex install: %v", err)
	}
	installed, _ := os.ReadFile(tomlPath)
	if !strings.Contains(string(installed), "[mcp_servers.san-desk]") || !strings.Contains(string(installed), "[mcp_servers.other]") {
		t.Fatalf("unexpected codex config.toml after install:\n%s", string(installed))
	}

	if _, err := RemoveClient(ClientCodex, opts); err != nil {
		t.Fatalf("Codex remove: %v", err)
	}
	after, _ := os.ReadFile(tomlPath)
	if strings.Contains(string(after), "san-desk") {
		t.Fatalf("codex uninstall left san-desk block:\n%s", string(after))
	}
	if !strings.Contains(string(after), `model = "o3"`) || !strings.Contains(string(after), "[mcp_servers.other]") {
		t.Fatalf("codex uninstall damaged existing config:\n%s", string(after))
	}
}

func TestRemoveNeverDeletesUnmanagedUserSkill(t *testing.T) {
	home := isolateDeskHome(t)
	work := t.TempDir()
	skillPath := filepath.Join(home, ".gemini", "antigravity", "skills", "san-desk", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("# My custom hand-written skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := RemoveClient(ClientAntigravity, SetupOptions{HomeDir: home, WorkDir: work, Scope: ScopeUser})
	if err != nil {
		t.Fatalf("RemoveClient: %v", err)
	}
	if !fileExists(skillPath) {
		t.Fatal("RemoveClient must never delete an unmanaged user skill")
	}
}

func TestFormatGenericConfig(t *testing.T) {
	out, err := FormatGenericConfig(SetupOptions{
		HomeDir:    t.TempDir(),
		WorkDir:    t.TempDir(),
		BinaryPath: "/usr/local/bin/san",
		Scope:      ScopeUser,
		AutoJoin:   true,
	})
	if err != nil {
		t.Fatalf("FormatGenericConfig: %v", err)
	}
	if !strings.Contains(out, `"san-desk"`) || !strings.Contains(out, `"--auto-join"`) {
		t.Fatalf("unexpected generic config:\n%s", out)
	}
	// Suppress unused import check if desk isn't referenced directly.
	_ = desk.DeskName
}

func TestSetupJSONNullEmptySymlinkAndZeroResidueProject(t *testing.T) {
	home := isolateDeskHome(t)
	work := t.TempDir()

	// 1. JSON file containing literal "null" must not panic on install.
	nullPath := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(nullPath, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallClient(ClientClaude, SetupOptions{HomeDir: home, WorkDir: work, BinaryPath: "/bin/san", Scope: ScopeUser}); err != nil {
		t.Fatalf("InstallClient on null JSON: %v", err)
	}

	// 2. Empty JSON file on remove returns unchanged instead of parse error.
	if err := os.WriteFile(nullPath, []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	remEmpty, err := RemoveClient(ClientClaude, SetupOptions{HomeDir: home, WorkDir: work, Scope: ScopeUser, NoSkill: true})
	if err != nil {
		t.Fatalf("RemoveClient on empty JSON: %v", err)
	}
	if remEmpty.Changes[0].Action != "unchanged" {
		t.Fatalf("expected unchanged on empty JSON, got %+v", remEmpty.Changes)
	}

	// 3. Symlinked user config must remain a symlink (dotfiles-safe).
	dotTarget := filepath.Join(t.TempDir(), "claude-dotfiles.json")
	if err := os.WriteFile(dotTarget, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(nullPath)
	if err := os.Symlink(dotTarget, nullPath); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallClient(ClientClaude, SetupOptions{HomeDir: home, WorkDir: work, BinaryPath: "/bin/san", Scope: ScopeUser, NoSkill: true}); err != nil {
		t.Fatalf("InstallClient on symlinked config: %v", err)
	}
	if info, err := os.Lstat(nullPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected %s to remain a symlink after install", nullPath)
	}

	// 4. Project scope creates readable file, removes empty .mcp.json cleanly on
	// uninstall, and never prunes global ~/.san/desk/sessions/.
	offlineDir := filepath.Join(home, ".san", "desk", "sessions", "claude-old")
	if err := os.MkdirAll(offlineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(offlineDir, "state.json"),
		[]byte(`{"name":"claude-old","agent":"claude","transport":"mcp","sessionID":"s1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	projOpts := SetupOptions{HomeDir: home, WorkDir: work, Scope: ScopeProject}
	if _, err := InstallClient(ClientClaude, projOpts); err != nil {
		t.Fatalf("Claude project install: %v", err)
	}
	projMCP := filepath.Join(work, ".mcp.json")
	if _, err := RemoveClient(ClientClaude, projOpts); err != nil {
		t.Fatalf("Claude project remove: %v", err)
	}
	if fileExists(projMCP) {
		t.Fatalf("expected empty project %s removed for zero-residue uninstall", projMCP)
	}
	if !dirExists(offlineDir) {
		t.Fatal("project-scope remove must not prune user-global ~/.san/desk/sessions/")
	}

	// 5. Shared project skill (.agents/skills/san-desk/SKILL.md) stays installed
	// when removing codex while copilot still uses it.
	if _, err := InstallClient(ClientCodex, projOpts); err != nil {
		t.Fatalf("Codex project install: %v", err)
	}
	if _, err := InstallClient(ClientCopilot, projOpts); err != nil {
		t.Fatalf("Copilot project install: %v", err)
	}
	sharedSkill := filepath.Join(work, ".agents", "skills", "san-desk", "SKILL.md")
	if _, err := RemoveClient(ClientCodex, projOpts); err != nil {
		t.Fatalf("Codex project remove: %v", err)
	}
	if !fileExists(sharedSkill) {
		t.Fatal("expected shared project SKILL.md kept while copilot still installed")
	}
	if fileExists(filepath.Join(work, ".codex", "config.toml")) {
		t.Fatal("expected empty project .codex/config.toml removed")
	}
	if _, err := RemoveClient(ClientCopilot, projOpts); err != nil {
		t.Fatalf("Copilot project remove: %v", err)
	}
	if fileExists(sharedSkill) {
		t.Fatal("expected shared project SKILL.md removed once last client uninstalled")
	}

	// 6. User-scope remove respects opts.HomeDir without touching $HOME.
	otherHome := t.TempDir()
	otherOffline := filepath.Join(otherHome, ".san", "desk", "sessions", "claude-isolated")
	if err := os.MkdirAll(otherOffline, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherOffline, "state.json"),
		[]byte(`{"name":"claude-isolated","agent":"claude","transport":"mcp","sessionID":"s2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveClient(ClientClaude, SetupOptions{HomeDir: otherHome, WorkDir: work, Scope: ScopeUser, NoSkill: true}); err != nil {
		t.Fatalf("RemoveClient isolated HomeDir: %v", err)
	}
	if dirExists(otherOffline) {
		t.Fatal("expected offline session under opts.HomeDir pruned")
	}
	if !dirExists(offlineDir) {
		t.Fatal("RemoveClient with custom opts.HomeDir must not prune $HOME Desk sessions")
	}
}

func TestSetupCodexTOMLSubtablesAndCRLF(t *testing.T) {
	home := isolateDeskHome(t)
	work := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tomlPath := filepath.Join(codexDir, "config.toml")
	raw := "model = \"o3\"\r\n\r\n[mcp_servers.\"san-desk\"]\r\ncommand = \"san\"\r\n\r\n[mcp_servers.\"san-desk\".env]\r\nFOO = \"1\"\r\n\r\n[mcp_servers.other]\r\ncommand = \"other\"\r\n"
	if err := os.WriteFile(tomlPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mcpEntryInstalled(tomlPath, formatTOMLCodex) {
		t.Fatal("expected quoted [mcp_servers.\"san-desk\"] detected as installed")
	}
	if _, err := RemoveClient(ClientCodex, SetupOptions{HomeDir: home, WorkDir: work, Scope: ScopeUser, NoSkill: true}); err != nil {
		t.Fatalf("RemoveClient: %v", err)
	}
	after, _ := os.ReadFile(tomlPath)
	if strings.Contains(string(after), "san-desk") || strings.Contains(string(after), "FOO") {
		t.Fatalf("expected san-desk table and .env subtable removed, got:\n%s", string(after))
	}
	if !strings.Contains(string(after), "[mcp_servers.other]") {
		t.Fatalf("expected other table preserved, got:\n%s", string(after))
	}
}
