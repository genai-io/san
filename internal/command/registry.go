// Package command provides slash-command metadata, parsing, and matching logic.
// Handler dispatch remains in the tui package since handlers reference the tui model.
package command

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/markdown"

	"gopkg.in/yaml.v3"
)

// Info holds the metadata for a slash command. A command left out of the
// registry (but still handled) is hidden from the catalog.
type Info struct {
	Name        string
	Description string
	// Group places a built-in under a /help heading (see HelpGroups).
	Group string
	// AliasOf names the command this one dispatches to; /help lists the alias
	// beside its target instead of as a separate row.
	AliasOf string
}

// HelpGroups orders the /help headings that built-in commands belong to.
var HelpGroups = []string{"Session", "Model & context", "Agents & automation", "Memory & instructions", "Extensions", "Settings"}

// builtinCommands returns the static set of built-in command metadata.
// This is the single source of truth for command names and descriptions.
func builtinCommands() []Info {
	return []Info{
		{Name: "models", Description: "Select model and manage provider connections", Group: "Model & context"},
		{Name: "blink", Description: "Toggle Blink fast brain & voice (/blink [on|off|voice|speak|model])", Group: "Model & context"},
		{Name: "voice", Description: "Start Push-to-Talk voice input (Ctrl+Y; /voice speak [on|off])", Group: "Model & context"},
		{Name: "clear", Description: "Clear chat history", Group: "Session"},
		{Name: "tree", Description: "Browse session history and switch branches (/tree switch|summarize|label|fork)", Group: "Session"},
		{Name: "export", Description: "Export current branch to HTML (/export [--full-tree] [path])", Group: "Session"},
		{Name: "fork", Description: "Fork current conversation into a new session", Group: "Session"},
		{Name: "resume", Description: "Resume a previous session (/resume named for named sessions only)", Group: "Session"},
		{Name: "tasks", Description: "Inspect background tasks, review approvals and stop a task", Group: "Agents & automation"},
		{Name: "help", Description: "Show available commands", Group: "Settings"},
		{Name: "tools", Description: "Manage available tools (enable/disable)", Group: "Extensions"},
		{Name: "skills", Description: "Manage skills (enable/disable/activate)", Group: "Extensions"},
		{Name: "agents", Description: "Manage available agents (enable/disable)", Group: "Agents & automation"},
		{Name: "identity", Description: "Switch the active persona (/identity <name>, or /identity to open the picker)", Group: "Agents & automation", AliasOf: "persona"},
		{Name: "persona", Description: "Switch the active persona (/persona <name>, or /persona to open the picker)", Group: "Agents & automation"},
		{Name: "context", Description: "Show what fills the context window · /context limit <window> <output> | reset to override it", Group: "Model & context"},
		{Name: "compact", Description: "Summarize conversation to reduce context size", Group: "Model & context"},
		{Name: "btw", Description: "Ask a side question, even mid-turn, without adding it to the conversation", Group: "Session"},
		{Name: "recap", Description: "Recap where this session stands: the goal, now, and the next step", Group: "Session"},
		{Name: "init", Description: "Initialize instruction files (AGENTS.md, local, rules)", Group: "Memory & instructions"},
		{Name: "memory", Description: "Browse instruction files and repository memory (browse/list/show/edit/on/off)", Group: "Memory & instructions"},
		{Name: "reflect", Description: "Configure Auto Memory, Auto Skill, and Recap, or run a memory update", Group: "Memory & instructions"},
		{Name: "mcp", Description: "Manage MCP servers (add/edit/remove/connect/list)", Group: "Extensions"},
		{Name: "plugin", Description: "Manage plugins (list/install/marketplace/enable/disable/info)", Group: "Extensions"},
		{Name: "reload-plugins", Description: "Reload plugins and refresh plugin-backed skills, agents, MCP, and hooks", Group: "Extensions"},
		{Name: "quota", Description: "Show the current model's subscription quota", Group: "Model & context"},
		{Name: "think", Description: "Toggle provider-native thinking effort", Group: "Model & context"},
		{Name: "loop", Description: "Schedule recurring or one-shot prompts and manage loop jobs", Group: "Agents & automation"},
		{Name: "search", Description: "Select search engine for web search", Group: "Model & context"},
		{Name: "settings", Description: "Configure appearance, permissions and other settings", Group: "Settings"},
		{Name: "autopilot", Description: "Configure the autopilot copilot (steers, system prompt, mission)", Group: "Agents & automation"},
		{Name: "goal", Description: "State a goal and let autopilot drive until it's met (/goal <text>, /goal clear)", Group: "Agents & automation"},
		{Name: "trust", Description: "Trust this folder so its own hooks, MCP servers, plugins and allow rules apply", Group: "Settings"},
		{Name: "name", Description: "Name this session and its Desk/peer handle (--role TEXT: what it owns)", Group: "Session"},
		{Name: "desk", Description: "Manage Desk & peer session registration (/desk, /desk off, /desk hold)", Group: "Agents & automation"},
		{Name: "quit", Description: "Exit the application (/exit also works)", Group: "Session"},
	}
}

// ParseCommand splits a slash-command input into the command name, arguments,
// and a boolean indicating whether the input was a command at all.
// This is a pure function with no state dependency.
func ParseCommand(input string) (cmd string, args string, isCmd bool) {
	input = strings.TrimSpace(input)
	if !strings.HasPrefix(input, "/") {
		return "", "", false
	}

	input = strings.TrimPrefix(input, "/")
	parts := strings.SplitN(input, " ", 2)
	cmd = strings.ToLower(parts[0])
	if len(parts) > 1 {
		args = strings.TrimSpace(parts[1])
	}
	return cmd, args, true
}

// ── implementation ─────────────────────────────────────────

// commandScope represents where a custom command was loaded from.
// Higher values have higher priority.
type commandScope int

const (
	scopeUser          commandScope = iota // ~/.san/commands/
	scopeUserPlugin                        // ~/.san/plugins/*/commands/
	scopeProjectPlugin                     // .san/plugins/*/commands/
	scopeProject                           // .san/commands/
	scopeBuiltin                           // embedded in the binary (internal/command/prompts/)
)

// CustomCommand represents a user-defined slash command from
// ~/.san/commands/, .san/commands/, or a plugin's commands/ directory.
// Unlike active skills, custom commands are never injected into the system
// prompt — they only execute when the user explicitly invokes /name.
type CustomCommand struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Namespace   string `yaml:"namespace"`
	FilePath    string
	Body        string // embedded workflow body for builtin commands (FilePath is empty)
	Scope       commandScope
}

// FullName returns the namespaced command name (namespace:name or just name).
func (cc *CustomCommand) FullName() string {
	if cc.Namespace != "" {
		return cc.Namespace + ":" + cc.Name
	}
	return cc.Name
}

// Instructions reads the markdown body (excluding frontmatter) from disk,
// or returns the embedded body for a builtin command.
func (cc *CustomCommand) Instructions() string {
	if cc.FilePath == "" {
		return cc.Body
	}
	_, body, _ := markdown.ParseFrontmatterFile(cc.FilePath)
	return body
}

// service is the internal implementation of Service.
type Registry struct {
	mu                   sync.RWMutex
	cwd                  string
	cachedCustomCommands []CustomCommand
	dynamicInfoProviders []func() []Info
	pluginCommandPaths   func() []PluginCommandPath
}

func (s *Registry) BuiltinNames() map[string]Info {
	cmds := builtinCommands()
	m := make(map[string]Info, len(cmds))
	for _, c := range cmds {
		m[c.Name] = c
	}
	return m
}

func (s *Registry) Get(name string) (Info, bool) {
	// Check builtins first.
	builtins := s.BuiltinNames()
	if info, ok := builtins[name]; ok {
		return info, true
	}
	// Check dynamic providers.
	for _, provider := range s.getDynamicInfoProviders() {
		for _, cmd := range provider() {
			if cmd.Name == name {
				return cmd, true
			}
		}
	}
	// Check custom commands.
	if cmd, ok := s.LookupPromptCommand(name); ok {
		return Info{Name: cmd.FullName(), Description: cmd.Description}, true
	}
	return Info{}, false
}

func (s *Registry) List() []Info {
	seen := make(map[string]bool)
	var all []Info

	for _, cmd := range builtinCommands() {
		all = append(all, cmd)
		seen[cmd.Name] = true
	}

	for _, provider := range s.getDynamicInfoProviders() {
		for _, cmd := range provider() {
			if !seen[cmd.Name] {
				all = append(all, cmd)
				seen[cmd.Name] = true
			}
		}
	}

	for _, cmd := range s.loadAllCustomCommands() {
		name := cmd.FullName()
		if !seen[name] {
			all = append(all, Info{Name: name, Description: cmd.Description})
			seen[name] = true
		}
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].Name < all[j].Name
	})
	return all
}

func (s *Registry) Matching(prefix string) []Info {
	query := strings.ToLower(strings.TrimPrefix(prefix, "/"))
	if strings.Contains(query, " ") {
		return matchingSubcommands(query)
	}
	matches := make([]Info, 0)
	ranks := make(map[string]int)
	add := func(cmd Info) {
		if _, seen := ranks[cmd.Name]; seen {
			return
		}
		if rank := matchRank(strings.ToLower(cmd.Name), query); rank >= 0 {
			matches = append(matches, cmd)
			ranks[cmd.Name] = rank
		}
	}

	for _, cmd := range s.BuiltinNames() {
		add(cmd)
	}
	for _, provider := range s.getDynamicInfoProviders() {
		for _, cmd := range provider() {
			add(cmd)
		}
	}
	for _, cmd := range s.CustomCommands() {
		add(cmd)
	}

	// Closer matches first, so "/se" offers /search and /settings before
	// /release; ties stay alphabetical.
	sort.Slice(matches, func(i, j int) bool {
		ri, rj := ranks[matches[i].Name], ranks[matches[j].Name]
		if ri != rj {
			return ri < rj
		}
		return matches[i].Name < matches[j].Name
	})

	return matches
}

func (s *Registry) LookupPromptCommand(cmd string) (*CustomCommand, bool) {
	commands := s.loadAllCustomCommands()
	for _, c := range commands {
		if c.FullName() == cmd {
			return &c, true
		}
	}
	for _, c := range commands {
		if c.Name == cmd {
			return &c, true
		}
	}
	return nil, false
}

func (s *Registry) CustomCommands() []Info {
	cmds := s.loadAllCustomCommands()
	infos := make([]Info, 0, len(cmds))
	for _, c := range cmds {
		infos = append(infos, Info{
			Name:        c.FullName(),
			Description: c.Description,
		})
	}
	return infos
}

// DynamicCommands lists provider-backed commands such as invocable skills.
func (s *Registry) DynamicCommands() []Info {
	var out []Info
	for _, provider := range s.getDynamicInfoProviders() {
		out = append(out, provider()...)
	}
	return out
}

func (s *Registry) getDynamicInfoProviders() []func() []Info {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]func() []Info(nil), s.dynamicInfoProviders...)
}

// loadAllCustomCommands returns custom commands from all sources, using cache
// when available. The cache is invalidated by Initialize.
func (s *Registry) loadAllCustomCommands() []CustomCommand {
	s.mu.RLock()
	if s.cachedCustomCommands != nil {
		defer s.mu.RUnlock()
		return s.cachedCustomCommands
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cachedCustomCommands != nil {
		return s.cachedCustomCommands
	}
	s.cachedCustomCommands = appendBuiltinPromptCommands(s.loadCustomCommandsFromDisk())
	return s.cachedCustomCommands
}

// appendBuiltinPromptCommands adds the workflows shipped inside the binary,
// unless a disk command already claims the name — user, project, and plugin
// commands override builtins.
func appendBuiltinPromptCommands(cmds []CustomCommand) []CustomCommand {
	taken := make(map[string]struct{}, len(cmds))
	for _, c := range cmds {
		taken[c.Name] = struct{}{}
	}
	for _, b := range builtinPromptCommands() {
		if _, shadowed := taken[b.Name]; !shadowed {
			cmds = append(cmds, b)
		}
	}
	return cmds
}

// loadCustomCommandsFromDisk loads custom commands from all sources in priority order:
// 1. ~/.san/commands/        (user level, lowest priority)
// 2. ~/.san/plugins/*/commands/ (user-plugin)
// 3. .san/plugins/*/commands/   (project-plugin)
// 4. .san/commands/          (project level, highest priority)
// Higher-priority commands override lower-priority ones with the same full name.
func (s *Registry) loadCustomCommandsFromDisk() []CustomCommand {
	cmdMap := make(map[string]CustomCommand)

	homeDir, _ := os.UserHomeDir()
	if homeDir != "" {
		userDir := filepath.Join(confdir.Dir(homeDir), "commands")
		for _, pc := range loadCommandsFromDir(userDir, "", scopeUser) {
			cmdMap[pc.FullName()] = pc
		}
	}

	if s.pluginCommandPaths != nil {
		for _, pp := range s.pluginCommandPaths() {
			pc := loadCustomCommandFile(pp.Path, pp.Namespace)
			if pc != nil {
				if pp.IsProject {
					pc.Scope = scopeProjectPlugin
				} else {
					pc.Scope = scopeUserPlugin
				}
				cmdMap[pc.FullName()] = *pc
			}
		}
	}

	if s.cwd != "" {
		projectDir := filepath.Join(confdir.Dir(s.cwd), "commands")
		for _, pc := range loadCommandsFromDir(projectDir, "", scopeProject) {
			cmdMap[pc.FullName()] = pc
		}
	}

	cmds := make([]CustomCommand, 0, len(cmdMap))
	for _, c := range cmdMap {
		cmds = append(cmds, c)
	}
	sort.Slice(cmds, func(i, j int) bool {
		return cmds[i].FullName() < cmds[j].FullName()
	})
	return cmds
}

// loadCommandsFromDir scans a directory for markdown command files.
func loadCommandsFromDir(dir, defaultNamespace string, scope commandScope) []CustomCommand {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var cmds []CustomCommand
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		pc := loadCustomCommandFile(filepath.Join(dir, entry.Name()), defaultNamespace)
		if pc != nil {
			pc.Scope = scope
			cmds = append(cmds, *pc)
		}
	}
	return cmds
}

// loadCustomCommandFile loads a single custom command from a markdown file.
func loadCustomCommandFile(path, defaultNamespace string) *CustomCommand {
	fm, _, _ := markdown.ParseFrontmatterFile(path)
	if fm == "" {
		return defaultCustomCommand(path, defaultNamespace)
	}
	var cc CustomCommand
	if err := yaml.Unmarshal([]byte(fm), &cc); err != nil {
		return defaultCustomCommand(path, defaultNamespace)
	}
	cc.FilePath = path
	if cc.Name == "" {
		cc.Name = strings.TrimSuffix(filepath.Base(path), ".md")
	}
	if cc.Namespace == "" && defaultNamespace != "" {
		cc.Namespace = defaultNamespace
	}
	return &cc
}

// defaultCustomCommand creates a CustomCommand with defaults derived from the filename.
func defaultCustomCommand(path, defaultNamespace string) *CustomCommand {
	return &CustomCommand{
		Name:      strings.TrimSuffix(filepath.Base(path), ".md"),
		Namespace: defaultNamespace,
		FilePath:  path,
	}
}

// fuzzyMatch returns true if every character in pattern appears in str in order.
// matchRank scores how closely name matches query: 0 exact, 1 prefix, 2 prefix
// of a later word ("gre" in "myplugin:greet"), 3 substring, 4 in-order
// subsequence, -1 no match.
func matchRank(name, query string) int {
	switch {
	case name == query:
		return 0
	case strings.HasPrefix(name, query):
		return 1
	}
	for i, r := range name {
		if (r == '-' || r == ':' || r == '_' || r == ' ') && strings.HasPrefix(name[i+1:], query) {
			return 2
		}
	}
	switch {
	case strings.Contains(name, query):
		return 3
	case fuzzyMatch(name, query):
		return 4
	}
	return -1
}

func fuzzyMatch(str, pattern string) bool {
	for _, r := range pattern {
		var found bool
		_, str, found = strings.Cut(str, string(r))
		if !found {
			return false
		}
	}
	return true
}
