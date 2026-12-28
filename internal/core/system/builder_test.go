package system

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
)

func TestBuildEnvironmentOmitsGitBranch(t *testing.T) {
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	body := renderEnvironment(Environment{Cwd: repo, Shell: "bash"})
	if !strings.Contains(body, "cwd: "+repo) || !strings.Contains(body, "shell: bash") {
		t.Fatalf("environment lost execution facts: %q", body)
	}
	if strings.Contains(body, "branch:") {
		t.Fatalf("environment should not freeze the current branch: %q", body)
	}
}

func TestBuildEnvironmentStaticOmitsVolatileFields(t *testing.T) {
	body := renderEnvironment(Environment{Shell: "bash"})
	if !strings.Contains(body, "platform:") || !strings.Contains(body, "shell: bash") {
		t.Fatalf("static environment lost platform/shell: %q", body)
	}
	if strings.Contains(body, "date:") || strings.Contains(body, "cwd:") || strings.Contains(body, "github:") {
		t.Fatalf("static environment must omit volatile date/cwd and absent gh: %q", body)
	}

	withGH := renderEnvironment(Environment{Shell: "zsh", HasGH: true})
	if !strings.Contains(withGH, "github: gh (prefer for GitHub operations)") {
		t.Fatalf("environment with gh missing github line: %q", withGH)
	}
}

func TestBuildPromptCaching(t *testing.T) {
	sys := Build(core.ScopeMain,
		WithEnvironment(Environment{Cwd: "/tmp/test"}),
	)

	first := sys.Prompt()
	if first == "" {
		t.Error("First Prompt() call should return non-empty string")
	}

	second := sys.Prompt()
	if first != second {
		t.Error("Second Prompt() call should return cached result identical to the first")
	}
}

func TestBuildPromptOmitsMemory(t *testing.T) {
	// Memory (AGENTS.md) no longer lives in the system prompt — it
	// rides on user messages as a <system-reminder> block via the harness's
	// reminder service so memory edits don't invalidate the cache prefix.
	sys := Build(core.ScopeMain,
		WithEnvironment(Environment{Cwd: "/tmp/test"}),
	)

	prompt := sys.Prompt()
	if strings.Contains(prompt, "<memory") {
		t.Error("prompt should NOT contain memory section (now a system-reminder)")
	}
}

func TestBuildPromptOmitsCapabilities(t *testing.T) {
	// Skills and agents directories no longer live in the system prompt.
	// Skills ride on user messages as <system-reminder> blocks; agents are
	// embedded in the Agent tool's description.
	sys := Build(core.ScopeMain,
		WithEnvironment(Environment{Cwd: "/tmp/test"}),
	)

	prompt := sys.Prompt()
	if strings.Contains(prompt, "<skills>") {
		t.Error("prompt should NOT contain <skills> tag (now lives in <system-reminder>)")
	}
	if strings.Contains(prompt, "<agents>") {
		t.Error("prompt should NOT contain <agents> tag (now lives in Agent tool description)")
	}
}

func TestBuildPromptOrder_StableBeforeVolatile(t *testing.T) {
	// Volatile sections (environment) must sit AFTER stable ones so the
	// prompt-cache prefix survives daily date rollovers.
	sys := Build(core.ScopeMain,
		WithEnvironment(Environment{Cwd: "/tmp/test"}),
	)
	prompt := sys.Prompt()

	indices := map[string]int{
		"identity": strings.Index(prompt, "You are a coding agent"),
		"behavior": strings.Index(prompt, "<behavior>"),
		"rules":    strings.Index(prompt, "<rules>"),
		"env":      strings.Index(prompt, "<environment>"),
	}
	for name, idx := range indices {
		if idx < 0 {
			t.Fatalf("section %q not found", name)
		}
	}

	order := []string{"identity", "behavior", "rules", "env"}
	for i := 1; i < len(order); i++ {
		if indices[order[i-1]] >= indices[order[i]] {
			t.Errorf("expected %s before %s; got idx %d vs %d",
				order[i-1], order[i], indices[order[i-1]], indices[order[i]])
		}
	}
}

func TestBuildPromptEmptyOptionsExcluded(t *testing.T) {
	sys := Build(core.ScopeMain, WithEnvironment(Environment{Cwd: "/tmp/test"}))
	prompt := sys.Prompt()

	if strings.Contains(prompt, "<memory") {
		t.Error("empty memory should not produce <memory> tag")
	}
	if strings.Contains(prompt, "<skills>") {
		t.Error("empty skills should not produce <skills> tag")
	}
	if strings.Contains(prompt, "<agents>") {
		t.Error("empty agents should not produce <agents> tag")
	}
	if strings.Contains(prompt, "<docs>") {
		t.Error("empty docsDir should not produce <docs> tag")
	}
}

func TestBuildDocsSectionMainOnly(t *testing.T) {
	mainPrompt := Build(core.ScopeMain, WithDocsDir("/home/user/.san/docs")).Prompt()
	if !strings.Contains(mainPrompt, "<docs>") ||
		!strings.Contains(mainPrompt, "San docs under /home/user/.san/docs") ||
		!strings.Contains(mainPrompt, "guides/configuration.md") ||
		!strings.Contains(mainPrompt, "concepts/persona.md") {
		t.Fatalf("main prompt missing docs index: %s", mainPrompt)
	}

	subPrompt := Build(core.ScopeSubagent, WithDocsDir("/home/user/.san/docs")).Prompt()
	if strings.Contains(subPrompt, "<docs>") {
		t.Fatalf("subagent prompt should omit <docs>: %s", subPrompt)
	}
}

func TestBuildScopeSubagent_OmitsMainOnlyGuidelines(t *testing.T) {
	sys := Build(core.ScopeSubagent, WithEnvironment(Environment{Cwd: "/tmp/test"}))
	prompt := sys.Prompt()

	if !strings.Contains(prompt, cachedSubagent) || strings.Contains(prompt, "<behavior>") {
		t.Error("subagent should use one prompt without a separate behavior section")
	}
}

func TestBuildSubagentIdentity_ReplacesDefault(t *testing.T) {
	sys := Build(core.ScopeSubagent,
		WithSubagentIdentity(SubagentBrief{
			AgentName:    "custom-reviewer",
			Description:  "Reviews code changes for bugs.",
			Mode:         "explore",
			CustomPrompt: "Use git diff to inspect changes.",
		}),
		WithEnvironment(Environment{Cwd: "/tmp/test"}),
	)
	prompt := sys.Prompt()

	if !strings.Contains(prompt, "You are a custom-reviewer subagent") {
		t.Error("subagent identity should announce agent name")
	}
	if !strings.Contains(prompt, `<identity mode="explore">`) {
		t.Error("identity tag should carry mode attribute")
	}
	if !strings.Contains(prompt, "Use git diff to inspect changes.") {
		t.Error("custom prompt body should appear inside identity")
	}
	// Default identity should be replaced, not duplicated.
	if strings.Contains(prompt, "You are a coding agent") {
		t.Error("default identity should be replaced by subagent identity")
	}
}

func TestBuildSubagentIdentityPreservesExplicitSubagentName(t *testing.T) {
	sys := Build(core.ScopeSubagent,
		WithSubagentIdentity(SubagentBrief{
			AgentName:   "subagent",
			Description: "An agent with a literal name.",
		}),
	)

	if prompt := sys.Prompt(); !strings.Contains(prompt, "You are a subagent subagent") {
		t.Fatalf("explicit name was not preserved:\n%s", prompt)
	}
}

func TestSubagentFinalHandoffGuidance(t *testing.T) {
	for _, brief := range []SubagentBrief{{}, {AgentName: "reviewer", CustomPrompt: "Review the diff."}} {
		t.Run(brief.AgentName, func(t *testing.T) {
			prompt := Build(core.ScopeSubagent, WithSubagentIdentity(brief)).Prompt()
			for _, want := range []string{
				"Follow the parent's brief",
				"Summarize the result",
				"State what remains unfinished or has not been verified",
				"Your final response is automatically sent to the parent",
				"Your final response is automatically sent to the parent",
			} {
				if !strings.Contains(prompt, want) {
					t.Errorf("subagent prompt missing %q", want)
				}
			}
		})
	}
	if strings.Contains(Build(core.ScopeMain).Prompt(), cachedSubagent) {
		t.Fatal("subagent handoff guidance leaked into main prompt")
	}
}

func TestSystemUseDropRefresh(t *testing.T) {
	sys := Build(core.ScopeMain, WithEnvironment(Environment{Cwd: "/tmp/test"}))
	first := sys.Prompt()

	// Use: register a new section.
	sys.Use(core.Section{
		Slot: core.SlotEnvironment, Name: "test-section", Source: core.Dynamic,
		Render: func() string { return "TEST_SECTION_BODY" },
	}, "test")
	if !strings.Contains(sys.Prompt(), "TEST_SECTION_BODY") {
		t.Error("Use should add a new section's content to Prompt()")
	}

	// Drop: remove it.
	sys.Drop("test-section", "test")
	if strings.Contains(sys.Prompt(), "TEST_SECTION_BODY") {
		t.Error("Drop should remove the section from Prompt()")
	}

	// After Drop the prompt should match the original.
	if sys.Prompt() != first {
		t.Error("Prompt should return to original state after Drop")
	}
}

func TestCachedTemplatesNonEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"cachedIdentity":      cachedIdentity,
		"cachedBehavior":      cachedBehavior,
		"cachedRules":         cachedRules,
		"cachedCompact":       cachedCompact,
		"cachedCompactUpdate": cachedCompactUpdate,
	} {
		if body == "" {
			t.Errorf("%s should be non-empty after init()", name)
		}
	}
}

func TestCompactPrompt(t *testing.T) {
	prompt := CompactPrompt()
	for _, want := range []string{
		"Do NOT continue the conversation",
		"### Done",
		"### In Progress",
		"### Blocked",
		"## Key Decisions",
		"Latest user decisions, scoped approvals, accepted known issues",
		"Mark superseded constraints or blockers",
		"<current-turn-prefix>",
		"Reference file paths and symbol names instead of pasting full code blocks",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("compaction prompt missing %q", want)
		}
	}

	update := CompactUpdatePrompt()
	for _, want := range []string{
		"Do NOT continue the conversation",
		"<previous-summary>",
		"<conversation>",
		"Move completed items from `In Progress` to `Done`",
		"Consolidate older completed items in `Done` into concise one-liners",
		"## Key Decisions",
	} {
		if !strings.Contains(update, want) {
			t.Errorf("compaction update prompt missing %q", want)
		}
	}

	if got := ResolveCompactPrompt(nil, false); got != prompt {
		t.Fatalf("ResolveCompactPrompt(nil, false) did not return CompactPrompt")
	}
	if got := ResolveCompactPrompt(nil, true); got != update {
		t.Fatalf("ResolveCompactPrompt(nil, true) did not return CompactUpdatePrompt")
	}
	custom := func() core.CompactionPolicy {
		return core.CompactionPolicy{Prompt: "Custom", Prompts: map[string]string{"Custom": "Custom compact."}}
	}
	if got := ResolveCompactPrompt(custom, true); got != "Custom compact." {
		t.Fatalf("ResolveCompactPrompt(custom, true) = %q, want custom prompt", got)
	}
}
