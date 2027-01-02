package tui

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/ext"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/search"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/tool"
)

// openToggleListPanel mounts a searchable status-dot ListPanel whose Space/Enter
// action toggles the selected row and reloads the list in place.
func (h *Host) openToggleListPanel(
	glyph, title, tagline, searchHint, emptyMsg string,
	build func() []overlay.ListRow,
	toggle func(row overlay.ListRow) (status string, err error),
) {
	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:          glyph,
		Title:          title,
		Tagline:        tagline,
		Searchable:     true,
		ShowStatusDot:  true,
		ShowInlineDesc: true,
		SearchHint:     searchHint,
		EmptyMessage:   emptyMsg,
		Hints:          "↑/↓ navigate · Space/Enter toggle · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			status, err := toggle(row)
			if err != nil {
				panel.SetStatus(err.Error(), true)
				return
			}
			panel.Reload(build())
			if status != "" {
				panel.SetStatus(status, false)
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showWideCard(panel)
}

func toggleStateLabel(name string, enabled bool) string {
	if enabled {
		return name + " enabled"
	}
	return name + " disabled"
}

// ── /memory ─────────────────────────────────────────────────────────────────

func (h *Host) openMemoryPanel() {
	build := func() []overlay.ListRow {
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
				Description: chat.ShortenPathForProject(target, h.cwd) + " · " + e.desc,
				DetailBody:  body,
				Enabled:     exists,
			})
		}
		for _, ruleFile := range system.ListRulesFiles(filepath.Join(confdir.Dir(h.cwd), "rules")) {
			meta := "rule"
			body := ""
			if info, err := os.Stat(ruleFile); err == nil {
				meta = fmt.Sprintf("%d B", info.Size())
			}
			if data, err := os.ReadFile(ruleFile); err == nil {
				body = string(data)
			}
			rows = append(rows, overlay.ListRow{
				ID:          ruleFile,
				Name:        "Rule · " + filepath.Base(ruleFile),
				Meta:        meta,
				Description: chat.ShortenPathForProject(ruleFile, h.cwd) + " · project rule",
				DetailBody:  body,
				Enabled:     true,
			})
		}
		if h.settings != nil {
			scopeLabel := "default"
			switch {
			case setting.AutoMemoryAt(h.cwd, setting.ScopeProject) != nil:
				scopeLabel = "project"
			case setting.AutoMemoryAt(h.cwd, setting.ScopeUser) != nil:
				scopeLabel = "user"
			}
			rows = append(rows, overlay.ListRow{
				ID:          "auto_memory",
				Name:        "Auto Memory",
				Meta:        onOffLabel(h.settings.AutoMemory()) + " · " + scopeLabel,
				Description: "Press Space to toggle Auto Memory (configure recall/update in /reflect).",
				Enabled:     h.settings.AutoMemory(),
			})
		}
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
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
				scope := setting.ScopeUser
				if setting.AutoMemoryAt(h.cwd, setting.ScopeProject) != nil || setting.IsGitRepo(confdir.RepoRoot(h.cwd)) {
					scope = setting.ScopeProject
				}
				if err := setting.SaveAutoMemory(h.cwd, next, scope); err != nil {
					panel.SetStatus(err.Error(), true)
					return
				}
				_ = h.settings.Reload(h.cwd)
				h.agentReloadPending = true
				panel.Reload(build())
				if h.settings.AutoMemory() != next {
					panel.SetStatus("Saved, but a higher-precedence setting overrides Auto Memory.", true)
					return
				}
				panel.SetStatus(toggleStateLabel("Auto Memory", next), false)
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
}

// ── /loop panel ─────────────────────────────────────────────────────────────

func (h *Host) openLoopPanel() {
	if h.cron == nil {
		h.addAnnotation(chat.AnnotationWarning, "Loop scheduler unavailable.")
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
	h.showStandardCard(panel)
}

// ── /skills, /agents, /tools, /persona, /mcp, /plugin, /search ──────────────

func skillScopeIsUser(s skill.SkillScope) bool {
	switch s {
	case skill.ScopeMCP, skill.ScopeClaudeUser, skill.ScopeUserPlugin, skill.ScopeUser:
		return true
	}
	return false
}

func skillScopeIsPlugin(s skill.SkillScope) bool {
	return s == skill.ScopeUserPlugin || s == skill.ScopeProjectPlugin
}

func skillStateSummary(name string, st skill.SkillState) string {
	switch st {
	case skill.StateActive:
		return name + " → active (model & slash)"
	case skill.StateEnable:
		return name + " → enabled (slash only)"
	default:
		return name + " → disabled"
	}
}

func (h *Host) openSkillsPanel() {
	if h.skills == nil {
		h.addAnnotation(chat.AnnotationWarning, "Skill registry unavailable.")
		return
	}

	type skillEntry struct {
		state                  skill.SkillState
		scope                  setting.Scope
		disableModelInvocation bool
	}
	entries := make(map[string]skillEntry)

	build := func() []overlay.ListRow {
		clear(entries)
		list := h.skills.List()
		rows := make([]overlay.ListRow, 0, len(list))
		for _, sk := range list {
			name := sk.FullName()
			isUser := skillScopeIsUser(sk.Scope)
			sc := setting.ScopeProject
			tab := 0
			if isUser {
				sc = setting.ScopeUser
				tab = 1
			}
			st := sk.State
			if sk.DisableModelInvocation && st == skill.StateActive {
				st = skill.StateEnable
			}
			entries[name] = skillEntry{state: st, scope: sc, disableModelInvocation: sk.DisableModelInvocation}
			var metaParts []string
			if sk.Scope == skill.ScopeMCP && sk.Namespace != "" {
				metaParts = append(metaParts, "[MCP: "+sk.Namespace+"]")
			} else if skillScopeIsPlugin(sk.Scope) && sk.Namespace != "" {
				metaParts = append(metaParts, "[Plugin: "+sk.Namespace+"]")
			}
			if sk.DisableModelInvocation {
				metaParts = append(metaParts, "[manual]")
			}
			meta := strings.Join(metaParts, " ")
			rows = append(rows, overlay.ListRow{
				ID:          name,
				Name:        name,
				Meta:        meta,
				Description: sk.Description,
				Hint:        sk.ArgumentHint,
				Tab:         tab,
				Enabled:     st == skill.StateActive,
				Warning:     st == skill.StateEnable,
			})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:          "✦",
		Title:          "Skills",
		Tagline:        "● active · ◐ enabled · ○ disabled",
		Tabs:           []string{"Project", "User"},
		Searchable:     true,
		ShowStatusDot:  true,
		ShowInlineDesc: true,
		SearchHint:     "Type to filter skills...",
		EmptyMessage:   "No skills in this scope",
		Hints:          "↑/↓ navigate · Enter/Space cycle state · Tab switch scope · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			cur := entries[row.ID]
			next := cur.state.NextState()
			if cur.disableModelInvocation && next == skill.StateActive {
				next = skill.StateDisable
			}
			if err := h.skills.SetState(row.ID, next, cur.scope); err != nil {
				panel.SetStatus(err.Error(), true)
				return
			}
			panel.Reload(build())
			panel.SetStatus(skillStateSummary(row.Name, next), false)
			if h.reminders != nil {
				h.reminders.RequeueSystemReminders()
			}
			h.reconfigureAgentTool()
		},
		OnCancel: h.dismissOverlay,
	})
	h.showWideCard(panel)
}

func (h *Host) openAgentsPanel() {
	if h.subagents == nil {
		h.addAnnotation(chat.AnnotationWarning, "Agent registry unavailable.")
		return
	}
	h.openToggleListPanel("◈", "Agents", "predefined subagents", "Type to filter agents...", "No subagents registered",
		func() []overlay.ListRow {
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
		},
		func(row overlay.ListRow) (string, error) {
			next := !row.Enabled
			if err := h.subagents.SetEnabled(row.ID, next, setting.ScopeUser); err != nil {
				return "", err
			}
			return toggleStateLabel(row.Name, next), nil
		})
}

type flashableStatusPanel interface {
	SetStatus(text string, isErr bool)
	StatusGen() uint64
	ClearStatusIfGen(gen uint64)
}

func (h *Host) flashPanelStatus(panel flashableStatusPanel, timer **time.Timer, text string, isErr bool) {
	if *timer != nil {
		(*timer).Stop()
		*timer = nil
	}
	panel.SetStatus(text, isErr)
	gen := panel.StatusGen()
	if !isErr && h.engine != nil {
		*timer = time.AfterFunc(2500*time.Millisecond, func() {
			h.engine.Update(func() {
				if any(h.activeOverlayComp) == any(panel) {
					panel.ClearStatusIfGen(gen)
				}
			})
		})
	}
}

func (h *Host) openToolsPanel() {
	if h.tools == nil && h.mcp == nil {
		h.addAnnotation(chat.AnnotationWarning, "Tool registry unavailable.")
		return
	}

	build := func() overlay.ToolsData {
		policy := h.mcpPolicy()
		locked := h.isToolExposureLocked()
		activeOverrides := h.deferredOverrides()
		liveOverrides := h.liveDeferredOverrides()
		disabled := h.effectiveDisabledTools()
		decision := h.mcpExposureDecision()

		builtinSchemaMap := make(map[string]core.ToolSchema)
		for _, s := range (&tool.Set{AgentCatalog: h.builtinCatalogFunc()}).Tools() {
			builtinSchemaMap[s.Name] = s
		}

		directCount, directTok := 0, 0
		deferredCount, deferredTok := 0, 0
		activeDeferredBuiltins := 0
		offCount := 0

		var builtinEntries []overlay.ToolEntry
		if h.tools != nil {
			rawNames := h.tools.List()
			names := make([]string, 0, len(rawNames))
			for _, raw := range rawNames {
				name := raw
				if t, ok := h.tools.Get(raw); ok && t != nil && t.Name() != "" {
					name = t.Name()
				}
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				desc := ""
				if t, ok := h.tools.Get(name); ok && t != nil {
					desc = t.Description()
				}
				schema, hasSchema := builtinSchemaMap[name]
				if !hasSchema {
					schema = core.ToolSchema{Name: name, Description: desc}
				}
				tok := core.EstimateToolSchemaTokens(schema)
				tokLabel := chat.FormatTokenCount(tok)
				activeDef := activeOverrides[name]
				liveDef := liveOverrides[name]
				if !disabled[name] && activeDef {
					activeDeferredBuiltins++
				}
				pending := locked && activeDef != liveDef
				var state overlay.ToolState
				var stateLabel string
				switch {
				case disabled[name]:
					state = overlay.ToolStateOff
					stateLabel = "off"
					pending = false
					offCount++
				case liveDef:
					state = overlay.ToolStateDeferred
					stateLabel = "deferred"
					deferredCount++
					deferredTok += tok
				default:
					state = overlay.ToolStateDirect
					stateLabel = "direct"
					directCount++
					directTok += tok
				}
				builtinEntries = append(builtinEntries, overlay.ToolEntry{
					ID:          name,
					Name:        name,
					Source:      "built-in",
					StateLabel:  stateLabel,
					Tokens:      tokLabel,
					Pending:     pending,
					Description: desc,
					State:       state,
				})
			}
		}
		liveDecision := decision
		var mcpEntries []overlay.ToolEntry
		if h.mcp != nil {
			schemas := h.mcp.ToolSchemas()
			liveDecision = mcp.ResolveExposure(schemas, policy, liveOverrides, disabled, h.mcpContextWindow())
			sort.Slice(schemas, func(i, j int) bool { return schemas[i].Name < schemas[j].Name })
			for _, schema := range schemas {
				tok := mcp.EstimateToolTokens(schema)
				tokLabel := chat.FormatTokenCount(tok)
				isDisabled := disabled[schema.Name]

				activeOv, hasActiveOv := activeOverrides[schema.Name]
				activeDef := decision.Mode == mcp.ExposureDeferred
				if hasActiveOv {
					activeDef = activeOv
				}

				liveOv, hasLiveOv := liveOverrides[schema.Name]
				isPinned := hasLiveOv && !liveOv
				isDeferred := liveDecision.Mode == mcp.ExposureDeferred
				if hasLiveOv {
					isDeferred = liveOv
				}
				pending := locked && activeDef != isDeferred
				var state overlay.ToolState
				var stateLabel string
				switch {
				case isDisabled:
					state = overlay.ToolStateOff
					stateLabel = "off"
					pending = false
					offCount++
				case isDeferred:
					state = overlay.ToolStateDeferred
					stateLabel = "deferred"
					deferredCount++
					deferredTok += tok
				case isPinned:
					state = overlay.ToolStateDirect
					stateLabel = "★ direct"
					directCount++
					directTok += tok
				default:
					state = overlay.ToolStateDirect
					stateLabel = "direct"
					directCount++
					directTok += tok
				}
				mcpEntries = append(mcpEntries, overlay.ToolEntry{
					ID:          schema.Name,
					Name:        schema.Name,
					Source:      "mcp",
					StateLabel:  stateLabel,
					Tokens:      tokLabel,
					Pending:     pending,
					Description: schema.Description,
					State:       state,
					IsMCP:       true,
					Pinned:      isPinned,
				})
			}
		}

		toolEntries := make([]overlay.ToolEntry, 0, len(builtinEntries)+len(mcpEntries))
		toolEntries = append(toolEntries, builtinEntries...)
		toolEntries = append(toolEntries, mcpEntries...)

		var tagParts []string
		tagParts = append(tagParts, fmt.Sprintf("%d direct (%s)", directCount, chat.FormatTokenCount(directTok)))
		if deferredCount > 0 {
			tagParts = append(tagParts, fmt.Sprintf("%d deferred (~%s saved)", deferredCount, chat.FormatTokenCount(deferredTok)))
		}
		if offCount > 0 {
			tagParts = append(tagParts, fmt.Sprintf("%d off", offCount))
		}
		toolsTagline := strings.Join(tagParts, " · ")

		promoteMode := disabled[tool.ToolToolCall]
		scriptOff := disabled[tool.ToolToolScript]

		loading := policy.ResolvedLoading()
		envOverride := strings.TrimSpace(setting.Getenv("MCP_TOOL_LOADING")) != ""
		toolsLimit := policy.DeferToolsLimit()
		pctLimit := policy.DeferPercentLimit()

		var policyTagParts []string
		loadingTag := "Loading: " + string(loading)
		if loading == setting.MCPToolLoadingAuto {
			mcpMode := "direct"
			if liveDecision.Mode == mcp.ExposureDeferred {
				mcpMode = "deferred"
			}
			loadingTag += " (MCP " + mcpMode + ")"
		}
		if locked {
			loadingTag += " · locked"
		}
		policyTagParts = append(policyTagParts, loadingTag)
		hasDeferredTools := deferredCount > 0 || h.mcpDeferredActive(liveDecision.Mode, liveOverrides, disabled) || (locked && (activeDeferredBuiltins > 0 || decision.DeferredTools > 0))
		if !h.isDeskHost() {
			switch {
			case !hasDeferredTools:
				policyTagParts = append(policyTagParts, "ToolSearch idle")
			case promoteMode:
				policyTagParts = append(policyTagParts, "Promote")
			default:
				policyTagParts = append(policyTagParts, "ToolCall proxy")
			}
			if !scriptOff {
				policyTagParts = append(policyTagParts, "Code Mode on")
			}
		}

		loadingVal := string(loading)
		if envOverride {
			loadingVal += " (env)"
		}
		loadingDesc := "Defer optional built-ins (WebSearch, WebFetch, Peer, GenerateImage) and auto-defer MCP tools above the limits below."
		switch loading {
		case setting.MCPToolLoadingDeferred:
			loadingDesc = "Defer optional built-ins and all MCP tools behind ToolSearch (core tools and ★ direct overrides stay direct)."
		case setting.MCPToolLoadingDirect:
			loadingDesc = "Load all enabled built-in and MCP tools directly in the model request (unless explicitly set deferred)."
		default:
			if toolsLimit == 0 && pctLimit == 0 {
				loadingDesc = "Defer optional built-ins; MCP auto limits are off so MCP tools load directly."
			}
		}
		if envOverride {
			loadingDesc = "Overridden by SAN_MCP_TOOL_LOADING. " + loadingDesc
		}
		policyItems := []overlay.ToolPolicyItem{
			{
				ID:          "tool_loading",
				Label:       "Tool loading",
				Value:       loadingVal,
				Description: loadingDesc,
			},
		}
		if loading == setting.MCPToolLoadingAuto {
			toolsVal := "off"
			if toolsLimit > 0 {
				toolsVal = fmt.Sprintf("%d tools", toolsLimit)
			}
			pctVal := "off"
			if pctLimit > 0 {
				budget := mcp.PercentTokenBudget(decision.WindowTokens, pctLimit)
				pctVal = fmt.Sprintf("%d%% (~%s)", pctLimit, chat.FormatTokenCount(budget))
			}
			policyItems = append(policyItems,
				overlay.ToolPolicyItem{
					ID:          "defer_tools",
					Label:       "MCP tools limit",
					Value:       toolsVal,
					Description: "Auto-defer MCP tools when enabled MCP tools exceed this count.",
					Indented:    true,
				},
				overlay.ToolPolicyItem{
					ID:          "defer_percent",
					Label:       "MCP context limit",
					Value:       pctVal,
					Description: "Auto-defer MCP tools when MCP tool schemas exceed this share of the context window.",
					Indented:    true,
				},
			)
		}
		if !h.isDeskHost() {
			searchVal := "proxy (+ ToolCall)"
			searchDesc := "Search deferred tools and invoke via ToolCall proxy (keeps prompt cache stable; active when deferred tools exist)."
			if promoteMode {
				searchVal = "promote"
				searchDesc = "Search deferred tools and promote schemas directly into req.Tools (ToolCall off; active when deferred tools exist)."
			}
			if !hasDeferredTools {
				if promoteMode {
					searchVal = "promote (idle)"
				} else {
					searchVal = "proxy (+ ToolCall · idle)"
				}
			}
			scriptVal := "on"
			scriptDesc := "Sandboxed JS tool orchestrator (wazero + QuickJS) chaining MCP and built-in tools with full permission and hook checks."
			if scriptOff {
				scriptVal = "off"
			}
			policyItems = append(policyItems,
				overlay.ToolPolicyItem{
					ID:          "tool_search",
					Label:       "ToolSearch",
					Value:       searchVal,
					Description: searchDesc,
				},
				overlay.ToolPolicyItem{
					ID:          "tool_script",
					Label:       "ToolScript (Code Mode)",
					Value:       scriptVal,
					Description: scriptDesc,
				},
			)
		}

		return overlay.ToolsData{
			ToolsTagline:  toolsTagline,
			PolicyTagline: strings.Join(policyTagParts, " · "),
			Tools:         toolEntries,
			Policy:        policyItems,
		}
	}

	var panel *overlay.ToolsPanel
	var statusTimer *time.Timer
	flashStatus := func(text string, isErr bool) {
		h.flashPanelStatus(panel, &statusTimer, text, isErr)
	}
	saveDisabledTool := func(toolID string, nowDisabled bool) {
		if h.disabledTools == nil {
			h.disabledTools = make(map[string]bool)
		}
		if nowDisabled {
			h.disabledTools[toolID] = true
		} else {
			delete(h.disabledTools, toolID)
		}
		if h.settings != nil {
			var ptr *bool
			defaultDisabled := setting.IsDefaultDisabledTool(toolID)
			if nowDisabled {
				if !defaultDisabled {
					v := true
					ptr = &v
				}
			} else if defaultDisabled {
				v := false
				ptr = &v
			}
			_ = h.settings.UpdateDisabledToolAt(toolID, ptr, setting.ScopeUser)
			_ = h.settings.Reload(h.cwd)
			h.disabledTools = h.settings.DisabledTools()
		}
	}

	panel = overlay.NewToolsPanel(build(), overlay.ToolsCallbacks{
		OnStepTool: func(entry overlay.ToolEntry, dir int) {
			// 3-state tools: direct ⇄ deferred ⇄ off.
			states := []overlay.ToolState{overlay.ToolStateDirect, overlay.ToolStateDeferred, overlay.ToolStateOff}
			nextState := stepChoice(entry.State, states, dir)

			if nextState == overlay.ToolStateOff {
				saveDisabledTool(entry.ID, true)
				if !entry.IsMCP {
					h.agentReloadPending = true
				}
				h.syncMCPTools()
				panel.Reload(build())
				flashStatus(entry.Name+" → off", false)
				return
			}

			if entry.ID == tool.ToolGenerateImage && nextState != overlay.ToolStateOff {
				var snap *setting.Data
				if h.settings != nil {
					snap = h.settings.Snapshot()
				}
				if !llm.HasImageGenerator(h.store, snap) {
					panel.Reload(build())
					flashStatus("GenerateImage unavailable: configure an image model or provider API key in /models", true)
					return
				}
			}

			saveDisabledTool(entry.ID, false)
			var nextPtr *bool
			var label string
			if !entry.IsMCP {
				defaultDef := setting.IsDefaultDeferredToolForLoading(entry.ID, h.mcpPolicy().ResolvedLoading())
				if nextState == overlay.ToolStateDirect {
					if defaultDef {
						v := false
						nextPtr = &v
					}
					label = entry.Name + " → direct"
				} else {
					if !defaultDef {
						v := true
						nextPtr = &v
					}
					label = entry.Name + " → deferred"
				}
			} else {
				var liveMode mcp.ExposureMode
				if h.mcp != nil {
					liveMode = mcp.ResolveExposure(h.mcp.ToolSchemas(), h.mcpPolicy(), h.liveDeferredOverrides(), h.effectiveDisabledTools(), h.mcpContextWindow()).Mode
				} else {
					liveMode = h.mcpExposureDecision().Mode
				}
				if nextState == overlay.ToolStateDirect {
					if liveMode == mcp.ExposureDeferred {
						v := false
						nextPtr = &v
						label = "★ " + entry.Name + " → direct"
					} else {
						label = entry.Name + " → direct"
					}
				} else {
					if liveMode != mcp.ExposureDeferred {
						v := true
						nextPtr = &v
					}
					label = entry.Name + " → deferred"
				}
			}
			if h.settings != nil {
				if err := h.settings.UpdateDeferredToolAt(entry.ID, nextPtr, setting.ScopeUser); err != nil {
					panel.Reload(build())
					flashStatus(err.Error(), true)
					return
				}
				_ = h.settings.Reload(h.cwd)
				h.disabledTools = h.settings.DisabledTools()
			}
			if !entry.IsMCP {
				h.agentReloadPending = true
			}
			suffix := " · applies on /compact, /model, or next session"
			if !h.isToolExposureLocked() {
				h.unlockToolExposure()
				h.syncMCPTools()
				suffix = ""
			} else {
				h.syncMCPTools()
			}
			panel.Reload(build())
			flashStatus(label+suffix, false)
		},
		OnStepPolicy: func(id string, dir int) {
			switch id {
			case "tool_search":
				nowPromote := !h.effectiveDisabledTools()[tool.ToolToolCall]
				saveDisabledTool(tool.ToolToolCall, nowPromote)
				h.agentReloadPending = true
				h.syncMCPTools()
				panel.Reload(build())
				if nowPromote {
					flashStatus("ToolSearch → promote (loads schemas directly, ToolCall off)", false)
				} else {
					flashStatus("ToolSearch → proxy (routes deferred calls via ToolCall)", false)
				}
				return
			case "tool_script":
				nowDisabled := !h.effectiveDisabledTools()[tool.ToolToolScript]
				saveDisabledTool(tool.ToolToolScript, nowDisabled)
				h.agentReloadPending = true
				h.syncMCPTools()
				panel.Reload(build())
				if nowDisabled {
					flashStatus("ToolScript (Code Mode) → off", false)
				} else {
					flashStatus("ToolScript (Code Mode) → on (active on next turn)", false)
				}
				return
			}

			policy := h.mcpPolicy()
			switch id {
			case "tool_loading":
				policy.ToolLoading = stepChoice(policy.ResolvedLoading(), []setting.MCPToolLoading{
					setting.MCPToolLoadingAuto,
					setting.MCPToolLoadingDeferred,
					setting.MCPToolLoadingDirect,
				}, dir)
			case "defer_tools":
				next := stepIntChoice(policy.DeferToolsLimit(), []int{0, 5, 10, 15, 20, 30, 50}, dir)
				policy.AutoDeferTools = &next
			case "defer_percent":
				next := stepIntChoice(policy.DeferPercentLimit(), []int{0, 2, 5, 8, 10, 15}, dir)
				policy.AutoDeferPercent = &next
			default:
				return
			}
			if err := setting.SaveMCPPolicy(policy); err != nil {
				flashStatus(err.Error(), true)
				return
			}
			if h.settings != nil {
				_ = h.settings.Reload(h.cwd)
			}
			if id == "tool_loading" && strings.TrimSpace(setting.Getenv("MCP_TOOL_LOADING")) != "" {
				panel.Reload(build())
				flashStatus("SAN_MCP_TOOL_LOADING overrides settings.json", false)
				return
			}
			status := "Saved · applies on /compact, /model, or next session"
			if !h.isToolExposureLocked() {
				h.unlockToolExposure()
				if id == "tool_loading" {
					h.agentReloadPending = true
				}
				h.syncMCPTools()
				status = "Saved · applied to current session"
			}
			panel.Reload(build())
			flashStatus(status, false)
		},
		OnCancel: func() {
			if statusTimer != nil {
				statusTimer.Stop()
				statusTimer = nil
			}
			h.dismissOverlay()
		},
	})
	h.showCardOverlaySized(panel, 92, 124, 92)
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", singular)
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func (h *Host) openMCPPanel() {
	h.openMCPPanelWith(false, "")
}

func (h *Host) openMCPPanelWith(openAdd bool, editID string) {
	if h.mcp == nil {
		h.addAnnotation(chat.AnnotationWarning, "MCP service unavailable.")
		return
	}

	build := func() overlay.MCPData {
		activeOverrides := h.deferredOverrides()
		liveOverrides := h.liveDeferredOverrides()
		disabled := h.effectiveDisabledTools()
		liveMode := mcp.ResolveExposure(h.mcp.ToolSchemas(), h.mcpPolicy(), liveOverrides, disabled, h.mcpContextWindow()).Mode

		servers := h.mcp.List()
		sort.Slice(servers, func(i, j int) bool { return servers[i].Config.Name < servers[j].Config.Name })

		pluginServers := make(map[string]bool)
		if h.plugins != nil {
			for _, ps := range h.plugins.MCPServers() {
				pluginServers[ps.Name] = true
			}
		}

		connectedCount, totalTools, totalSkills, totalPrompts, totalResources := 0, 0, 0, 0, 0
		entries := make([]overlay.MCPServerEntry, 0, len(servers))
		for _, srv := range servers {
			transport := string(srv.Config.GetType())
			var endpoint string
			if srv.Config.URL != "" {
				endpoint = transport + " · " + srv.Config.URL
			} else if srv.Config.Command != "" {
				cmdParts := append([]string{srv.Config.Command}, srv.Config.Args...)
				endpoint = transport + " · " + strings.Join(cmdParts, " ")
			}

			var detail string
			detailErr := false
			var capabilities []overlay.MCPCapabilityItem
			if srv.Error != "" {
				detail = "Error: " + srv.Error
				detailErr = true
			} else if srv.Status == mcp.StatusConnected {
				var caps []string
				if len(srv.Tools) > 0 {
					sortedTools := append([]mcp.MCPTool(nil), srv.Tools...)
					sort.Slice(sortedTools, func(i, j int) bool { return sortedTools[i].Name < sortedTools[j].Name })
					names := make([]string, len(sortedTools))
					for i, t := range sortedTools {
						names[i] = t.Name
						fullName := fmt.Sprintf("mcp__%s__%s", srv.Config.Name, t.Name)
						tok := mcp.EstimateToolTokens(core.ToolSchema{Name: fullName, Description: t.Description, Definition: t.InputSchema})
						ov, hasOv := liveOverrides[fullName]
						isDef := liveMode == mcp.ExposureDeferred
						if hasOv {
							isDef = ov
						}
						isPinned := hasOv && !ov
						var st overlay.ToolState
						glyph, stateLabel := "●", "direct"
						switch {
						case disabled[fullName]:
							st = overlay.ToolStateOff
							glyph, stateLabel = "○", "off"
						case isDef:
							st = overlay.ToolStateDeferred
							glyph, stateLabel = "◐", "deferred"
						case isPinned:
							st = overlay.ToolStateDirect
							glyph, stateLabel = "●", "★ direct"
						}
						capabilities = append(capabilities, overlay.MCPCapabilityItem{
							Kind:        "Tools",
							Name:        t.Name,
							Meta:        fmt.Sprintf("%s · ~%s", stateLabel, chat.FormatTokenCount(tok)),
							Description: t.Description,
							Glyph:       glyph,
							State:       st,
							Pinned:      isPinned,
						})
					}
					caps = append(caps, "Tools: "+strings.Join(names, ", "))
				}
				if len(srv.Skills) > 0 {
					sortedSkills := append([]mcp.MCPSkill(nil), srv.Skills...)
					sort.Slice(sortedSkills, func(i, j int) bool { return sortedSkills[i].Name < sortedSkills[j].Name })
					names := make([]string, len(sortedSkills))
					for i, sk := range sortedSkills {
						names[i] = sk.Name
						meta := fmt.Sprintf("/%s:%s", srv.Config.Name, sk.Name)
						if len(sk.Resources) > 0 {
							meta += fmt.Sprintf(" · %s", pluralCount(len(sk.Resources), "file", "files"))
						}
						capabilities = append(capabilities, overlay.MCPCapabilityItem{
							Kind:        "Skills",
							Name:        sk.Name,
							Meta:        meta,
							Description: sk.Description,
							Glyph:       "◆",
						})
					}
					caps = append(caps, "Skills: "+strings.Join(names, ", "))
				}
				if len(srv.Prompts) > 0 {
					sortedPrompts := append([]mcp.MCPPrompt(nil), srv.Prompts...)
					sort.Slice(sortedPrompts, func(i, j int) bool { return sortedPrompts[i].Name < sortedPrompts[j].Name })
					names := make([]string, len(sortedPrompts))
					for i, pr := range sortedPrompts {
						names[i] = pr.Name
						meta := fmt.Sprintf("/mcp__%s__%s", srv.Config.Name, pr.Name)
						if len(pr.Arguments) > 0 {
							meta += fmt.Sprintf(" · %s", pluralCount(len(pr.Arguments), "arg", "args"))
						}
						capabilities = append(capabilities, overlay.MCPCapabilityItem{
							Kind:        "Prompts",
							Name:        pr.Name,
							Meta:        meta,
							Description: pr.Description,
							Glyph:       "⌘",
						})
					}
					caps = append(caps, "Prompts: "+strings.Join(names, ", "))
				}
				if len(srv.Resources) > 0 || len(srv.ResourceTemplates) > 0 {
					sortedRes := append([]mcp.MCPResource(nil), srv.Resources...)
					sort.Slice(sortedRes, func(i, j int) bool { return sortedRes[i].URI < sortedRes[j].URI })
					for _, res := range sortedRes {
						name := res.Name
						if name == "" {
							name = res.URI
						}
						meta := res.URI
						if res.MimeType != "" {
							meta = res.MimeType + " · " + res.URI
						}
						capabilities = append(capabilities, overlay.MCPCapabilityItem{
							Kind:        "Resources",
							Name:        name,
							Meta:        meta,
							Description: res.Description,
							Glyph:       "◇",
						})
					}
					sortedTpl := append([]mcp.MCPResourceTemplate(nil), srv.ResourceTemplates...)
					sort.Slice(sortedTpl, func(i, j int) bool { return sortedTpl[i].URITemplate < sortedTpl[j].URITemplate })
					for _, tpl := range sortedTpl {
						name := tpl.Name
						if name == "" {
							name = tpl.URITemplate
						}
						meta := tpl.URITemplate
						if tpl.MimeType != "" {
							meta = tpl.MimeType + " · " + tpl.URITemplate
						}
						capabilities = append(capabilities, overlay.MCPCapabilityItem{
							Kind:        "Resources",
							Name:        name,
							Meta:        meta,
							Description: tpl.Description,
							Glyph:       "◇",
						})
					}
				}
				if len(caps) > 0 {
					detail = strings.Join(caps, "  ·  ")
				} else {
					detail = "Connected (no tools or skills advertised)"
				}
			} else if srv.Status == mcp.StatusConnecting {
				detail = "Connecting…"
			} else {
				detail = "Not connected — press Enter to connect"
			}

			scopeLabel := string(srv.Config.Scope)
			removable := true
			if pluginServers[srv.Config.Name] {
				scopeLabel = "plugin"
				removable = false
			}

			pinnedOnServer := 0
			for _, t := range srv.Tools {
				fullName := fmt.Sprintf("mcp__%s__%s", srv.Config.Name, t.Name)
				if !disabled[fullName] {
					if ov, ok := activeOverrides[fullName]; ok && !ov {
						pinnedOnServer++
					}
				}
			}
			meta := string(srv.Status)
			if srv.Status == mcp.StatusConnected {
				connectedCount++
				totalTools += len(srv.Tools)
				totalSkills += len(srv.Skills)
				totalPrompts += len(srv.Prompts)
				totalResources += srv.ResourceCount

				// Green ● dot already signals connected state; omit redundant "connected · " to save width.
				parts := []string{pluralCount(len(srv.Tools), "tool", "tools")}
				if len(srv.Skills) > 0 {
					parts = append(parts, pluralCount(len(srv.Skills), "skill", "skills"))
				}
				if len(srv.Prompts) > 0 {
					parts = append(parts, pluralCount(len(srv.Prompts), "prompt", "prompts"))
				}
				if srv.ResourceCount > 0 {
					parts = append(parts, pluralCount(srv.ResourceCount, "resource", "resources"))
				}
				if srvTok := mcp.EstimateServerTokens(srv.Config.Name, srv.Tools); srvTok > 0 {
					parts = append(parts, "~"+chat.FormatTokenCount(srvTok))
				}
				if pinnedOnServer > 0 {
					parts = append(parts, fmt.Sprintf("★ %d direct", pinnedOnServer))
				}
				meta = strings.Join(parts, " · ")
			}
			entries = append(entries, overlay.MCPServerEntry{
				ID:           srv.Config.Name,
				Name:         srv.Config.Name,
				Scope:        scopeLabel,
				Meta:         meta,
				Endpoint:     endpoint,
				Detail:       detail,
				DetailErr:    detailErr,
				ErrorDetail:  srv.Error,
				Connected:    srv.Status == mcp.StatusConnected,
				Connecting:   srv.Status == mcp.StatusConnecting,
				Error:        srv.Error != "",
				Removable:    removable,
				Capabilities: capabilities,
				Transport:    transport,
				Command:      srv.Config.Command,
				Args:         append([]string(nil), srv.Config.Args...),
				Env:          maps.Clone(srv.Config.Env),
				URL:          srv.Config.URL,
				Headers:      maps.Clone(srv.Config.Headers),
			})
		}

		var skippedProjectCount int
		if h.cwd != "" && !setting.IsWorkspaceTrusted(h.cwd) {
			skippedProjectCount = len(mcp.ProjectServerFindings(h.cwd))
		}

		var tagParts []string
		var emptyTitle, emptyHint string
		if len(servers) == 0 {
			if skippedProjectCount > 0 {
				tagParts = append(tagParts, fmt.Sprintf("%d project skipped (untrusted)", skippedProjectCount))
				emptyTitle = "Project MCP servers skipped until workspace is trusted"
				emptyHint = "Run /trust to load .san/mcp.json (or press Tab to add a user/local server)"
			} else {
				tagParts = append(tagParts, "no servers configured")
			}
		} else {
			tagParts = append(tagParts, fmt.Sprintf("%d/%d connected", connectedCount, len(servers)))
			if totalTools > 0 {
				tagParts = append(tagParts, pluralCount(totalTools, "tool", "tools"))
			}
			if totalSkills > 0 {
				tagParts = append(tagParts, pluralCount(totalSkills, "skill", "skills"))
			}
			if totalPrompts > 0 {
				tagParts = append(tagParts, pluralCount(totalPrompts, "prompt", "prompts"))
			}
			if totalResources > 0 {
				tagParts = append(tagParts, pluralCount(totalResources, "resource", "resources"))
			}
			if skippedProjectCount > 0 {
				tagParts = append(tagParts, fmt.Sprintf("%d project skipped (/trust)", skippedProjectCount))
			}
		}

		return overlay.MCPData{
			Tagline:    strings.Join(tagParts, " · "),
			Servers:    entries,
			EmptyTitle: emptyTitle,
			EmptyHint:  emptyHint,
		}
	}

	var panel *overlay.MCPPanel
	var statusTimer *time.Timer
	flashStatus := func(text string, isErr bool) {
		h.flashPanelStatus(panel, &statusTimer, text, isErr)
	}

	connectCancels := make(map[string]context.CancelFunc)
	connectSeq := make(map[string]uint64)
	cancelConnect := func(name string) {
		if cancel, ok := connectCancels[name]; ok {
			cancel()
			delete(connectCancels, name)
		}
		connectSeq[name]++
	}

	var connectServer func(name string, reconnecting bool)
	connectServer = func(name string, reconnecting bool) {
		serverSet := h.mcp
		if serverSet == nil {
			return
		}
		cancelConnect(name)
		seq := connectSeq[name]
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		connectCancels[name] = cancel

		if reconnecting {
			serverSet.Disconnect(name)
			h.syncMCPTools()
		}
		serverSet.SetConnecting(name, true)
		panel.Reload(build())
		if statusTimer != nil {
			statusTimer.Stop()
			statusTimer = nil
		}
		if reconnecting {
			panel.SetStatus("Reconnecting "+name+"…", false)
		} else {
			panel.SetStatus("Connecting "+name+"…", false)
		}
		go func(serverName string, wasConnected bool, attempt uint64, runCtx context.Context, runCancel context.CancelFunc) {
			defer runCancel()
			err := serverSet.Connect(runCtx, serverName)
			if h.engine == nil {
				serverSet.SetConnecting(serverName, false)
				return
			}
			h.engine.Update(func() {
				if connectSeq[serverName] != attempt {
					return
				}
				delete(connectCancels, serverName)
				serverSet.SetConnecting(serverName, false)
				if err != nil {
					serverSet.SetConnectError(serverName, err.Error())
				} else {
					serverSet.SetConnectError(serverName, "")
					h.syncMCPTools()
				}
				if any(h.activeOverlayComp) == any(panel) {
					panel.Reload(build())
					if err != nil {
						flashStatus(fmt.Sprintf("%s: %v", serverName, err), true)
					} else if wasConnected {
						flashStatus("Reconnected "+serverName, false)
					} else {
						flashStatus("Connected "+serverName, false)
					}
				}
				h.engine.RequestRender()
			})
		}(name, reconnecting, seq, ctx, cancel)
	}

	panel = overlay.NewMCPPanel(build(), overlay.MCPCallbacks{
		OnConnect: func(srv overlay.MCPServerEntry) {
			if srv.Connecting {
				return
			}
			connectServer(srv.ID, srv.Connected)
		},
		OnDisconnect: func(srv overlay.MCPServerEntry) {
			if h.mcp == nil || (!srv.Connected && !srv.Connecting) {
				return
			}
			cancelConnect(srv.ID)
			h.mcp.SetConnecting(srv.ID, false)
			h.mcp.SetConnectError(srv.ID, "")
			h.mcp.Disconnect(srv.ID)
			h.syncMCPTools()
			panel.Reload(build())
			flashStatus("Disconnected "+srv.Name, false)
		},
		OnRemove: func(srv overlay.MCPServerEntry) {
			if h.mcp == nil {
				return
			}
			cancelConnect(srv.ID)
			if err := h.mcp.RemoveServer(srv.ID); err != nil {
				flashStatus(fmt.Sprintf("Failed to remove %s: %v", srv.Name, err), true)
				return
			}
			h.syncMCPTools()
			panel.Reload(build())
			flashStatus("Removed "+srv.Name, false)
		},
		OnAdd: func(req overlay.MCPAddRequest) error {
			if h.mcp == nil {
				return fmt.Errorf("MCP service unavailable")
			}
			if _, exists := h.mcp.Config(req.Name); exists {
				return fmt.Errorf("server %q already exists (remove it first)", req.Name)
			}
			scope := mcp.ScopeProject
			switch req.Scope {
			case string(mcp.ScopeLocal):
				scope = mcp.ScopeLocal
			case string(mcp.ScopeUser):
				scope = mcp.ScopeUser
			}
			if scope == mcp.ScopeProject && h.cwd != "" && !setting.IsWorkspaceTrusted(h.cwd) {
				return fmt.Errorf("workspace is untrusted — run /trust first or choose local/user scope")
			}
			cfg := mcp.ServerConfig{
				Name:    req.Name,
				Type:    mcp.TransportType(req.Transport),
				Command: req.Command,
				Args:    append([]string(nil), req.Args...),
				Env:     maps.Clone(req.Env),
				URL:     req.URL,
				Headers: maps.Clone(req.Headers),
				CWD:     h.cwd,
			}
			if err := h.mcp.AddServer(req.Name, cfg, scope); err != nil {
				return err
			}
			panel.Reload(build())
			panel.SelectServer(req.Name)
			connectServer(req.Name, false)
			return nil
		},
		OnEdit: func(req overlay.MCPAddRequest) error {
			if h.mcp == nil {
				return fmt.Errorf("MCP service unavailable")
			}
			origName := req.OriginalName
			if origName == "" {
				origName = req.Name
			}
			if req.Name != origName {
				if _, exists := h.mcp.Config(req.Name); exists {
					return fmt.Errorf("server %q already exists (remove it first)", req.Name)
				}
			}
			scope := mcp.ScopeProject
			switch req.Scope {
			case string(mcp.ScopeLocal):
				scope = mcp.ScopeLocal
			case string(mcp.ScopeUser):
				scope = mcp.ScopeUser
			}
			if scope == mcp.ScopeProject && h.cwd != "" && !setting.IsWorkspaceTrusted(h.cwd) {
				return fmt.Errorf("workspace is untrusted — run /trust first or choose local/user scope")
			}
			origScope := mcp.Scope(req.OriginalScope)
			cfg := mcp.ServerConfig{
				Name:    req.Name,
				Type:    mcp.TransportType(req.Transport),
				Command: req.Command,
				Args:    append([]string(nil), req.Args...),
				Env:     maps.Clone(req.Env),
				URL:     req.URL,
				Headers: maps.Clone(req.Headers),
				CWD:     h.cwd,
			}
			if err := h.mcp.UpdateServer(origName, origScope, req.Name, cfg, scope); err != nil {
				return err
			}
			cancelConnect(origName)
			cancelConnect(req.Name)
			h.mcp.SetConnecting(origName, false)
			h.syncMCPTools()
			panel.Reload(build())
			panel.SelectServer(req.Name)
			connectServer(req.Name, true)
			return nil
		},
		OnCancel: func() {
			if statusTimer != nil {
				statusTimer.Stop()
				statusTimer = nil
			}
			h.dismissOverlay()
		},
	})
	if openAdd {
		panel.OpenAdd()
	} else if editID != "" {
		panel.OpenEdit(editID)
	}
	h.showCardOverlaySized(panel, 92, 124, 88)
}

func (h *Host) openPersonaPanel() {
	if h.personas == nil {
		h.addAnnotation(chat.AnnotationWarning, "Persona registry unavailable.")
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
	h.showStandardCard(panel)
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
			h.addAnnotation(chat.AnnotationError, err.Error())
			return
		}
	}
	scope := setting.ScopeUser
	if h.personas != nil {
		if p, ok := h.personas.Get(name); ok && p.Scope == persona.ScopeProject {
			scope = setting.ScopeProject
		}
	}
	if setting.PersonaAt(h.cwd, setting.ScopeProject) != "" {
		scope = setting.ScopeProject
	}
	if err := setting.SavePersonaAt(h.cwd, name, scope); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to save persona: %v", err))
		return
	}
	h.personaOverride = ""
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	h.applyPersonaSkills()
	h.applyPersonaAgents()
	ext.SyncMCPSkills(h.mcp, h.skills)
	if h.reminders != nil {
		h.reminders.RequeueSystemReminders()
	}
	if h.runtime != nil {
		if sys := h.runtime.System(); sys != nil {
			system.SwapPersona(sys, h.personaPrompt())
		}
	}
	h.reconfigureAgentTool()
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Switched persona to %s", name))
}

func (h *Host) openPluginPanel() {
	if h.plugins == nil {
		h.addAnnotation(chat.AnnotationWarning, "Plugin registry unavailable.")
		return
	}
	h.openToggleListPanel("❖", "Plugins", "installed extensions", "Type to filter plugins...", "No plugins installed",
		func() []overlay.ListRow {
			list := h.plugins.List()
			rows := make([]overlay.ListRow, len(list))
			for i, p := range list {
				name := p.FullName()
				rows[i] = overlay.ListRow{
					ID:          name,
					Name:        name,
					Meta:        fmt.Sprintf("v%s · [%s]", p.Manifest.Version, p.Scope),
					Description: p.Manifest.Description,
					Enabled:     p.Enabled,
					Error:       len(p.Errors) > 0,
				}
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
			return rows
		},
		func(row overlay.ListRow) (string, error) {
			p, ok := h.plugins.Get(row.ID)
			if !ok {
				return "", nil
			}
			var err error
			if p.Enabled {
				err = h.plugins.Disable(row.ID, p.Scope)
			} else {
				err = h.plugins.Enable(row.ID, p.Scope)
			}
			if err != nil {
				return "", err
			}
			return "Updated " + row.Name + " (run /reload-plugins to refresh)", nil
		})
}

func (h *Host) reloadPlugins() {
	if err := plugin.Initialize(context.Background(), plugin.Options{CWD: h.cwd}); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Reload plugins failed: %v", err))
		return
	}
	source := ext.Plugin{Registry: plugin.Default()}
	skill.Initialize(skill.Options{CWD: h.cwd, PluginSkillPaths: source.SkillPaths})
	command.Initialize(command.Options{
		CWD:                h.cwd,
		PluginCommandPaths: source.CommandPaths,
		DynamicProviders:   []func() []command.Info{skillCommandInfos, mcpPromptCommandInfos},
	})
	_ = subagent.Initialize(subagent.Options{CWD: h.cwd, PluginAgentPaths: source.AgentPaths})
	_ = mcp.Initialize(mcp.Options{CWD: h.cwd, PluginServers: source.MCPServers})
	h.plugins = plugin.Default()
	h.skills = skill.Default()
	h.commands = command.Default()
	h.subagents = subagent.Default()
	h.mcp = mcp.Default()
	h.wireMCPToolsChanged()
	h.syncSettingsToHookEngine()
	h.applyPersonaSkills()
	h.applyPersonaAgents()
	ext.SyncMCPSkills(h.mcp, h.skills)
	if h.reminders != nil {
		h.reminders.RequeueSystemReminders()
	}
	h.agentReloadPending = true
	h.reconfigureAgentTool()
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Reloaded %d plugin(s).", h.plugins.Count()))
}

func (h *Host) openSearchPanel() {
	if h.store == nil {
		h.addAnnotation(chat.AnnotationWarning, "Settings store unavailable.")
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
				h.addAnnotation(chat.AnnotationError, err.Error())
				return
			}
			if h.settings != nil {
				h.settings.SetSearchProvider(row.ID)
			}
			h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Web search engine set to %s", row.Name))
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
}
