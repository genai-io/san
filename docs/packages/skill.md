---
package: github.com/genai-io/san/internal/skill
layer: feature
---

# skill

Loads markdown-defined skills from user / project / plugin scopes, tracks
their enable state, and renders the active-skills directory that the
harness attaches to user messages via the `skills-directory` reminder
(see [Reminders and hot reload](../concepts/context-management.md#reminders-and-hot-reload)).

## Purpose

A skill is a markdown file (with YAML frontmatter) that the model can be
made aware of (`active`), made invocable via slash command (`enabled`), or
hidden (`disabled`). This package:

1. Discovers skills in this order, from lowest to highest priority:
   `~/.claude/skills/` → user plugins → `~/.san/skills/` →
   `.claude/skills/` → `.agents/skills/` → project plugins → `.san/skills/`.
   Project paths are relative to the current working directory. Skills with
   the same full name (`namespace:name`, or `name`) resolve to the highest
   priority source.
2. Persists per-skill state in user / project state stores.
3. Renders the active-skills block consumed by the `skills-directory`
   reminder provider in the TUI and ACP hosts.

For the broader extension model see
[`concepts/extension-model.md`](../concepts/extension-model.md). A
how-to-author-a-skill guide is tracked in `notes/tech-debt.md`.

## Contract

The package exposes `*Registry` directly. Skill consumers each use a
different subset of the registry surface — the TUI selector goes wide
(`List` / `StatesAt` / `SetState`), the slash-command flow uses
narrow lookups (`Get` / `FindByPartialName` / `SkillInvocationPrompt`),
the system-prompt builder uses one method (`PromptSection`), and the
session writer attaches an observer (`SetStateChangeObserver`). No
shared narrow surface ⇒ no producer-side role interface earns its keep.

```go
package skill

// Registry is an opaque handle to the loaded skill set plus per-scope
// enabled-state stores. The type is exported so callers can hold and
// pass *Registry values; all fields are unexported.
type Registry struct { /* internal fields */ }

// Query
func (r *Registry) Get(name string) (*Skill, bool)
func (r *Registry) FindByPartialName(name string) *Skill
func (r *Registry) List() []*Skill
func (r *Registry) ListEnabled() []*Skill
func (r *Registry) ListActive() []*Skill
func (r *Registry) HasModelInvocable() bool
func (r *Registry) Count() int
func (r *Registry) IsEnabled(name string) bool

// State (used by the TUI selector)
func (r *Registry) SetState(name string, state SkillState, scope setting.Scope) error
func (r *Registry) StatesAt(scope setting.Scope) map[string]SkillState
func (r *Registry) SetEnabled(name string, enabled bool, scope setting.Scope) error
func (r *Registry) DisabledAt(scope setting.Scope) map[string]bool

// Rendering (consumed by the skills-directory reminder provider)
func (r *Registry) PromptSection() string
func (r *Registry) SkillInvocationPrompt(name string) string

// Writer observer (used by the session writer)
func (r *Registry) SetStateChangeObserver(cb StateChangeObserver)

// Package-level access
func Initialize(opts Options)
func Default() *Registry
func DefaultIfInit() *Registry        // nil if pre-Initialize
func SetDefaultRegistry(r *Registry)  // test-only
func ResetDefaultRegistry()           // test-only

// Skill, SkillState, SkillScope — see types.go for value types.
```

## Internals

- `Registry` (`registry.go`) is the only implementation, holding:
  - `skills []*Skill` — loaded by `loader`
  - `userStore`, `projectStore` — JSON-backed persistence of per-skill
    `SkillState`
  - `cwd` — for project-scope resolution
- `loader.go` walks the skill directories in priority order, parsing
  `SKILL.md` frontmatter and bundled resource directories
  (`scripts/` / `references/` / `assets/`).
- Newly discovered skills default to `active` so the model can see and
  invoke them immediately. Setting `disable-model-invocation: true` in
  frontmatter locks a skill to manual slash-command invocation (`enable`
  or `disable` only): it stays out of `PromptSection()` and the `Skill`
  tool rejects model-initiated calls.
- State (`disable` → `enable` → `active` → `disable`, or
  `disable` ↔ `enable` for `disable-model-invocation` skills) cycles via
  the TUI's `/skills` flow.
- Active skills render through `PromptSection()` and are delivered to
  the model via the `skills-directory` reminder attached to each user
  message; enable-only skills surface as slash commands but stay out of
  the model's awareness entirely.
- Loading a skill via the `Skill` tool is read-only and auto-allowed by
  default (`perm.IsSafeTool("Skill")`), while `permissions.deny`,
  `permissions.ask`, and `PreToolUse` hooks still apply. The tool requires
  the exact registered skill name so name-based permission rules cannot be
  bypassed.

## Lifecycle

- Construction: `Initialize(Options{CWD})` at app startup, before
  `internal/command` builds its slash-command list. Singleton thereafter.
- The `Skill` tool reuses matching full instructions (including resource paths)
  from active conversation history, whether they came from a tool result or a
  slash command. It loads the current instructions if they changed or are no
  longer present; an `Already loaded` receipt still carries any new arguments.
- Mutation: `SetEnabled` writes through to user or project store
  immediately; in-memory `skills` slice is updated in place.
- Plugin sources are added post-init by `internal/plugin` via
  `AddPluginSkills`.
- Concurrency: registry mutations are mutex-guarded; reads are
  RWMutex-locked.

## Tests

```
internal/skill/skill_test.go            — loader, state cycling,
                                            scope priority, prompt rendering.
internal/skill/lazy_loading_test.go     — verifies content stays on disk
                                            until Instructions().
```

## See Also

- Code: `internal/skill/`
- Concepts: [`concepts/extension-model.md`](../concepts/extension-model.md), [Reminders and hot reload](../concepts/context-management.md#reminders-and-hot-reload)
- Related: [`packages/command.md`](command.md) (slash-command surface), [`packages/plugin.md`](plugin.md) (plugin-scoped skills), [`packages/reminder.md`](reminder.md) (the channel that delivers `PromptSection`)
- Layer: `feature` (see [`operations/dependency-rules.md`](../operations/dependency-rules.md))
