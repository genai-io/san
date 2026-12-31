package tui

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/widget"
)

func (h *Host) updateSlashSuggestions(text string) {
	if strings.Contains(text, "\n") {
		h.view.Suggestions.Clear()
		return
	}
	if items, ok := h.deskAtSuggestions(text); ok {
		h.view.Suggestions.SetItems(items)
		return
	}
	profile := h.activeProfile()
	// @file path suggestions when the trailing token starts with '@'.
	if profile.FileAtSuggest {
		if atIdx := fileQueryStart(text); atIdx >= 0 {
			query := text[atIdx+1:]
			matches := matchFileSuggestions(h.cwd, text[:atIdx], query, 12)
			h.view.Suggestions.SetItems(matches)
			return
		}
	}
	if !strings.HasPrefix(text, "/") {
		h.view.Suggestions.Clear()
		return
	}
	prefix := strings.TrimPrefix(strings.ToLower(text), "/")
	var matches []chat.CommandSuggestion
	seen := make(map[string]bool)

	if h.commands != nil {
		for _, info := range h.commands.Matching(prefix) {
			if profile.commandDisabled(info.Name) || (h.isDeskHost() && strings.EqualFold(info.Name, "desk")) {
				continue
			}
			name := "/" + info.Name
			if seen[name] {
				continue
			}
			seen[name] = true
			desc := info.Description
			if name == "/voice" || strings.HasPrefix(name, "/voice ") {
				desc = h.voiceSuggestionDescription(name, desc)
			}
			matches = append(matches, chat.CommandSuggestion{
				Name:        name,
				Description: desc,
			})
		}
	}
	// Also include tui-native convenience commands when matching a top-level prefix.
	if !strings.Contains(prefix, " ") {
		if h.isDeskHost() {
			for _, extra := range []chat.CommandSuggestion{
				{Name: "/brief", Description: "Overview of all attached Desk sessions"},
				{Name: "/attach", Description: "Attach a terminal pane (Rex / tmux) to Desk (/attach [pane-id])"},
				{Name: "/focus", Description: "Focus a session's terminal pane (/focus [member])"},
				{Name: "/autonomy", Description: "Set Desk event autonomy (/autonomy manual|assist|auto)"},
				{Name: "/stop", Description: "Interrupt a running session (/stop <member> or /stop on a member page)"},
				{Name: "/name", Description: "Rename a session or set its role (/name <old> <new> [--role TEXT])"},
				{Name: "/drop", Description: "Remove sessions from Desk (/drop <m1>... or /drop --keep <m1>...)"},
				{Name: "/all", Description: "Broadcast FYI message to all online sessions (no reply storm)"},
				{Name: "/all?", Description: "Broadcast and collect one reply per online session"},
			} {
				if !strings.HasPrefix(strings.TrimPrefix(extra.Name, "/"), prefix) {
					continue
				}
				if seen[extra.Name] {
					for i := range matches {
						if matches[i].Name == extra.Name {
							matches[i].Description = extra.Description
							break
						}
					}
					continue
				}
				seen[extra.Name] = true
				matches = append(matches, extra)
			}
		}
		for _, extra := range []chat.CommandSuggestion{
			{Name: "/mode", Description: "Toggle Fullscreen / Inline TUI screen mode"},
			{Name: "/theme", Description: "Toggle Dark / Light theme"},
		} {
			if profile.commandDisabled(extra.Name) {
				continue
			}
			if !seen[extra.Name] && strings.HasPrefix(strings.TrimPrefix(extra.Name, "/"), prefix) {
				matches = append(matches, extra)
			}
		}
	} else if strings.HasPrefix(prefix, "desk ") && !h.isDeskHost() {
		rawArgs := text[len("/desk "):]
		for _, sub := range deskSuggestionsForHost(rawArgs) {
			if !seen[sub.Name] {
				seen[sub.Name] = true
				matches = append(matches, sub)
			}
		}
	} else if strings.HasPrefix(prefix, "resume ") {
		arg := strings.TrimSpace(strings.TrimPrefix(prefix, "resume "))
		if strings.HasPrefix("named", arg) && !seen["/resume named"] {
			seen["/resume named"] = true
			matches = append(matches, chat.CommandSuggestion{
				Name:        "/resume named",
				Description: "Browse custom-named sessions only",
			})
		}
	}
	h.view.Suggestions.SetItems(matches)
}

func (h *Host) completeCommand(text string, row, col int) (widget.Completion, bool) {
	if row != 0 || !strings.HasPrefix(text, "/") {
		return widget.Completion{}, false
	}
	runes := []rune(text)
	head := string(runes[:min(col, len(runes))])
	prefix := strings.TrimPrefix(strings.ToLower(head), "/")
	if h.commands != nil {
		profile := h.activeProfile()
		for _, m := range h.commands.Matching(prefix) {
			if profile.commandDisabled(m.Name) || (h.isDeskHost() && strings.EqualFold(m.Name, "desk")) {
				continue
			}
			full := "/" + m.Name
			if full != head {
				return widget.Completion{Text: full, Offset: len([]rune(head))}, true
			}
			break
		}
	}
	return widget.Completion{}, false
}

func matchFileSuggestions(cwd, prefixText, query string, limit int) []chat.CommandSuggestion {
	if cwd == "" || limit <= 0 {
		return nil
	}
	lowerQ := strings.ToLower(strings.TrimSpace(query))
	const (
		maxDirs  = 1000
		maxDepth = 5
	)
	type candidate struct {
		rel   string
		isDir bool
		score int
	}
	var cands []candidate
	dirsVisited := 0
	_ = filepath.WalkDir(cwd, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == cwd {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			switch name {
			case ".git", "node_modules", "vendor", ".codegraph", ".next", "dist", "build", "__pycache__":
				return filepath.SkipDir
			}
			dirsVisited++
			if dirsVisited > maxDirs {
				return filepath.SkipDir
			}
		}
		rel, err := filepath.Rel(cwd, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		depth := strings.Count(rel, "/")
		if d.IsDir() && depth >= maxDepth {
			return filepath.SkipDir
		}
		lowerRel := strings.ToLower(rel)
		lowerBase := strings.ToLower(name)
		score := 0
		switch {
		case lowerQ == "":
			if depth > 1 {
				return nil
			}
			score = 10 + depth
		case strings.HasPrefix(lowerRel, lowerQ):
			score = 1
		case strings.HasPrefix(lowerBase, lowerQ):
			score = 2
		case strings.Contains(lowerRel, lowerQ):
			score = 3
		default:
			return nil
		}
		cands = append(cands, candidate{rel: rel, isDir: d.IsDir(), score: score})
		return nil
	})
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score < cands[j].score
		}
		if cands[i].isDir != cands[j].isDir {
			return !cands[i].isDir
		}
		return cands[i].rel < cands[j].rel
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]chat.CommandSuggestion, 0, len(cands))
	for _, c := range cands {
		display := "@" + c.rel
		desc := "file"
		insert := prefixText + "@" + c.rel + " "
		if c.isDir {
			display += "/"
			desc = "dir"
			insert = prefixText + "@" + c.rel + "/"
		}
		out = append(out, chat.CommandSuggestion{
			Name:        display,
			Description: desc,
			Insert:      insert,
			KeepEditing: true,
		})
	}
	return out
}

func (h *Host) handleSlashCommand(text string) bool {
	cmdName, args, ok := command.ParseCommand(text)
	if !ok {
		return false
	}
	if msg := h.activeProfile().disabledCommandReason(cmdName); msg != "" {
		h.addAnnotation(chat.AnnotationInfo, msg)
		return true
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

	case "export":
		h.handleExportCommand(args)
		return true

	case "fork":
		h.forkCurrentSession()
		return true

	case "name":
		h.renameSession(args)
		return true

	case "models", "model":
		if args != "" {
			h.handleModelsCommand(args)
		} else {
			h.openModelPicker()
		}
		return true

	case "settings":
		h.openSettingsPanel()
		return true

	case "config":
		h.addAnnotation(chat.AnnotationInfo, "/config is deprecated — use /settings.")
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
		trimmed := strings.TrimSpace(args)
		switch {
		case strings.EqualFold(trimmed, "named"):
			h.openSessionPickerFiltered(true)
		case trimmed != "":
			if err := h.resumeSessionByID(context.Background(), trimmed); err != nil {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to resume %s: %v", trimmed, err))
			}
		default:
			h.openSessionPicker()
		}
		return true

	case "tasks":
		h.openTaskViewer()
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

	case "voice":
		h.handleVoiceCommand(args)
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

	case "autopilot":
		h.openAutopilotPanel()
		return true

	case "goal":
		h.handleGoalCommand(args)
		return true

	case "trust":
		h.handleTrustCommand()
		return true

	case "desk":
		h.handleDeskCommand(args)
		return true

	case "all":
		if h.isDeskHost() {
			h.runDeskBroadcast(args, false)
			return true
		}
		h.addAnnotation(chat.AnnotationWarning, "/all is only available inside san desk.")
		return true

	case "all?":
		if h.isDeskHost() {
			h.runDeskBroadcast(args, true)
			return true
		}
		h.addAnnotation(chat.AnnotationWarning, "/all? is only available inside san desk.")
		return true

	case "brief":
		if h.isDeskHost() {
			h.handleDeskBriefCommand()
			return true
		}
		h.addAnnotation(chat.AnnotationWarning, "/brief is only available inside san desk.")
		return true

	case "attach":
		h.handleDeskAttachCommand(args)
		return true

	case "focus":
		h.handleDeskFocusCommand(args)
		return true

	case "drop":
		h.handleDeskDropCommand(args)
		return true

	case "stop":
		h.handleDeskStopCommand(args)
		return true

	case "autonomy":
		h.handleDeskAutonomyCommand(args)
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
			prompt, err := sk.InvocationPromptE()
			if err != nil {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Skill /%s failed: %v", sk.FullName(), err))
				return true
			}
			if strings.TrimSpace(prompt) == "" {
				h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Skill /%s has no instructions.", sk.FullName()))
				return true
			}
			userMsg := "/" + sk.FullName()
			if args != "" {
				userMsg += " " + args
			}
			if h.runtime != nil && !h.streaming {
				h.runtime.SetPluginRoot(plugin.FindPluginRootForPath(sk.SkillDir))
			}
			h.submitOrQueueWithDisplay(prompt+"\n\n"+userMsg, userMsg)
			return true
		}
	}

	// Support custom Markdown & plugin prompt commands from command.Registry.
	if h.commands != nil {
		if custom, ok := h.commands.LookupPromptCommand(cmdName); ok && custom != nil {
			if instructions := custom.Instructions(); strings.TrimSpace(instructions) != "" {
				expanded := command.ExpandTemplate(instructions, args)
				wrapped := command.WrapInvocation(custom.FullName(), expanded)
				if strings.TrimSpace(wrapped) != "" {
					display := "/" + custom.FullName()
					if args != "" {
						display += " " + args
					}
					if h.runtime != nil && !h.streaming {
						h.runtime.SetPluginRoot(plugin.FindPluginRootForPath(custom.FilePath))
					}
					h.submitOrQueueWithDisplay(wrapped, display)
					return true
				}
			}
		}
	}

	// Support MCP server prompts as user-controlled slash commands: /mcp__<server>__<prompt> [args...]
	if h.mcp != nil {
		if serverName, promptName, ok := mcp.ParsePromptCommand(cmdName); ok {
			if p, found := h.mcp.LookupPrompt(serverName, promptName); found {
				promptArgs, missing, parseErr := parseMCPPromptSlashArgs(p.Arguments, args)
				if parseErr != nil {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Invalid arguments for /%s: %v", cmdName, parseErr))
					return true
				}
				if len(missing) > 0 {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("/%s requires argument(s): %s", cmdName, strings.Join(missing, ", ")))
					return true
				}
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				res, err := h.mcp.GetPrompt(ctx, serverName, promptName, promptArgs)
				cancel()
				if err != nil {
					h.addAnnotation(chat.AnnotationError, fmt.Sprintf("MCP prompt /%s failed: %v", cmdName, err))
					return true
				}
				expanded := mcp.RenderPromptMessages(res)
				if strings.TrimSpace(expanded) == "" {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("MCP prompt /%s returned no content.", cmdName))
					return true
				}
				wrapped := command.WrapInvocation(cmdName, expanded)
				display := "/" + cmdName
				if strings.TrimSpace(args) != "" {
					display += " " + strings.TrimSpace(args)
				}
				h.submitOrQueueWithDisplay(wrapped, display)
				return true
			}
		}
	}

	// Don't swallow filesystem paths like /usr/local/bin.
	if strings.Contains(cmdName, "/") {
		return false
	}
	h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Unknown command /%s. Type /help for available commands.", cmdName))
	return true
}

func (h *Host) submitOrQueue(prompt string) {
	h.submitOrQueueWithDisplay(prompt, prompt)
}

func (h *Host) submitOrQueueWithDisplay(prompt, display string) {
	if h.provider == nil || h.currentModel == nil {
		h.addAnnotation(chat.AnnotationWarning, noProviderMsg)
		h.openModelPicker()
		return
	}
	if h.streaming {
		queued := display
		if strings.TrimSpace(queued) == "" {
			queued = prompt
		}
		h.enqueuePrompt(queued)
		return
	}
	h.dispatchTurnWithDisplay(prompt, display)
}

func (h *Host) showHelp() {
	var b strings.Builder
	b.WriteString("Shortcuts:\n")
	b.WriteString("  Enter send (queues while streaming) · Shift+Enter newline · Shift+Tab permission mode\n")
	b.WriteString("  Ctrl+V / Alt+V paste (image or text) · Ctrl+T thinking effort · Ctrl+E / Ctrl+O expand tools\n")
	b.WriteString("  Alt+T toggle tasks · Ctrl+F search · Ctrl+P palette · Ctrl+L clear · Alt+↑/↓ jump prompts\n")
	b.WriteString("  Esc stop · Ctrl+D / exit / quit\n\n")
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
	h.addAnnotation(chat.AnnotationInfo, strings.TrimRight(b.String(), "\n"))
}

func (h *Host) forkCurrentSession() {
	h.forkCurrentSessionAt(0, false)
}

func (h *Host) forkCurrentSessionAt(seq uint64, fullTree bool) {
	if h.session == nil || h.sessions == nil {
		h.addAnnotation(chat.AnnotationWarning, "No active session to fork.")
		return
	}
	if h.foregroundBusy() || h.autopilotDeciding {
		h.addAnnotation(chat.AnnotationWarning, "Cannot fork session while busy.")
		return
	}
	origID := h.session.ID()
	forked, err := h.session.Fork(context.Background(), session.ForkOptions{Seq: seq, FullTree: fullTree})
	if err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Fork failed: %v", err))
		return
	}
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		_ = h.runtime.Stop(context.Background())
	}
	h.cancelSessionBackground()
	h.shutdownSessionHooks()
	_ = h.closeActiveSession()
	h.resetSessionScopedState()
	h.contextTokens = 0
	h.cost = llm.CostTotal{}
	h.compressions = 0
	h.session = forked
	if h.tracker != nil {
		_ = h.tracker.SetStorageDir("")
	}
	h.initTaskStorage(forked.ID())
	if h.reminders != nil {
		h.reminders.ResetConversation()
	}
	h.clearDockedPrompt()
	if h.engine != nil {
		h.engine.ClearImages()
	}
	if h.view != nil && h.view.Welcome != nil {
		h.view.Welcome.Invalidate()
	}
	changedCWD := h.syncCWDWithSessionBranch()
	h.releaseDeskOnSwitch()
	h.autoJoinDeskIfConfigured()
	h.rebuildTranscriptFromSession()
	h.restoreSessionMetadata()
	h.bindSessionLifecycle()
	if changedCWD != "" {
		h.noteUntrustedWorkspace(changedCWD)
	}
	if seq > 0 {
		h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Forked node #%d to %s. Use /resume to switch back to %s.", seq, forked.ID(), origID))
	} else {
		h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Forked conversation to %s. Use /resume to switch back to %s.", forked.ID(), origID))
	}
}

func (h *Host) renameSession(args string) {
	if h.isDeskHost() {
		h.handleDeskRenameCommand(args)
		return
	}
	name, role, _ := strings.Cut(args, "--role")
	name, role = strings.TrimSpace(name), strings.Trim(strings.TrimSpace(role), `"'`)
	if name == "" && role == "" {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /name [session-name] [--role TEXT]")
		return
	}
	if h.session == nil {
		h.addAnnotation(chat.AnnotationWarning, "No active session.")
		return
	}
	var out []string
	if name != "" {
		if err := h.session.SetAttrs(context.Background(), session.AttrsPatch{Title: session.SetField(name)}); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to rename session: %v", err))
			return
		}
		out = append(out, "Session renamed to: "+name)
	}
	handleName := ""
	if name != "" && desk.ValidName(name) {
		handleName = name
	}
	if _, inDesk := desk.Current(); inDesk && (handleName != "" || role != "") {
		if err := h.renameDeskMember(handleName, role); err != nil {
			h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Desk rename failed: %v", err))
		} else {
			if handleName != "" {
				out = append(out, "desk: "+handleName)
			}
			if role != "" {
				out = append(out, "role: "+role)
			}
		}
	} else if role != "" {
		out = append(out, "run /desk to publish --role")
	}
	h.addAnnotation(chat.AnnotationSuccess, strings.Join(out, " · "))
}

func (h *Host) openCommandPalette() {
	modeName := "fullscreen"
	if h.engine.Mode() == tui.ModeInline {
		modeName = "inline"
	}
	profile := h.activeProfile()
	allRows := []overlay.ListRow{
		{ID: "/models", Name: "Models & Providers", Meta: "/models", Description: "Switch model, adjust thinking effort, connect or configure providers"},
		{ID: "/settings", Name: "Settings", Meta: "/settings", Description: "Appearance, permissions, context bar, git bar, preview lines"},
		{ID: "/resume", Name: "Resume Session", Meta: "/resume", Description: "Browse, resume, fork, or delete saved sessions"},
		{ID: "/tree", Name: "Session Tree", Meta: "/tree", Description: "Browse history and switch branches in this session"},
		{ID: "/export", Name: "Export Session", Meta: "/export", Description: "Export this session to standalone HTML or JSONL"},
		{ID: "/memory", Name: "Memory & Instructions", Meta: "/memory", Description: "Inspect AGENTS.md files and repository auto-memory"},
		{ID: "/reflect", Name: "Reflection", Meta: "/reflect", Description: "Configure Auto Memory, Auto Skill, and Recap"},
		{ID: "/autopilot", Name: "Autopilot", Meta: "/autopilot", Description: "Configure autopilot steers, continuations, and mission"},
		{ID: "/skills", Name: "Skills", Meta: "/skills", Description: "Enable or disable installed skills"},
		{ID: "/agents", Name: "Agents", Meta: "/agents", Description: "Enable or disable predefined subagents"},
		{ID: "/tools", Name: "Tools", Meta: "/tools", Description: "Enable or disable built-in and MCP tools"},
		{ID: "/persona", Name: "Persona", Meta: "/persona", Description: "Switch the active persona"},
		{ID: "/mcp", Name: "MCP Servers", Meta: "/mcp", Description: "Connect, refresh, or disconnect MCP servers"},
		{ID: "/plugin", Name: "Plugins", Meta: "/plugin", Description: "Enable or disable installed plugins"},
		{ID: "/tasks", Name: "Background Tasks", Meta: "/tasks", Description: "Inspect output or stop running tasks"},
		{ID: "/loop list", Name: "Scheduled Loops", Meta: "/loop", Description: "View or cancel recurring and one-shot loop jobs"},
		{ID: "/search", Name: "Search Engine", Meta: "/search", Description: "Select web search provider"},
		{ID: "/mode", Name: "Toggle Screen Mode", Meta: modeName, Description: "Switch between Fullscreen and Inline TUI modes"},
		{ID: "/theme", Name: "Toggle Theme", Meta: h.engine.Theme().Name, Description: "Switch between Dark and Light themes"},
		{ID: "find", Name: "Search Transcript", Meta: "Ctrl+F", Description: "Search and highlight matches in the conversation"},
		{ID: "/clear", Name: "Clear Conversation", Meta: "Ctrl+L", Description: "Start a fresh session"},
		{ID: "/quit", Name: "Quit San", Meta: "exit", Description: "Exit San cleanly"},
	}
	rows := make([]overlay.ListRow, 0, len(allRows)+3)
	if h.isDeskHost() {
		rows = append(rows,
			overlay.ListRow{ID: "desk-sessions", Name: "Desk Sessions", Meta: "Alt+M", Description: "Switch between Desk and attached sessions"},
			overlay.ListRow{ID: "/brief", Name: "Desk Brief", Meta: "/brief", Description: "Overview of all attached sessions, watches, and file overlaps"},
			overlay.ListRow{ID: "/autonomy", Name: "Desk Autonomy", Meta: "/autonomy", Description: "View or switch Desk event autonomy (manual / assist / auto)"},
		)
	}
	for _, r := range allRows {
		if strings.HasPrefix(r.ID, "/") && profile.commandDisabled(r.ID) {
			continue
		}
		rows = append(rows, r)
	}

	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:          "✦",
		Title:          "Command Palette",
		Tagline:        "jump to any panel or action",
		Searchable:     true,
		ShowInlineDesc: true,
		SearchHint:     "Type a panel or command...",
		EmptyMessage:   "No matching command",
		Hints:          "↑/↓ navigate · Enter open · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			h.dismissOverlay()
			switch row.ID {
			case "find":
				h.engine.StartSearch()
				return
			case "desk-sessions":
				h.openDeskMemberPicker()
				return
			}
			h.handleSlashCommand(row.ID)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
}

const (
	// Unified overlay sizing tiers keep San floating cards visually harmonious
	// while giving conversation-browsing cards (such as /resume) near-fullscreen room.
	cardStandardPct = 84
	cardStandardMax = 92
	cardWidePct     = 88
	cardWideMax     = 102
	cardLargePct    = 98
	cardLargeMax    = 240
)

func (h *Host) showStandardCard(comp tui.Component) {
	h.showCardOverlay(comp, cardStandardPct, cardStandardMax)
}

func (h *Host) showWideCard(comp tui.Component) {
	h.showCardOverlay(comp, cardWidePct, cardWideMax)
}

func (h *Host) showLargeCard(comp tui.Component) {
	h.showCardOverlaySized(comp, cardLargePct, cardLargeMax, 96)
}

func (h *Host) showCardOverlay(comp tui.Component, widthPct, maxWidth int) {
	h.showCardOverlaySized(comp, widthPct, maxWidth, 85)
}

func (h *Host) showCardOverlaySized(comp tui.Component, widthPct, maxWidth, maxHeightPct int) {
	h.showOverlay(comp, tui.OverlayOptions{
		Anchor:          tui.AnchorCenter,
		Width:           tui.Percent(widthPct),
		MinWidth:        48,
		MaxWidth:        maxWidth,
		MaxHeight:       tui.Percent(maxHeightPct),
		Margin:          tui.UniformMargin(1),
		BackdropDim:     true,
		OnBackdropClick: h.dismissOverlay,
	})
}

// CycleThinkingEffort cycles provider-native thinking effort (Ctrl+T / /think).
func (h *Host) CycleThinkingEffort() {
	if h.provider == nil || h.currentModel == nil || h.store == nil {
		h.showStatus("No active model")
		return
	}
	next, ok := llm.NextThinkingEffortForModel(h.provider, h.store, h.currentModel, h.effectiveThinkingEffort())
	if !ok {
		h.showStatus("Thinking effort not configurable")
		return
	}
	h.applyThinkingEffort(next, true)
	h.persistThinkingEffort(next)
}

func (h *Host) handleModelsCommand(rawArgs string) {
	sub, rest, _ := strings.Cut(strings.TrimSpace(rawArgs), " ")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(sub) {
	case "auto", "router", "instruction":
		h.handleModelsAutoCommand(rest)
	default:
		h.addAnnotation(chat.AnnotationInfo, "Usage: /models  |  /models auto [init [project] | reset | <instruction>]")
	}
}

func (h *Host) handleModelsAutoCommand(args string) {
	var settingsInst string
	if h.settings != nil {
		settingsInst = h.settings.Snapshot().AutoInstruction
	}
	if args == "" {
		text, source := setting.ResolveAutoInstruction(h.cwd, settingsInst)
		if text == "" {
			text = llm.DefaultAutoRoutingInstruction
			source = "default"
		}
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Auto instruction (%s):\n%s\n\nCommands: /models auto init [project] · /models auto <text> · /models auto reset", source, text))
		return
	}

	action, rest, _ := strings.Cut(args, " ")
	switch strings.ToLower(action) {
	case "init":
		var scope setting.Scope
		scopeArg := strings.ToLower(strings.TrimSpace(rest))
		switch scopeArg {
		case "", "user":
			scope = setting.ScopeUser
		case "project":
			scope = setting.ScopeProject
		default:
			h.addAnnotation(chat.AnnotationError, "Usage: /models auto init [user | project]")
			return
		}
		path, err := setting.AutoInstructionFilePath(scope, h.cwd)
		if err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to resolve %s path: %v", setting.AutoInstructionFilename, err))
			return
		}
		if _, err := os.Stat(path); err == nil {
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Already exists: %s", path))
			return
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to create directory: %v", err))
			return
		}
		content := llm.DefaultAutoRoutingInstruction + "\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to write %s: %v", path, err))
			return
		}
		if h.reminders != nil {
			h.reminders.RequeueSystemReminders()
		}
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Created %s (edit it to override the default Auto instruction).", path))

	case "reset", "clear":
		if err := setting.UpdateAutoInstructionAt("", setting.ScopeUser); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to reset Auto instruction: %v", err))
			return
		}
		h.reloadSettingsLive()
		if h.reminders != nil {
			h.reminders.RequeueSystemReminders()
		}
		var effectiveSettingsInst string
		if h.settings != nil {
			effectiveSettingsInst = h.settings.Snapshot().AutoInstruction
		}
		if _, source := setting.ResolveAutoInstruction(h.cwd, effectiveSettingsInst); source != "" {
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Cleared user settings.autoInstruction, but %s is still active.", source))
			return
		}
		h.addAnnotation(chat.AnnotationInfo, "Auto instruction reset to default.")

	default:
		if err := setting.UpdateAutoInstructionAt(args, setting.ScopeUser); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to save Auto instruction: %v", err))
			return
		}
		h.reloadSettingsLive()
		if h.reminders != nil {
			h.reminders.RequeueSystemReminders()
		}
		var effectiveSettingsInst string
		if h.settings != nil {
			effectiveSettingsInst = h.settings.Snapshot().AutoInstruction
		}
		if _, source := setting.ResolveAutoInstruction(h.cwd, effectiveSettingsInst); source != "settings.json" && source != "" {
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Saved to settings.json, but %s currently takes precedence.", source))
			return
		}
		h.addAnnotation(chat.AnnotationInfo, "Auto instruction updated.")
	}
}
