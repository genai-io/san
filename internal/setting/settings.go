// Package config provides multi-level settings management for San.
// Data are loaded from multiple sources with the following priority (lowest to highest):
//  1. ~/.claude/settings.json (Claude user level - compatibility)
//  2. ~/.san/settings.json (San user level)
//  3. .claude/settings.json (Claude project level - compatibility)
//  4. .san/settings.json (San project level)
//  5. .claude/settings.local.json (Claude local level - compatibility)
//  6. .san/settings.local.json (San local level)
//  7. Environment variables / CLI arguments
//  8. managed-settings.json (system level - cannot be overridden)
package setting

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/confdir"
)

// How the model's reasoning is drawn. This is a display preference only: it
// never changes what the provider is asked to reason about (that is thinking
// effort — see llm.ThinkingEffortForModel).
const (
	// ThinkingDisplayFull draws the reasoning body, live and in scrollback.
	ThinkingDisplayFull = "full"
	// ThinkingDisplayCollapsed draws no reasoning body anywhere; the live tail
	// shows the waiting star and the settled turn a single
	// "✦ Thought for 3.2s" line. Opt in when a reasoning model's transcript is
	// mostly thinking and it buries the operations and the answer — committed
	// native scrollback is permanent, so the noise cannot be cleaned up
	// after the fact.
	ThinkingDisplayCollapsed = "collapsed"
	// ThinkingDisplayHidden draws nothing at all, not even the
	// "Thought for 3.2s" line.
	ThinkingDisplayHidden = "hidden"
)

// DefaultThinkingDisplay is what an unset or unrecognized value resolves to.
// Full, so the preference is opt-in: a reasoning model's answer is not made
// less legible by default for users who never asked for it.
const DefaultThinkingDisplay = ThinkingDisplayFull

// Data represents the complete San configuration.
type Data struct {
	Permissions PermissionSettings `json:"permissions,omitzero"`
	Model       string             `json:"model,omitempty"`
	// SubagentModel selects the default worker model; empty or "inherit" uses the parent.
	SubagentModel string `json:"subagentModel,omitempty"`
	// Models assigns models (and optional effort/strict policy) per AI slot.
	Models map[ModelSlot]ModelConfig `json:"models,omitempty"`
	// ImageModels declares custom image-generation models/endpoints keyed by alias.
	ImageModels map[string]ImageModelConfig `json:"imageModels,omitempty"`
	// Auto defines the pool of physical models (and optional allowed efforts)
	// eligible for automatic routing when a slot is set to "auto".
	Auto []AutoModelEntry `json:"auto,omitempty"`
	// AutoInstruction overrides the default model-selection policy shared by
	// the Auto router classifier and the Main agent's Subagent Auto reminder.
	AutoInstruction string            `json:"autoInstruction,omitempty"`
	Hooks           map[string][]Hook `json:"hooks,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	EnabledPlugins  map[string]bool   `json:"enabledPlugins,omitempty"`
	DisabledTools   map[string]bool   `json:"disabledTools,omitempty"`
	// DeferredTools records per-tool loading overrides: true defers a tool
	// behind ToolSearch/ToolCall; false pins a tool direct even when MCP
	// deferred mode is active. Absent entries follow the default policy.
	DeferredTools  map[string]bool `json:"deferredTools,omitempty"`
	Theme          string          `json:"theme,omitempty"`
	SearchProvider string          `json:"searchProvider,omitempty"`
	// AllowBypass gates Bypass Permissions mode. Opt-out: nil/absent means
	// allowed (bypass is in the Shift+Tab cycle by default); set false to
	// lock it out. Read via Settings.AllowBypass().
	AllowBypass *bool `json:"allowBypass,omitempty"`
	// AllowImageInput gates visual image input (Read image files, pasted/attached
	// images, and MCP image passthrough). Opt-out: nil/absent means allowed;
	// set false (e.g. in managed-settings.json) to disable.
	AllowImageInput *bool `json:"allowImageInput,omitempty"`
	// AutoUpdate lets an installer-managed binary update itself in the
	// background at startup. Opt-out: nil/absent means on. Read via
	// Settings.AutoUpdate(); SAN_DISABLE_AUTOUPDATE overrides it.
	AutoUpdate *bool `json:"autoUpdate,omitempty"`
	// AutoMemory lets the agent keep its own per-project memory. Opt-out:
	// nil/absent means on. Read via Settings.AutoMemory();
	// SAN_DISABLE_AUTO_MEMORY overrides it.
	AutoMemory *bool `json:"autoMemory,omitempty"`
	// AutoMemoryDirectory overrides the repository's memory location only in the
	// main checkout's untracked settings.local.json. Other files round-trip it
	// but do not control storage (see MemoryStoreFor).
	AutoMemoryDirectory string `json:"autoMemoryDirectory,omitempty"`
	// Recall settings are independent of the AutoMemory enable switch.
	MemoryRecallLookup  MemoryRecallMode `json:"memoryRecallMode,omitempty"`
	MemoryRecallTimeout string           `json:"memoryRecallTimeout,omitempty"`
	MemoryPreviewLines  int              `json:"memoryPreviewLines,omitempty"`
	MemoryPreviewKB     int              `json:"memoryPreviewKB,omitempty"`
	// MemoryUpdate opts in to automatic memory updates. Nil inherits; absent defaults off.
	MemoryUpdate *bool `json:"memoryUpdate,omitempty"`
	// StreamFirstChunkTimeout overrides the core default (5m) for time-to-first-
	// chunk. A valid time.Duration string (e.g. "5m", "120s"); empty = core default.
	StreamFirstChunkTimeout string `json:"streamFirstChunkTimeout,omitempty"`
	// StreamIdleTimeout overrides the core default (60s) for the gap between
	// chunks once a stream has started. A valid time.Duration string (e.g. "60s",
	// "120s"); empty = core default.
	StreamIdleTimeout string `json:"streamIdleTimeout,omitempty"`
	// HookUITimeout bounds a hook the UI goroutine waits on (UserPromptSubmit,
	// SessionEnd) before it is cut short and the prompt proceeds. Raise it for a
	// legitimately slow prompt gate (e.g. a network-backed secret scanner). A
	// valid time.Duration string (e.g. "5s", "20s"); empty = the 5s default.
	HookUITimeout string `json:"hookUITimeout,omitempty"`
	// Compaction replaces the entire lower-priority policy when present.
	Compaction *core.CompactionPolicy `json:"compaction,omitempty"`
	MCP        *MCPPolicy             `json:"mcp,omitempty"`

	// ContextBar toggles the visual context-usage bar ([██████░░░░] 71%) in
	// the status line. Pointer so an explicit "off" persists distinctly from
	// "unset"; nil (unset) means off — the bar is opt-in. The numeric
	// "X/Y" context label is unaffected and always shows.
	ContextBar *bool `json:"contextBar,omitempty"`
	// GitBar enables the optional repository status row. Nil means off;
	// a pointer preserves an explicit false across settings overlays.
	GitBar *bool `json:"gitBar,omitempty"`
	// ThinkingDisplay selects how the model's reasoning is drawn: "full",
	// "collapsed", or "hidden" (see the ThinkingDisplay* constants). Empty or
	// unrecognized resolves to DefaultThinkingDisplay. Read via
	// Data.ThinkingDisplayMode().
	ThinkingDisplay string `json:"thinkingDisplay,omitempty"`
	// BashPreviewLines is how many of a shell command's last output lines its
	// row shows, while it runs and after; 0 shows none. Nil means
	// DefaultBashPreviewLines. Read via Data.BashPreviewLineCount().
	BashPreviewLines *int `json:"bashPreviewLines,omitempty"`
	// AgentPreviewLines bounds the activity preview on Agent rows independently
	// of shell output. Nil means DefaultAgentPreviewLines; zero hides the preview.
	AgentPreviewLines *int `json:"agentPreviewLines,omitempty"`
	// Persona selects an active persona directory under ~/.san/personas/<name>/
	// or .san/personas/<name>/. Empty = no persona override. The persona's own
	// settings.json is applied as the highest config overlay (see
	// ApplyPersonaOverlay).
	Persona string `json:"persona,omitempty"`
	// AutoSkill configures background Auto Skill review.
	AutoSkill AutoSkillSettings `json:"autoSkill,omitzero" yaml:"autoSkill,omitempty"`

	// SkillUpdate opts in to automatic Auto Skill reviews. Nil inherits; absent defaults off.
	SkillUpdate *bool `json:"skillUpdate,omitempty" yaml:"skillUpdate,omitempty"`
	// Recap configures when automatic session summaries are shown.
	Recap RecapSettings `json:"recap,omitzero"`
	// AutoPilot configures the autopilot copilot: which lifecycle points it
	// steers, how it drives (model + system prompt), and the mission it steers
	// toward (JSON key "autoPilot").
	AutoPilot AutoPilotSettings `json:"autoPilot,omitzero"`
	Voice     VoiceSettings     `json:"voice,omitzero"`
	Desk      DeskSettings      `json:"desk,omitzero"`
	// LastOperationMode is the user-wide mode restored when starting a new session.
	LastOperationMode string `json:"lastOperationMode,omitempty"`
}

// VoiceSettings configures Tap-to-Talk voice mode and audio preferences.
type VoiceSettings struct {
	Enabled     *bool  `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Speak       *bool  `json:"speak,omitempty" yaml:"speak,omitempty"`
	InputDevice string `json:"inputDevice,omitempty" yaml:"inputDevice,omitempty"`
}

// IsEnabled reports whether /voice mode is enabled. Defaults to false.
func (v VoiceSettings) IsEnabled() bool {
	return v.Enabled != nil && *v.Enabled
}

// SpeakEnabled reports whether voice-triggered replies should be spoken aloud
// via OS TTS. Defaults to false (silent text output) unless explicitly enabled.
func (v VoiceSettings) SpeakEnabled() bool {
	return v.Speak != nil && *v.Speak
}

// InputDeviceID returns the configured microphone device identifier, or empty
// to use the OS default input.
func (v VoiceSettings) InputDeviceID() string {
	return strings.TrimSpace(v.InputDevice)
}

func (v VoiceSettings) Clone() VoiceSettings {
	if v.Enabled != nil {
		cp := *v.Enabled
		v.Enabled = &cp
	}
	if v.Speak != nil {
		cp := *v.Speak
		v.Speak = &cp
	}
	return v
}

// AutoPilotSettings tunes the autopilot copilot. Every field is optional;
// empty keeps the built-in defaults (session model + built-in system prompt, no
// mission, permission steer on).
type AutoPilotSettings struct {
	// Model overrides the model used for steer decisions. A bare id (e.g.
	// "claude-haiku-4-5") stays on the session provider; a "vendor/model" ref
	// (e.g. "anthropic/claude-haiku-4-5") routes to that connected provider.
	// Empty uses the session model.
	Model string `json:"model,omitempty"`
	// ThinkingEffort sets the judge model's reasoning rung (e.g. "low"). Empty
	// keeps the model's default; a rung the model lacks falls back to it.
	ThinkingEffort string `json:"thinkingEffort,omitempty"`
	// SystemPrompt replaces the built-in steering prompt inline (edited in the
	// /autopilot panel). Per-session, like Mission: it rides the transcript and
	// restores on /resume, but the panel does not write it as the new-session
	// default — that stays the built-in prompt, and a custom one is carried to
	// another session only via export/import. Takes precedence over
	// SystemPromptFile.
	SystemPrompt string `json:"systemPrompt,omitempty"`
	// SystemPromptFile loads the system prompt from a file — the settings.json
	// hook for a persistent custom default (the panel never sets it). Used only
	// when SystemPrompt is empty; empty falls back to the built-in system prompt.
	SystemPromptFile string `json:"systemPromptFile,omitempty"`
	// Mission is the per-session directive the copilot steers toward — the
	// briefing composed in the /autopilot Mission dialog.
	Mission string `json:"mission,omitempty"`
	// MissionState is where the mission's run stands (see MissionState). It is
	// session state, never a default: it rides the transcript and is stripped
	// from settings.json and presets.
	MissionState MissionState `json:"missionState,omitempty"`
	// Steers selects which lifecycle points the copilot takes the helm at.
	Steers SteerSettings `json:"steers,omitzero"`
	// MaxContinuations caps how many times the TurnEnd steer may auto-continue
	// a finished turn before yielding to the human. 0 = the default cap,
	// negative = no cap (see AutoPilotUnlimitedContinuations).
	MaxContinuations int `json:"maxContinuations,omitempty"`
	// RecapAfterMinutes is the legacy settings key for recap.afterMinutes.
	// Retained for settings, presets and session state written by older versions.
	RecapAfterMinutes int `json:"recapAfterMinutes,omitempty"`
}

// SteerSettings toggles each point where the copilot steers the session.
// Field names track the trigger: turnEnd caps the turn; the middle three name
// the agent event that hands control over. (Starting a mission is an explicit
// action — the start offer or /goal — not a persisted steer.)
type SteerSettings struct {
	// Suggest is the feature switch for the input hint (on by default, in and
	// out of AutoPilot mode, like the recap): while a mission is driven it proposes the next
	// step toward it, otherwise it predicts the human's next input. Tri-state
	// keeps an explicit off distinct from the default-on zero value.
	Suggest *bool `json:"suggest,omitempty"`
	// Permission auto-approves gray-zone tool calls. Tri-state so the baseline
	// can default on while an explicit off still persists: nil = on (autopilot's
	// whole point), false = escalate every gray-zone prompt to the human.
	Permission *bool `json:"permission,omitempty"`
	// BashPrompt answers a running command's interactive prompts.
	BashPrompt bool `json:"bashPrompt,omitempty"`
	// Question answers an AskUserQuestion on the human's behalf.
	Question bool `json:"question,omitempty"`
	// TurnEnd auto-continues a finished turn toward the mission.
	TurnEnd bool `json:"turnEnd,omitempty"`
}

// SuggestOn reports whether automatic input hints are enabled. Unset defaults
// on; an explicit false from the AutoPilot panel disables them persistently.
func (s SteerSettings) SuggestOn() bool { return s.Suggest == nil || *s.Suggest }

// PermissionOn reports whether the permission steer is active. It defaults on
// because gray-zone approval is the baseline of autopilot; an explicit false
// makes the copilot escalate every gray-zone prompt to the human instead.
func (s SteerSettings) PermissionOn() bool { return s.Permission == nil || *s.Permission }

// MissionState is the lifecycle of a mission's run. Only a running mission is
// driven: Continue advances it turn by turn, and every other state waits for the
// human. The zero value is a mission not started yet (shown as "ready");
// changing the mission text resets it there.
type MissionState string

const (
	MissionRunning MissionState = "running" // the copilot is driving it
	MissionPaused  MissionState = "paused"  // the human stepped in or the copilot handed back; offers to resume
	MissionDone    MissionState = "done"    // the copilot judged it accomplished; never driven again
)

// ActiveMission is the mission the copilot should weigh right now: the text,
// unless its run is done — a finished mission must not keep steering decisions.
func (a AutoPilotSettings) ActiveMission() string {
	if a.MissionState == MissionDone {
		return ""
	}
	return strings.TrimSpace(a.Mission)
}

// AutoPilotDefaultMaxContinuations bounds TurnEnd auto-continuation when the
// config leaves maxContinuations unset — the single source of truth shared by
// the runtime driver and the /autopilot panel's default display.
const AutoPilotDefaultMaxContinuations = 20

// AutoPilotUnlimitedContinuations is the maxContinuations value that lifts the
// cap entirely: the copilot drives until the mission is done or it decides the
// run needs a human, rather than until it runs out of turns. For a long
// unattended run the cap is the wrong stopping rule — it fires on a step count
// that has nothing to do with whether the work is finished.
const AutoPilotUnlimitedContinuations = -1

// ContinuationsUnlimited reports whether auto-continuation is uncapped.
func (a AutoPilotSettings) ContinuationsUnlimited() bool { return a.MaxContinuations < 0 }

// EngageDriving switches on every steer that lets the copilot act without the
// human and lifts the continuation cap — the configuration behind /goal, where
// the run should end when the goal is met rather than when a counter expires.
// Permission is left alone: it defaults on, and an explicit off is a safety
// choice no stated goal should overrule.
func (a *AutoPilotSettings) EngageDriving() {
	a.Steers.BashPrompt = true
	a.Steers.Question = true
	a.Steers.TurnEnd = true
	a.MaxContinuations = AutoPilotUnlimitedContinuations
}

// ResolvedMaxContinuations returns the configured continuation cap, or the
// default when unset. Meaningless when ContinuationsUnlimited — check that
// first; it returns the default so a caller that forgets still gets a sane
// number rather than a negative one.
func (a AutoPilotSettings) ResolvedMaxContinuations() int {
	if a.MaxContinuations <= 0 {
		return AutoPilotDefaultMaxContinuations
	}
	return a.MaxContinuations
}

// Clone returns a deep copy, duplicating the tri-state permission pointer so
// callers can mutate the copy without touching the original.
func (a AutoPilotSettings) Clone() AutoPilotSettings {
	if p := a.Steers.Suggest; p != nil {
		v := *p
		a.Steers.Suggest = &v
	}
	if p := a.Steers.Permission; p != nil {
		v := *p
		a.Steers.Permission = &v
	}
	return a
}

// IsZero reports whether the config is entirely unset — used to keep the value
// out of persisted session state and settings files when nothing was configured.
func (a AutoPilotSettings) IsZero() bool {
	return a.Model == "" && a.ThinkingEffort == "" && a.SystemPrompt == "" && a.SystemPromptFile == "" &&
		a.Mission == "" && a.MissionState == "" && a.MaxContinuations == 0 && a.RecapAfterMinutes == 0 &&
		a.Steers.Suggest == nil && a.Steers.Permission == nil &&
		!a.Steers.BashPrompt && !a.Steers.Question && !a.Steers.TurnEnd
}

// Equal compares two configs by value, normalizing the tri-state permission
// steer via PermissionOn (nil and &true are equal). Used for the /autopilot
// panel's unsaved-edits check, so MissionState — session state the panel never
// sets — is left out.
func (a AutoPilotSettings) Equal(b AutoPilotSettings) bool {
	return a.Model == b.Model &&
		a.ThinkingEffort == b.ThinkingEffort &&
		a.SystemPrompt == b.SystemPrompt &&
		a.SystemPromptFile == b.SystemPromptFile &&
		a.Mission == b.Mission &&
		a.MaxContinuations == b.MaxContinuations &&
		resolvedRecapMinutes(a.RecapAfterMinutes) == resolvedRecapMinutes(b.RecapAfterMinutes) &&
		a.Steers.SuggestOn() == b.Steers.SuggestOn() &&
		a.Steers.PermissionOn() == b.Steers.PermissionOn() &&
		a.Steers.BashPrompt == b.Steers.BashPrompt &&
		a.Steers.Question == b.Steers.Question &&
		a.Steers.TurnEnd == b.Steers.TurnEnd
}

// AutoSkillSettings configures background Auto Skill review. Memory is separate:
// see Data.AutoMemory.
type AutoSkillSettings struct {
	Skills AutoSkillPermissions `json:"skills" yaml:"skills"`

	// Strategy, when non-empty, replaces the built-in learning strategy in the
	// reviewer prompt (edited via /reflect). Empty ⇒ built-in.
	Strategy string `json:"strategy,omitempty" yaml:"strategy,omitempty"`
}

// AutoSkillPermissions bounds what a background Auto Skill review may do when
// Data.SkillUpdate is enabled. The review is scoped by skill use: a turn that
// used a skill weighs UPDATE / DELETE of that skill, while a skill-free turn
// with tool work weighs CREATE.
//
// There is no separate on/off toggle inside AutoSkillPermissions: it is Active
// when at least one action is allowed. Action gates are encoded as Deny*
// booleans so the zero value is "allow" — the Go idiom of "zero value should be
// a sensible default" — and an omitted field gets the permissive default. (The
// JSON codecs below still read/write an explicit `enabled` marker for
// compatibility with the pre-permission schema.)
type AutoSkillPermissions struct {
	// DenyCreate / DenyUpdate / DenyDelete gate the corresponding action on
	// agent-created skills. Zero ⇒ allowed; set to true to disable that action.
	// They bound what an Auto Skill review may do to the skill set.
	DenyCreate bool `json:"denyCreate,omitempty"`
	DenyUpdate bool `json:"denyUpdate,omitempty"`
	DenyDelete bool `json:"denyDelete,omitempty"`
}

// wireSkills is the JSON shape of AutoSkillPermissions: the Deny* gates plus an
// explicit `enabled` marker retained for compatibility with the legacy
// explicit-toggle schema (see the codec methods below).
type wireSkills struct {
	Enabled    bool `json:"enabled" yaml:"enabled"`
	DenyCreate bool `json:"denyCreate,omitempty" yaml:"denyCreate,omitempty"`
	DenyUpdate bool `json:"denyUpdate,omitempty" yaml:"denyUpdate,omitempty"`
	DenyDelete bool `json:"denyDelete,omitempty" yaml:"denyDelete,omitempty"`
}

// MarshalJSON always writes the `enabled` marker. Before skill-evolving became
// permission-driven, enabled:false was omitted by encoding/json and therefore
// commonly persisted as an empty skills object; the explicit marker lets
// UnmarshalJSON distinguish new permissive configurations from those legacy
// opt-outs.
func (s AutoSkillPermissions) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.wire())
}

func (s AutoSkillPermissions) wire() wireSkills {
	return wireSkills{
		Enabled:    s.Active(),
		DenyCreate: s.DenyCreate,
		DenyUpdate: s.DenyUpdate,
		DenyDelete: s.DenyDelete,
	}
}

// UnmarshalJSON migrates the legacy explicit-toggle schema: a missing or false
// `enabled` (both decode to false) is the old disabled state, so all
// autonomous actions are denied. Files emitted by MarshalJSON always carry
// enabled:true when any action is allowed, so the permission gates round-trip
// exactly.
func (s *AutoSkillPermissions) UnmarshalJSON(data []byte) error {
	var wire wireSkills
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	s.fromWire(wire)
	return nil
}

func (s *AutoSkillPermissions) fromWire(wire wireSkills) {
	*s = AutoSkillPermissions{
		DenyCreate: wire.DenyCreate,
		DenyUpdate: wire.DenyUpdate,
		DenyDelete: wire.DenyDelete,
	}
	if !wire.Enabled {
		s.DenyCreate = true
		s.DenyUpdate = true
		s.DenyDelete = true
	}
}

// AllowCreate / AllowUpdate / AllowDelete report whether the named action
// is permitted under the current configuration. These are the read paths
// the runtime takes — settings.json stores Deny*.
func (s AutoSkillPermissions) AllowCreate() bool { return !s.DenyCreate }
func (s AutoSkillPermissions) AllowUpdate() bool { return !s.DenyUpdate }
func (s AutoSkillPermissions) AllowDelete() bool { return !s.DenyDelete }

// Active reports whether skill-evolving is on — i.e. at least one action is
// allowed. This replaces the old explicit Enabled toggle (implicit enable).
func (s AutoSkillPermissions) Active() bool {
	return s.AllowCreate() || s.AllowUpdate() || s.AllowDelete()
}

// Validate enforces the cross-field invariants of §3.1: two illegal skill
// boolean combinations are rejected.
// Returns nil when the configuration is acceptable (including the all-zero
// "feature off" case).
//
// denyDelete is intentionally NOT constrained: "let the reviewer create and
// refine its own skills but never auto-delete them" is a legitimate
// conservative config. Delete is already restricted to agent-created skills,
// so opting out of it removes no safety.
func (s AutoSkillSettings) Validate() error {
	if s.Skills.AllowCreate() && !s.Skills.AllowUpdate() {
		return fmt.Errorf(
			"\"Create new skills\" needs \"Update a skill\" — otherwise created skills could never be refined",
		)
	}
	return nil
}

// ShowContextBar reports whether the visual context-usage bar is enabled.
// Nil (unset) resolves to off — the bar is opt-in.
func (s *Data) ShowContextBar() bool {
	return s != nil && s.ContextBar != nil && *s.ContextBar
}

// ShowGitBar reports whether the optional repository status row is enabled.
func (s *Data) ShowGitBar() bool {
	return s != nil && s.GitBar != nil && *s.GitBar
}

// DefaultBashPreviewLines and MaxBashPreviewLines bound a shell row's output
// preview; the cap keeps a row from crowding the screen.
const (
	DefaultBashPreviewLines = 3
	MaxBashPreviewLines     = 20
)

// Agent preview limits are independent of shell output preview preferences.
const (
	DefaultAgentPreviewLines = 3
	MaxAgentPreviewLines     = 20
)

// AgentPreviewLineCount resolves AgentPreviewLines, clamped to [0, MaxAgentPreviewLines].
func (s *Data) AgentPreviewLineCount() int {
	if s == nil || s.AgentPreviewLines == nil {
		return DefaultAgentPreviewLines
	}
	return min(max(*s.AgentPreviewLines, 0), MaxAgentPreviewLines)
}

// BashPreviewLineCount resolves BashPreviewLines, clamped to [0, MaxBashPreviewLines].
func (s *Data) BashPreviewLineCount() int {
	if s == nil || s.BashPreviewLines == nil {
		return DefaultBashPreviewLines
	}
	return min(max(*s.BashPreviewLines, 0), MaxBashPreviewLines)
}

// ThinkingDisplayMode resolves how reasoning is drawn, mapping an unset or
// unrecognized value to DefaultThinkingDisplay so the render paths can compare
// against the ThinkingDisplay* constants without a default case of their own.
func (s *Data) ThinkingDisplayMode() string {
	if s == nil {
		return DefaultThinkingDisplay
	}
	switch s.ThinkingDisplay {
	case ThinkingDisplayFull, ThinkingDisplayCollapsed, ThinkingDisplayHidden:
		return s.ThinkingDisplay
	default:
		return DefaultThinkingDisplay
	}
}

// StartupMode prefers the last-used mode, then the configured default, then YOLO.
func (s *Data) StartupMode() string {
	if s == nil {
		return ""
	}
	return cmp.Or(s.LastOperationMode, s.Permissions.DefaultMode, ModeBypassPermissions.PersistenceName())
}

// PermissionSettings defines permission rules for tool execution.
// Rule format: "Tool(pattern)" — e.g. "Bash(npm:*)", "Read(**/.env)".
type PermissionSettings struct {
	DefaultMode string   `json:"defaultMode,omitempty"`
	Allow       []string `json:"allow,omitempty"`
	Deny        []string `json:"deny,omitempty"`
	Ask         []string `json:"ask,omitempty"`
}

// Hook defines an event hook configuration.
type Hook struct {
	Matcher string    `json:"matcher,omitempty"`
	Hooks   []HookCmd `json:"hooks,omitempty"`
}

type HookCmd struct {
	Type           string            `json:"type"`
	Command        string            `json:"command,omitempty"`
	Prompt         string            `json:"prompt,omitempty"`
	URL            string            `json:"url,omitempty"`
	If             string            `json:"if,omitempty"`
	Shell          string            `json:"shell,omitempty"`
	Model          string            `json:"model,omitempty"`
	Async          bool              `json:"async,omitempty"`
	AsyncRewake    bool              `json:"asyncRewake,omitempty"`
	Timeout        int               `json:"timeout,omitempty"`
	StatusMessage  string            `json:"statusMessage,omitempty"`
	Once           bool              `json:"once,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	AllowedEnvVars []string          `json:"allowedEnvVars,omitempty"`
	PluginRoot     string            `json:"-"` // Set by the plugin registry, not settings JSON.
}

// SessionPermissions tracks runtime permission state for the current session.
//
// It is shared across goroutines: the UI goroutine switches the active mode
// when the user cycles modes (Shift+Tab), while the agent goroutine reads it on
// every tool call. Mutations go through the methods below, which hold mu;
// readers take a Snapshot rather than reading fields directly, so one decision
// never straddles a mode switch.
type SessionPermissions struct {
	mu sync.RWMutex

	Mode            OperationMode // Active permission mode (Normal, BypassPermissions, DontAsk, etc.)
	AllowAllEdits   bool
	AllowAllWrites  bool
	AllowAllBash    bool
	AllowAllSkills  bool
	AllowAllTasks   bool
	AllowedTools    map[string]bool
	AllowedPatterns map[string]bool

	WorkingDirectories []string

	// ShouldAvoidPrompts is set for headless/async subagents that cannot
	// show interactive dialogs. When true, ask → deny automatically.
	ShouldAvoidPrompts bool
}

func NewSessionPermissions() *SessionPermissions {
	return &SessionPermissions{
		AllowedTools:    make(map[string]bool),
		AllowedPatterns: make(map[string]bool),
	}
}

// Snapshot returns a detached copy safe to read without holding the lock.
// A permission decision reads the mode, the blanket allowances, the granted
// patterns and the working directories in sequence; taking them from one
// snapshot keeps the decision coherent even if the user cycles the operation
// mode mid-turn. Returns nil for a nil receiver, since callers pass an
// optional session through.
func (sp *SessionPermissions) Snapshot() *SessionPermissions {
	if sp == nil {
		return nil
	}
	sp.mu.RLock()
	defer sp.mu.RUnlock()
	// Field-by-field rather than *sp: the copy gets its own zero mutex, and a
	// snapshot is read-only anyway.
	return &SessionPermissions{
		Mode:               sp.Mode,
		AllowAllEdits:      sp.AllowAllEdits,
		AllowAllWrites:     sp.AllowAllWrites,
		AllowAllBash:       sp.AllowAllBash,
		AllowAllSkills:     sp.AllowAllSkills,
		AllowAllTasks:      sp.AllowAllTasks,
		AllowedTools:       maps.Clone(sp.AllowedTools),
		AllowedPatterns:    maps.Clone(sp.AllowedPatterns),
		WorkingDirectories: slices.Clone(sp.WorkingDirectories),
		ShouldAvoidPrompts: sp.ShouldAvoidPrompts,
	}
}

func (sp *SessionPermissions) SetMode(mode OperationMode) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.AllowAllEdits = false
	sp.AllowAllWrites = false
	sp.AllowAllBash = false
	sp.AllowAllSkills = false
	sp.Mode = mode
}

// CurrentMode reads the active mode under the lock — a lighter alternative to
// Snapshot for callers that only need the mode.
func (sp *SessionPermissions) CurrentMode() OperationMode {
	sp.mu.RLock()
	defer sp.mu.RUnlock()
	return sp.Mode
}

func (sp *SessionPermissions) AllowTool(toolName string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.AllowedTools == nil {
		sp.AllowedTools = make(map[string]bool)
	}
	sp.AllowedTools[toolName] = true
}

func (sp *SessionPermissions) AllowPattern(pattern string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.AllowedPatterns == nil {
		sp.AllowedPatterns = make(map[string]bool)
	}
	sp.AllowedPatterns[pattern] = true
}

func (sp *SessionPermissions) IsToolAllowed(toolName string) bool {
	if sp.AllowedTools[toolName] {
		return true
	}
	switch toolName {
	case "Edit":
		return sp.AllowAllEdits
	case "Write":
		return sp.AllowAllWrites
	case "Bash", "PowerShell":
		return sp.AllowAllBash
	case "Skill":
		return sp.AllowAllSkills
	case "Subagent":
		return sp.AllowAllTasks
	}
	return false
}

// AddWorkingDirectory adds a directory to the allowed working directories list.
func (sp *SessionPermissions) AddWorkingDirectory(dir string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if slices.Contains(sp.WorkingDirectories, dir) {
		return
	}
	sp.WorkingDirectories = append(sp.WorkingDirectories, dir)
}

// OperationMode defines the current operation mode.
type OperationMode int

const (
	ModeNormal            OperationMode = iota
	ModeAutoAccept                      // auto-approve edits/writes
	ModeBypassPermissions               // "YOLO mode": allow all except deny rules and the root/home-removal circuit breaker
	ModeDontAsk                         // convert ask → deny (never prompt)
	ModeReadOnly                        // safe tools only; everything else denied (subagent explore)
	ModeAutoPilot                       // auto-approve edits; delegate the rest to the judge
)

// allModes lists the modes that the user can cycle through with the mode toggle.
// BypassPermissions is in the cycle unless `allowBypass: false` locks it out;
// DontAsk and ReadOnly are entered programmatically (headless subagents), not
// via cycling.
var cycleModes = []OperationMode{ModeNormal, ModeAutoAccept, ModeAutoPilot}
var cycleModesWithBypass = []OperationMode{ModeNormal, ModeAutoAccept, ModeAutoPilot, ModeBypassPermissions}

func (m OperationMode) String() string {
	switch m {
	case ModeAutoAccept:
		return "accept edits"
	case ModeAutoPilot:
		return "autopilot"
	case ModeBypassPermissions:
		return "YOLO"
	case ModeDontAsk:
		return "don't ask"
	case ModeReadOnly:
		return "read-only"
	default:
		return "normal"
	}
}

func (m OperationMode) PersistenceName() string {
	switch m {
	case ModeAutoAccept:
		return "auto-accept"
	case ModeAutoPilot:
		return "auto-pilot"
	case ModeBypassPermissions:
		return "bypass"
	case ModeDontAsk:
		return "dont-ask"
	case ModeReadOnly:
		return "read-only"
	default:
		return "normal"
	}
}

func ParseOperationMode(mode string) (OperationMode, bool) {
	switch strings.TrimSpace(mode) {
	case "normal", "default":
		return ModeNormal, true
	case "acceptEdits", "accept-edits", "autoAccept", "auto-accept":
		return ModeAutoAccept, true
	case "autoPilot", "auto-pilot", "autopilot", "pilot":
		return ModeAutoPilot, true
	case "bypassPermissions", "bypass-permissions", "bypass", "yolo":
		return ModeBypassPermissions, true
	case "dontAsk", "dont-ask":
		return ModeDontAsk, true
	case "readOnly", "read-only":
		return ModeReadOnly, true
	default:
		return ModeNormal, false
	}
}

func OperationModeFromString(mode string) OperationMode {
	parsed, _ := ParseOperationMode(mode)
	return parsed
}

func (m OperationMode) Next() OperationMode {
	for i, mode := range cycleModes {
		if mode == m {
			return cycleModes[(i+1)%len(cycleModes)]
		}
	}
	// If current mode is not in the cycle list (e.g. BypassPermissions),
	// return to normal.
	return ModeNormal
}

// NextWithBypass cycles to the next operation mode.
// When enabled is true, BypassPermissions is included in the cycle.
func (m OperationMode) NextWithBypass(enabled bool) OperationMode {
	modes := cycleModes
	if enabled {
		modes = cycleModesWithBypass
	}
	for i, mode := range modes {
		if mode == m {
			return modes[(i+1)%len(modes)]
		}
	}
	return ModeNormal
}

func NewData() *Data {
	return &Data{
		Hooks:          make(map[string][]Hook),
		Env:            make(map[string]string),
		EnabledPlugins: make(map[string]bool),
		DisabledTools:  make(map[string]bool),
		DeferredTools:  make(map[string]bool),
	}
}

// InitForApp loads settings for cwd, deep-clones them, and returns
// an isolated copy safe for mutation by the app layer.
// It also merges external provider preferences (e.g., search provider
// from providers.json) into the unified Data struct.
func InitForApp(cwd string) *Data {
	var (
		settings *Data
		err      error
	)
	if cwd != "" {
		settings, err = LoadForCwd(cwd)
	} else {
		settings, err = Load()
	}
	_ = err
	if settings == nil {
		settings = defaultData()
	}
	mergeProviderPreferences(settings)
	return settings.Clone()
}

// mergeProviderPreferences reads external provider config files and merges
// relevant preferences into Data. Currently reads searchProvider from
// ~/.san/providers.json (owned by the llm package) so that search config
// is accessible via the unified Data struct.
func mergeProviderPreferences(s *Data) {
	if s.SearchProvider != "" {
		return
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return
	}
	data, err := os.ReadFile(filepath.Join(confdir.Dir(homeDir), "providers.json"))
	if err != nil {
		return
	}
	var raw struct {
		SearchProvider *string `json:"searchProvider"`
	}
	if json.Unmarshal(data, &raw) == nil && raw.SearchProvider != nil {
		s.SearchProvider = *raw.SearchProvider
	}
}

// Clone returns a deep copy of the Data. It copies the struct whole, so a new
// scalar field needs nothing here; only reference fields — pointers, slices,
// maps — get their own storage below.
func (s *Data) Clone() *Data {
	if s == nil {
		return defaultData()
	}
	dst := *s
	dst.Permissions.Allow = slices.Clone(s.Permissions.Allow)
	dst.Permissions.Deny = slices.Clone(s.Permissions.Deny)
	dst.Permissions.Ask = slices.Clone(s.Permissions.Ask)
	dst.AutoPilot = s.AutoPilot.Clone()
	dst.Voice = s.Voice.Clone()
	dst.Desk = s.Desk.Clone()
	dst.Models = maps.Clone(s.Models)
	dst.ImageModels = cloneImageModels(s.ImageModels)
	dst.Auto = cloneAutoPool(s.Auto)
	dst.AllowBypass = clonePtr(s.AllowBypass)
	dst.AllowImageInput = clonePtr(s.AllowImageInput)
	dst.AutoUpdate = clonePtr(s.AutoUpdate)
	dst.AutoMemory = clonePtr(s.AutoMemory)
	dst.MemoryUpdate = clonePtr(s.MemoryUpdate)
	dst.SkillUpdate = clonePtr(s.SkillUpdate)
	dst.Compaction = cloneCompactionPolicy(s.Compaction)
	dst.MCP = cloneMCPPolicy(s.MCP)
	dst.ContextBar = clonePtr(s.ContextBar)
	dst.GitBar = clonePtr(s.GitBar)
	dst.BashPreviewLines = clonePtr(s.BashPreviewLines)
	dst.AgentPreviewLines = clonePtr(s.AgentPreviewLines)
	empty := NewData() // the maps are never nil on a clone
	dst.Env, dst.EnabledPlugins, dst.DisabledTools, dst.DeferredTools, dst.Hooks = empty.Env, empty.EnabledPlugins, empty.DisabledTools, empty.DeferredTools, empty.Hooks
	maps.Copy(dst.Env, s.Env)
	maps.Copy(dst.EnabledPlugins, s.EnabledPlugins)
	maps.Copy(dst.DisabledTools, s.DisabledTools)
	maps.Copy(dst.DeferredTools, s.DeferredTools)
	for event, hooks := range s.Hooks {
		clonedHooks := make([]Hook, len(hooks))
		for i, hook := range hooks {
			clonedHooks[i].Matcher = hook.Matcher
			clonedHooks[i].Hooks = make([]HookCmd, len(hook.Hooks))
			for j, cmd := range hook.Hooks {
				// Value copy, so a new HookCmd field cannot be forgotten here;
				// only the reference fields need their own storage.
				cmd.Headers = maps.Clone(cmd.Headers)
				cmd.AllowedEnvVars = slices.Clone(cmd.AllowedEnvVars)
				clonedHooks[i].Hooks[j] = cmd
			}
		}
		dst.Hooks[event] = clonedHooks
	}
	return &dst
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
