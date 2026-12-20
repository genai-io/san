package tui

import (
	"context"
	"fmt"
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
		if mainResolved, rerr := h.resolveSlot(setting.SlotMain, setting.ModelConfig{Model: modelFlag, Strict: true}); rerr != nil {
			log.Logger().Warn("configured --model unavailable", zap.String("model", modelFlag), zap.Error(rerr))
			h.statusMsg = fmt.Sprintf("--model %s unavailable: %v", modelFlag, rerr)
		} else if mainResolved.Provider != nil && mainResolved.ModelID != "" {
			h.provider = mainResolved.Provider
			h.currentModel = mainResolved.CurrentModelInfo()
			if mainResolved.ThinkingEffort != "" {
				h.thinkingEffort = mainResolved.ThinkingEffort
			}
		}
	} else if h.settings != nil {
		if cfg := h.settings.Snapshot().Models[setting.SlotMain]; !cfg.IsZero() && !cfg.IsInherit() {
			if mainResolved, rerr := h.routeSlot(setting.SlotMain); rerr != nil {
				log.Logger().Warn("configured models.main unavailable", zap.Error(rerr))
			} else if mainResolved.Provider != nil && mainResolved.ModelID != "" {
				h.provider = mainResolved.Provider
				h.currentModel = mainResolved.CurrentModelInfo()
				if mainResolved.ThinkingEffort != "" {
					h.thinkingEffort = mainResolved.ThinkingEffort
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
			pName = fmt.Sprintf("%s (%s)", pName, authDisplayName(pid, authMethod))
		}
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
				h.syncEffectiveThinkingEffort()
			}
			c, p := h.buildModelPickerData()
			picker.Reload(c, p)
			picker.SetRoles(h.buildModelRoleAssignments())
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
			h.switchModel(picked)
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
		OnSaveRole: func(slot setting.ModelSlot, cfg setting.ModelConfig) {
			if err := setting.UpdateModelSlotAt(slot, cfg, setting.ScopeUser); err != nil {
				picker.SetStatus(fmt.Sprintf("Save %s failed: %v", slot, err), true)
				return
			}
			if h.settings != nil {
				_ = h.settings.Reload(h.cwd)
			}
			h.reconfigureAgentTool()
			h.rebuildAutopilotJudge()
			picker.SetRoles(h.buildModelRoleAssignments())
			shadowed := false
			if h.settings != nil {
				if actual := h.settings.Snapshot().Models[slot]; actual != cfg {
					shadowed = true
				}
			}
			switch {
			case shadowed:
				picker.SetStatus(fmt.Sprintf("Saved %s to user settings (overridden by project settings)", slot), false)
			case cfg.IsZero():
				picker.SetStatus(fmt.Sprintf("Reset %s to default", slot), false)
			default:
				picker.SetStatus(fmt.Sprintf("Saved %s", slot), false)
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
					if h.currentModel != nil && h.currentModel.Provider == pid && (h.currentModel.AuthMethod == "" || h.currentModel.AuthMethod == auth) {
						h.provider = nil
						h.currentModel = nil
						if h.llmConn != nil {
							h.llmConn.SetProvider(nil)
							h.llmConn.SetCurrentModel(nil)
						}
						h.reconfigureAgentTool()
					}
					c, p := h.buildModelPickerData()
					picker.Reload(c, p)
					picker.SetRoles(h.buildModelRoleAssignments())
					picker.SetStatus(fmt.Sprintf("Disconnected %s", llm.ProviderDisplayName(pid)), false)
					h.refreshStatus()
					h.engine.RequestRender()
				})
			}()
		},
		OnCancel: h.dismissOverlay,
	})
	picker.SetRoles(h.buildModelRoleAssignments())

	h.showWideCard(picker)
}

func (h *Host) buildModelRoleAssignments() []overlay.RoleAssignment {
	specs := []struct {
		slot  setting.ModelSlot
		label string
		desc  string
	}{
		{setting.SlotMain, "Main", "Primary conversation model"},
		{setting.SlotSubagent, "Subagent", "Default model for spawned subagent workers"},
		{setting.SlotAutopilot, "Autopilot", "Default model for autopilot judge and steering"},
		{setting.SlotAutopilotJudge, "Autopilot judge", "Permission/approval judge in Autopilot mode"},
		{setting.SlotAutopilotSteer, "Autopilot steer", "Mission continuation and prompt refinement"},
		{setting.SlotCompaction, "Compaction", "Context compaction summarizer"},
		{setting.SlotReflect, "Reflect", "Default model for background reflection"},
		{setting.SlotReflectRecall, "Memory recall", "Auto Memory recall lookup"},
		{setting.SlotReflectMemory, "Memory update", "Auto Memory turn-end update"},
		{setting.SlotReflectSkill, "Auto skill", "Auto Skill extraction and review"},
		{setting.SlotReflectRecap, "Recap", "Away-time return recap summary"},
		{setting.SlotUtility, "Utility", "Default model for lightweight utility calls"},
		{setting.SlotUtilitySummary, "Branch summary", "Branch switch summary"},
		{setting.SlotUtilityBtw, "Side question (/btw)", "Quick side question outside main turn"},
		{setting.SlotUtilitySuggest, "Prompt suggest", "Ghost-text next-prompt suggestion"},
		{setting.SlotUtilityFlow, "Flow draft", "Authoring draft flow blueprints"},
		{setting.SlotUtilityHook, "Prompt hooks", "LLM-backed hook evaluations"},
		{setting.SlotUtilityGroup, "Group control", "Natural-language /group command interpreter"},
	}

	var snap *setting.Data
	if h.settings != nil {
		snap = h.settings.Snapshot()
	}
	roles := make([]overlay.RoleAssignment, 0, len(specs))
	for _, sp := range specs {
		var direct, effectiveCfg setting.ModelConfig
		if snap != nil {
			direct = snap.Models[sp.slot]
			effectiveCfg = snap.ResolveModelConfig(sp.slot)
		}
		parent := setting.ParentModelSlot(sp.slot)
		parentConfigured := false
		if snap != nil && parent != "" {
			pc := snap.ResolveModelConfig(parent)
			parentConfigured = !pc.IsZero() && !pc.IsInherit()
		}
		inherited := strings.TrimSpace(direct.Model) == ""
		effective := ""
		switch {
		case strings.TrimSpace(effectiveCfg.Model) == "" || effectiveCfg.IsInherit():
			if h.currentModel != nil && h.currentModel.ModelID != "" {
				effective = "session (" + h.currentModel.ModelID + ")"
			} else {
				effective = "session model"
			}
		case inherited && parent != "":
			effective = effectiveCfg.Model + " (via " + string(parent) + ")"
		default:
			effective = effectiveCfg.Model
		}
		var efforts []string
		if resolved, err := h.resolveSlot(sp.slot); err == nil && resolved.Provider != nil && resolved.ModelID != "" {
			efforts = llm.ThinkingEffortsForModel(resolved.Provider, h.store, resolved.CurrentModelInfo())
		}
		roles = append(roles, overlay.RoleAssignment{
			Slot:             sp.slot,
			Label:            sp.label,
			Description:      sp.desc,
			Config:           direct,
			Effective:        effective,
			Inherited:        inherited,
			HasParent:        parent != "",
			ParentConfigured: parentConfigured,
			Efforts:          efforts,
		})
	}
	return roles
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
