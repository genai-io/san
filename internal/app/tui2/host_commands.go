package tui2

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/app/tui/input"
	"github.com/genai-io/san/internal/app/tui2/chat"
	"github.com/genai-io/san/internal/app/tui2/overlay"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/widget"
)

func (h *Host) updateSlashSuggestions(text string) {
	if !strings.HasPrefix(text, "/") || strings.Contains(text, "\n") {
		h.layout.Suggestions.Clear()
		return
	}
	prefix := strings.TrimPrefix(strings.ToLower(text), "/")
	var matches []chat.CommandSuggestion
	seen := make(map[string]bool)

	if h.commands != nil {
		for _, info := range h.commands.Matching(prefix) {
			name := "/" + info.Name
			if seen[name] {
				continue
			}
			seen[name] = true
			matches = append(matches, chat.CommandSuggestion{
				Name:        name,
				Description: info.Description,
			})
		}
	}
	// Also include tui2-native convenience commands when matching a top-level prefix,
	// and /group subcommands when typing "/group ...".
	if !strings.Contains(prefix, " ") {
		for _, extra := range []chat.CommandSuggestion{
			{Name: "/mode", Description: "Toggle Fullscreen / Inline TUI screen mode"},
			{Name: "/theme", Description: "Toggle Dark / Light theme"},
		} {
			if !seen[extra.Name] && strings.HasPrefix(strings.TrimPrefix(extra.Name, "/"), prefix) {
				matches = append(matches, extra)
			}
		}
	} else if strings.HasPrefix(prefix, "group ") {
		frag := strings.TrimPrefix(prefix, "group ")
		for _, sub := range []chat.CommandSuggestion{
			{Name: "/group join", Description: "Join or create a group"},
			{Name: "/group members", Description: "List members in your group"},
			{Name: "/group list", Description: "List every group"},
			{Name: "/group leave", Description: "Leave your current group"},
			{Name: "/group hold", Description: "Hold incoming messages (on|off)"},
			{Name: "/group kick", Description: "Remove a member from the group"},
			{Name: "/group disband", Description: "Disband a group"},
		} {
			leaf := strings.TrimPrefix(sub.Name, "/group ")
			if !seen[sub.Name] && strings.HasPrefix(leaf, frag) {
				matches = append(matches, sub)
			}
		}
	}
	h.layout.Suggestions.SetItems(matches)
}

func (h *Host) completeCommand(text string, row, col int) (widget.Completion, bool) {
	if row != 0 || !strings.HasPrefix(text, "/") {
		return widget.Completion{}, false
	}
	head := text[:min(col, len(text))]
	prefix := strings.TrimPrefix(strings.ToLower(head), "/")
	if h.commands != nil {
		if matches := h.commands.Matching(prefix); len(matches) > 0 {
			full := "/" + matches[0].Name
			if full != head {
				return widget.Completion{Text: full, Offset: len([]rune(head))}, true
			}
		}
	}
	return widget.Completion{}, false
}

func (h *Host) handleSlashCommand(text string) bool {
	cmdName, args, ok := command.ParseCommand(text)
	if !ok {
		return false
	}

	switch cmdName {
	case "quit", "exit":
		h.engine.Stop()
		return true

	case "help":
		h.showHelp()
		return true

	case "clear", "new":
		h.resetConversation()
		return true

	case "tree":
		h.handleTreeCommand(args)
		return true

	case "fork":
		h.forkCurrentSession()
		return true

	case "name":
		h.renameSession(args)
		return true

	case "models", "model":
		h.openModelPicker()
		return true

	case "settings":
		h.openSettingsPanel()
		return true

	case "config":
		h.addNotice(chat.NoticeInfo, "/config is deprecated — use /settings.")
		h.openSettingsPanel()
		return true

	case "skills", "skill":
		h.openSkillsPanel()
		return true

	case "agents", "agent":
		h.openAgentsPanel()
		return true

	case "tools", "tool":
		h.openToolsPanel()
		return true

	case "persona", "identity":
		if args != "" {
			h.applyPersona(args)
		} else {
			h.openPersonaPanel()
		}
		return true

	case "mcp":
		h.handleMCPCommand(args)
		return true

	case "plugin", "plugins":
		h.handlePluginCommand(args)
		return true

	case "reload-plugins":
		h.reloadPlugins()
		return true

	case "search":
		h.openSearchPanel()
		return true

	case "resume":
		if args != "" {
			if err := h.resumeSessionByID(context.Background(), args); err != nil {
				h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to resume %s: %v", args, err))
			}
		} else {
			h.openSessionPicker()
		}
		return true

	case "tasks":
		h.openTaskViewer()
		return true

	case "history":
		h.openHistoryPanel()
		return true

	case "context":
		h.handleContextCommand(args)
		return true

	case "compact":
		h.handleCompactCommand(args)
		return true

	case "btw":
		h.handleBtwCommand(args)
		return true

	case "recap":
		h.handleRecapCommand()
		return true

	case "init":
		h.handleInitCommand(args)
		return true

	case "memory":
		h.handleMemoryCommand(args)
		return true

	case "reflect", "reflection":
		h.handleReflectCommand(args)
		return true

	case "quota":
		h.handleQuotaCommand(args)
		return true

	case "think":
		h.handleThinkCommand(args)
		return true

	case "loop":
		h.handleLoopCommand(args)
		return true

	case "flow":
		h.handleFlowCommand(args)
		return true

	case "autopilot":
		h.openAutopilotPanel()
		return true

	case "goal":
		h.handleGoalCommand(args)
		return true

	case "trust":
		h.handleTrustCommand()
		return true

	case "group":
		h.handleGroupCommand(args)
		return true

	case "mode":
		h.ToggleTUIMode()
		return true

	case "theme":
		h.toggleTheme()
		return true
	}

	// Support invocable enabled skills (/<skill-name> [args]).
	if h.skills != nil {
		if sk, ok := h.skills.Get(cmdName); ok && sk != nil && sk.IsEnabled() {
			prompt := h.skills.SkillInvocationPrompt(sk.FullName())
			if strings.TrimSpace(prompt) != "" {
				userMsg := "/" + sk.FullName()
				if args != "" {
					userMsg += " " + args
				}
				h.submitOrQueue(prompt + "\n\n" + userMsg)
				return true
			}
		}
	}

	// Support custom Markdown & plugin prompt commands from command.Registry.
	if h.commands != nil {
		if custom, ok := h.commands.LookupPromptCommand(cmdName); ok && custom != nil {
			if instructions := custom.Instructions(); strings.TrimSpace(instructions) != "" {
				expanded := command.ExpandTemplate(instructions, args)
				wrapped := command.WrapInvocation(custom.FullName(), expanded)
				if strings.TrimSpace(wrapped) != "" {
					h.submitOrQueue(wrapped)
					return true
				}
			}
		}
	}

	// Don't swallow filesystem paths like /usr/local/bin.
	if strings.Contains(cmdName, "/") {
		return false
	}
	h.addNotice(chat.NoticeWarning, fmt.Sprintf("Unknown command /%s. Type /help for available commands.", cmdName))
	return true
}

func (h *Host) submitOrQueue(prompt string) {
	if h.provider == nil || h.currentModel == nil {
		h.addNotice(chat.NoticeWarning, input.NoProviderMsg)
		h.openModelPicker()
		return
	}
	if h.streaming {
		h.pendingQueue = append(h.pendingQueue, prompt)
		h.layout.Queue.SetItems(h.pendingQueue)
		h.engine.RequestRender()
		return
	}
	h.dispatchTurn(prompt)
}

func (h *Host) showHelp() {
	var b strings.Builder
	b.WriteString("Shortcuts:\n")
	b.WriteString("  Enter send (queues while streaming) · Shift+Enter newline · Shift+Tab permission mode\n")
	b.WriteString("  Ctrl+T thinking effort · Ctrl+E / Ctrl+O expand tools · Ctrl+F search · Ctrl+P palette\n")
	b.WriteString("  Ctrl+D dark/light theme · Ctrl+L clear · Alt+↑/↓ jump prompts · Esc stop · exit/quit\n\n")
	b.WriteString("Commands:\n")
	if h.commands != nil {
		builtins := h.commands.BuiltinNames()
		aliases := make(map[string][]string)
		for _, info := range builtins {
			if info.AliasOf != "" {
				aliases[info.AliasOf] = append(aliases[info.AliasOf], "/"+info.Name)
			}
		}
		for _, g := range command.HelpGroups {
			var rows []command.Info
			for _, info := range builtins {
				if info.Group != g || info.AliasOf != "" {
					continue
				}
				if names := aliases[info.Name]; len(names) > 0 {
					sort.Strings(names)
					info.Description += " (alias " + strings.Join(names, ", ") + ")"
				}
				rows = append(rows, info)
			}
			if len(rows) == 0 {
				continue
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
			b.WriteString("  [" + g + "]\n")
			for _, info := range rows {
				b.WriteString(fmt.Sprintf("    /%-16s %s\n", info.Name, info.Description))
			}
		}
		if skills := h.commands.DynamicCommands(); len(skills) > 0 {
			sort.Slice(skills, func(i, j int) bool { return skills[i].Name < skills[j].Name })
			b.WriteString("  [Skills]\n")
			for _, info := range skills {
				b.WriteString(fmt.Sprintf("    /%-16s %s\n", info.Name, info.Description))
			}
		}
		if customs := h.commands.CustomCommands(); len(customs) > 0 {
			b.WriteString("  [Custom]\n")
			for _, info := range customs {
				b.WriteString(fmt.Sprintf("    /%-16s %s\n", info.Name, info.Description))
			}
		}
	}
	b.WriteString("  [TUI]\n")
	b.WriteString(fmt.Sprintf("    /%-16s %s\n", "mode", "Toggle Fullscreen / Inline TUI screen mode"))
	b.WriteString(fmt.Sprintf("    /%-16s %s\n", "theme", "Toggle Dark / Light theme"))
	h.addNotice(chat.NoticeInfo, strings.TrimRight(b.String(), "\n"))
}

func (h *Host) forkCurrentSession() {
	if h.session == nil || h.sessions == nil {
		h.addNotice(chat.NoticeWarning, "No active session to fork.")
		return
	}
	origID := h.session.ID()
	forked, err := h.session.Fork(context.Background(), session.ForkOptions{})
	if err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Fork failed: %v", err))
		return
	}
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		_ = h.runtime.Stop(context.Background())
	}
	_ = h.session.Close()
	h.session = forked
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Forked conversation to %s. Use /resume to switch back to %s.", forked.ID(), origID))
}

func (h *Host) renameSession(args string) {
	name, role, _ := strings.Cut(args, "--role")
	name, role = strings.TrimSpace(name), strings.Trim(strings.TrimSpace(role), `"'`)
	if name == "" && role == "" {
		h.addNotice(chat.NoticeInfo, "Usage: /name [session-name] [--role TEXT]")
		return
	}
	if h.session == nil {
		h.addNotice(chat.NoticeWarning, "No active session.")
		return
	}
	var out []string
	if name != "" {
		if err := h.session.SetAttrs(context.Background(), session.AttrsPatch{Title: session.SetField(name)}); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to rename session: %v", err))
			return
		}
		out = append(out, "Session renamed to: "+name)
		if g, _ := group.Current(); g != "" && group.ValidName(name) {
			if err := group.Rename(name); err == nil {
				out = append(out, "group member @"+name)
			}
		}
	}
	if role != "" {
		if g, _ := group.Current(); g != "" {
			if err := group.SetRole(role); err != nil {
				h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to set role: %v", err))
				return
			}
			out = append(out, "role: "+role)
		} else {
			out = append(out, "join a group with /group join to publish --role")
		}
	}
	h.addNotice(chat.NoticeSuccess, strings.Join(out, " · "))
}

func (h *Host) openCommandPalette() {
	modeName := "fullscreen"
	if h.engine.Mode() == tui.ModeInline {
		modeName = "inline"
	}
	rows := []overlay.ListRow{
		{ID: "model", Name: "Models & Providers", Meta: "/models", Description: "Switch model, adjust thinking effort, connect or configure providers"},
		{ID: "settings", Name: "Settings", Meta: "/settings", Description: "Appearance, permissions, context bar, git bar, preview lines"},
		{ID: "resume", Name: "Resume Session", Meta: "/resume", Description: "Browse, resume, fork, or delete saved sessions"},
		{ID: "tree", Name: "Session Tree", Meta: "/tree", Description: "Browse and switch branches in this session"},
		{ID: "history", Name: "Session History", Meta: "/history", Description: "Browse turns and expand tool outputs"},
		{ID: "memory", Name: "Memory & Instructions", Meta: "/memory", Description: "Inspect AGENTS.md files and repository auto-memory"},
		{ID: "reflect", Name: "Reflection", Meta: "/reflect", Description: "Configure Auto Memory, Auto Skill, and Recap"},
		{ID: "autopilot", Name: "Autopilot", Meta: "/autopilot", Description: "Configure autopilot steers, continuations, and mission"},
		{ID: "skills", Name: "Skills", Meta: "/skills", Description: "Enable or disable installed skills"},
		{ID: "agents", Name: "Agents", Meta: "/agents", Description: "Enable or disable predefined subagents"},
		{ID: "tools", Name: "Tools", Meta: "/tools", Description: "Enable or disable built-in and MCP tools"},
		{ID: "persona", Name: "Persona", Meta: "/persona", Description: "Switch the active persona"},
		{ID: "mcp", Name: "MCP Servers", Meta: "/mcp", Description: "Connect, refresh, or disconnect MCP servers"},
		{ID: "plugin", Name: "Plugins", Meta: "/plugin", Description: "Enable or disable installed plugins"},
		{ID: "tasks", Name: "Background Tasks", Meta: "/tasks", Description: "Inspect output or stop running tasks"},
		{ID: "loop", Name: "Scheduled Loops", Meta: "/loop", Description: "View or cancel recurring and one-shot loop jobs"},
		{ID: "flow", Name: "Flows", Meta: "/flow", Description: "Inspect saved flow blueprints"},
		{ID: "group", Name: "Session Group", Meta: "/group", Description: "Inspect group members and collaborate across sessions"},
		{ID: "search_eng", Name: "Search Engine", Meta: "/search", Description: "Select web search provider"},
		{ID: "mode", Name: "Toggle Screen Mode", Meta: modeName, Description: "Switch between Fullscreen and Inline TUI modes"},
		{ID: "theme", Name: "Toggle Theme", Meta: h.engine.Theme().Name, Description: "Switch between Dark and Light themes (Ctrl+D)"},
		{ID: "find", Name: "Search Transcript", Meta: "Ctrl+F", Description: "Search and highlight matches in the conversation"},
		{ID: "clear", Name: "Clear Conversation", Meta: "Ctrl+L", Description: "Start a fresh session"},
		{ID: "quit", Name: "Quit San", Meta: "exit", Description: "Exit San cleanly"},
	}

	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:        "✦",
		Title:        "Command Palette",
		Tagline:      "jump to any panel or action",
		Searchable:   true,
		SearchHint:   "Type a panel or command...",
		EmptyMessage: "No matching command",
		Hints:        "↑/↓ navigate · Enter open · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			h.dismissOverlay()
			switch row.ID {
			case "model":
				h.openModelPicker()
			case "settings":
				h.openSettingsPanel()
			case "resume":
				h.openSessionPicker()
			case "tree":
				h.openTreePanel()
			case "history":
				h.openHistoryPanel()
			case "memory":
				h.openMemoryPanel()
			case "reflect":
				h.openReflectPanel()
			case "autopilot":
				h.openAutopilotPanel()
			case "skills":
				h.openSkillsPanel()
			case "agents":
				h.openAgentsPanel()
			case "tools":
				h.openToolsPanel()
			case "persona":
				h.openPersonaPanel()
			case "mcp":
				h.openMCPPanel()
			case "plugin":
				h.openPluginPanel()
			case "tasks":
				h.openTaskViewer()
			case "loop":
				h.openLoopPanel()
			case "flow":
				h.openFlowPanel()
			case "group":
				h.openGroupPanel()
			case "search_eng":
				h.openSearchPanel()
			case "mode":
				h.ToggleTUIMode()
			case "theme":
				h.toggleTheme()
			case "find":
				h.engine.StartSearch()
			case "clear":
				h.resetConversation()
			case "quit":
				h.engine.Stop()
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlay(panel, 76, 80)
}

func (h *Host) showCardOverlay(comp tui.Component, widthPct, maxWidth int) {
	h.showOverlay(comp, tui.OverlayOptions{
		Anchor:          tui.AnchorCenter,
		Width:           tui.Percent(widthPct),
		MinWidth:        48,
		MaxWidth:        maxWidth,
		MaxHeight:       tui.Percent(85),
		Margin:          tui.UniformMargin(1),
		BackdropDim:     true,
		OnBackdropClick: h.dismissOverlay,
	})
}

// isExitRequest delegates to San's canonical exit recognizer ("exit" / "quit").
func isExitRequest(raw string) bool { return input.IsExitRequest(raw) }

// CycleThinkingEffort cycles provider-native thinking effort (Ctrl+T / /think).
func (h *Host) CycleThinkingEffort() {
	if h.provider == nil || h.currentModel == nil || h.store == nil {
		h.showToast("No active model")
		return
	}
	next, ok := llm.NextThinkingEffortForModel(h.provider, h.store, h.currentModel, h.thinkingEffort)
	if !ok {
		h.showToast("Thinking effort not configurable")
		return
	}
	h.thinkingEffort = next
	_ = h.store.SetThinkingEffort(h.currentModel.ModelID, next)
	h.showToast("Thinking: " + next)
}
