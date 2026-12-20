package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
)

func TestPrintUsesEffectiveToolAndPermissionSettings(t *testing.T) {
	t.Setenv("SAN_TRUST_WORKSPACE", "1") // project settings apply in a trusted folder
	cwd := t.TempDir()
	dir := filepath.Join(cwd, ".san")
	if err := os.MkdirAll(filepath.Join(dir, "personas", "restricted"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.local.json"), []byte(`{
		"disabledTools":{"Read":true,"Cron":false,"AgentStop":false},
		"permissions":{"allow":["Bash(echo:*)"],"deny":["Write(**/.env)"]}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "personas", "restricted", "settings.json"), []byte(`{
		"disabledTools":{"Edit":true},
		"permissions":{"deny":["Bash(echo:blocked)"],"ask":["Bash(echo:review)"]}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := persona.Default()
	persona.SetDefault(persona.NewRegistry(cwd))
	t.Cleanup(func() { persona.SetDefault(old) })
	for _, name := range []string{"", "restricted"} {
		params, _, err := buildPrintParams(cwd, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, schema := range params.Schemas() {
			switch schema.Name {
			case tool.ToolAskUserQuestion, tool.ToolSkill, tool.ToolAgent, tool.ToolAgentStop, tool.ToolSendMessage, tool.ToolCron:
				t.Fatalf("headless print exposed unavailable tool %s", schema.Name)
			}
			if schema.Name == "Read" || (name != "" && schema.Name == "Edit") {
				t.Errorf("persona %q still offers disabled %s", name, schema.Name)
			}
		}
		if got := params.PermissionRules("Write", map[string]any{"file_path": "/repo/.env"}); got.Decision != perm.Reject {
			t.Errorf("persona %q dropped base deny: %+v", name, got)
		}
		if name != "" {
			for _, arg := range []string{"blocked", "review"} {
				got := params.PermissionRules("Bash", map[string]any{"command": "echo " + arg})
				if got.Decision != perm.Reject || !strings.Contains(got.Reason, "rule:") {
					t.Errorf("persona %q dropped %s rule: %+v", name, arg, got)
				}
			}
		}
	}
	if _, _, err := buildPrintParams(cwd, "missing"); err == nil {
		t.Fatal("unknown persona accepted")
	}
}

func TestPrintMemoryWritesAreNotPrivileged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	params, _, err := buildPrintParams(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	store := params.AutoMemory.Store
	if store.Off() {
		t.Fatal("expected an enabled Auto Memory store")
	}
	for _, name := range []string{"Write", "Edit"} {
		if got := params.PermissionRules(name, map[string]any{"file_path": filepath.Join(string(store), "note.md")}); got.Decision != perm.Reject || !strings.HasPrefix(got.Reason, "headless:") {
			t.Errorf("%s in %s should follow headless policy: %+v", name, store, got)
		}
	}
}
