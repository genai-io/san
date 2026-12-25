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
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/search"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/subagent"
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

// ── /loop, /group panels ────────────────────────────────────────────────────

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
	h.showStandardCard(panel)
}

// ── /skills, /agents, /tools, /persona, /mcp, /plugin, /search ──────────────

func skillScopeIsUser(s skill.SkillScope) bool {
	switch s {
	case skill.ScopeClaudeUser, skill.ScopeUserPlugin, skill.ScopeUser:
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
			if skillScopeIsPlugin(sk.Scope) && sk.Namespace != "" {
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

func (h *Host) openToolsPanel() {
	if h.tools == nil {
		h.addAnnotation(chat.AnnotationWarning, "Tool registry unavailable.")
		return
	}
	h.openToggleListPanel("⚒", "Tools", "built-in and MCP tools available to the model", "Type to filter tools...", "No tools registered",
		func() []overlay.ListRow {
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
		},
		func(row overlay.ListRow) (string, error) {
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
			return toggleStateLabel(row.Name, !nowDisabled), nil
		})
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

func (h *Host) openMCPPanel() {
	if h.mcp == nil {
		h.addAnnotation(chat.AnnotationWarning, "MCP service unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		servers := h.mcp.List()
		rows := make([]overlay.ListRow, len(servers))
		for i, srv := range servers {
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
				Meta:        fmt.Sprintf("%s · %d tools", srv.Status, len(srv.Tools)),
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
			if key == "disconnect" {
				h.mcp.Disconnect(row.ID)
				h.syncMCPTools()
				panel.Reload(build())
				panel.SetStatus("Disconnected "+row.Name, false)
				return
			}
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
						h.syncMCPTools()
						panel.SetStatus("✓ Connected "+name, false)
					}
					h.engine.RequestRender()
				})
			}(row.ID)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showWideCard(panel)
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
