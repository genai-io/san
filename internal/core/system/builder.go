// Package system constructs and manages the layered system prompt for an
// agent. See internal/core/section.go for the Slot layout and Section type.
//
// Construction is via Build(scope, opts...). The prompt is assembled from a
// small fixed set of parts — identity, behavior, rules, environment — each
// rendered once from the resolved buildConfig. Options populate that config;
// they do not mutate the System directly.
package system

import (
	"github.com/genai-io/san/internal/core"
)

// Option configures a buildConfig during Build. Options are applied in order.
type Option func(*buildConfig)

// Persona holds the prompt-part overrides a persona supplies — identity,
// behavior, and rules. An empty field means "keep San's built-in default for
// that part". This is the system layer's view of a persona (just the prompt
// bodies); the full on-disk bundle lives in internal/persona.Persona.
type Persona struct {
	Identity string
	Behavior string
	Rules    string
}

// buildConfig accumulates everything Build needs to render the prompt parts.
// Options populate it; Build then constructs each part once from the resolved
// values.
type buildConfig struct {
	scope    core.Scope
	env      *Environment   // volatile footer; nil when not supplied
	docsDir  string         // local directory of materialized San docs (main only)
	persona  Persona        // per-part overrides; empty fields use the default
	subagent *SubagentBrief // non-nil for a subagent charter
}

// Build constructs a System for the given Scope and applies the options.
//
// The main prompt has identity, behavior, rules, and environment sections.
// Subagents use one charter with shared guidance, plus harness safety rules
// and the dynamic environment footer.
func Build(scope core.Scope, opts ...Option) core.System {
	cfg := &buildConfig{scope: scope}
	for _, opt := range opts {
		opt(cfg)
	}

	if scope == core.ScopeSubagent && cfg.subagent == nil {
		cfg.subagent = &SubagentBrief{}
	}
	sys := core.NewSystem()
	const caller = "system:init"

	// Identity (slot 0): subagent charter, persona override, or default.
	if cfg.subagent != nil {
		sys.Use(subagentIdentitySection(*cfg.subagent), caller)
	} else {
		sys.Use(identitySection(cfg.persona.Identity), caller)
	}

	// Only the main agent has a separate behavior section.
	if scope == core.ScopeMain {
		sys.Use(behaviorSection(cfg.persona.Behavior), caller)
	}

	// Rules (slot 2): safety contract + harness protocols. Per-tool guidance
	// lives in tool schemas, so the rules part does not vary by scope or tool
	// availability.
	sys.Use(rulesSection(cfg.persona.Rules), caller)
	if scope == core.ScopeMain && cfg.docsDir != "" {
		sys.Use(docsSection(cfg.docsDir), caller)
	}
	if cfg.env != nil {
		sys.Use(EnvironmentSection(*cfg.env), caller)
	}

	return sys
}

// CompactPrompt returns the built-in prompt for a first-time compaction call.
func CompactPrompt() string { return cachedCompact }

// CompactUpdatePrompt returns the built-in prompt for updating a prior briefing
// with new conversation turns.
func CompactUpdatePrompt() string { return cachedCompactUpdate }

// ResolveCompactPrompt uses a custom configured prompt when set, otherwise
// selects the incremental update prompt when a prior summary is being updated
// or the initial compaction prompt.
func ResolveCompactPrompt(policy func() core.CompactionPolicy, incremental bool) string {
	if policy != nil {
		if text := policy().PromptText(); text != "" {
			return text
		}
	}
	if incremental {
		return CompactUpdatePrompt()
	}
	return CompactPrompt()
}
