package setting

import "maps"

// mergeSettings merges two Data, with overlay taking precedence over base.
// Slices (permission rules) are deduplicated unions. Maps are merged with overlay winning on conflicts.
func mergeSettings(base, overlay *Data) *Data {
	if base == nil {
		return overlay
	}
	if overlay == nil {
		return base
	}

	result := NewData()
	result.Permissions = mergePermissions(base.Permissions, overlay.Permissions)
	result.Model = coalesce(overlay.Model, base.Model)
	result.SubagentModel = coalesce(overlay.SubagentModel, base.SubagentModel)
	result.Models = mergeModelsWithLegacy(base.Models, overlay)
	result.ImageModels = mergeImageModels(base.ImageModels, overlay.ImageModels)
	result.Auto = mergeAutoPool(base.Auto, overlay.Auto)
	result.AutoInstruction = coalesce(overlay.AutoInstruction, base.AutoInstruction)
	result.Theme = coalesce(overlay.Theme, base.Theme)
	result.Hooks = mergeHooks(base.Hooks, overlay.Hooks)
	result.Env = mergeMaps(base.Env, overlay.Env)
	result.EnabledPlugins = mergeMaps(base.EnabledPlugins, overlay.EnabledPlugins)
	result.DisabledTools = mergeMaps(base.DisabledTools, overlay.DisabledTools)
	result.DeferredTools = mergeMaps(base.DeferredTools, overlay.DeferredTools)
	result.SearchProvider = coalesce(overlay.SearchProvider, base.SearchProvider)
	result.StreamFirstChunkTimeout = coalesce(overlay.StreamFirstChunkTimeout, base.StreamFirstChunkTimeout)
	result.StreamIdleTimeout = coalesce(overlay.StreamIdleTimeout, base.StreamIdleTimeout)
	result.HookUITimeout = coalesce(overlay.HookUITimeout, base.HookUITimeout)
	result.AllowBypass = coalescePtr(overlay.AllowBypass, base.AllowBypass)
	result.AllowImageInput = coalescePtr(overlay.AllowImageInput, base.AllowImageInput)
	result.AutoUpdate = coalescePtr(overlay.AutoUpdate, base.AutoUpdate)
	result.AutoMemory = coalescePtr(overlay.AutoMemory, base.AutoMemory)
	result.AutoMemoryDirectory = coalesce(overlay.AutoMemoryDirectory, base.AutoMemoryDirectory)
	result.MemoryRecallLookup = base.MemoryRecallLookup
	if overlay.MemoryRecallLookup != "" {
		result.MemoryRecallLookup = overlay.MemoryRecallLookup
	}
	result.MemoryRecallTimeout = coalesce(overlay.MemoryRecallTimeout, base.MemoryRecallTimeout)
	result.MemoryPreviewLines = coalesceInt(overlay.MemoryPreviewLines, base.MemoryPreviewLines)
	result.MemoryPreviewKB = coalesceInt(overlay.MemoryPreviewKB, base.MemoryPreviewKB)
	result.MemoryUpdate = coalescePtr(overlay.MemoryUpdate, base.MemoryUpdate)
	result.Compaction = cloneCompactionPolicy(coalescePtr(overlay.Compaction, base.Compaction))
	result.MCP = mergeMCPPolicy(base.MCP, overlay.MCP)
	result.ContextBar = coalescePtr(overlay.ContextBar, base.ContextBar)
	result.GitBar = coalescePtr(overlay.GitBar, base.GitBar)
	result.ThinkingDisplay = coalesce(overlay.ThinkingDisplay, base.ThinkingDisplay)
	result.BashPreviewLines = coalescePtr(overlay.BashPreviewLines, base.BashPreviewLines)
	result.AgentPreviewLines = coalescePtr(overlay.AgentPreviewLines, base.AgentPreviewLines)
	result.Persona = coalesce(overlay.Persona, base.Persona)
	result.AutoSkill = mergeAutoSkill(base.AutoSkill, overlay.AutoSkill)
	result.SkillUpdate = coalescePtr(overlay.SkillUpdate, base.SkillUpdate)
	result.Recap = mergeRecap(base.Recap, overlay.Recap)
	result.AutoPilot = mergeAutoPilot(base.AutoPilot, overlay.AutoPilot)
	result.Voice = mergeVoice(base.Voice, overlay.Voice)
	result.Desk = mergeDesk(base.Desk, overlay.Desk)
	result.LastOperationMode = coalesce(overlay.LastOperationMode, base.LastOperationMode)

	return result
}

// mergeAutoPilot does a field-level merge of the autopilot config: strings and
// the continuation cap coalesce (overlay's non-zero wins), ordinary steer bools
// OR (enable-anywhere wins), and tri-state default-on steers coalesce (overlay's
// explicit value wins, else base's, else nil = default on). Without this the
// entire autoPilot block is dropped on every Load and every save.
func mergeVoice(base, overlay VoiceSettings) VoiceSettings {
	return VoiceSettings{
		Enabled:     coalescePtr(overlay.Enabled, base.Enabled),
		Speak:       coalescePtr(overlay.Speak, base.Speak),
		InputDevice: coalesce(overlay.InputDevice, base.InputDevice),
	}
}

func mergeAutoPilot(base, overlay AutoPilotSettings) AutoPilotSettings {
	return AutoPilotSettings{
		Model:             coalesce(overlay.Model, base.Model),
		ThinkingEffort:    coalesce(overlay.ThinkingEffort, base.ThinkingEffort),
		SystemPrompt:      coalesce(overlay.SystemPrompt, base.SystemPrompt),
		SystemPromptFile:  coalesce(overlay.SystemPromptFile, base.SystemPromptFile),
		Mission:           coalesce(overlay.Mission, base.Mission),
		MaxContinuations:  coalesceInt(overlay.MaxContinuations, base.MaxContinuations),
		RecapAfterMinutes: coalesceInt(overlay.RecapAfterMinutes, base.RecapAfterMinutes),
		Steers: SteerSettings{
			Suggest:    coalescePtr(overlay.Steers.Suggest, base.Steers.Suggest),
			Permission: coalescePtr(overlay.Steers.Permission, base.Steers.Permission),
			BashPrompt: overlay.Steers.BashPrompt || base.Steers.BashPrompt,
			Question:   overlay.Steers.Question || base.Steers.Question,
			TurnEnd:    overlay.Steers.TurnEnd || base.Steers.TurnEnd,
		},
	}
}

// ApplyPersonaOverlay merges a persona's settings.json overlay on top of the
// resolved base settings, as the highest file-level layer. Maps merge per key
// (a persona can even re-enable a tool a lower layer disabled, via
// "disabledTools": {"X": false}); permission allow/deny/ask are deduplicated
// unions, so a persona can tighten but never loosen them. A nil overlay
// returns base unchanged.
//
// The overlay's own Persona selector is ignored: a persona cannot re-select the
// active persona (which would be circular).
func ApplyPersonaOverlay(base, overlay *Data) *Data {
	if overlay == nil {
		return base
	}
	ov := overlay.Clone()
	ov.Persona = ""
	return mergeSettings(base, ov)
}

// mergeAutoSkill keeps denies from either layer; the higher layer supplies
// the strategy when non-empty. Key migration happens before layering.
func mergeAutoSkill(base, overlay AutoSkillSettings) AutoSkillSettings {
	return AutoSkillSettings{
		Skills: AutoSkillPermissions{
			DenyCreate: overlay.Skills.DenyCreate || base.Skills.DenyCreate,
			DenyUpdate: overlay.Skills.DenyUpdate || base.Skills.DenyUpdate,
			DenyDelete: overlay.Skills.DenyDelete || base.Skills.DenyDelete,
		},
		Strategy: coalesce(overlay.Strategy, base.Strategy),
	}
}

func coalesceInt(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

func mergePermissions(base, overlay PermissionSettings) PermissionSettings {
	return PermissionSettings{
		DefaultMode: coalesce(overlay.DefaultMode, base.DefaultMode),
		Allow:       mergeStringSlices(base.Allow, overlay.Allow),
		Deny:        mergeStringSlices(base.Deny, overlay.Deny),
		Ask:         mergeStringSlices(base.Ask, overlay.Ask),
	}
}

func mergeStringSlices(base, overlay []string) []string {
	seen := make(map[string]bool, len(base)+len(overlay))
	result := make([]string, 0, len(base)+len(overlay))
	for _, s := range append(base, overlay...) {
		if !seen[s] {
			seen[s] = true
			result = append(result, s)
		}
	}
	return result
}

// mergeHooks merges hook configurations, appending overlay hooks to base hooks per event.
func mergeHooks(base, overlay map[string][]Hook) map[string][]Hook {
	result := make(map[string][]Hook, len(base)+len(overlay))
	for k, v := range base {
		result[k] = append([]Hook{}, v...)
	}
	for k, v := range overlay {
		result[k] = append(result[k], v...)
	}
	return result
}

// coalesce returns the first non-empty string.
func coalesce(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// coalescePtr picks the overlay's value when explicitly set. An explicit false
// or 0 must survive — that is a real choice, not an absent value, which is the
// whole reason these fields are pointers.
func coalescePtr[T any](a, b *T) *T {
	if a != nil {
		return a
	}
	return b
}

// mergeMaps merges two maps with overlay taking precedence over base.
func mergeMaps[V any](base, overlay map[string]V) map[string]V {
	result := make(map[string]V, len(base)+len(overlay))
	maps.Copy(result, base)
	maps.Copy(result, overlay)
	return result
}
