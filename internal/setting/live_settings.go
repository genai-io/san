// Package setting owns the merged user+project settings and the
// central permission decision gate. Exposes *Settings directly.
//
// *Settings is the live, mutex-protected handle (controller). *Data is
// the on-disk schema (struct with the actual setting fields). The
// controller wraps a *Data under a mutex and exposes mutex-protected
// views.
package setting

import (
	"strings"
	"sync"

	"github.com/genai-io/san/internal/tool/perm"
)

// Options holds configuration for Initialize.
type Options struct {
	CWD string
}

// Initialize loads settings for cwd and installs the package-level *Settings.
func Initialize(opts Options) {
	d := InitForApp(opts.CWD)
	defaultSettings = &Settings{data: d}
}

// Default returns the package-level *Settings.
func Default() *Settings {
	return defaultSettings
}

// New wraps a *Data in a live *Settings handle, independent of the package-level
// default. Intended for tests and any caller that needs an isolated instance.
func New(d *Data) *Settings {
	return &Settings{data: d}
}

// DefaultIfInit returns the package-level *Settings, or nil if it
// has not been initialized with real settings yet.
func DefaultIfInit() *Settings {
	if defaultSettings == nil || defaultSettings.data == nil {
		return nil
	}
	return defaultSettings
}

var defaultSettings = &Settings{}

// Settings is the live handle: a *Data under a mutex. Methods are
// mutex-protected views over the underlying *Data.
type Settings struct {
	mu   sync.RWMutex
	data *Data
}

func (s *Settings) Snapshot() *Data {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Clone()
}

// AutoUpdate reports whether background auto-update is on. It is opt-out:
// enabled unless the user sets "autoUpdate": false.
func (s *Settings) AutoUpdate() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data == nil || s.data.AutoUpdate == nil || *s.data.AutoUpdate
}

// AutoMemory reports whether agent-written memory is on. Opt-out: on unless
// "autoMemory": false is set. SAN_DISABLE_AUTO_MEMORY=1 turns it off.
func (s *Settings) AutoMemory() bool {
	if AutoMemoryDisabledByEnv() {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data == nil || s.data.AutoMemory == nil || *s.data.AutoMemory
}

// AutoMemoryDisabledByEnv reports whether SAN_DISABLE_AUTO_MEMORY forces auto
// memory off.
func AutoMemoryDisabledByEnv() bool {
	v := Getenv("DISABLE_AUTO_MEMORY")
	return v == "1" || strings.EqualFold(v, "true")
}

// AllowBypass reports whether Bypass Permissions mode is reachable (in the
// Shift+Tab cycle and as a settings defaultMode). It is opt-out: enabled
// unless the user explicitly sets "allowBypass": false to lock it out.
func (s *Settings) AllowBypass() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data == nil || s.data.AllowBypass == nil || *s.data.AllowBypass
}

// AllowImageInput reports whether image input (Read image files, attachments,
// and MCP image passthrough) is allowed. Opt-out: enabled unless
// "allowImageInput": false is set or SAN_DISABLE_IMAGE_INPUT=1/true.
func (s *Settings) AllowImageInput() bool {
	if ImageInputDisabledByEnv() {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data == nil || s.data.AllowImageInput == nil || *s.data.AllowImageInput
}

// ImageInputDisabledByEnv reports whether SAN_DISABLE_IMAGE_INPUT disables
// image input.
func ImageInputDisabledByEnv() bool {
	v := Getenv("DISABLE_IMAGE_INPUT")
	return v == "1" || strings.EqualFold(v, "true")
}

func (s *Settings) IsGitRepo(cwd string) bool {
	return IsGitRepo(cwd)
}

func (s *Settings) Reload(cwd string) error {
	var (
		newData *Data
		err     error
	)
	if cwd != "" {
		newData, err = LoadForCwd(cwd)
	} else {
		newData, err = Load()
	}
	if err != nil {
		return err
	}
	if newData == nil {
		newData = NewData()
	}
	mergeProviderPreferences(newData)
	cloned := newData.Clone()

	s.mu.Lock()
	s.data = cloned
	s.mu.Unlock()

	return nil
}

func (s *Settings) DisabledTools() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return WithDefaultDisabledTools(nil)
	}
	return WithDefaultDisabledTools(s.data.DisabledTools)
}

// SubagentModel returns the configured worker model; empty means inherit.
func (s *Settings) SubagentModel() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return ""
	}
	return s.data.ResolveModelConfig(SlotSubagent).Model
}

// VoiceEnabled reports whether /voice mode is enabled. Defaults to false.
func (s *Settings) VoiceEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data != nil && s.data.Voice.IsEnabled()
}

// VoiceSpeak reports whether voice-triggered fast replies should be spoken aloud.
func (s *Settings) VoiceSpeak() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data != nil && s.data.Voice.SpeakEnabled()
}

// VoiceInputDevice returns the configured microphone input device, or empty for
// the OS default.
func (s *Settings) VoiceInputDevice() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return ""
	}
	return s.data.Voice.InputDeviceID()
}

// ModelConfigFor returns the effective ModelConfig for slot.
func (s *Settings) ModelConfigFor(slot ModelSlot) ModelConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return ModelConfig{}
	}
	return s.data.ResolveModelConfig(slot)
}

func (s *Settings) SearchProvider() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return ""
	}
	return s.data.SearchProvider
}

func (s *Settings) SetSearchProvider(provider string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data != nil {
		s.data.SearchProvider = provider
	}
}

func (s *Settings) StreamFirstChunkTimeout() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return ""
	}
	return s.data.StreamFirstChunkTimeout
}

func (s *Settings) StreamIdleTimeout() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return ""
	}
	return s.data.StreamIdleTimeout
}

func (s *Settings) HookUITimeout() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return ""
	}
	return s.data.HookUITimeout
}

// AutoSkill returns the skill evolution settings by value, without cloning Data.
func (s *Settings) AutoSkill() AutoSkillSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return AutoSkillSettings{}
	}
	return s.data.AutoSkill
}

func (s *Settings) Hooks() map[string][]Hook {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return nil
	}
	return s.data.Hooks
}

func (s *Settings) CheckPermission(toolName string, args map[string]any, session *SessionPermissions) perm.Decision {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return perm.Prompt
	}
	return s.data.CheckPermission(toolName, args, session)
}

func (s *Settings) DenyRule(toolName string, args map[string]any) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return ""
	}
	return s.data.DenyRule(toolName, args)
}

func (s *Settings) HasPermissionToUseTool(toolName string, args map[string]any, session *SessionPermissions) PermissionDecision {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return decide(perm.Prompt, "default: no settings loaded")
	}
	return s.data.HasPermissionToUseTool(toolName, args, session)
}

func (s *Settings) CanApproveByHook(toolName string, args map[string]any, session *SessionPermissions) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		// No settings loaded means no deny rules, no ask rules and no
		// confirmation tiers to check the hook's allow against, so the waiver
		// cannot be certified: refuse it and let the call reach the gate, which
		// prompts for the same reason.
		return false
	}
	return s.data.CanApproveByHook(toolName, args, session)
}

func (s *Settings) AlwaysAllowRules(toolName string, args map[string]any, session *SessionPermissions) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return nil
	}
	return s.data.AlwaysAllowRules(toolName, args, session)
}

func (s *Settings) SessionGrantTakesEffect(toolName string, args map[string]any, session *SessionPermissions) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return true
	}
	return s.data.SessionGrantTakesEffect(toolName, args, session)
}

// AddLocalAllowRules saves rules to the project's .san/settings.local.json and
// reloads, so the next identical call passes the gate. Returns the file's path.
func (s *Settings) AddLocalAllowRules(cwd string, rules []string) (string, error) {
	path, err := addLocalAllowRules(cwd, rules)
	if err != nil {
		return path, err
	}
	return path, s.Reload(cwd)
}

func (s *Settings) DisabledToolsAt(scope Scope) map[string]bool {
	return DisabledToolsAt(scope)
}

func (s *Settings) UpdateDisabledToolAt(name string, disabled *bool, scope Scope) error {
	return updateSettingsFile(scope, func(d *Data) {
		if disabled == nil {
			delete(d.DisabledTools, name)
			return
		}
		if d.DisabledTools == nil {
			d.DisabledTools = make(map[string]bool)
		}
		d.DisabledTools[name] = *disabled
	})
}
