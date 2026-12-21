package tui

import (
	"context"
	"fmt"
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
	if modelFlag := strings.TrimSpace(h.runOpts.Model); modelFlag != "" {
		isRoute := h.modelRouter().HasRoute(modelFlag)
		if mainResolved, rerr := h.routeSlot(setting.SlotMain, setting.ModelConfig{Model: modelFlag, Strict: true}); rerr != nil {
			log.Logger().Warn("configured --model unavailable", zap.String("model", modelFlag), zap.Error(rerr))
			h.statusMsg = fmt.Sprintf("--model %s unavailable: %v", modelFlag, rerr)
			if isRoute {
				h.activeRoute = modelFlag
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
					RouteKind:       mainResolved.RouteKind,
					Active:          mainResolved,
					ActiveTier:      mainResolved.RouteTier,
					ActiveCandidate: mainResolved.RouteCandidate,
				}
			}
		}
	} else if h.settings != nil {
		if cfg := h.settings.Snapshot().ResolveModelConfig(setting.SlotMain); !cfg.IsZero() && !cfg.IsInherit() {
			isRoute := h.modelRouter().HasRoute(cfg.Model)
			if mainResolved, rerr := h.routeSlot(setting.SlotMain); rerr != nil {
				log.Logger().Warn("configured models.main unavailable", zap.Error(rerr))
				h.statusMsg = fmt.Sprintf("models.main unavailable: %v", rerr)
				if isRoute || cfg.Strict {
					if isRoute {
						h.activeRoute = strings.TrimSpace(cfg.Model)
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
						RouteName:  mainResolved.RouteName,
						Active:     mainResolved,
						ActiveTier: mainResolved.RouteTier,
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
	if h.settings != nil {
		snap := h.settings.Snapshot()
		routes := snap.Routes
		if len(routes) > 0 {
			names := make([]string, 0, len(routes))
			for name := range routes {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				rc := routes[name]
				desc := strings.TrimSpace(rc.Description)
				if desc == "" {
					parts := []string{"sticky=" + string(rc.EffectiveSticky())}
					if rc.LocalOnly {
						parts = append(parts, "local-only")
					}
					if rc.Default.Model != "" {
						parts = append(parts, "default "+rc.Default.Model)
					}
					desc = strings.Join(parts, " · ")
				}
				choices = append(choices, overlay.ModelChoice{
					ProviderID:   "__route__",
					ProviderName: "Custom Routes",
					ModelID:      name,
					Display:      name,
					Description:  desc,
					IsRoute:      true,
					Current:      h.activeRoute == name,
				})
			}
		}
	}
	sort.Slice(choices, func(i, j int) bool {
		if choices[i].IsRoute != choices[j].IsRoute {
			return choices[i].IsRoute
		}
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
		if na.Model != nb.Model || !slices.Equal(na.Efforts, nb.Efforts) {
			return false
		}
	}
	return true
}

func (h *Host) buildAutoPoolConfig() overlay.AutoPoolConfig {
	var cfg overlay.AutoPoolConfig
	if h.settings != nil {
		snap := h.settings.Snapshot()
		cfg.Entries = snap.Auto
		_, cfg.CustomAutoRoute = snap.Routes[setting.AutoRouteName]
		cfg.MainSlotAuto = strings.EqualFold(strings.TrimSpace(snap.ResolveModelConfig(setting.SlotMain).Model), setting.AutoRouteName)
		cfg.SubagentAuto = strings.EqualFold(strings.TrimSpace(snap.ResolveModelConfig(setting.SlotSubagent).Model), setting.AutoRouteName)
	}
	cfg.MainActive = strings.EqualFold(h.activeRoute, setting.AutoRouteName) && !cfg.CustomAutoRoute
	if cfg.MainActive && h.currentModel != nil {
		cfg.ActiveModel = h.currentModel.ModelID
		if h.store != nil {
			if disp := h.store.CachedModelDisplayName(h.currentModel.ModelID); disp != "" {
				cfg.ActiveModel = disp
			}
		}
		cfg.ActiveEffort = h.effectiveThinkingEffort()
		cfg.ActiveReason = h.activeRouteReason
	}
	return cfg
}

func (h *Host) reloadSettingsLive() {
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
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
	router := h.modelRouter()
	reloadPicker := func(status string, isErr bool) {
		h.engine.Update(func() {
			if !isErr {
				if h.activeRoute != "" && h.provider == nil {
					h.applyMainSlotLive()
				}
				h.syncEffectiveThinkingEffort()
			}
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetAutoConfig(h.buildAutoPoolConfig())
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
			router.Reset()
			reloadPicker(fmt.Sprintf("✓ Connected %s (%d models)", llm.ProviderDisplayName(pid), len(models)), false)
		}()
	}

	picker = overlay.NewModelPicker(choices, providers, overlay.ModelPickerCallbacks{
		OnPickModel: func(picked overlay.ModelChoice) {
			h.dismissOverlay()
			if !picked.IsRoute && h.settings != nil &&
				strings.EqualFold(strings.TrimSpace(h.settings.Snapshot().ResolveModelConfig(setting.SlotMain).Model), setting.AutoRouteName) {
				if err := setting.UpdateModelSlotAt(setting.SlotMain, setting.ModelConfig{}, setting.ScopeUser); err == nil {
					h.reloadSettingsLive()
				}
			}
			h.switchModel(picked)
		},
		OnActivateAuto: func() {
			if err := setting.UpdateModelSlotAt(setting.SlotMain, setting.ModelConfig{Model: setting.AutoRouteName}, setting.ScopeUser); err != nil {
				picker.SetStatus(fmt.Sprintf("Failed to enable Auto: %v", err), true)
				return
			}
			h.reloadSettingsLive()
			h.dismissOverlay()
			h.switchModel(overlay.ModelChoice{ModelID: setting.AutoRouteName, IsRoute: true})
		},
		OnUpdateAutoPool: func(entries []setting.AutoModelEntry) {
			if err := setting.UpdateAutoPoolAt(entries, setting.ScopeUser); err != nil {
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
			mainWantsAuto := strings.EqualFold(h.activeRoute, setting.AutoRouteName) ||
				(h.settings != nil && strings.EqualFold(strings.TrimSpace(h.settings.Snapshot().ResolveModelConfig(setting.SlotMain).Model), setting.AutoRouteName))
			if mainWantsAuto {
				if len(effectivePool) > 0 || h.modelRouter().HasRoute(setting.AutoRouteName) {
					h.applyMainSlotLive()
				} else {
					h.activeRoute = ""
					h.activeRouteReason = ""
					h.refreshStatus()
				}
			}
			h.reconfigureAgentTool()
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetAutoConfig(h.buildAutoPoolConfig())
			switch {
			case shadowed:
				picker.SetStatus("Saved Auto pool to user settings (overridden by project settings)", true)
			case len(entries) == 0:
				picker.SetStatus("Auto pool cleared", false)
			default:
				picker.SetStatus(fmt.Sprintf("✓ Saved Auto pool (%d models)", len(entries)), false)
			}
		},
		OnToggleAutoSlot: func(slot setting.ModelSlot, enabled bool) {
			cfg := setting.ModelConfig{}
			if enabled {
				cfg = setting.ModelConfig{Model: setting.AutoRouteName}
			}
			if err := setting.UpdateModelSlotAt(slot, cfg, setting.ScopeUser); err != nil {
				picker.SetStatus(fmt.Sprintf("Failed to update %s: %v", slot, err), true)
				return
			}
			h.reloadSettingsLive()
			shadowed := false
			if h.settings != nil {
				actualAuto := strings.EqualFold(strings.TrimSpace(h.settings.Snapshot().ResolveModelConfig(slot).Model), setting.AutoRouteName)
				shadowed = actualAuto != enabled
			}
			switch slot {
			case setting.SlotMain:
				if enabled {
					if h.modelRouter().HasRoute(setting.AutoRouteName) {
						h.applyMainSlotLive()
					}
				} else {
					h.applyMainSlotLive()
				}
			case setting.SlotSubagent:
				h.reconfigureAgentTool()
			}
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetAutoConfig(h.buildAutoPoolConfig())
			label := "Main"
			if slot == setting.SlotSubagent {
				label = "Subagents"
			}
			switch {
			case shadowed:
				picker.SetStatus(fmt.Sprintf("Saved %s to user settings (overridden by project settings)", label), true)
			case enabled && !h.modelRouter().HasRoute(setting.AutoRouteName):
				picker.SetStatus(fmt.Sprintf("Enabled Auto for %s — select at least one model below", label), false)
			case enabled:
				picker.SetStatus(fmt.Sprintf("✓ Enabled Auto for %s", label), false)
			default:
				picker.SetStatus(fmt.Sprintf("Disabled Auto for %s", label), false)
			}
		},
		OnChangeChoiceEffort: func(choice overlay.ModelChoice, effort string) {
			pid := llm.ProviderID(choice.ProviderID)
			auth := llm.AuthMethod(choice.AuthMethod)
			if pid != "" {
				_ = h.store.SetThinkingEffortFor(pid, auth, choice.ModelID, effort)
			} else {
				_ = h.store.SetThinkingEffort(choice.ModelID, effort)
			}
			if h.currentModel != nil && h.currentModel.ModelID == choice.ModelID &&
				(pid == "" || h.currentModel.Provider == pid) &&
				(auth == "" || h.currentModel.AuthMethod == "" || h.currentModel.AuthMethod == auth) {
				h.applyThinkingEffort(effort, true)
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
				router.Reset()
				h.engine.Update(func() {
					if h.routeState.Active.ProviderID == pid && (h.routeState.Active.AuthMethod == "" || h.routeState.Active.AuthMethod == auth) {
						h.routeState = llm.RouteSessionState{}
						h.activeRouteReason = ""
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
					if h.activeRoute != "" && h.provider == nil {
						h.applyMainSlotLive()
					}
					c, p := h.buildModelPickerData()
					picker.Reload(c, p)
					picker.SetAutoConfig(h.buildAutoPoolConfig())
					picker.SetStatus(fmt.Sprintf("Disconnected %s", llm.ProviderDisplayName(pid)), false)
					h.refreshStatus()
					h.engine.RequestRender()
				})
			}()
		},
		OnCancel: h.dismissOverlay,
	})
	picker.SetAutoConfig(h.buildAutoPoolConfig())

	h.showWideCard(picker)
}

func (h *Host) applyMainSlotLive() {
	if h.settings == nil {
		return
	}
	cfg := h.settings.Snapshot().ResolveModelConfig(setting.SlotMain)
	if cfg.IsZero() || cfg.IsInherit() {
		if h.activeRoute != "" {
			h.activeRoute = ""
			h.activeRouteReason = ""
			h.routeState = llm.RouteSessionState{}
			h.refreshStatus()
			h.redraw()
		}
		return
	}
	if h.modelRouter().HasRoute(cfg.Model) {
		h.switchModel(overlay.ModelChoice{ModelID: strings.TrimSpace(cfg.Model), IsRoute: true})
		return
	}
	resolved, err := h.routeSlot(setting.SlotMain)
	if err != nil || resolved.Provider == nil || resolved.ModelID == "" {
		return
	}
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		if err := h.runtime.Stop(context.Background()); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to stop active runtime: %v", err))
			return
		}
	}
	h.activeRoute = ""
	h.activeRouteReason = ""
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
	h.syncSubscriptionUsage(false)
	h.refreshStatus()
	h.redraw()
}

func (h *Host) switchModel(picked overlay.ModelChoice) {
	if picked.IsRoute {
		resolved, err := h.modelRouter().Route(context.Background(), llm.RouteRequest{
			Slot:     setting.SlotMain,
			Override: setting.ModelConfig{Model: picked.ModelID, Strict: true},
			Fallback: h.mainTarget(),
		})
		if err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to activate route %q: %v", picked.ModelID, err))
			return
		}
		if h.runtime != nil && h.runtime.Active() {
			h.stopPumps()
			if err := h.runtime.Stop(context.Background()); err != nil {
				h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to stop active runtime: %v", err))
				return
			}
		}
		h.activeRoute = picked.ModelID
		h.activeRouteReason = resolved.RouteReason
		h.routeState = llm.RouteSessionState{
			RouteName:       picked.ModelID,
			RouteKind:       resolved.RouteKind,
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
		h.rebuildAutopilotJudge()
		h.reconfigureAgentTool()
		h.syncSubscriptionUsage(false)
		h.refreshStatus()
		h.redraw()
		return
	}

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

	h.activeRoute = ""
	h.activeRouteReason = ""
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
	h.rebuildAutopilotJudge()
	h.reconfigureAgentTool()
	h.syncSubscriptionUsage(false)
	h.refreshStatus()
	h.redraw()
}
