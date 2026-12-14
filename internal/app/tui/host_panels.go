package tui

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/ext"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/flow"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/infra/proc"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/search"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
)

// ── /models ─────────────────────────────────────────────────────────────────

// parseModelCacheKey splits a composite provider key ("provider:auth_method")
// into its bare ProviderID and AuthMethod. When auth_method is absent, it
// falls back to the store's active connection auth method for that provider.
func parseModelCacheKey(store *llm.Store, key string) (llm.ProviderID, llm.AuthMethod) {
	providerName, authPart, _ := strings.Cut(key, ":")
	pid := llm.ProviderID(providerName)
	auth := llm.AuthMethod(authPart)
	if auth == "" && store != nil {
		auth = store.ConnectionAuthMethod(pid)
	}
	return pid, auth
}

// repairCompositeModelSelection heals any legacy selection persisted with a
// composite provider key (e.g. "deepseek:api_key" + empty AuthMethod) so both
// user defaults and project overrides resolve cleanly on startup.
func repairCompositeModelSelection(store *llm.Store) {
	if store == nil {
		return
	}
	if userDef := store.UserDefaultModel(); userDef != nil && strings.Contains(string(userDef.Provider), ":") {
		pid, auth := parseModelCacheKey(store, string(userDef.Provider))
		if userDef.AuthMethod != "" {
			auth = userDef.AuthMethod
		}
		_ = store.SetUserDefaultModel(userDef.ModelID, pid, auth)
	}
	if store.HasProjectModel() {
		if cur := store.CurrentModel(); cur != nil && strings.Contains(string(cur.Provider), ":") {
			pid, auth := parseModelCacheKey(store, string(cur.Provider))
			if cur.AuthMethod != "" {
				auth = cur.AuthMethod
			}
			_ = store.SetCurrentModel(cur.ModelID, pid, auth)
		}
	}
}

func (h *Host) resolveInitialModel(store *llm.Store) {
	repairCompositeModelSelection(store)

	resolved, ok := llm.ResolveProvider(context.Background(), store)
	if !ok {
		return
	}
	pid, auth := parseModelCacheKey(store, resolved.Provider.Name())
	if resolved.AuthMethod != "" {
		auth = resolved.AuthMethod
	}

	modelID := resolved.ModelID
	if modelID == "" {
		// ResolveProvider fell back to another connected provider because the
		// saved model's provider was unavailable. Never pair that fallback
		// provider with an incompatible model ID from a different vendor.
		modelID = setting.DefaultModel(string(pid), string(auth))
		if modelID == "" {
			if cached, ok := store.CachedModels(pid, auth); ok && len(cached) > 0 {
				modelID = cached[0].ID
			}
		}
	}

	h.provider = resolved.Provider
	if modelID != "" {
		h.currentModel = &llm.CurrentModelInfo{
			Provider:   pid,
			AuthMethod: auth,
			ModelID:    modelID,
		}
	}
	if h.llmConn != nil {
		h.llmConn.SetProvider(h.provider)
		if h.currentModel != nil {
			h.llmConn.SetCurrentModel(h.currentModel)
		}
	}
	if h.currentModel != nil {
		h.thinkingEffort = llm.ResolveThinkingEffortForModel(h.provider, store, h.currentModel, "")
	}
}

func (h *Host) buildModelPickerData() ([]overlay.ModelChoice, []overlay.ProviderEntry) {
	byProvider := h.store.CachedModelsByProvider()
	var choices []overlay.ModelChoice
	for cacheKey, models := range byProvider {
		pid, authMethod := parseModelCacheKey(h.store, cacheKey)
		if !h.store.IsConnected(pid, authMethod) {
			continue
		}
		pName := llm.ProviderDisplayName(pid)
		for _, m := range models {
			isCur := h.currentModel != nil &&
				h.currentModel.Provider == pid &&
				h.currentModel.ModelID == m.ID &&
				(h.currentModel.AuthMethod == "" || authMethod == "" || h.currentModel.AuthMethod == authMethod)
			ctxWin := h.store.EffectiveContextWindow(pid, authMethod, m.ID)
			if ctxWin == 0 {
				ctxWin = m.ContextWindow
			}
			var efforts []string
			var defaultEffort string
			thinks := false
			capInfo, ok := h.store.CachedModelReasoningForProvider(pid, authMethod, m.ID)
			if !ok || capInfo == nil {
				capInfo = m.Reasoning
			}
			if capInfo != nil {
				efforts = capInfo.SupportedEfforts
				defaultEffort = capInfo.DefaultEffort
				thinks = len(efforts) > 0 || defaultEffort != ""
			}
			effort := h.store.ThinkingEffort(m.ID)
			if effort == "" {
				effort = defaultEffort
			}
			choices = append(choices, overlay.ModelChoice{
				ProviderID:    string(pid),
				ProviderName:  pName,
				AuthMethod:    string(authMethod),
				ModelID:       m.ID,
				Display:       m.DisplayName,
				Description:   m.Description,
				ContextWindow: ctxWin,
				Efforts:       efforts,
				Effort:        effort,
				Thinks:        thinks,
				TextOnly:      m.TextOnly,
				Current:       isCur,
			})
		}
	}
	sort.Slice(choices, func(i, j int) bool {
		if choices[i].ProviderID != choices[j].ProviderID {
			return choices[i].ProviderID < choices[j].ProviderID
		}
		if choices[i].Current != choices[j].Current {
			return choices[i].Current
		}
		return choices[i].ModelID < choices[j].ModelID
	})

	var providers []overlay.ProviderEntry
	for pid, methods := range llm.GetProvidersWithStatus(h.store) {
		entry := overlay.ProviderEntry{
			ID:   string(pid),
			Name: llm.ProviderDisplayName(pid),
		}
		for _, am := range methods {
			disp := am.Meta.DisplayName
			if disp == "" {
				disp = string(am.Meta.AuthMethod)
			}
			entry.AuthMethods = append(entry.AuthMethods, overlay.AuthMethodEntry{
				ProviderID:       string(pid),
				AuthMethod:       am.Meta.AuthMethod,
				DisplayName:      disp,
				Status:           am.Status,
				EnvVars:          am.Meta.EnvVars,
				OptionalEnvVars:  am.Meta.OptionalEnvVars,
				Hint:             am.Meta.Hint,
				InteractiveLogin: llm.SupportsInteractiveLogin(pid, am.Meta.AuthMethod),
			})
		}
		sort.Slice(entry.AuthMethods, func(i, j int) bool {
			return entry.AuthMethods[i].DisplayName < entry.AuthMethods[j].DisplayName
		})
		providers = append(providers, entry)
	}
	sort.Slice(providers, func(i, j int) bool {
		ci := providerEntryConnected(providers[i])
		cj := providerEntryConnected(providers[j])
		if ci != cj {
			return ci
		}
		return providers[i].Name < providers[j].Name
	})
	return choices, providers
}

func providerEntryConnected(p overlay.ProviderEntry) bool {
	for _, am := range p.AuthMethods {
		if am.Status == llm.StatusConnected {
			return true
		}
	}
	return false
}

func (h *Host) openModelPicker() {
	if h.store == nil {
		h.addNotice(chat.NoticeWarning, "Model store unavailable.")
		return
	}
	choices, providers := h.buildModelPickerData()
	if len(choices) == 0 && len(providers) == 0 {
		h.addNotice(chat.NoticeWarning, "No providers available.")
		return
	}

	var picker *overlay.ModelPicker
	reloadPicker := func(status string, isErr bool) {
		h.engine.Update(func() {
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetStatus(status, isErr)
			h.refreshStatus()
			h.engine.RequestRender()
		})
	}

	connectAndFetch := func(providerID string, auth llm.AuthMethod, secrets map[string]string) {
		go func() {
			for k, v := range secrets {
				if err := secret.Default().Set(k, v); err != nil {
					reloadPicker(fmt.Sprintf("Save %s failed: %v", k, err), true)
					return
				}
			}
			pid := llm.ProviderID(providerID)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			prov, err := llm.GetProvider(ctx, pid, auth)
			if err != nil {
				reloadPicker(fmt.Sprintf("Connect failed: %v", err), true)
				return
			}
			models, err := prov.ListModels(ctx)
			if err != nil {
				reloadPicker(fmt.Sprintf("List models failed: %v", err), true)
				return
			}
			_ = h.store.Connect(pid, auth)
			_ = h.store.CacheModels(pid, auth, models)
			reloadPicker(fmt.Sprintf("✓ Connected %s (%d models)", llm.ProviderDisplayName(pid), len(models)), false)
		}()
	}

	picker = overlay.NewModelPicker(choices, providers, overlay.ModelPickerCallbacks{
		OnPickModel: func(picked overlay.ModelChoice) {
			h.dismissOverlay()
			h.switchModel(picked)
		},
		OnChangeEffort: func(modelID, effort string) {
			_ = h.store.SetThinkingEffort(modelID, effort)
			if h.currentModel != nil && h.currentModel.ModelID == modelID {
				h.thinkingEffort = effort
				h.refreshStatus()
			}
		},
		OnConnect: connectAndFetch,
		OnRefresh: func(providerID string, auth llm.AuthMethod) {
			connectAndFetch(providerID, auth, nil)
		},
		OnLogin: func(providerID string, auth llm.AuthMethod) {
			go func() {
				pid := llm.ProviderID(providerID)
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				defer cancel()
				err := llm.Login(ctx, pid, auth, func(prompt llm.LoginPrompt) {
					if prompt.URL != "" {
						_ = proc.OpenURL(prompt.URL)
					}
					msg := "Opened browser to sign in…"
					if prompt.UserCode != "" {
						msg = fmt.Sprintf("Code: %s  (%s)", prompt.UserCode, prompt.URL)
					}
					h.engine.Update(func() {
						picker.SetStatus(msg, false)
						h.engine.RequestRender()
					})
				})
				if err != nil {
					reloadPicker(fmt.Sprintf("Sign-in failed: %v", err), true)
					return
				}
				connectAndFetch(providerID, auth, nil)
			}()
		},
		OnDisconnect: func(providerID string, auth llm.AuthMethod) {
			go func() {
				pid := llm.ProviderID(providerID)
				_ = llm.Logout(pid, auth)
				_ = h.store.Disconnect(pid)
				_ = h.store.RemoveCachedModels(pid, auth)
				reloadPicker(fmt.Sprintf("Disconnected %s", llm.ProviderDisplayName(pid)), false)
			}()
		},
		OnCancel: h.dismissOverlay,
	})

	h.showCardOverlay(picker, 90, 104)
}

func (h *Host) switchModel(picked overlay.ModelChoice) {
	pid, auth := parseModelCacheKey(h.store, picked.ProviderID)
	if picked.AuthMethod != "" {
		auth = llm.AuthMethod(picked.AuthMethod)
	}
	if auth == "" && h.store != nil {
		auth = h.store.ConnectionAuthMethod(pid)
	}

	// Open the exact chosen provider/auth pair directly rather than calling
	// llm.ResolveProvider, which silently falls back to another connected
	// provider if the target cannot be initialized.
	prov, err := llm.GetProvider(context.Background(), pid, auth)
	if err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to switch to %s (%s): %v", picked.ModelID, llm.ProviderDisplayName(pid), err))
		return
	}

	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		if err := h.runtime.Stop(context.Background()); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to stop active runtime: %v", err))
			return
		}
	}

	if err := h.store.SetCurrentModel(picked.ModelID, pid, auth); err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to save model: %v", err))
		return
	}

	h.provider = prov
	h.currentModel = &llm.CurrentModelInfo{
		Provider:   pid,
		AuthMethod: auth,
		ModelID:    picked.ModelID,
	}
	if h.llmConn != nil {
		h.llmConn.SetProvider(prov)
		h.llmConn.SetCurrentModel(h.currentModel)
	}
	h.thinkingEffort = llm.ResolveThinkingEffortForModel(h.provider, h.store, h.currentModel, "")
	h.refreshStatus()
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Switched model to %s (%s)", h.modelDisplayName(), llm.ProviderDisplayName(pid)))
}

// ── /settings ───────────────────────────────────────────────────────────────

func onOffLabel(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (h *Host) buildSettingsTabs() []overlay.SettingsTab {
	thinkingLabel := "full"
	switch h.thinking {
	case chat.ThinkingCollapsed:
		thinkingLabel = "collapsed"
	case chat.ThinkingHidden:
		thinkingLabel = "hidden"
	}
	tuiMode := "fullscreen"
	if h.engine.Mode() == tui.ModeInline {
		tuiMode = "inline"
	}
	allowBypass := h.settings != nil && h.settings.AllowBypass()
	autoUpdate := true
	var compaction core.CompactionPolicy
	if h.settings != nil {
		autoUpdate = h.settings.AutoUpdate()
		compaction = h.settings.Compaction()
	}
	effComp := compaction.WithDefaults()
	pctLabel := "off"
	if effComp.Percent > 0 {
		pctLabel = fmt.Sprintf("%d%%", effComp.Percent)
	}
	tokLabel := "off"
	if effComp.TokensK > 0 {
		tokLabel = fmt.Sprintf("%dk", effComp.TokensK)
	}
	promptLabel := "Default"
	if compaction.Prompt != "" {
		promptLabel = compaction.Prompt
	}

	return []overlay.SettingsTab{
		{
			Title: "Appearance",
			Items: []overlay.SettingItem{
				{ID: "theme", Label: "Theme", Value: h.engine.Theme().Name, Description: "Color palette (persisted to user settings)."},
				{ID: "thinking", Label: "Thinking display", Value: thinkingLabel, Description: "Show full reasoning body, collapsed timer, or hide reasoning."},
				{ID: "context_bar", Label: "Context usage bar", Value: onOffLabel(h.showBar), Description: "Show the [██████░░░░] % visual bar in the status line."},
				{ID: "git_bar", Label: "Git status bar", Value: onOffLabel(h.showGitBar), Description: "Show repository branch and dirty counts below the status line."},
				{ID: "bash_preview", Label: "Bash preview lines", Value: strconv.Itoa(h.bashPreviewLines), Description: "Number of tail output lines shown for collapsed Bash calls."},
				{ID: "agent_preview", Label: "Agent preview lines", Value: strconv.Itoa(h.agentPreviewLines), Description: "Number of preview lines shown for subagent activity."},
				{ID: "tui_mode", Label: "Screen mode", Value: tuiMode, Description: "Switch live between Fullscreen (alternate screen) and Inline."},
			},
		},
		{
			Title: "Permissions",
			Items: []overlay.SettingItem{
				{ID: "op_mode", Label: "Operation mode", Value: h.mode.PersistenceName(), Description: "Cycle default, auto-accept, autopilot, or bypass (YOLO)."},
				{ID: "allow_bypass", Label: "Allow YOLO mode", Value: onOffLabel(allowBypass), Description: "Permit cycling into unrestricted bypass-permissions mode."},
			},
		},
		{
			Title: "General",
			Items: []overlay.SettingItem{
				{ID: "auto_update", Label: "Auto update", Value: onOffLabel(autoUpdate), Description: "Install new San releases in the background for next launch."},
			},
		},
		{
			Title: "Compaction",
			Items: []overlay.SettingItem{
				{ID: "compact_auto", Label: "Auto compaction", Value: onOffLabel(!compaction.DisableAuto), Description: "Automatically summarize older turns before hitting the context limit."},
				{ID: "compact_pct", Label: "Window usage", Value: pctLabel, Description: "Compact when context reaches this percentage of the model window."},
				{ID: "compact_tokens", Label: "Token limit", Value: tokLabel, Description: "Optional hard token ceiling (in thousands) that also triggers compaction."},
				{ID: "compact_prompt", Label: "Prompt", Value: promptLabel, Description: "Summary prompt used for auto and manual /compact."},
			},
		},
	}
}

func (h *Host) openSettingsPanel() {
	var panel *overlay.Settings
	panel = overlay.NewSettings("⚙", "Settings", "configure San", h.buildSettingsTabs(), func(id string, step int) {
		switch id {
		case "theme":
			h.toggleTheme()
		case "thinking":
			h.CycleThinkingDisplay()
			switch h.thinking {
			case chat.ThinkingExpanded:
				_ = setting.SaveThinkingDisplay(setting.ThinkingDisplayFull)
			case chat.ThinkingHidden:
				_ = setting.SaveThinkingDisplay(setting.ThinkingDisplayHidden)
			default:
				_ = setting.SaveThinkingDisplay(setting.ThinkingDisplayCollapsed)
			}
		case "context_bar":
			h.showBar = !h.showBar
			_ = setting.SaveContextBar(h.showBar)
			h.refreshStatus()
		case "git_bar":
			h.showGitBar = !h.showGitBar
			h.layout.showGitBar = h.showGitBar
			_ = setting.SaveGitBar(h.showGitBar)
			if h.showGitBar {
				h.pollGitBarAsync()
			}
		case "bash_preview":
			h.bashPreviewLines = nextPreviewCount(h.bashPreviewLines)
			_ = setting.SaveBashPreviewLines(h.bashPreviewLines)
		case "agent_preview":
			h.agentPreviewLines = nextPreviewCount(h.agentPreviewLines)
			_ = setting.SaveAgentPreviewLines(h.agentPreviewLines)
		case "tui_mode":
			h.ToggleTUIMode()
		case "op_mode":
			h.CycleOperationMode()
		case "allow_bypass":
			if h.settings != nil {
				_ = setting.SaveAllowBypass(!h.settings.AllowBypass())
				_ = h.settings.Reload(h.cwd)
			}
		case "auto_update":
			if h.settings != nil {
				_ = setting.SaveAutoUpdate(!h.settings.AutoUpdate())
				_ = h.settings.Reload(h.cwd)
			}
		case "compact_auto", "compact_pct", "compact_tokens", "compact_prompt":
			if h.settings != nil {
				policy := h.settings.Compaction().Clone()
				switch id {
				case "compact_auto":
					policy.DisableAuto = !policy.DisableAuto
				case "compact_pct":
					policy.Percent = stepIntChoice(policy.WithDefaults().Percent, []int{60, 70, 80, 90, 95}, step)
				case "compact_tokens":
					policy.TokensK = stepIntChoice(policy.TokensK, []int{0, 64, 100, 150, 200, 300}, step)
				case "compact_prompt":
					names := []string{""}
					for name := range policy.Prompts {
						names = append(names, name)
					}
					sort.Strings(names[1:])
					if len(names) > 1 {
						idx := 0
						for i, n := range names {
							if n == policy.Prompt {
								idx = i
								break
							}
						}
						if step < 0 {
							idx = (idx - 1 + len(names)) % len(names)
						} else {
							idx = (idx + 1) % len(names)
						}
						policy.Prompt = names[idx]
					}
				}
				_ = setting.SaveCompaction(policy)
				_ = h.settings.Reload(h.cwd)
			}
		}
		panel.UpdateTabs(h.buildSettingsTabs())
		h.engine.RequestRender()
	}, h.dismissOverlay)

	h.showCardOverlay(panel, 78, 80)
}

func stepIntChoice(cur int, choices []int, step int) int {
	if len(choices) == 0 {
		return cur
	}
	idx := 0
	for i, v := range choices {
		if v == cur {
			idx = i
			break
		}
		if v < cur {
			idx = i
		}
	}
	if step < 0 {
		return choices[(idx-1+len(choices))%len(choices)]
	}
	return choices[(idx+1)%len(choices)]
}

func nextPreviewCount(cur int) int {
	steps := []int{2, 4, 8, 12}
	for i, v := range steps {
		if cur <= v {
			return steps[(i+1)%len(steps)]
		}
	}
	return steps[0]
}

// ── /reflect ────────────────────────────────────────────────────────────────

func (h *Host) buildReflectTabs() []overlay.SettingsTab {
	autoMem := false
	memUpdate := false
	recallMode := setting.MemoryRecallFast
	var autoSkill setting.AutoSkillSettings
	var recapCfg setting.RecapSettings
	if h.settings != nil {
		autoMem = h.settings.AutoMemory()
		memUpdate = h.settings.MemoryUpdate()
		recallMode = h.settings.MemoryRecall().Mode
		autoSkill = h.settings.AutoSkill()
		recapCfg = h.settings.Recap()
	}
	awayLabel := fmt.Sprintf("%dm", int(recapCfg.AwayTime().Minutes()))
	if recapCfg.AfterMinutes < 0 {
		awayLabel = "off"
	}
	turnsLabel := "default"
	if recapCfg.Turns > 0 {
		turnsLabel = strconv.Itoa(recapCfg.Turns)
	}

	return []overlay.SettingsTab{
		{
			Title: "Auto Memory",
			Items: []overlay.SettingItem{
				{ID: "auto_memory", Label: "Auto Memory", Value: onOffLabel(autoMem), Description: "Enable repository memory recall and note updates."},
				{ID: "mem_update", Label: "Auto-update notes", Value: onOffLabel(memUpdate), Description: "Extract durable facts into memory notes after turns."},
				{ID: "mem_recall", Label: "Recall mode", Value: string(recallMode), Description: "fast (non-blocking), wait (block up to timeout), or off."},
			},
		},
		{
			Title: "Auto Skill",
			Items: []overlay.SettingItem{
				{ID: "skill_create", Label: "Allow create", Value: onOffLabel(autoSkill.Skills.AllowCreate()), Description: "Let Auto Skill create new reusable skills from tool work."},
				{ID: "skill_update", Label: "Allow update", Value: onOffLabel(autoSkill.Skills.AllowUpdate()), Description: "Let Auto Skill refine existing agent-created skills."},
				{ID: "skill_delete", Label: "Allow delete", Value: onOffLabel(autoSkill.Skills.AllowDelete()), Description: "Let Auto Skill remove obsolete agent-created skills."},
			},
		},
		{
			Title: "Recap",
			Items: []overlay.SettingItem{
				{ID: "recap_away", Label: "Auto recap after away", Value: awayLabel, Description: "Write a return recap after being away (off / 5m / 15m / 30m)."},
				{ID: "recap_turns", Label: "Recap turn depth", Value: turnsLabel, Description: "Minimum turns before an automatic recap is offered."},
			},
		},
	}
}

func (h *Host) openReflectPanel() {
	if h.settings == nil {
		h.addNotice(chat.NoticeWarning, "Settings unavailable.")
		return
	}
	var panel *overlay.Settings
	panel = overlay.NewSettings("✦", "Reflection", "memory, skills & recap", h.buildReflectTabs(), func(id string, _ int) {
		switch id {
		case "auto_memory":
			_ = setting.SaveAutoMemory(h.cwd, !h.settings.AutoMemory(), setting.ScopeUser)
		case "mem_update":
			_ = setting.SaveMemoryUpdate(h.cwd, setting.ScopeUser, !h.settings.MemoryUpdate())
		case "mem_recall":
			var next setting.MemoryRecallMode
			switch h.settings.MemoryRecall().Mode {
			case setting.MemoryRecallFast:
				next = setting.MemoryRecallWait
			case setting.MemoryRecallWait:
				next = setting.MemoryRecallOff
			default:
				next = setting.MemoryRecallFast
			}
			_ = setting.SaveMemoryRecallMode(h.cwd, setting.ScopeUser, next)
		case "skill_create":
			cfg := h.settings.AutoSkill()
			cfg.Skills.DenyCreate = !cfg.Skills.DenyCreate
			_ = setting.UpdateAutoSkillAt(cfg, setting.ScopeUser)
		case "skill_update":
			cfg := h.settings.AutoSkill()
			cfg.Skills.DenyUpdate = !cfg.Skills.DenyUpdate
			_ = setting.UpdateAutoSkillAt(cfg, setting.ScopeUser)
		case "skill_delete":
			cfg := h.settings.AutoSkill()
			cfg.Skills.DenyDelete = !cfg.Skills.DenyDelete
			_ = setting.UpdateAutoSkillAt(cfg, setting.ScopeUser)
		case "recap_away":
			cur := h.settings.Recap()
			steps := []int{-1, 5, 15, 30}
			next := steps[0]
			for i, v := range steps {
				if cur.AfterMinutes == v {
					next = steps[(i+1)%len(steps)]
					break
				}
				if v > cur.AfterMinutes {
					next = v
					break
				}
			}
			cur.AfterMinutes = next
			_ = setting.SaveRecapSettings(h.cwd, setting.ScopeUser, cur)
		case "recap_turns":
			cur := h.settings.Recap()
			steps := []int{0, 3, 5, 10}
			next := steps[0]
			for i, v := range steps {
				if cur.Turns <= v {
					next = steps[(i+1)%len(steps)]
					break
				}
			}
			cur.Turns = next
			_ = setting.SaveRecapSettings(h.cwd, setting.ScopeUser, cur)
		}
		_ = h.settings.Reload(h.cwd)
		panel.UpdateTabs(h.buildReflectTabs())
		h.engine.RequestRender()
	}, h.dismissOverlay)

	h.showCardOverlay(panel, 78, 80)
}

// ── /autopilot ──────────────────────────────────────────────────────────────

func (h *Host) buildAutopilotTabs() []overlay.SettingsTab {
	contLabel := strconv.Itoa(h.autoPilot.ResolvedMaxContinuations())
	if h.autoPilot.ContinuationsUnlimited() {
		contLabel = "unlimited"
	}
	mission := strings.TrimSpace(h.autoPilot.Mission)
	if mission == "" {
		mission = "(none — use /goal <text>)"
	}
	modelLabel := h.autoPilot.Model
	if modelLabel == "" {
		modelLabel = "session model"
	}
	return []overlay.SettingsTab{
		{
			Title: "Steers",
			Items: []overlay.SettingItem{
				{ID: "steer_perm", Label: "Approve permissions", Value: onOffLabel(h.autoPilot.Steers.PermissionOn()), Description: "Auto-approve gray-zone tool calls while in Autopilot mode."},
				{ID: "steer_question", Label: "Answer questions", Value: onOffLabel(h.autoPilot.Steers.Question), Description: "Let the copilot answer AskUserQuestion prompts on your behalf."},
				{ID: "steer_bash", Label: "Answer Bash prompts", Value: onOffLabel(h.autoPilot.Steers.BashPrompt), Description: "Respond to interactive terminal prompts in running commands."},
				{ID: "steer_turnend", Label: "Auto-continue turns", Value: onOffLabel(h.autoPilot.Steers.TurnEnd), Description: "Continue driving after a turn finishes until the mission is met."},
				{ID: "steer_suggest", Label: "Input suggestions", Value: onOffLabel(h.autoPilot.Steers.SuggestOn()), Description: "Propose the next prompt in the input line."},
			},
		},
		{
			Title: "Session",
			Items: []overlay.SettingItem{
				{ID: "max_cont", Label: "Max continuations", Value: contLabel, Description: "Cap on automatic TurnEnd continuations before yielding to you."},
				{ID: "ap_engage", Label: "Autopilot mode", Value: onOffLabel(h.mode == setting.ModeAutoPilot), Description: "Toggle Autopilot operation mode immediately."},
				{ID: "ap_mission", Label: "Current mission", Value: mission, Description: "Press Enter to clear the active mission (use /goal <text> to set)."},
				{ID: "ap_model", Label: "Judge model", Value: modelLabel, Description: "Model used for copilot steer decisions (configured in settings.json)."},
			},
		},
	}
}

func (h *Host) openAutopilotPanel() {
	var panel *overlay.Settings
	panel = overlay.NewSettings("✦", "Autopilot", "configure copilot steers & mission", h.buildAutopilotTabs(), func(id string, _ int) {
		switch id {
		case "steer_perm":
			v := !h.autoPilot.Steers.PermissionOn()
			h.autoPilot.Steers.Permission = &v
		case "steer_question":
			h.autoPilot.Steers.Question = !h.autoPilot.Steers.Question
		case "steer_bash":
			h.autoPilot.Steers.BashPrompt = !h.autoPilot.Steers.BashPrompt
		case "steer_turnend":
			h.autoPilot.Steers.TurnEnd = !h.autoPilot.Steers.TurnEnd
		case "steer_suggest":
			v := !h.autoPilot.Steers.SuggestOn()
			h.autoPilot.Steers.Suggest = &v
		case "max_cont":
			switch {
			case h.autoPilot.ContinuationsUnlimited():
				h.autoPilot.MaxContinuations = 3
			case h.autoPilot.ResolvedMaxContinuations() < 10:
				h.autoPilot.MaxContinuations = 10
			case h.autoPilot.ResolvedMaxContinuations() < 25:
				h.autoPilot.MaxContinuations = 25
			default:
				h.autoPilot.MaxContinuations = -1
			}
		case "ap_engage":
			if h.mode == setting.ModeAutoPilot {
				h.mode = setting.ModeNormal
			} else {
				h.mode = setting.ModeAutoPilot
			}
			if h.sessionPerms != nil {
				h.sessionPerms.SetMode(h.mode)
			}
			h.refreshStatus()
		case "ap_mission":
			h.autoPilot.Mission = ""
			h.autoPilot.MissionState = ""
		}
		_ = setting.UpdateAutoPilotAt(h.autoPilot, setting.ScopeUser)
		if h.settings != nil {
			_ = h.settings.Reload(h.cwd)
		}
		panel.UpdateTabs(h.buildAutopilotTabs())
		h.engine.RequestRender()
	}, h.dismissOverlay)

	h.showCardOverlay(panel, 80, 82)
}

// ── /tree ───────────────────────────────────────────────────────────────────

func (h *Host) openTreePanel() {
	if h.session == nil {
		h.addNotice(chat.NoticeWarning, "No active session.")
		return
	}
	tree := h.session.Tree()
	rows := buildTreeOverlayRows(tree)
	if len(rows) == 0 {
		h.addNotice(chat.NoticeInfo, "Session tree is empty. Send a message first.")
		return
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:         "⎇",
		Title:         "Session Tree",
		Tagline:       fmt.Sprintf("%d branch(es) · select a node to switch", tree.BranchCount()),
		Searchable:    true,
		ShowStatusDot: true,
		SearchHint:    "Filter nodes by text or label...",
		EmptyMessage:  "No matching tree nodes",
		Hints:         "↑/↓ navigate · Enter switch branch · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			seq, err := strconv.ParseUint(row.ID, 10, 64)
			if err != nil {
				return
			}
			h.dismissOverlay()
			h.switchSessionBranch(seq)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 86, 102)
}

func (h *Host) switchSessionBranch(target uint64) {
	if h.session == nil {
		return
	}
	if h.streaming {
		h.addNotice(chat.NoticeWarning, "Cannot switch branches while streaming.")
		return
	}
	ctx := context.Background()
	if h.runtime != nil && h.runtime.Active() {
		if _, err := h.runtime.SwitchBranch(ctx, h.session, target); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Branch switch failed: %v", err))
			return
		}
	} else if err := h.session.SwitchBranch(ctx, target); err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Branch switch failed: %v", err))
		return
	}
	h.rebuildTranscriptFromSession()
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Switched session branch to node #%d.", target))
}

func buildTreeOverlayRows(tree session.Tree) []overlay.ListRow {
	root := tree.Root()
	if root == nil {
		return nil
	}
	head := tree.Head()
	onBranch := make(map[uint64]bool)
	for _, e := range tree.Path(head) {
		onBranch[e.Seq] = true
	}

	type viewNode struct {
		node     *session.Node
		children []*viewNode
	}
	showNode := func(n *session.Node, visibleKids int) bool {
		if n.Seq == 1 || n.Seq == head || n.Label != "" || visibleKids > 1 {
			return true
		}
		switch p := n.Event.Payload.(type) {
		case *session.MessageAppendPayload:
			if len(p.Messages) == 0 {
				return false
			}
			m := p.Messages[0]
			return !(m.Role == ai.RoleUser && len(m.ToolResults()) > 0)
		case *session.ContextCompactPayload, *session.BranchSummarizePayload, *session.ContextEditPayload:
			return true
		default:
			return false
		}
	}
	var compact func(n *session.Node) []*viewNode
	compact = func(n *session.Node) []*viewNode {
		var kids []*viewNode
		for _, c := range n.Children {
			kids = append(kids, compact(c)...)
		}
		if showNode(n, len(kids)) {
			return []*viewNode{{node: n, children: kids}}
		}
		return kids
	}
	roots := compact(root)
	var rows []overlay.ListRow
	var walk func(vn *viewNode, prefix string, isLast, isRoot bool)
	walk = func(vn *viewNode, prefix string, isLast, isRoot bool) {
		nodePrefix := ""
		childPrefix := ""
		if !isRoot {
			if isLast {
				nodePrefix = prefix + "└─ "
				childPrefix = prefix + "   "
			} else {
				nodePrefix = prefix + "├─ "
				childPrefix = prefix + "│  "
			}
		}
		kind, preview := describeTreeEvent(vn.node.Event)
		name := fmt.Sprintf("%s#%d %s", nodePrefix, vn.node.Seq, kind)
		if vn.node.Label != "" {
			name += " [" + vn.node.Label + "]"
		}
		meta := ""
		if vn.node.Seq == head {
			meta = "HEAD"
		} else if onBranch[vn.node.Seq] {
			meta = "active"
		}
		rows = append(rows, overlay.ListRow{
			ID:          strconv.FormatUint(vn.node.Seq, 10),
			Name:        name,
			Meta:        meta,
			Description: preview,
			Enabled:     vn.node.Seq == head,
			Warning:     onBranch[vn.node.Seq] && vn.node.Seq != head,
		})
		for i, c := range vn.children {
			walk(c, childPrefix, i == len(vn.children)-1, false)
		}
	}
	for i, r := range roots {
		walk(r, "", i == len(roots)-1, true)
	}
	return rows
}

func describeTreeEvent(e session.Event) (kind, preview string) {
	clean := func(s string) string {
		return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	}
	switch p := e.Payload.(type) {
	case *session.SessionCreatePayload:
		return "root", p.AgentID
	case *session.MessageAppendPayload:
		if len(p.Messages) == 0 {
			return "message", ""
		}
		m := p.Messages[0]
		switch m.Role {
		case ai.RoleUser:
			return "user", clean(m.Text())
		case ai.RoleAssistant:
			txt := clean(m.Text())
			if txt == "" && len(m.ToolCalls()) > 0 {
				txt = fmt.Sprintf("[%d tool call(s)]", len(m.ToolCalls()))
			}
			return "assistant", txt
		default:
			return string(m.Role), clean(m.Text())
		}
	case *session.ContextCompactPayload:
		return "compact", "context compacted"
	case *session.BranchSummarizePayload:
		return "branch", "branch summary"
	default:
		return string(e.Type), ""
	}
}

// ── /memory ─────────────────────────────────────────────────────────────────

func (h *Host) openMemoryPanel() {
	paths := system.GetAllMemoryPaths(h.cwd)
	entries := []struct {
		label string
		desc  string
		paths []string
	}{
		{"Global", "user instructions", []string{paths.Global}},
		{"Project", "repository instructions (checked in)", paths.Project},
		{"Local", "local instructions (git-ignored)", []string{paths.Local}},
	}
	rows := make([]overlay.ListRow, 0, len(entries)+1)
	for _, e := range entries {
		found := system.FindNearestMemoryFile(e.paths)
		exists := found != ""
		target := found
		if !exists && len(e.paths) > 0 {
			target = e.paths[0]
		}
		meta := "not created"
		body := "(file not created yet — use /init to create instruction files)"
		if exists {
			if info, err := os.Stat(target); err == nil {
				meta = fmt.Sprintf("%d B", info.Size())
			}
			if data, err := os.ReadFile(target); err == nil {
				body = string(data)
			}
		}
		rows = append(rows, overlay.ListRow{
			ID:          target,
			Name:        e.label,
			Meta:        meta,
			Description: widgets.ShortenPathForProject(target, h.cwd) + " · " + e.desc,
			DetailBody:  body,
			Enabled:     exists,
		})
	}
	if h.settings != nil {
		rows = append(rows, overlay.ListRow{
			ID:          "auto_memory",
			Name:        "Auto Memory",
			Meta:        onOffLabel(h.settings.AutoMemory()),
			Description: "Press Space to toggle Auto Memory (configure recall/update in /reflect).",
			Enabled:     h.settings.AutoMemory(),
		})
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:             "▤",
		Title:             "Memory & Instructions",
		Tagline:           "AGENTS.md hierarchy and auto-memory",
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		EmptyMessage:      "No memory files configured",
		Hints:             "↑/↓ navigate · Enter view file · Space toggle Auto Memory · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			if row.ID == "auto_memory" && h.settings != nil {
				next := !h.settings.AutoMemory()
				if err := setting.SaveAutoMemory(h.cwd, next, setting.ScopeUser); err != nil {
					panel.SetStatus(err.Error(), true)
					return
				}
				_ = h.settings.Reload(h.cwd)
				h.dismissOverlay()
				h.openMemoryPanel()
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 82, 98)
}

// ── /history ────────────────────────────────────────────────────────────────

func (h *Host) openHistoryPanel() {
	if h.session == nil || h.sessions == nil {
		h.ToggleToolsExpanded()
		return
	}
	msgs := h.sessions.ChatRows(h.session.Snapshot())
	if len(msgs) == 0 {
		h.addNotice(chat.NoticeInfo, "No conversation history yet.")
		return
	}
	rows := make([]overlay.ListRow, 0, len(msgs))
	for i, m := range msgs {
		if m.ToolResult != nil {
			continue
		}
		role := string(m.Role)
		text := strings.TrimSpace(m.DisplayContent)
		if text == "" {
			text = strings.TrimSpace(m.Content)
		}
		if text == "" && len(m.ToolCalls) > 0 {
			names := make([]string, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				names[j] = tc.Name
			}
			text = "Tools: " + strings.Join(names, ", ")
		}
		preview := strings.Join(strings.Fields(text), " ")
		rows = append(rows, overlay.ListRow{
			ID:          strconv.Itoa(i),
			Name:        fmt.Sprintf("#%d %s", len(rows)+1, role),
			Meta:        fmt.Sprintf("%d chars", len(text)),
			Description: preview,
			DetailBody:  text,
			Enabled:     m.Role == core.ChatAssistant,
		})
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:             "☰",
		Title:             "Session History",
		Tagline:           fmt.Sprintf("%d entries in current conversation", len(rows)),
		Searchable:        true,
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		SearchHint:        "Filter turns...",
		EmptyMessage:      "No matching turns",
		Hints:             "↑/↓ navigate · Enter inspect · Ctrl+E toggle tool outputs · Esc close",
		Shortcuts:         map[rune]string{'e': "expand"},
		OnAction: func(_ overlay.ListRow, key string) {
			if key == "expand" {
				h.ToggleToolsExpanded()
				h.dismissOverlay()
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 84, 100)
}

// ── /loop, /group, /flow panels ─────────────────────────────────────────────

func (h *Host) openLoopPanel() {
	if h.cron == nil {
		h.addNotice(chat.NoticeWarning, "Loop scheduler unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		jobs := h.cron.List()
		rows := make([]overlay.ListRow, len(jobs))
		for i, j := range jobs {
			mode := "recurring"
			if !j.Recurring {
				mode = "one-shot"
			}
			rows[i] = overlay.ListRow{
				ID:          j.ID,
				Name:        j.ID + " · " + cron.Describe(j.Cron),
				Meta:        mode + " · next " + j.NextFire.Format("15:04"),
				Description: j.Prompt,
				DetailBody:  fmt.Sprintf("ID: %s\nCron: %s (%s)\nNext: %s\n\nPrompt:\n%s", j.ID, j.Cron, mode, j.NextFire.Format(time.RFC3339), j.Prompt),
				Enabled:     true,
			}
		}
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:             "↻",
		Title:             "Scheduled Loops",
		Tagline:           "recurring and one-shot prompts",
		Searchable:        true,
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		SearchHint:        "Filter loop jobs...",
		EmptyMessage:      "No scheduled loop jobs (/loop 5m <prompt>)",
		Hints:             "↑/↓ navigate · Enter inspect · Ctrl+X cancel job · Esc close",
		Shortcuts:         map[rune]string{'x': "cancel"},
		ConfirmActions:    map[string]string{"cancel": "cancel"},
		OnAction: func(row overlay.ListRow, key string) {
			if key == "cancel" {
				if err := h.cron.Delete(row.ID); err != nil {
					panel.SetStatus(err.Error(), true)
					return
				}
				panel.Reload(build())
				panel.SetStatus("Cancelled loop "+row.ID, false)
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 84, 100)
}

func (h *Host) openGroupPanel() {
	g, self := group.Current()
	var rows []overlay.ListRow
	tagline := "session collaboration"
	if g != "" {
		tagline = fmt.Sprintf("group %q · you are @%s", g, self.Name)
		for _, m := range group.Members(g) {
			online := m.Online()
			meta := string(m.State)
			if !online {
				meta = "offline"
			}
			if m.SessionID == self.SessionID {
				meta += " · you"
			}
			desc := m.Role
			if desc == "" {
				desc = m.Cwd
			}
			rows = append(rows, overlay.ListRow{
				ID:          m.Name,
				Name:        "@" + m.Name,
				Meta:        meta,
				Description: desc,
				Enabled:     online,
				Warning:     online && m.State == group.Approval,
			})
		}
	} else {
		for _, name := range group.Groups() {
			mems := group.Members(name)
			rows = append(rows, overlay.ListRow{
				ID:          name,
				Name:        name,
				Meta:        group.MemberCount(len(mems)),
				Description: "Press Enter to join group " + name,
				Enabled:     len(mems) > 0,
			})
		}
	}
	hints := "↑/↓ navigate · Esc close (/group join [name] to join)"
	if g == "" && len(rows) > 0 {
		hints = "↑/↓ navigate · Enter join group · Esc close"
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:         "◎",
		Title:         "Session Group",
		Tagline:       tagline,
		Searchable:    true,
		ShowStatusDot: true,
		SearchHint:    "Filter members or groups...",
		EmptyMessage:  "Not in a group. Run /group join to create or join one.",
		Hints:         hints,
		OnAction: func(row overlay.ListRow, _ string) {
			if g == "" {
				h.dismissOverlay()
				h.handleGroupJoin([]string{row.ID})
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 80, 82)
}

func (h *Host) openFlowPanel() {
	dirs := h.flowDirs()
	defs := flow.ListDefinitions(dirs...)
	rows := make([]overlay.ListRow, 0, len(defs))
	for _, d := range defs {
		body, _ := flow.ReadDefinition(d.Name, dirs...)
		desc := d.Description
		if desc == "" {
			desc = d.Path
		}
		rows = append(rows, overlay.ListRow{
			ID:          d.Name,
			Name:        d.Name,
			Meta:        widgets.ShortenPathForProject(d.Path, h.cwd),
			Description: desc,
			DetailBody:  body,
			Enabled:     true,
		})
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:             "⇶",
		Title:             "Flows",
		Tagline:           "saved workflow blueprints (/flow <goal> to draft)",
		Searchable:        true,
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		SearchHint:        "Filter saved flows...",
		EmptyMessage:      "No saved flows. Describe a goal with /flow <goal>.",
		Hints:             "↑/↓ navigate · Enter inspect blueprint · Esc close",
		OnCancel:          h.dismissOverlay,
	})
	h.showCardOverlay(panel, 84, 100)
}

// ── /skills, /agents, /tools, /persona, /mcp, /plugin, /search ──────────────

func (h *Host) openSkillsPanel() {
	if h.skills == nil {
		h.addNotice(chat.NoticeWarning, "Skill registry unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		list := h.skills.List()
		rows := make([]overlay.ListRow, len(list))
		for i, sk := range list {
			name := sk.FullName()
			rows[i] = overlay.ListRow{
				ID:          name,
				Name:        name,
				Meta:        "[" + sk.Scope.String() + "]",
				Description: sk.Description,
				Enabled:     h.skills.IsEnabled(name),
			}
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:         "✦",
		Title:         "Skills",
		Tagline:       "enable or disable skills",
		Searchable:    true,
		ShowStatusDot: true,
		SearchHint:    "Type to filter skills...",
		EmptyMessage:  "No skills installed",
		Hints:         "↑/↓ navigate · Space/Enter toggle · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			next := !row.Enabled
			if err := h.skills.SetEnabled(row.ID, next, setting.ScopeUser); err != nil {
				panel.SetStatus(err.Error(), true)
				return
			}
			panel.Reload(build())
			state := "disabled"
			if next {
				state = "enabled"
			}
			panel.SetStatus(fmt.Sprintf("%s %s", row.Name, state), false)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 82, 98)
}

func (h *Host) openAgentsPanel() {
	if h.subagents == nil {
		h.addNotice(chat.NoticeWarning, "Agent registry unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		cfgs := h.subagents.ListConfigs()
		rows := make([]overlay.ListRow, len(cfgs))
		for i, cfg := range cfgs {
			meta := cfg.Model
			if meta == "" {
				meta = "inherit model"
			}
			rows[i] = overlay.ListRow{
				ID:          cfg.Name,
				Name:        cfg.Name,
				Meta:        meta,
				Description: cfg.Description,
				Enabled:     h.subagents.IsEnabled(cfg.Name),
			}
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:         "◈",
		Title:         "Agents",
		Tagline:       "predefined subagents",
		Searchable:    true,
		ShowStatusDot: true,
		SearchHint:    "Type to filter agents...",
		EmptyMessage:  "No subagents registered",
		Hints:         "↑/↓ navigate · Space/Enter toggle · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			next := !row.Enabled
			if err := h.subagents.SetEnabled(row.ID, next, setting.ScopeUser); err != nil {
				panel.SetStatus(err.Error(), true)
				return
			}
			panel.Reload(build())
			state := "disabled"
			if next {
				state = "enabled"
			}
			panel.SetStatus(fmt.Sprintf("%s %s", row.Name, state), false)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 82, 98)
}

func (h *Host) openToolsPanel() {
	if h.tools == nil {
		h.addNotice(chat.NoticeWarning, "Tool registry unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		names := h.tools.List()
		sort.Strings(names)
		rows := make([]overlay.ListRow, 0, len(names))
		for _, name := range names {
			desc := ""
			if t, ok := h.tools.Get(name); ok && t != nil {
				desc = t.Description()
			}
			rows = append(rows, overlay.ListRow{
				ID:          name,
				Name:        name,
				Meta:        "built-in",
				Description: desc,
				Enabled:     !h.disabledTools[name],
			})
		}
		if h.mcp != nil {
			for _, schema := range h.mcp.ToolSchemas() {
				rows = append(rows, overlay.ListRow{
					ID:          schema.Name,
					Name:        schema.Name,
					Meta:        "mcp",
					Description: schema.Description,
					Enabled:     !h.disabledTools[schema.Name],
				})
			}
		}
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:         "⚒",
		Title:         "Tools",
		Tagline:       "built-in and MCP tools available to the model",
		Searchable:    true,
		ShowStatusDot: true,
		SearchHint:    "Type to filter tools...",
		EmptyMessage:  "No tools registered",
		Hints:         "↑/↓ navigate · Space/Enter toggle · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			if h.disabledTools == nil {
				h.disabledTools = make(map[string]bool)
			}
			nowDisabled := !h.disabledTools[row.ID]
			if nowDisabled {
				h.disabledTools[row.ID] = true
			} else {
				delete(h.disabledTools, row.ID)
			}
			if h.settings != nil {
				var ptr *bool
				if nowDisabled {
					v := true
					ptr = &v
				}
				_ = h.settings.UpdateDisabledToolAt(row.ID, ptr, setting.ScopeUser)
				_ = h.settings.Reload(h.cwd)
			}
			if nowDisabled {
				panel.SetStatus(row.Name+" disabled", false)
			} else {
				panel.SetStatus(row.Name+" enabled", false)
			}
			panel.Reload(build())
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 82, 98)
}

func (h *Host) openPersonaPanel() {
	if h.personas == nil {
		h.addNotice(chat.NoticeWarning, "Persona registry unavailable.")
		return
	}
	activeName := ""
	if h.settings != nil {
		if snap := h.settings.Snapshot(); snap != nil {
			activeName = snap.Persona
		}
	}
	list := h.personas.List()
	rows := make([]overlay.ListRow, len(list))
	for i, p := range list {
		sel := p.Name == activeName || (activeName == "" && p.IsBuiltin())
		rows[i] = overlay.ListRow{
			ID:          p.Name,
			Name:        p.Name,
			Meta:        "[" + personaScopeLabel(p.Scope) + "]",
			Description: p.Description,
			Selected:    sel,
		}
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:        "◉",
		Title:        "Persona",
		Tagline:      "switch active identity and prompt parts",
		Searchable:   true,
		RadioSelect:  true,
		SearchHint:   "Type to filter personas...",
		EmptyMessage: "No personas found",
		Hints:        "↑/↓ navigate · Enter activate · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			h.dismissOverlay()
			h.applyPersona(row.ID)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 78, 80)
}

func personaScopeLabel(s persona.Scope) string {
	switch s {
	case persona.ScopeProject:
		return "project"
	case persona.ScopeUser:
		return "user"
	default:
		return "built-in"
	}
}

func (h *Host) applyPersona(name string) {
	if h.personas != nil {
		if err := h.personas.Validate(name); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
	}
	if err := setting.SavePersonaAt(h.cwd, name, setting.ScopeUser); err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to save persona: %v", err))
		return
	}
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Switched persona to %s", name))
}

func (h *Host) openMCPPanel() {
	if h.mcp == nil {
		h.addNotice(chat.NoticeWarning, "MCP service unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		servers := h.mcp.List()
		rows := make([]overlay.ListRow, len(servers))
		for i, srv := range servers {
			meta := fmt.Sprintf("%s · %d tools", srv.Status, len(srv.Tools))
			desc := srv.Config.Command
			if desc == "" {
				desc = srv.Config.URL
			}
			if srv.Error != "" {
				desc = "Error: " + srv.Error
			}
			rows[i] = overlay.ListRow{
				ID:          srv.Config.Name,
				Name:        srv.Config.Name,
				Meta:        meta,
				Description: desc,
				Enabled:     srv.Status == mcp.StatusConnected,
				Warning:     srv.Status == mcp.StatusConnecting,
				Error:       srv.Error != "",
			}
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:          "⬡",
		Title:          "MCP Servers",
		Tagline:        "Model Context Protocol integrations",
		Searchable:     true,
		ShowStatusDot:  true,
		SearchHint:     "Type to filter servers...",
		EmptyMessage:   "No MCP servers configured",
		Hints:          "↑/↓ navigate · Enter/Ctrl+R connect · Ctrl+D disconnect · Esc close",
		Shortcuts:      map[rune]string{'r': "connect", 'd': "disconnect"},
		ConfirmActions: map[string]string{"disconnect": "disconnect"},
		OnAction: func(row overlay.ListRow, key string) {
			switch key {
			case "disconnect":
				h.mcp.Disconnect(row.ID)
				panel.Reload(build())
				panel.SetStatus("Disconnected "+row.Name, false)
			default:
				panel.SetStatus("Connecting "+row.Name+"…", false)
				go func(name string) {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					err := h.mcp.Connect(ctx, name)
					h.engine.Update(func() {
						panel.Reload(build())
						if err != nil {
							panel.SetStatus(fmt.Sprintf("%s: %v", name, err), true)
						} else {
							panel.SetStatus("✓ Connected "+name, false)
						}
						h.engine.RequestRender()
					})
				}(row.ID)
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 84, 100)
}

func (h *Host) openPluginPanel() {
	if h.plugins == nil {
		h.addNotice(chat.NoticeWarning, "Plugin registry unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		list := h.plugins.List()
		rows := make([]overlay.ListRow, len(list))
		for i, p := range list {
			name := p.FullName()
			meta := fmt.Sprintf("v%s · [%s]", p.Manifest.Version, p.Scope)
			rows[i] = overlay.ListRow{
				ID:          name,
				Name:        name,
				Meta:        meta,
				Description: p.Manifest.Description,
				Enabled:     p.Enabled,
				Error:       len(p.Errors) > 0,
			}
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:         "❖",
		Title:         "Plugins",
		Tagline:       "installed extensions",
		Searchable:    true,
		ShowStatusDot: true,
		SearchHint:    "Type to filter plugins...",
		EmptyMessage:  "No plugins installed",
		Hints:         "↑/↓ navigate · Space/Enter toggle · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			p, ok := h.plugins.Get(row.ID)
			if !ok {
				return
			}
			var err error
			if p.Enabled {
				err = h.plugins.Disable(row.ID, p.Scope)
			} else {
				err = h.plugins.Enable(row.ID, p.Scope)
			}
			if err != nil {
				panel.SetStatus(err.Error(), true)
				return
			}
			panel.Reload(build())
			panel.SetStatus("Updated "+row.Name+" (run /reload-plugins to refresh)", false)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 84, 100)
}

func (h *Host) reloadPlugins() {
	if err := plugin.Initialize(context.Background(), plugin.Options{CWD: h.cwd}); err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Reload plugins failed: %v", err))
		return
	}
	source := ext.Plugin{Registry: plugin.Default()}
	skill.Initialize(skill.Options{CWD: h.cwd, PluginSkillPaths: source.SkillPaths})
	command.Initialize(command.Options{
		CWD:                h.cwd,
		PluginCommandPaths: source.CommandPaths,
		DynamicProviders:   []func() []command.Info{input.SkillCommandInfos},
	})
	_ = subagent.Initialize(subagent.Options{CWD: h.cwd, PluginAgentPaths: source.AgentPaths})
	_ = mcp.Initialize(mcp.Options{CWD: h.cwd, PluginServers: source.MCPServers})
	h.plugins = plugin.Default()
	h.skills = skill.Default()
	h.commands = command.Default()
	h.subagents = subagent.Default()
	h.mcp = mcp.Default()
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Reloaded %d plugin(s).", h.plugins.Count()))
}

func (h *Host) openSearchPanel() {
	if h.store == nil {
		h.addNotice(chat.NoticeWarning, "Settings store unavailable.")
		return
	}
	cur := h.store.SearchProvider()
	providers := search.AllProviders()
	rows := make([]overlay.ListRow, 0, len(providers)+1)
	rows = append(rows, overlay.ListRow{
		ID:          "auto",
		Name:        "Auto",
		Meta:        "ready",
		Description: "Use the best configured web search provider automatically",
		Selected:    cur == "" || cur == "auto",
	})
	for _, p := range providers {
		avail := !p.RequiresAPIKey
		if p.RequiresAPIKey {
			for _, env := range p.EnvVars {
				if os.Getenv(env) != "" || secret.Default().Get(env) != "" {
					avail = true
					break
				}
			}
		}
		meta := "ready"
		desc := "No API key required"
		if p.RequiresAPIKey {
			desc = "Requires " + strings.Join(p.EnvVars, " / ")
			if !avail {
				meta = "needs key"
			}
		}
		rows = append(rows, overlay.ListRow{
			ID:          string(p.Name),
			Name:        p.DisplayName,
			Meta:        meta,
			Description: desc,
			Selected:    cur == string(p.Name),
		})
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:       "⌕",
		Title:       "Search Engine",
		Tagline:     "web search provider",
		RadioSelect: true,
		Hints:       "↑/↓ navigate · Enter select · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			h.dismissOverlay()
			if err := h.store.SetSearchProvider(row.ID); err != nil {
				h.addNotice(chat.NoticeError, err.Error())
				return
			}
			if h.settings != nil {
				h.settings.SetSearchProvider(row.ID)
			}
			h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Web search engine set to %s", row.Name))
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 76, 78)
}

// ── /resume & /tasks ────────────────────────────────────────────────────────

func (h *Host) openSessionPicker() {
	if h.sessions == nil {
		h.addNotice(chat.NoticeWarning, "Session store unavailable.")
		return
	}
	load := func() ([]session.Overview, error) {
		page, err := h.sessions.List(context.Background(), session.ListQuery{Limit: 40})
		if err != nil {
			return nil, err
		}
		overviews := make([]session.Overview, 0, len(page.Items))
		for _, it := range page.Items {
			if it.Err != nil || it.Trashed != nil {
				continue
			}
			ov := it.Overview
			if ov.Title == "" {
				ov.Title = it.DisplayTitle()
			}
			overviews = append(overviews, ov)
		}
		return overviews, nil
	}
	overviews, err := load()
	if err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to list sessions: %v", err))
		return
	}
	if len(overviews) == 0 {
		h.addNotice(chat.NoticeInfo, "No saved sessions in this workspace.")
		return
	}
	var picker *overlay.ListPanel
	picker = overlay.NewSessionPicker(overviews, func(ov session.Overview, action string) {
		switch action {
		case "delete":
			if err := h.sessions.Delete(context.Background(), ov.SessionID); err != nil {
				picker.SetStatus(fmt.Sprintf("Delete failed: %v", err), true)
				return
			}
			h.dismissOverlay()
			h.openSessionPicker()
		case "fork":
			forked, err := h.sessions.Fork(context.Background(), ov.SessionID, session.ForkOptions{})
			if err != nil {
				picker.SetStatus(fmt.Sprintf("Fork failed: %v", err), true)
				return
			}
			h.dismissOverlay()
			_ = h.resumeSessionByID(context.Background(), forked.ID())
		default:
			h.dismissOverlay()
			if err := h.resumeSessionByID(context.Background(), ov.SessionID); err != nil {
				h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to resume session: %v", err))
			}
		}
	}, h.dismissOverlay)

	h.showCardOverlay(picker, 84, 100)
}

func (h *Host) openTaskViewer() {
	if h.tasks == nil {
		h.addNotice(chat.NoticeInfo, "No background tasks.")
		return
	}
	raw := h.tasks.List()
	infos := make([]task.TaskInfo, 0, len(raw))
	for _, bg := range raw {
		infos = append(infos, bg.GetStatus())
	}
	if len(infos) == 0 {
		h.addNotice(chat.NoticeInfo, "No background tasks.")
		return
	}
	var viewer *overlay.ListPanel
	viewer = overlay.NewTaskViewer(infos, func(info task.TaskInfo) {
		if bg, ok := h.tasks.Get(info.ID); ok {
			if err := bg.Stop(); err != nil {
				viewer.SetStatus(fmt.Sprintf("Stop failed: %v", err), true)
				return
			}
			viewer.SetStatus("Stopped task "+info.ID, false)
		}
	}, h.dismissOverlay)

	h.showCardOverlay(viewer, 84, 100)
}
