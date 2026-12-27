package tui

import (
	"context"
	"fmt"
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
		activeDeferredCount := 0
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
				if !disabled[name] && activeDef {
					activeDeferredCount++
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
		var mcpEntries []overlay.ToolEntry
		if h.mcp != nil {
			schemas := h.mcp.ToolSchemas()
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
				if !isDisabled && activeDef {
					activeDeferredCount++
				}

				liveOv, hasLiveOv := liveOverrides[schema.Name]
				isPinned := hasLiveOv && !liveOv
				isDeferred := decision.Mode == mcp.ExposureDeferred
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

		// Always show system tools (ToolSearch, ToolCall, ToolScript) in a fixed
		// order so toggling deferred tools never causes rows to pop in or out.
		var systemEntries []overlay.ToolEntry
		if !h.isDeskHost() {
			deferredActive := activeDeferredCount > 0 || deferredCount > 0 || h.mcpDeferredActive(decision.Mode, activeOverrides, disabled)
			promoteMode := disabled[tool.ToolToolCall]
			var searchTool core.Tool
			if promoteMode {
				searchTool = tool.NewDeferredSearchTool(nil, func(core.Tool) {})
			} else {
				searchTool = tool.NewDeferredSearchTool(nil, nil)
			}
			callTool := tool.NewDeferredCallTool(nil)

			searchSchema := searchTool.Schema()
			searchTok := core.EstimateToolSchemaTokens(searchSchema)
			searchState := overlay.ToolStateDirect
			searchLabel := "active"
			if !deferredActive {
				searchState = overlay.ToolStateOff
				searchLabel = "idle"
			} else if promoteMode {
				searchLabel = "promote"
			}
			if deferredActive {
				directCount++
				directTok += searchTok
			}
			systemEntries = append(systemEntries, overlay.ToolEntry{
				ID:          searchSchema.Name,
				Name:        searchSchema.Name,
				Source:      "system",
				StateLabel:  searchLabel,
				Tokens:      chat.FormatTokenCount(searchTok),
				Description: searchSchema.Description,
				State:       searchState,
				Managed:     true,
			})

			callSchema := callTool.Schema()
			callTok := core.EstimateToolSchemaTokens(callSchema)
			callState := overlay.ToolStateDirect
			callLabel := "proxy"
			callDesc := "Proxy executor for deferred tools (keeps req.Tools cache-stable). Switch to off to put ToolSearch in promote mode."
			if promoteMode {
				callState = overlay.ToolStateOff
				callLabel = "off"
				callDesc = "Disabled — ToolSearch is in promote mode and loads searched tools directly into req.Tools. Switch to proxy to keep req.Tools cache-stable."
				offCount++
			} else if deferredActive {
				directCount++
				directTok += callTok
			}
			systemEntries = append(systemEntries, overlay.ToolEntry{
				ID:          callSchema.Name,
				Name:        callSchema.Name,
				Source:      "system",
				StateLabel:  callLabel,
				Tokens:      chat.FormatTokenCount(callTok),
				Description: callDesc,
				State:       callState,
			})

			scriptSchema := tool.NewToolScriptTool(tool.ToolScriptConfig{}).Schema()
			scriptTok := core.EstimateToolSchemaTokens(scriptSchema)
			scriptOff := disabled[tool.ToolToolScript]
			scriptState := overlay.ToolStateDirect
			scriptLabel := "codemode"
			scriptDesc := "Sandboxed JS tool orchestrator (Code Mode). Runs async JS (tools.search / await tools.call / Promise.all) across MCP and built-in tools with full permission and hook checks."
			if scriptOff {
				scriptState = overlay.ToolStateOff
				scriptLabel = "off"
				scriptDesc = "Sandboxed JS tool orchestrator (Code Mode). Chains or parallelizes MCP and built-in tools inside Wasm QuickJS and filters large outputs locally."
				offCount++
			} else {
				directCount++
				directTok += scriptTok
			}
			systemEntries = append(systemEntries, overlay.ToolEntry{
				ID:          scriptSchema.Name,
				Name:        scriptSchema.Name,
				Source:      "system",
				StateLabel:  scriptLabel,
				Tokens:      chat.FormatTokenCount(scriptTok),
				Description: scriptDesc,
				State:       scriptState,
			})
		}

		toolEntries := make([]overlay.ToolEntry, 0, len(builtinEntries)+len(systemEntries)+len(mcpEntries))
		toolEntries = append(toolEntries, builtinEntries...)
		toolEntries = append(toolEntries, systemEntries...)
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

		modeTitle := "Direct"
		if decision.Mode == mcp.ExposureDeferred {
			modeTitle = "Deferred"
		}
		var cfgTagParts []string
		if locked {
			cfgTagParts = append(cfgTagParts, fmt.Sprintf("MCP · Session: %s (%s)", modeTitle, decision.Configured))
		} else {
			cfgTagParts = append(cfgTagParts, fmt.Sprintf("MCP · %s (%s)", modeTitle, decision.Configured))
		}
		if decision.TotalTools > 0 {
			toolWord := "tools"
			if decision.TotalTools == 1 {
				toolWord = "tool"
			}
			cfgTagParts = append(cfgTagParts, fmt.Sprintf("%d %s", decision.TotalTools, toolWord))
			if decision.PinnedCount > 0 {
				cfgTagParts = append(cfgTagParts, fmt.Sprintf("★ %d direct", decision.PinnedCount))
			}
			if decision.Mode == mcp.ExposureDeferred && decision.DeferredTokens > 0 {
				cfgTagParts = append(cfgTagParts, fmt.Sprintf("~%s saved", chat.FormatTokenCount(decision.DeferredTokens)))
			} else if decision.TotalTokens > 0 {
				cfgTagParts = append(cfgTagParts, fmt.Sprintf("~%s", chat.FormatTokenCount(decision.TotalTokens)))
			}
		} else {
			cfgTagParts = append(cfgTagParts, "0 MCP tools")
		}

		loading := policy.ResolvedLoading()
		envOverride := strings.TrimSpace(setting.Getenv("MCP_TOOL_LOADING")) != ""
		toolsLimit := policy.DeferToolsLimit()
		pctLimit := policy.DeferPercentLimit()
		loadingVal := string(loading)
		if envOverride {
			loadingVal += " (env)"
		}
		loadingDesc := "Evaluate MCP direct vs deferred on a fresh cache (start, /compact, /model)."
		switch loading {
		case setting.MCPToolLoadingDeferred:
			loadingDesc = "Always defer MCP tools behind ToolSearch (except ★ direct overrides)."
		case setting.MCPToolLoadingDirect:
			loadingDesc = "Always expose enabled MCP tools directly in the model request."
		default:
			if toolsLimit == 0 && pctLimit == 0 {
				loadingDesc = "Both auto limits are off — MCP tools load directly."
			}
		}
		if envOverride {
			loadingDesc = "Overridden by SAN_MCP_TOOL_LOADING. " + loadingDesc
		}
		configItems := []overlay.ToolConfigItem{
			{
				ID:          "tool_loading",
				Label:       "MCP tool loading",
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
			configItems = append(configItems,
				overlay.ToolConfigItem{
					ID:          "defer_tools",
					Label:       "Above tools",
					Value:       toolsVal,
					Description: "Auto-defer when enabled MCP tools exceed this count.",
					Indented:    true,
				},
				overlay.ToolConfigItem{
					ID:          "defer_percent",
					Label:       "Above context",
					Value:       pctVal,
					Description: "Auto-defer when MCP tool schemas exceed this share of the context window.",
					Indented:    true,
				},
			)
		}

		return overlay.ToolsData{
			ToolsTagline:  toolsTagline,
			ConfigTagline: strings.Join(cfgTagParts, " · "),
			Tools:         toolEntries,
			Config:        configItems,
		}
	}

	var panel *overlay.ToolsPanel
	var statusTimer *time.Timer
	flashStatus := func(text string, isErr bool) {
		h.flashPanelStatus(panel, &statusTimer, text, isErr)
	}

	panel = overlay.NewToolsPanel(build(), overlay.ToolsCallbacks{
		OnStepTool: func(entry overlay.ToolEntry, dir int) {
			if entry.Managed {
				flashStatus(entry.Name+" is managed automatically while deferred tools are active", false)
				return
			}

			saveDisabled := func(nowDisabled bool) {
				if h.disabledTools == nil {
					h.disabledTools = make(map[string]bool)
				}
				if nowDisabled {
					h.disabledTools[entry.ID] = true
				} else {
					delete(h.disabledTools, entry.ID)
				}
				if h.settings != nil {
					var ptr *bool
					defaultDisabled := setting.IsDefaultDisabledTool(entry.ID)
					if nowDisabled {
						if !defaultDisabled {
							v := true
							ptr = &v
						}
					} else if defaultDisabled {
						v := false
						ptr = &v
					}
					_ = h.settings.UpdateDisabledToolAt(entry.ID, ptr, setting.ScopeUser)
					_ = h.settings.Reload(h.cwd)
					h.disabledTools = h.settings.DisabledTools()
				}
			}

			// 2-state system tools: ToolCall (proxy ⇄ off) and ToolScript (codemode ⇄ off).
			if entry.ID == tool.ToolToolCall || entry.ID == tool.ToolToolScript {
				nowDisabled := entry.State != overlay.ToolStateOff
				saveDisabled(nowDisabled)
				h.agentReloadPending = true
				h.syncMCPTools()
				panel.Reload(build())
				if entry.ID == tool.ToolToolCall {
					if nowDisabled {
						flashStatus("ToolCall → off (ToolSearch now loads searched tools directly)", false)
					} else {
						flashStatus("ToolCall → proxy (deferred tools stay cache-stable)", false)
					}
					return
				}
				if nowDisabled {
					flashStatus("ToolScript → off", false)
				} else {
					flashStatus("ToolScript → codemode (active on next turn)", false)
				}
				return
			}

			// 3-state tools: direct ⇄ deferred ⇄ off.
			states := []overlay.ToolState{overlay.ToolStateDirect, overlay.ToolStateDeferred, overlay.ToolStateOff}
			nextState := stepChoice(entry.State, states, dir)

			if nextState == overlay.ToolStateOff {
				saveDisabled(true)
				if !entry.IsMCP {
					h.agentReloadPending = true
				}
				h.syncMCPTools()
				panel.Reload(build())
				flashStatus(entry.Name+" → off", false)
				return
			}

			saveDisabled(false)
			var nextPtr *bool
			var label string
			if !entry.IsMCP {
				defaultDef := setting.IsDefaultDeferredTool(entry.ID)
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
				decision := h.mcpExposureDecision()
				if nextState == overlay.ToolStateDirect {
					if decision.Mode == mcp.ExposureDeferred {
						v := false
						nextPtr = &v
						label = "★ " + entry.Name + " → direct"
					} else {
						label = entry.Name + " → direct"
					}
				} else {
					if decision.Mode != mcp.ExposureDeferred {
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
		OnStepConfig: func(id string, dir int) {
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
	h.showWideCard(panel)
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", singular)
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func (h *Host) openMCPPanel() {
	if h.mcp == nil {
		h.addAnnotation(chat.AnnotationWarning, "MCP service unavailable.")
		return
	}

	build := func() overlay.MCPData {
		activeOverrides := h.deferredOverrides()
		disabled := h.effectiveDisabledTools()

		servers := h.mcp.List()
		sort.Slice(servers, func(i, j int) bool { return servers[i].Config.Name < servers[j].Config.Name })

		connectedCount, totalTools, totalSkills, totalPrompts, totalResources := 0, 0, 0, 0, 0
		entries := make([]overlay.MCPServerEntry, 0, len(servers))
		for _, srv := range servers {
			desc := srv.Config.Command
			if desc == "" {
				desc = srv.Config.URL
			}
			if srv.Error != "" {
				desc = "Error: " + srv.Error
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
				ID:          srv.Config.Name,
				Name:        srv.Config.Name,
				Meta:        meta,
				Description: desc,
				Connected:   srv.Status == mcp.StatusConnected,
				Connecting:  srv.Status == mcp.StatusConnecting,
				Error:       srv.Error != "",
			})
		}

		var tagParts []string
		if len(servers) == 0 {
			tagParts = append(tagParts, "no servers configured")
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
		}

		return overlay.MCPData{
			Tagline: strings.Join(tagParts, " · "),
			Servers: entries,
		}
	}

	var panel *overlay.MCPPanel
	var statusTimer *time.Timer
	flashStatus := func(text string, isErr bool) {
		h.flashPanelStatus(panel, &statusTimer, text, isErr)
	}

	panel = overlay.NewMCPPanel(build(), overlay.MCPCallbacks{
		OnConnect: func(srv overlay.MCPServerEntry) {
			if srv.Connecting {
				return
			}
			serverSet := h.mcp
			if serverSet == nil {
				return
			}
			reconnecting := srv.Connected
			if reconnecting {
				serverSet.Disconnect(srv.ID)
			}
			serverSet.SetConnecting(srv.ID, true)
			panel.Reload(build())
			if statusTimer != nil {
				statusTimer.Stop()
				statusTimer = nil
			}
			if reconnecting {
				panel.SetStatus("Reconnecting "+srv.Name+"…", false)
			} else {
				panel.SetStatus("Connecting "+srv.Name+"…", false)
			}
			go func(name string, wasConnected bool) {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				err := serverSet.Connect(ctx, name)
				serverSet.SetConnecting(name, false)
				if err != nil {
					serverSet.SetConnectError(name, err.Error())
				} else {
					serverSet.SetConnectError(name, "")
				}
				if h.engine == nil {
					return
				}
				h.engine.Update(func() {
					if err == nil {
						h.syncMCPTools()
					}
					if any(h.activeOverlayComp) == any(panel) {
						panel.Reload(build())
						if err != nil {
							flashStatus(fmt.Sprintf("%s: %v", name, err), true)
						} else if wasConnected {
							flashStatus("✓ Reconnected "+name, false)
						} else {
							flashStatus("✓ Connected "+name, false)
						}
					}
					h.engine.RequestRender()
				})
			}(srv.ID, reconnecting)
		},
		OnDisconnect: func(srv overlay.MCPServerEntry) {
			if h.mcp == nil || (!srv.Connected && !srv.Connecting) {
				return
			}
			h.mcp.Disconnect(srv.ID)
			h.syncMCPTools()
			panel.Reload(build())
			flashStatus("Disconnected "+srv.Name, false)
		},
		OnCancel: func() {
			if statusTimer != nil {
				statusTimer.Stop()
				statusTimer = nil
			}
			h.dismissOverlay()
		},
	})
	h.showWideCard(panel)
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
