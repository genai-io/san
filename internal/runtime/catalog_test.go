package runtime

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	infrashell "github.com/genai-io/san/internal/infra/shell"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/tool"
	_ "github.com/genai-io/san/internal/tool/register"
)

func TestMainSchemasDiscoverConfiguredAgentsAndRefreshCatalog(t *testing.T) {
	r := subagent.NewRegistry()
	r.Register(&subagent.AgentConfig{Name: "reviewer", Description: "Reviews changes"})
	params := BuildParams{AgentCatalog: r.AgentCatalog}
	description := func() string {
		for _, schema := range params.Schemas() {
			if schema.Name == tool.ToolSubagent {
				return schema.Description
			}
		}
		t.Fatal("Agent schema missing")
		return ""
	}
	if got := description(); !strings.Contains(got, "Available predefined agents:") || !strings.Contains(got, "- reviewer: Reviews changes") {
		t.Fatalf("main model cannot discover configured agent: %s", got)
	}
	r.Register(&subagent.AgentConfig{Name: "test-runner", Description: "Runs tests"})
	if got := description(); !strings.Contains(got, "- test-runner: Runs tests") {
		t.Fatalf("catalog did not refresh: %s", got)
	}
	r.LoadPersona([]string{"reviewer"})
	if got := description(); strings.Contains(got, "test-runner") {
		t.Fatalf("main model sees persona-hidden agent: %s", got)
	}
	calls := 0
	child := tool.Set{IsAgent: true, AgentCatalog: func() string { calls++; return r.AgentCatalog() }}
	for _, schema := range child.Tools() {
		if schema.Name == tool.ToolSubagent {
			t.Fatal("worker can recursively spawn agents")
		}
	}
	if calls != 0 {
		t.Fatal("worker eagerly rendered a main-only catalog")
	}
}

func TestMainSystemEnvironmentReflectsGHAvailability(t *testing.T) {
	_, _ = infrashell.DefaultShell()
	if runtime.GOOS == "windows" {
		t.Setenv("PATHEXT", ".EXE")
	}
	emptyDir := t.TempDir()
	t.Setenv("PATH", emptyDir)
	if got := (BuildParams{}).System().Prompt(); strings.Contains(got, "github: gh") {
		t.Fatalf("unexpected gh hint when gh is absent from PATH:\n%s", got)
	}

	withGH := t.TempDir()
	name := "gh"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(withGH, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", withGH)
	if got := (BuildParams{}).System().Prompt(); !strings.Contains(got, "github: gh (prefer for GitHub operations)") {
		t.Fatalf("expected gh hint in <environment> when gh is on PATH:\n%s", got)
	}
	disabled := BuildParams{DisabledTools: map[string]bool{tool.ToolBash: true, tool.ToolPowerShell: true}}
	if got := disabled.System().Prompt(); strings.Contains(got, "github: gh") {
		t.Fatalf("gh hint should be omitted when shell tools are disabled:\n%s", got)
	}
}
