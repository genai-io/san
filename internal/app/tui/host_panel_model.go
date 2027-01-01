package tui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	apphook "github.com/genai-io/san/internal/app/hook"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/infra/launcher"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
)

// parseModelCacheKey splits a composite provider key ("provider:auth_method")
// into its bare ProviderID and AuthMethod. When auth_method is absent, it
// falls back to the store's active connection auth method for that provider.
func parseModelCacheKey(store *llm.Store, key string) (llm.ProviderID, llm.AuthMethod) {
	pid, auth := llm.ParseProviderKey(key)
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

	if !h.isDeskHost() {
		resolved, ok := llm.ResolveProvider(context.Background(), store)
		if ok {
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
		}
	}

	slot := h.activeMainSlot()
	if modelFlag := strings.TrimSpace(h.runOpts.Model); modelFlag != "" {
		isAuto := setting.IsAutoModel(modelFlag)
		if mainResolved, rerr := h.modelRouter().Route(context.Background(), llm.RouteRequest{
			Slot:     slot,
			Override: setting.ModelConfig{Model: modelFlag, Strict: true},
			Fallback: h.mainTarget(),
			AllowEnv: true,
		}); rerr != nil {
			log.Logger().Warn("configured --model unavailable", zap.String("model", modelFlag), zap.Error(rerr))
			h.statusMsg = fmt.Sprintf("--model %s unavailable: %v", modelFlag, rerr)
			if isAuto {
				h.activeRoute = setting.AutoRouteName
				h.activeRouteReason = ""
				h.routeState = llm.RouteSessionState{}
				h.provider = nil
				h.currentModel = nil
			}
		} else if mainResolved.Provider != nil && mainResolved.ModelID != "" {
			h.provider = mainResolved.Provider
			h.currentModel = mainResolved.CurrentModelInfo()
			if mainResolved.ThinkingEffort != "" {
				h.thinkingEffort = mainResolved.ThinkingEffort
			}
			if mainResolved.RouteName != "" {
				h.activeRoute = mainResolved.RouteName
				h.activeRouteReason = mainResolved.RouteReason
				h.routeState = llm.RouteSessionState{
					RouteName:       mainResolved.RouteName,
					Active:          mainResolved,
					ActiveTier:      mainResolved.RouteTier,
					ActiveCandidate: mainResolved.RouteCandidate,
				}
			}
		}
	} else if h.isDeskHost() {
		// Desk model is strictly user-scoped (models.desk -> models.fast ->
		// user default provider) so project .san/settings.json or .san/providers.json
		// never override san desk.
		h.resolveDeskInitialModel(store)
	} else if h.settings != nil {
		if cfg := h.settings.Snapshot().ResolveModelConfig(setting.SlotMain); !cfg.IsZero() && !cfg.IsInherit() {
			isAuto := setting.IsAutoModel(cfg.Model)
			if mainResolved, rerr := h.routeSlot(setting.SlotMain); rerr != nil {
				log.Logger().Warn("configured models.main unavailable", zap.Error(rerr))
				h.statusMsg = fmt.Sprintf("models.main unavailable: %v", rerr)
				if isAuto || cfg.Strict {
					if isAuto {
						h.activeRoute = setting.AutoRouteName
					}
					h.activeRouteReason = ""
					h.routeState = llm.RouteSessionState{}
					h.provider = nil
					h.currentModel = nil
				}
			} else if mainResolved.Provider != nil && mainResolved.ModelID != "" {
				h.provider = mainResolved.Provider
				h.currentModel = mainResolved.CurrentModelInfo()
				if mainResolved.ThinkingEffort != "" {
					h.thinkingEffort = mainResolved.ThinkingEffort
				}
				if mainResolved.RouteName != "" {
					h.activeRoute = mainResolved.RouteName
					h.activeRouteReason = mainResolved.RouteReason
					h.routeState = llm.RouteSessionState{
						RouteName:       mainResolved.RouteName,
						Active:          mainResolved,
						ActiveTier:      mainResolved.RouteTier,
						ActiveCandidate: mainResolved.RouteCandidate,
					}
				}
			}
		}
	}
	if h.provider == nil {
		return
	}
	if h.llmConn != nil {
		h.llmConn.SetProvider(h.provider)
		if h.currentModel != nil {
			h.llmConn.SetCurrentModel(h.currentModel)
		}
	}
	if h.currentModel != nil && h.thinkingEffort == "" {
		h.thinkingEffort = llm.ResolveThinkingEffortForModel(h.provider, store, h.currentModel, h.savedThinkingEffort(store, h.currentModel))
	}
}

func (h *Host) buildModelPickerData() ([]overlay.ModelChoice, []overlay.ProviderEntry) {
	byProvider := h.store.CachedModelsByProvider()
	providerMeta := llm.GetProvidersWithStatus(h.store)
	authDisplayName := func(pid llm.ProviderID, auth llm.AuthMethod) string {
		for _, am := range providerMeta[pid] {
			if am.Meta.AuthMethod == auth && am.Meta.DisplayName != "" {
				return am.Meta.DisplayName
			}
		}
		return string(auth)
	}
	var choices []overlay.ModelChoice
	for cacheKey, models := range byProvider {
		pid, authMethod := parseModelCacheKey(h.store, cacheKey)
		if !h.store.IsConnected(pid, authMethod) {
			continue
		}
		pName := llm.ProviderDisplayName(pid)
		if len(h.store.ProviderConnections(pid)) > 1 && authMethod != "" {
			pName = fmt.Sprintf("%s · %s", pName, authDisplayName(pid, authMethod))
		}
		for _, m := range models {
			isCur := h.activeRoute == "" &&
				h.currentModel != nil &&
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
			effort := h.store.ThinkingEffortFor(pid, authMethod, m.ID)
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
		if choices[i].AuthMethod != choices[j].AuthMethod {
			return choices[i].AuthMethod < choices[j].AuthMethod
		}
		if choices[i].Current != choices[j].Current {
			return choices[i].Current
		}
		return choices[i].ModelID < choices[j].ModelID
	})

	var providers []overlay.ProviderEntry
	var vertexHint string
	for pid, methods := range providerMeta {
		entry := overlay.ProviderEntry{
			ID:   string(pid),
			Name: llm.ProviderDisplayName(pid),
		}
		for _, am := range methods {
			disp := am.Meta.DisplayName
			if disp == "" {
				disp = string(am.Meta.AuthMethod)
			}
			hint := am.Meta.Hint
			var envDefaults map[string]string
			var statusDetail string
			if am.Meta.AuthMethod == llm.AuthVertex {
				if vertexHint == "" {
					vertexHint = llm.VertexHint()
				}
				hint = vertexHint
				if len(am.Meta.EnvVars) > 0 {
					if project := llm.ResolveVertexProject(am.Meta.EnvVars[0]); project != "" {
						envDefaults = map[string]string{am.Meta.EnvVars[0]: project}
						if am.Status == llm.StatusAvailable || am.Status == llm.StatusConnected {
							statusDetail = project
						}
					}
				}
			} else if pid == llm.CustomProvider {
				if baseURL := llm.ResolveCustomBaseURL(h.store); baseURL != "" {
					envDefaults = map[string]string{llm.CustomBaseURLEnvVar: baseURL}
					if am.Status == llm.StatusAvailable || am.Status == llm.StatusConnected {
						statusDetail = compactBaseURL(baseURL)
					}
				}
			}
			entry.AuthMethods = append(entry.AuthMethods, overlay.AuthMethodEntry{
				ProviderID:       string(pid),
				AuthMethod:       am.Meta.AuthMethod,
				DisplayName:      disp,
				Status:           am.Status,
				StatusDetail:     statusDetail,
				EnvVars:          am.Meta.EnvVars,
				OptionalEnvVars:  am.Meta.OptionalEnvVars,
				EnvDefaults:      envDefaults,
				Hint:             hint,
				InteractiveLogin: llm.SupportsInteractiveLogin(pid, am.Meta.AuthMethod),
			})
		}
		sort.Slice(entry.AuthMethods, func(i, j int) bool {
			return entry.AuthMethods[i].DisplayName < entry.AuthMethods[j].DisplayName
		})
		providers = append(providers, entry)
	}
	providerOrder := make(map[string]int)
	for i, pid := range llm.ProvidersByOrder() {
		providerOrder[string(pid)] = i
	}
	sort.Slice(providers, func(i, j int) bool {
		ci := providerEntryConnected(providers[i])
		cj := providerEntryConnected(providers[j])
		if ci != cj {
			return ci
		}
		oi, oki := providerOrder[providers[i].ID]
		oj, okj := providerOrder[providers[j].ID]
		if oki != okj {
			return oki
		}
		if oki && oi != oj {
			return oi < oj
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

func sameAutoPool(a, b []setting.AutoModelEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		na, nb := a[i].Normalized(), b[i].Normalized()
		if na.Model != nb.Model || na.Note != nb.Note || !slices.Equal(na.Efforts, nb.Efforts) {
			return false
		}
	}
	return true
}

func sameModelConfig(a, b setting.ModelConfig) bool {
	return strings.EqualFold(strings.TrimSpace(a.Model), strings.TrimSpace(b.Model)) &&
		strings.EqualFold(strings.TrimSpace(a.Effort), strings.TrimSpace(b.Effort)) &&
		a.Strict == b.Strict
}

func directSlotConfig(snap *setting.Data, slot setting.ModelSlot) setting.ModelConfig {
	if snap == nil {
		return setting.ModelConfig{}
	}
	if snap.Models != nil {
		if cfg, ok := snap.Models[slot]; ok && !cfg.IsZero() {
			return cfg
		}
	}
	switch slot {
	case setting.SlotMain:
		if m := strings.TrimSpace(snap.Model); m != "" {
			return setting.ModelConfig{Model: m}
		}
	case setting.SlotSubagent:
		if m := strings.TrimSpace(snap.SubagentModel); m != "" {
			return setting.ModelConfig{Model: m}
		}
	case setting.SlotAutopilot:
		if m := strings.TrimSpace(snap.AutoPilot.Model); m != "" || strings.TrimSpace(snap.AutoPilot.ThinkingEffort) != "" {
			return setting.ModelConfig{Model: m, Effort: strings.TrimSpace(snap.AutoPilot.ThinkingEffort)}
		}
	}
	return setting.ModelConfig{}
}

func effectiveSlotMap(snap *setting.Data) map[setting.ModelSlot]setting.ModelConfig {
	if snap == nil {
		return nil
	}
	slots := maps.Clone(snap.Models)
	for _, slot := range []setting.ModelSlot{setting.SlotMain, setting.SlotSubagent, setting.SlotAutopilot} {
		if cfg := directSlotConfig(snap, slot); !cfg.IsZero() {
			if slots == nil {
				slots = make(map[setting.ModelSlot]setting.ModelConfig)
			}
			if slots[slot].IsZero() {
				slots[slot] = cfg
			}
		}
	}
	return slots
}

func (h *Host) buildAutoPoolConfig() overlay.AutoPoolConfig {
	var cfg overlay.AutoPoolConfig
	if h.settings != nil {
		snap := h.settings.Snapshot()
		cfg.Entries = snap.Auto
		cfg.MainSlotAuto = setting.IsAutoModel(snap.ResolveModelConfig(h.activeMainSlot()).Model)
		cfg.SubagentAuto = setting.IsAutoModel(snap.ResolveModelConfig(setting.SlotSubagent).Model)
		cfg.Slots = effectiveSlotMap(snap)
		cfg.AutoInstructionCustom = strings.TrimSpace(snap.AutoInstruction)
		if inst, src := setting.ResolveAutoInstruction(h.cwd, snap.AutoInstruction); inst != "" {
			cfg.AutoInstruction = inst
			cfg.AutoInstructionSource = src
		} else {
			cfg.AutoInstruction = llm.DefaultAutoRoutingInstruction
		}
		cfg.ImageModels = llm.AvailableImageModels(h.store, snap)
		if defImg, ok := llm.DefaultImageModel(h.store, snap); ok {
			cfg.DefaultImageModel = defImg.Name
		}
	} else {
		cfg.AutoInstruction = llm.DefaultAutoRoutingInstruction
		cfg.ImageModels = llm.AvailableImageModels(h.store, nil)
		if defImg, ok := llm.DefaultImageModel(h.store, nil); ok {
			cfg.DefaultImageModel = defImg.Name
		}
	}
	cfg.DeskMode = h.isDeskHost()
	cfg.MainActive = setting.IsAutoModel(h.activeRoute)
	cfg.RoutingStats = h.autoFast.stats.summary()
	var curName string
	if h.currentModel != nil {
		curName = h.currentModel.ModelID
		if h.store != nil {
			if disp := h.store.CachedModelDisplayName(h.currentModel.ModelID); disp != "" {
				curName = disp
			}
		}
	}
	eff := h.effectiveThinkingEffort()
	if cfg.MainActive && h.currentModel != nil {
		cfg.ActiveModel = curName
	}
	switch {
	case cfg.MainActive:
		cfg.MainLabel = "auto"
	case curName != "":
		cfg.MainLabel = curName
		if eff != "" {
			cfg.MainLabel += " (" + eff + ")"
		}
	}
	return cfg
}

func (h *Host) hasConfiguredAutoFast() bool {
	if h.isDeskHost() {
		cfg := setting.UserModelSlot(setting.SlotFast)
		return !cfg.IsZero() && !cfg.IsInherit() && !setting.IsAutoModel(cfg.Model)
	}
	return h.modelRouter().HasAutoRouter()
}

func (h *Host) activeMainSlotIsAuto() bool {
	if h.isDeskHost() {
		return setting.IsAutoModel(setting.UserModelSlot(setting.SlotDesk).Model)
	}
	return h.settings != nil && setting.IsAutoModel(h.settings.Snapshot().ResolveModelConfig(setting.SlotMain).Model)
}

func (h *Host) reloadSettingsLive() {
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
}

func (h *Host) openModelPicker() {
	h.openModelPickerAt(false)
}

func (h *Host) openModelPickerAuto() {
	h.openModelPickerAt(true)
}

func (h *Host) openModelPickerAt(autoTab bool) {
	if h.store == nil {
		h.addAnnotation(chat.AnnotationWarning, "Model store unavailable.")
		return
	}
	choices, providers := h.buildModelPickerData()
	if len(choices) == 0 && len(providers) == 0 {
		h.addAnnotation(chat.AnnotationWarning, "No providers available.")
		return
	}

	var picker *overlay.ModelPicker
	router := h.modelRouter()
	reloadPicker := func(status string, isErr bool) {
		h.engine.Update(func() {
			if !isErr {
				h.agentReloadPending = true
				if setting.IsAutoModel(h.activeRoute) && h.provider == nil {
					_ = h.activateAutoMain()
				}
				h.syncEffectiveThinkingEffort()
				if h.reminders != nil {
					h.reminders.RequeueSystemReminders()
				}
			}
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetAutoConfig(h.buildAutoPoolConfig())
			picker.SetStatus(status, isErr)
			h.syncVoiceCapability()
			h.refreshStatus()
			h.engine.RequestRender()
		})
	}

	connectAndFetch := func(providerID string, auth llm.AuthMethod, secrets map[string]string) {
		go func() {
			pid := llm.ProviderID(providerID)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			prov, models, err := h.connectProvider(ctx, pid, auth, secrets)
			if err != nil {
				reloadPicker(err.Error(), true)
				return
			}
			_ = h.store.Connect(pid, auth)
			_ = h.store.CacheModels(pid, auth, models)
			_, _ = llm.RefreshImageModelsForProvider(ctx, pid, auth)
			router.Reset()
			h.engine.Update(func() {
				if h.currentModel != nil && h.currentModel.Provider == pid &&
					(h.currentModel.AuthMethod == "" || h.currentModel.AuthMethod == auth) {
					h.provider = prov
					if h.llmConn != nil {
						h.llmConn.SetProvider(prov)
					}
				}
			})
			reloadPicker(fmt.Sprintf("✓ Connected %s (%d models)", llm.ProviderDisplayName(pid), len(models)), false)
		}()
	}

	picker = overlay.NewModelPicker(choices, providers, overlay.ModelPickerCallbacks{
		OnPickModel: func(picked overlay.ModelChoice) {
			h.dismissOverlay()
			if !h.isDeskHost() && h.settings != nil &&
				!h.settings.Snapshot().ResolveModelConfig(setting.SlotMain).IsZero() {
				if err := setting.UpdateModelSlotAt(setting.SlotMain, setting.ModelConfig{}, setting.ScopeUser); err == nil {
					h.reloadSettingsLive()
				}
			}
			h.switchModel(picked)
		},
		OnActivateAuto: func() {
			if err := h.activateAutoMain(); err != nil {
				picker.SetStatus(fmt.Sprintf("Failed to activate Auto: %v", err), true)
				return
			}
			saveErr := setting.UpdateModelSlotAt(h.activeMainSlot(), setting.ModelConfig{Model: setting.AutoRouteName}, setting.ScopeUser)
			if saveErr == nil {
				h.reloadSettingsLive()
			}
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetAutoConfig(h.buildAutoPoolConfig())
			if saveErr != nil {
				picker.SetStatus(fmt.Sprintf("Auto active for session (saving failed: %v)", saveErr), true)
			} else {
				picker.SetStatus("✓ Auto enabled", false)
			}
		},
		OnDeactivateAuto: func() {
			saveErr := h.deactivateAutoMain()
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			autoCfg := h.buildAutoPoolConfig()
			picker.SetAutoConfig(autoCfg)
			switch {
			case saveErr != nil:
				picker.SetStatus(fmt.Sprintf("Auto disabled for session (saving failed: %v)", saveErr), true)
			case autoCfg.MainSlotAuto:
				picker.SetStatus("Auto disabled for session (project settings still pin Auto)", true)
			case h.currentModel != nil && h.currentModel.ModelID != "":
				picker.SetStatus("✓ Auto disabled · pinned to "+h.physicalModelDisplayName(), false)
			default:
				picker.SetStatus("✓ Auto disabled", false)
			}
		},
		OnUpdateAutoPool: func(entries []setting.AutoModelEntry) {
			if err := setting.UpdateAutoPoolAt(entries, setting.ScopeUser); err != nil {
				picker.SetAutoConfig(h.buildAutoPoolConfig())
				picker.SetStatus(fmt.Sprintf("Failed to save Auto pool: %v", err), true)
				return
			}
			h.reloadSettingsLive()
			h.routeState = llm.RouteSessionState{}
			var effectivePool []setting.AutoModelEntry
			shadowed := false
			if h.settings != nil {
				effectivePool = h.settings.Snapshot().Auto
				shadowed = !sameAutoPool(effectivePool, entries)
			} else {
				effectivePool = entries
			}
			if setting.IsAutoModel(h.activeRoute) {
				if len(effectivePool) > 0 {
					if err := h.activateAutoMain(); err != nil {
						h.activeRouteReason = ""
						h.autoAnnounced = false
					}
				} else {
					h.activeRoute = ""
					h.activeRouteReason = ""
					h.autoAnnounced = false
					h.lastDisplayedModel = ""
					if h.runtime != nil {
						h.runtime.SetRoute(nil)
					}
					h.syncVoiceCapability()
					h.syncDeskState()
					h.refreshStatus()
				}
			} else if h.settings != nil && setting.IsAutoModel(h.settings.Snapshot().ResolveModelConfig(h.activeMainSlot()).Model) && len(effectivePool) > 0 {
				h.applyMainSlotLive()
			}
			h.reconfigureAgentTool()
			if h.settings != nil {
				snap := h.settings.Snapshot()
				for _, s := range []setting.ModelSlot{setting.SlotAutopilot, setting.SlotAutopilotJudge, setting.SlotAutopilotSteer} {
					if setting.IsAutoModel(snap.ResolveModelConfig(s).Model) {
						h.rebuildAutopilotJudge()
						break
					}
				}
				for _, s := range []setting.ModelSlot{setting.SlotCompaction, setting.SlotReflect, setting.SlotReflectRecall, setting.SlotReflectSkill} {
					if setting.IsAutoModel(snap.ResolveModelConfig(s).Model) {
						h.agentReloadPending = true
						break
					}
				}
			}
			if h.reminders != nil {
				h.reminders.RequeueSystemReminders()
			}
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetAutoConfig(h.buildAutoPoolConfig())
			switch {
			case shadowed:
				picker.SetStatus("Saved Auto pool to user settings (overridden by project settings)", true)
			case len(entries) == 0:
				picker.SetStatus("Auto pool cleared", false)
			case len(entries) == 1:
				picker.SetStatus("✓ Saved (1 model)", false)
			default:
				picker.SetStatus(fmt.Sprintf("✓ Saved (%d models)", len(entries)), false)
			}
		},
		OnUpdateAutoInstruction: func(instruction string) {
			if err := setting.UpdateAutoInstructionAt(instruction, setting.ScopeUser); err != nil {
				picker.SetAutoConfig(h.buildAutoPoolConfig())
				picker.SetStatus(fmt.Sprintf("Failed to save instruction: %v", err), true)
				return
			}
			h.reloadSettingsLive()
			router.Reset()
			if h.reminders != nil {
				h.reminders.RequeueSystemReminders()
			}
			autoCfg := h.buildAutoPoolConfig()
			picker.SetAutoConfig(autoCfg)
			switch {
			case autoCfg.AutoInstructionSource != "" && autoCfg.AutoInstructionSource != "settings.json":
				picker.SetStatus(fmt.Sprintf("Saved to settings.json (overridden by %s)", autoCfg.AutoInstructionSource), true)
			case strings.TrimSpace(instruction) == "":
				picker.SetStatus("✓ Reset Switch rule to default", false)
			default:
				picker.SetStatus("✓ Updated Switch rule", false)
			}
		},
		OnUpdateModelSlot: func(slot setting.ModelSlot, cfg setting.ModelConfig) {
			if err := setting.UpdateModelSlotAt(slot, cfg, setting.ScopeUser); err != nil {
				picker.SetAutoConfig(h.buildAutoPoolConfig())
				picker.SetStatus(fmt.Sprintf("Failed to update %s: %v", slot, err), true)
				return
			}
			h.reloadSettingsLive()
			shadowed := false
			if h.settings != nil {
				actual := directSlotConfig(h.settings.Snapshot(), slot)
				shadowed = !sameModelConfig(actual, cfg)
			}
			switch slot {
			case setting.SlotMain:
				if !h.isDeskHost() && (!setting.IsAutoModel(cfg.Model) || (h.modelRouter().HasAutoPool() && h.modelRouter().HasAutoRouter())) {
					h.applyMainSlotLive()
				}
			case setting.SlotDesk:
				if h.isDeskHost() && (!setting.IsAutoModel(cfg.Model) || (h.modelRouter().HasAutoPool() && h.hasConfiguredAutoFast())) {
					h.applyMainSlotLive()
				}
			case setting.SlotFast:
				h.routeState = llm.RouteSessionState{}
				hasFast := h.hasConfiguredAutoFast()
				hasPool := h.modelRouter().HasAutoPool()
				if setting.IsAutoModel(h.activeRoute) {
					if hasPool && hasFast {
						_ = h.activateAutoMain()
					} else {
						h.activeRoute = ""
						h.activeRouteReason = ""
						h.autoAnnounced = false
						h.lastDisplayedModel = ""
						if h.runtime != nil {
							h.runtime.SetRoute(nil)
						}
						h.syncDeskState()
						h.refreshStatus()
					}
				} else if hasPool && hasFast && h.activeMainSlotIsAuto() {
					h.applyMainSlotLive()
				}
				h.syncVoiceCapability()
			case setting.SlotSubagent:
				h.reconfigureAgentTool()
				if h.reminders != nil {
					h.reminders.RequeueSystemReminders()
				}
			case setting.SlotAutopilot, setting.SlotAutopilotJudge, setting.SlotAutopilotSteer:
				h.rebuildAutopilotJudge()
			case setting.SlotCompaction, setting.SlotReflect, setting.SlotReflectRecall, setting.SlotReflectSkill, setting.SlotImage:
				h.agentReloadPending = true
			}
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetAutoConfig(h.buildAutoPoolConfig())
			switch {
			case shadowed:
				picker.SetStatus(fmt.Sprintf("Saved %s to user settings (overridden by project settings)", slot), true)
			case cfg.IsZero() && slot == setting.SlotFast:
				picker.SetStatus("Cleared Fast model (required for Auto mode)", false)
			case cfg.IsZero() && slot == setting.SlotImage:
				picker.SetStatus("✓ image → auto", false)
			case cfg.IsZero():
				picker.SetStatus(fmt.Sprintf("✓ %s → inherit", slot), false)
			case cfg.IsInherit():
				picker.SetStatus(fmt.Sprintf("✓ %s → follow Main", slot), false)
			case setting.IsAutoModel(cfg.Model) && (!h.modelRouter().HasAutoPool() || !h.modelRouter().HasAutoRouter()):
				picker.SetStatus(fmt.Sprintf("Enabled Auto for %s — configure Fast & Reasoning models in the Auto tab", slot), false)
			case setting.IsAutoModel(cfg.Model):
				picker.SetStatus(fmt.Sprintf("✓ %s → Auto", slot), false)
			default:
				target := cfg.Model
				if cfg.Effort != "" {
					target += " (" + cfg.Effort + ")"
				}
				if cfg.Strict {
					target += " · strict"
				}
				picker.SetStatus(fmt.Sprintf("✓ %s → %s", slot, target), false)
			}
		},
		OnChangeChoiceEffort: func(choice overlay.ModelChoice, effort string) {
			pid := llm.ProviderID(choice.ProviderID)
			auth := llm.AuthMethod(choice.AuthMethod)
			if !h.isDeskHost() {
				if pid != "" {
					_ = h.store.SetThinkingEffortFor(pid, auth, choice.ModelID, effort)
				} else {
					_ = h.store.SetThinkingEffort(choice.ModelID, effort)
				}
			}
			if h.currentModel != nil && h.currentModel.ModelID == choice.ModelID &&
				(pid == "" || h.currentModel.Provider == pid) &&
				(auth == "" || h.currentModel.AuthMethod == "" || h.currentModel.AuthMethod == auth) {
				h.applyThinkingEffort(effort, true)
				if h.isDeskHost() {
					h.persistThinkingEffort(effort)
				}
				picker.SetAutoConfig(h.buildAutoPoolConfig())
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
						_ = launcher.OpenURL(prompt.URL)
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
				_ = h.store.Disconnect(pid, auth)
				_ = h.store.RemoveCachedModels(pid, auth)
				llm.RemoveCachedImageModels(pid, auth)
				router.Reset()
				h.engine.Update(func() {
					h.agentReloadPending = true
					if h.routeState.Active.ProviderID == pid && (h.routeState.Active.AuthMethod == "" || h.routeState.Active.AuthMethod == auth) {
						h.routeState = llm.RouteSessionState{}
						h.activeRouteReason = ""
						h.autoAnnounced = false
					}
					if h.currentModel != nil && h.currentModel.Provider == pid && (h.currentModel.AuthMethod == "" || h.currentModel.AuthMethod == auth) {
						h.provider = nil
						h.currentModel = nil
						if h.llmConn != nil {
							h.llmConn.SetProvider(nil)
							h.llmConn.SetCurrentModel(nil)
						}
						h.reconfigureAgentTool()
					}
					if setting.IsAutoModel(h.activeRoute) && h.provider == nil {
						_ = h.activateAutoMain()
					}
					if h.reminders != nil {
						h.reminders.RequeueSystemReminders()
					}
					c, p := h.buildModelPickerData()
					picker.Reload(c, p)
					picker.SetAutoConfig(h.buildAutoPoolConfig())
					picker.SetStatus(fmt.Sprintf("Disconnected %s", llm.ProviderDisplayName(pid)), false)
					h.syncVoiceCapability()
					h.refreshStatus()
					h.engine.RequestRender()
				})
			}()
		},
		OnCancel: h.dismissOverlay,
	})
	picker.SetAutoConfig(h.buildAutoPoolConfig())
	if autoTab {
		picker.OpenAutoTab()
	}
	picker.SetMaxHeightPct(96)

	h.showCardOverlaySized(picker, 98, 220, 96)
}

func (h *Host) resolveDeskDefaultConfig(store *llm.Store) (setting.ModelSlot, setting.ModelConfig) {
	if cfg := setting.UserModelSlot(setting.SlotDesk); !cfg.IsZero() && !cfg.IsInherit() {
		return setting.SlotDesk, cfg
	}
	if fastCfg := setting.UserModelSlot(setting.SlotFast); !fastCfg.IsZero() && !fastCfg.IsInherit() && !setting.IsAutoModel(fastCfg.Model) {
		return setting.SlotFast, fastCfg
	}
	if store != nil {
		if udef := store.UserDefaultModel(); udef != nil && udef.ModelID != "" && udef.Provider != "" {
			auth := udef.AuthMethod
			if auth == "" {
				auth = store.ConnectionAuthMethod(udef.Provider)
			}
			return setting.SlotDesk, setting.ModelConfig{Model: llm.FormatModelRef(udef.Provider, auth, udef.ModelID)}
		}
	}
	return setting.SlotDesk, setting.ModelConfig{}
}

func (h *Host) resolveDeskInitialModel(store *llm.Store) {
	resolveSlot, cfg := h.resolveDeskDefaultConfig(store)
	if !cfg.IsZero() && !cfg.IsInherit() {
		isAuto := setting.IsAutoModel(cfg.Model)
		if mainResolved, rerr := h.routeSlot(resolveSlot, cfg); rerr != nil {
			log.Logger().Warn("configured desk model unavailable", zap.String("slot", string(resolveSlot)), zap.Error(rerr))
			h.statusMsg = fmt.Sprintf("models.%s unavailable: %v", resolveSlot, rerr)
			if isAuto || cfg.Strict {
				if isAuto {
					h.activeRoute = setting.AutoRouteName
				}
				h.activeRouteReason = ""
				h.routeState = llm.RouteSessionState{}
				h.provider = nil
				h.currentModel = nil
				return
			}
		} else if mainResolved.Provider != nil && mainResolved.ModelID != "" {
			h.provider = mainResolved.Provider
			h.currentModel = mainResolved.CurrentModelInfo()
			if mainResolved.ThinkingEffort != "" {
				h.thinkingEffort = mainResolved.ThinkingEffort
			}
			if mainResolved.RouteName != "" {
				h.activeRoute = mainResolved.RouteName
				h.activeRouteReason = mainResolved.RouteReason
				h.routeState = llm.RouteSessionState{
					RouteName:       mainResolved.RouteName,
					Active:          mainResolved,
					ActiveTier:      mainResolved.RouteTier,
					ActiveCandidate: mainResolved.RouteCandidate,
				}
			}
			return
		}
	}
	// Last resort when no user-level desk/fast/default model exists: open the
	// first connected provider without honoring a project-local model override.
	if store == nil {
		return
	}
	conns := store.Connections()
	for _, key := range slices.Sorted(maps.Keys(conns)) {
		conn := conns[key]
		pid, auth := parseModelCacheKey(store, key)
		if conn.AuthMethod != "" {
			auth = conn.AuthMethod
		}
		prov, err := llm.GetProvider(context.Background(), pid, auth)
		if err != nil {
			continue
		}
		modelID := setting.DefaultModel(string(pid), string(auth))
		if modelID == "" {
			if cached, ok := store.CachedModels(pid, auth); ok && len(cached) > 0 {
				modelID = cached[0].ID
			}
		}
		h.provider = prov
		if modelID != "" {
			h.currentModel = &llm.CurrentModelInfo{
				Provider:   pid,
				AuthMethod: auth,
				ModelID:    modelID,
			}
		}
		return
	}
}

func (h *Host) applyMainSlotLive() {
	if h.settings == nil {
		return
	}
	if h.isDeskHost() {
		resolveSlot, cfg := h.resolveDeskDefaultConfig(h.store)
		if cfg.IsZero() || cfg.IsInherit() {
			if h.activeRoute != "" {
				h.activeRoute = ""
				h.activeRouteReason = ""
				h.autoAnnounced = false
				h.lastDisplayedModel = ""
				h.routeState = llm.RouteSessionState{}
				if h.runtime != nil {
					h.runtime.SetRoute(nil)
				}
				h.syncVoiceCapability()
				h.syncDeskState()
				h.refreshStatus()
				h.redraw()
			}
			return
		}
		if setting.IsAutoModel(cfg.Model) {
			if err := h.activateAutoMain(); err != nil {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to activate Auto: %v", err))
			}
			return
		}
		resolved, err := h.routeSlot(resolveSlot, cfg)
		if err != nil || resolved.Provider == nil || resolved.ModelID == "" {
			return
		}
		h.applyResolvedMainLive(resolved)
		return
	}
	cfg := h.settings.Snapshot().ResolveModelConfig(setting.SlotMain)
	if cfg.IsZero() || cfg.IsInherit() {
		if h.activeRoute != "" {
			h.activeRoute = ""
			h.activeRouteReason = ""
			h.autoAnnounced = false
			h.lastDisplayedModel = ""
			h.routeState = llm.RouteSessionState{}
			if h.runtime != nil {
				h.runtime.SetRoute(nil)
			}
			h.syncVoiceCapability()
			h.syncDeskState()
			h.refreshStatus()
			h.redraw()
		}
		return
	}
	if setting.IsAutoModel(cfg.Model) {
		if err := h.activateAutoMain(); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to activate Auto: %v", err))
		}
		return
	}
	resolved, err := h.routeSlot(setting.SlotMain)
	if err != nil || resolved.Provider == nil || resolved.ModelID == "" {
		return
	}
	h.applyResolvedMainLive(resolved)
}

func (h *Host) applyResolvedMainLive(resolved llm.ResolvedModel) {
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		if err := h.runtime.Stop(context.Background()); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to stop active runtime: %v", err))
			return
		}
	}
	h.activeRoute = ""
	h.activeRouteReason = ""
	h.autoAnnounced = false
	h.lastDisplayedModel = ""
	h.routeState = llm.RouteSessionState{}
	h.provider = resolved.Provider
	h.currentModel = resolved.CurrentModelInfo()
	if resolved.ThinkingEffort != "" {
		h.thinkingEffort = resolved.ThinkingEffort
	}
	if h.llmConn != nil {
		h.llmConn.SetProvider(h.provider)
		h.llmConn.SetCurrentModel(h.currentModel)
	}
	if h.hooks != nil && h.currentModel != nil {
		apphook.Bind(h.hooks, h.provider, h.session, h.currentModel.ModelID, h.modelRouter())
	}
	h.unlockToolExposure()
	h.rebuildAutopilotJudge()
	h.reconfigureAgentTool()
	h.syncSubscriptionUsage(false)
	h.syncVoiceCapability()
	h.refreshStatus()
	h.syncDeskState()
	h.redraw()
}

func (h *Host) activateAutoMain() error {
	resolved, err := h.modelRouter().Route(context.Background(), llm.RouteRequest{
		Slot:     h.activeMainSlot(),
		Override: setting.ModelConfig{Model: setting.AutoRouteName, Strict: true},
		Fallback: h.mainTarget(),
	})
	if err != nil {
		return err
	}
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		if err := h.runtime.Stop(context.Background()); err != nil {
			return fmt.Errorf("failed to stop active runtime: %w", err)
		}
	}
	h.activeRoute = setting.AutoRouteName
	if h.shouldPollGit() {
		h.pollGitBarAsync()
	}
	h.activeRouteReason = resolved.RouteReason
	h.autoAnnounced = false
	h.lastDisplayedModel = ""
	h.routeState = llm.RouteSessionState{
		RouteName:       setting.AutoRouteName,
		Active:          resolved,
		ActiveTier:      resolved.RouteTier,
		ActiveCandidate: resolved.RouteCandidate,
	}
	h.provider = resolved.Provider
	h.currentModel = resolved.CurrentModelInfo()
	h.thinkingEffort = resolved.ThinkingEffort
	if h.llmConn != nil {
		h.llmConn.SetProvider(h.provider)
		h.llmConn.SetCurrentModel(h.currentModel)
	}
	if h.hooks != nil && h.currentModel != nil {
		apphook.Bind(h.hooks, h.provider, h.session, h.currentModel.ModelID, h.modelRouter())
	}
	h.unlockToolExposure()
	h.rebuildAutopilotJudge()
	h.reconfigureAgentTool()
	h.syncSubscriptionUsage(false)
	h.syncVoiceCapability()
	h.refreshStatus()
	h.syncDeskState()
	h.redraw()
	return nil
}

func (h *Host) deactivateAutoMain() error {
	slot := h.activeMainSlot()
	saveErr := setting.UpdateModelSlotAt(slot, setting.ModelConfig{}, setting.ScopeUser)
	if saveErr == nil {
		h.reloadSettingsLive()
	}
	h.activeRoute = ""
	h.activeRouteReason = ""
	h.autoAnnounced = false
	h.lastDisplayedModel = ""
	h.routeState = llm.RouteSessionState{}
	// Restore the user's saved pinned model if available; in Desk mode prefer
	// the user's default reasoning model over falling back to models.fast.
	if h.store != nil {
		var target *llm.CurrentModelInfo
		if h.isDeskHost() {
			target = h.store.UserDefaultModel()
		} else {
			target = h.store.CurrentModel()
		}
		if target != nil && target.Provider != "" && target.ModelID != "" {
			auth := target.AuthMethod
			if auth == "" {
				auth = h.store.ConnectionAuthMethod(target.Provider)
			}
			if prov, err := llm.GetProvider(context.Background(), target.Provider, auth); err == nil {
				h.applyResolvedMainLive(llm.ResolvedModel{
					Provider:       prov,
					ProviderID:     target.Provider,
					AuthMethod:     auth,
					ModelID:        target.ModelID,
					ThinkingEffort: h.savedThinkingEffort(h.store, target),
				})
				return saveErr
			}
		}
	}
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		_ = h.runtime.Stop(context.Background())
	}
	h.rebuildAutopilotJudge()
	h.reconfigureAgentTool()
	h.syncVoiceCapability()
	h.refreshStatus()
	h.syncDeskState()
	h.redraw()
	return saveErr
}

func (h *Host) switchModel(picked overlay.ModelChoice) {
	if err := h.switchModelErr(picked); err != nil {
		h.addAnnotation(chat.AnnotationError, err.Error())
	}
}

func (h *Host) switchModelErr(picked overlay.ModelChoice) error {
	pid, auth := parseModelCacheKey(h.store, picked.ProviderID)
	if picked.AuthMethod != "" {
		auth = llm.AuthMethod(picked.AuthMethod)
	}
	if auth == "" && h.store != nil {
		auth = h.store.ConnectionAuthMethod(pid)
	}

	prov, err := llm.GetProvider(context.Background(), pid, auth)
	if err != nil {
		return fmt.Errorf("Failed to switch to %s (%s): %w", picked.ModelID, llm.ProviderDisplayName(pid), err)
	}

	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		if err := h.runtime.Stop(context.Background()); err != nil {
			return fmt.Errorf("Failed to stop active runtime: %w", err)
		}
	}

	if h.isDeskHost() {
		// Desk keeps its own user-scoped models.desk slot so switching Desk's
		// model never overwrites project or global coding-session models.
		ref := llm.FormatModelRef(pid, auth, picked.ModelID)
		effort := picked.Effort
		if err := setting.UpdateModelSlotAt(setting.SlotDesk, setting.ModelConfig{Model: ref, Effort: effort}, setting.ScopeUser); err != nil {
			return fmt.Errorf("Failed to save Desk model: %w", err)
		}
		h.reloadSettingsLive()
	} else {
		if err := h.store.SetCurrentModel(picked.ModelID, pid, auth); err != nil {
			return fmt.Errorf("Failed to save model: %w", err)
		}
	}

	h.activeRoute = ""
	h.activeRouteReason = ""
	h.autoAnnounced = false
	h.lastDisplayedModel = ""
	h.routeState = llm.RouteSessionState{}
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
	h.thinkingEffort = llm.ResolveThinkingEffortForModel(h.provider, h.store, h.currentModel, h.savedThinkingEffort(h.store, h.currentModel))
	if h.hooks != nil {
		apphook.Bind(h.hooks, h.provider, h.session, h.currentModel.ModelID, h.modelRouter())
	}
	h.unlockToolExposure()
	h.rebuildAutopilotJudge()
	h.reconfigureAgentTool()
	h.syncSubscriptionUsage(false)
	h.syncVoiceCapability()
	h.refreshStatus()
	h.syncDeskState()
	h.redraw()
	return nil
}

func compactBaseURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	runes := []rune(s)
	if len(runes) > 28 {
		return string(runes[:27]) + "…"
	}
	return s
}

func (h *Host) connectProvider(ctx context.Context, pid llm.ProviderID, auth llm.AuthMethod, secrets map[string]string) (llm.Provider, []llm.ModelInfo, error) {
	var rollback func()
	if pid == llm.CustomProvider && secrets != nil {
		baseURL, err := llm.ValidateCustomBaseURL(secrets[llm.CustomBaseURLEnvVar])
		if err != nil {
			return nil, nil, err
		}
		prevCustom := h.store.CustomProvider()
		var prevKey string
		if sec := secret.Default(); sec != nil {
			prevKey = sec.Get(llm.CustomAPIKeyEnvVar)
		}
		rollback = func() {
			if prevCustom != nil {
				_ = h.store.SetCustomProvider(*prevCustom)
			} else {
				_ = h.store.ClearCustomProvider()
			}
			if sec := secret.Default(); sec != nil {
				if prevKey != "" {
					_ = sec.Set(llm.CustomAPIKeyEnvVar, prevKey)
				} else {
					_ = sec.Delete(llm.CustomAPIKeyEnvVar)
				}
			}
		}
		if err := h.store.SetCustomProvider(llm.CustomProviderConfig{
			ID:      string(llm.CustomProvider),
			BaseURL: baseURL,
		}); err != nil {
			return nil, nil, fmt.Errorf("Save custom base URL failed: %v", err)
		}
		if sec := secret.Default(); sec != nil {
			if key := strings.TrimSpace(secrets[llm.CustomAPIKeyEnvVar]); key != "" {
				if err := sec.Set(llm.CustomAPIKeyEnvVar, key); err != nil {
					rollback()
					return nil, nil, fmt.Errorf("Save %s failed: %v", llm.CustomAPIKeyEnvVar, err)
				}
			} else if prevKey != "" {
				if err := sec.Delete(llm.CustomAPIKeyEnvVar); err != nil {
					rollback()
					return nil, nil, fmt.Errorf("Clear %s failed: %v", llm.CustomAPIKeyEnvVar, err)
				}
			}
		}
	} else {
		for k, v := range secrets {
			if err := secret.Default().Set(k, v); err != nil {
				return nil, nil, fmt.Errorf("Save %s failed: %v", k, err)
			}
		}
	}

	prov, err := llm.GetProvider(ctx, pid, auth)
	if err != nil {
		if rollback != nil {
			rollback()
		}
		return nil, nil, fmt.Errorf("Connect failed: %v", err)
	}
	models, err := prov.ListModels(ctx)
	if err != nil {
		if rollback != nil {
			rollback()
		}
		return nil, nil, fmt.Errorf("List models failed: %v", err)
	}
	return prov, models, nil
}
