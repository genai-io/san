package setting

import (
	"testing"

	infrashell "github.com/genai-io/san/internal/infra/shell"
)

func TestWithDefaultDisabledToolsOverlay(t *testing.T) {
	// Absent key falls back to the factory default.
	got := WithDefaultDisabledTools(nil)
	if !got["Cron"] {
		t.Fatal("Cron should be disabled by default")
	}

	// An explicit false entry (the /tool panel's enable) overrides the default.
	got = WithDefaultDisabledTools(map[string]bool{"Cron": false})
	if got["Cron"] {
		t.Fatal("explicit enable must override the factory default")
	}

	// Explicit disables of normal tools pass through.
	got = WithDefaultDisabledTools(map[string]bool{"WebSearch": true})
	if !got["WebSearch"] || !got["Cron"] {
		t.Fatalf("unexpected map: %#v", got)
	}

	// Cron ships disabled by default, and re-enabling it from /tool (an
	// explicit false) overrides that.
	got = WithDefaultDisabledTools(nil)
	if !got["Cron"] {
		t.Fatal("Cron should be disabled by default")
	}
	got = WithDefaultDisabledTools(map[string]bool{"Cron": false})
	if got["Cron"] {
		t.Fatal("explicit enable must override the Cron default")
	}

	// Steering local workers is available without joining a group, but users
	// retain the ability to disable messaging explicitly.
	if IsDefaultDisabledTool("SendMessage") || WithDefaultDisabledTools(nil)["SendMessage"] {
		t.Fatal("SendMessage must be available for ordinary background workers")
	}
	if !WithDefaultDisabledTools(map[string]bool{"SendMessage": true})["SendMessage"] {
		t.Fatal("explicit messaging disable was ignored")
	}

	if IsDefaultDisabledTool("Flow") {
		t.Fatal("Flow is a slash-command service, not a disabled model tool")
	}

	// Optional tools ship disabled and can be enabled explicitly.
	for _, name := range []string{"AgentStop"} {
		if !IsDefaultDisabledTool(name) || !WithDefaultDisabledTools(nil)[name] {
			t.Fatalf("%s should be disabled by default", name)
		}
		if WithDefaultDisabledTools(map[string]bool{name: false})[name] {
			t.Fatalf("explicit enable must override the %s default", name)
		}
	}
}

// On a Windows that also has Git Bash, Bash ships disabled beside the default
// PowerShell — the /tools panel turns it on.
func TestSecondShellShipsDisabled(t *testing.T) {
	shells := infrashell.Shells()
	if len(shells) < 2 {
		t.Skip("this machine offers one shell")
	}
	def, second := shells[0].Kind.ToolName(), shells[1].Kind.ToolName()
	disabled := WithDefaultDisabledTools(nil)
	if !IsDefaultDisabledTool(second) || !disabled[second] {
		t.Errorf("%s, the second shell, does not ship disabled", second)
	}
	if IsDefaultDisabledTool(def) || disabled[def] {
		t.Errorf("%s, the default shell, ships disabled", def)
	}
	if WithDefaultDisabledTools(map[string]bool{second: false})[second] {
		t.Errorf("turning %s on in /tools did not override its default", second)
	}
}
