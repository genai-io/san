// Package skill provides skill management for San.
// Skills are markdown-based prompts that can be invoked via slash commands
// or proactively by the model when active.
package skill

import (
	"context"
	"strings"

	"github.com/genai-io/san/internal/infra/markdown"
)

// SkillState represents the state of a skill.
// Three states control visibility and model awareness.
type SkillState string

const (
	// StateDisable means the skill is hidden and not available.
	StateDisable SkillState = "disable"

	// StateEnable means the skill is visible as a slash command but the model
	// is not aware of it (user-invoked only).
	StateEnable SkillState = "enable"

	// StateActive means the skill metadata is included in the system prompt
	// and the model can invoke it proactively.
	StateActive SkillState = "active"
)

// NextState cycles through states: disable -> enable -> active -> disable.
func (s SkillState) NextState() SkillState {
	switch s {
	case StateDisable:
		return StateEnable
	case StateEnable:
		return StateActive
	case StateActive:
		return StateDisable
	default:
		return StateEnable
	}
}

// SkillScope represents where a skill was loaded from.
// Higher values have higher priority.
type SkillScope int

const (
	// ScopeMCP is a remote skill discovered over MCP (SEP-2640, lowest priority).
	ScopeMCP SkillScope = iota

	// ScopeClaudeUser is ~/.claude/skills/ (Claude compatibility)
	ScopeClaudeUser

	// ScopeUserPlugin is ~/.san/plugins/*/skills/ (User plugins)
	ScopeUserPlugin

	// ScopeUser is ~/.san/skills/ (San user level)
	ScopeUser

	// ScopeClaudeProject is .claude/skills/ (Claude project compatibility)
	ScopeClaudeProject

	// ScopeAgentsProject is .agents/skills/ (shared project skills)
	ScopeAgentsProject

	// ScopeProjectPlugin is .san/plugins/*/skills/ (Project plugins)
	ScopeProjectPlugin

	// ScopeProject is .san/skills/ (San project level, highest priority)
	ScopeProject

	// ScopePersona is the selected persona's skills/ — loaded in-memory at the
	// highest priority and never persisted to skills.json.
	ScopePersona
)

// String returns the display name for the scope.
func (s SkillScope) String() string {
	switch s {
	case ScopeMCP:
		return "mcp"
	case ScopeClaudeUser:
		return "claude-user"
	case ScopeUserPlugin:
		return "user-plugin"
	case ScopeUser:
		return "user"
	case ScopeClaudeProject:
		return "claude-project"
	case ScopeAgentsProject:
		return "agents-project"
	case ScopeProjectPlugin:
		return "project-plugin"
	case ScopeProject:
		return "project"
	case ScopePersona:
		return "persona"
	default:
		return "unknown"
	}
}

// Skill represents a loaded skill with metadata and instructions.
type Skill struct {
	// Frontmatter fields (parsed from YAML header)
	Name                   string   `yaml:"name"`
	Namespace              string   `yaml:"namespace"` // Optional namespace (e.g., "git", "jira")
	Description            string   `yaml:"description"`
	AllowedTools           []string `yaml:"allowed-tools"`
	ArgumentHint           string   `yaml:"argument-hint"`
	DisableModelInvocation bool     `yaml:"disable-model-invocation"`
	// Origin marks provenance. Absent/empty means "user-created" (the
	// default); other producers may set a non-empty value to mark the
	// source so downstream consumers can scope writes by provenance.
	Origin string `yaml:"origin,omitempty"`

	// Runtime fields
	FilePath string     `yaml:"-"` // Full path to the skill file
	SkillDir string     `yaml:"-"` // Directory containing the skill
	Scope    SkillScope `yaml:"-"` // Where the skill was loaded from
	State    SkillState `yaml:"-"` // Current state (persisted separately)

	// Resource directories (Agent Skills spec)
	Scripts    []string `yaml:"-"` // Files in scripts/ directory
	References []string `yaml:"-"` // Files in references/ directory
	Assets     []string `yaml:"-"` // Files in assets/ directory

	// Remote MCP skill metadata (SEP-2640, in-memory only)
	ResourceURIs     []string                                  `yaml:"-"` // Non-primary skill:// reference URIs
	LoadInstructions func(ctx context.Context) (string, error) `yaml:"-"` // Lazy verified loader for non-disk skills
}

// FullName returns the namespaced skill name (namespace:name or just name).
func (s *Skill) FullName() string {
	if s.Namespace != "" {
		return s.Namespace + ":" + s.Name
	}
	return s.Name
}

// IsEnabled returns true if the skill is enabled or active.
func (s *Skill) IsEnabled() bool {
	return s.State == StateEnable || s.State == StateActive
}

// IsActive returns true if the skill is active (model aware).
func (s *Skill) IsActive() bool {
	return s.State == StateActive && !s.DisableModelInvocation
}

// Instructions returns the full skill instructions, reading from disk or its
// configured remote loader each time.
func (s *Skill) Instructions() string {
	body, _ := s.InstructionsE()
	return body
}

// InstructionsE returns the full skill instructions along with any load or
// integrity-verification error.
func (s *Skill) InstructionsE() (string, error) {
	return s.InstructionsWithContext(context.Background())
}

// InstructionsWithContext returns the full skill instructions, propagating ctx
// to remote loaders when present.
func (s *Skill) InstructionsWithContext(ctx context.Context) (string, error) {
	if s.LoadInstructions != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		raw, err := s.LoadInstructions(ctx)
		if err != nil {
			return "", err
		}
		src := strings.ReplaceAll(raw, "\r\n", "\n")
		if _, body, fmErr := markdown.SplitFrontmatter(src); fmErr == nil {
			return strings.TrimSpace(body), nil
		}
		return strings.TrimSpace(src), nil
	}
	if s.FilePath == "" {
		return "", nil
	}
	return loadInstructions(s.FilePath)
}

// HasResources returns true if the skill has any bundled or remote resources.
func (s *Skill) HasResources() bool {
	return len(s.Scripts) > 0 || len(s.References) > 0 || len(s.Assets) > 0 || len(s.ResourceURIs) > 0
}
