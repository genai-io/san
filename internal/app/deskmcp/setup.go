package deskmcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/infra/atomicfile"
)

const (
	ServerEntryName = "san-desk"

	ScopeUser    = "user"
	ScopeProject = "project"

	skillManagedMarker = "managed-by: san-desk"
	tomlBeginMarker    = "# san-desk:begin"
	tomlEndMarker      = "# san-desk:end"
)

// ClientID identifies a supported external coding agent or IDE.
type ClientID string

const (
	ClientAntigravity ClientID = "antigravity"
	ClientClaude      ClientID = "claude"
	ClientCodex       ClientID = "codex"
	ClientCopilot     ClientID = "copilot"
)

// SupportedClients returns all built-in setup adapters in display order.
func SupportedClients() []ClientID {
	return []ClientID{
		ClientAntigravity,
		ClientClaude,
		ClientCodex,
		ClientCopilot,
	}
}

// ParseClient normalizes common client aliases (e.g. "claude-code", "vscode").
func ParseClient(raw string) (ClientID, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "antigravity", "anti-gravity", "agy":
		return ClientAntigravity, nil
	case "claude", "claude-code", "claudecode":
		return ClientClaude, nil
	case "codex", "openai-codex":
		return ClientCodex, nil
	case "copilot", "github-copilot", "vscode", "vs-code":
		return ClientCopilot, nil
	default:
		return "", fmt.Errorf("unknown client %q (supported: antigravity, claude, codex, copilot; or use --print-config for any MCP client)", raw)
	}
}

// ParseScope validates a setup scope ("user" or "project").
func ParseScope(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ScopeUser:
		return ScopeUser, nil
	case ScopeProject:
		return ScopeProject, nil
	default:
		return "", fmt.Errorf("invalid scope %q (supported: user, project)", raw)
	}
}

// SetupOptions controls install, uninstall, and status operations.
type SetupOptions struct {
	HomeDir    string // defaults to os.UserHomeDir()
	WorkDir    string // defaults to os.Getwd()
	BinaryPath string // defaults to resolved os.Executable() for user scope, "san" for project scope
	Scope      string // "user" (default) or "project"
	NoSkill    bool
	AutoJoin   bool
	DryRun     bool
}

// FileChange describes one file or Desk state action taken (or planned under DryRun).
type FileChange struct {
	Action string // "created", "updated", "removed", "unchanged", "pruned", "note"
	Path   string
	Detail string
}

// SetupResult summarizes all changes for one client.
type SetupResult struct {
	Client  ClientID
	Scope   string
	Changes []FileChange
}

// ClientStatus describes detection and installation status for one client.
type ClientStatus struct {
	Client           ClientID
	Detected         bool
	UserMCPPath      string
	UserMCPInstalled bool
	UserSkillPath    string
	UserSkillFound   bool
	ProjMCPPath      string
	ProjMCPInstalled bool
	ProjSkillPath    string
	ProjSkillFound   bool
}

type configFormat string

const (
	formatJSONMCPServers configFormat = "json-mcpServers"
	formatJSONVSCode     configFormat = "json-vscode-servers"
	formatTOMLCodex      configFormat = "toml-codex"
)

type clientSpec struct {
	id          ClientID
	displayName string
	detect      func(home, cwd string) bool
	mcpPath     func(home, cwd, scope string) string
	mcpFormat   configFormat
	skillPath   func(home, cwd, scope string) string
}

var clientSpecs = map[ClientID]clientSpec{
	ClientAntigravity: {
		id:          ClientAntigravity,
		displayName: "Antigravity",
		detect: func(home, _ string) bool {
			return dirExists(filepath.Join(home, ".gemini", "config")) ||
				dirExists(filepath.Join(home, ".gemini", "antigravity")) ||
				dirExists(filepath.Join(home, ".gemini", "antigravity-cli"))
		},
		mcpPath: func(home, cwd, scope string) string {
			if scope == ScopeProject {
				return filepath.Join(cwd, ".agents", "mcp_config.json")
			}
			return filepath.Join(antigravityUserConfigDir(home), "mcp_config.json")
		},
		mcpFormat: formatJSONMCPServers,
		skillPath: func(home, cwd, scope string) string {
			if scope == ScopeProject {
				return filepath.Join(cwd, ".agents", "skills", ServerEntryName, "SKILL.md")
			}
			return filepath.Join(antigravityUserConfigDir(home), "skills", ServerEntryName, "SKILL.md")
		},
	},
	ClientClaude: {
		id:          ClientClaude,
		displayName: "Claude Code",
		detect: func(home, _ string) bool {
			return dirExists(filepath.Join(home, ".claude")) || fileExists(filepath.Join(home, ".claude.json"))
		},
		mcpPath: func(home, cwd, scope string) string {
			if scope == ScopeProject {
				return filepath.Join(cwd, ".mcp.json")
			}
			return filepath.Join(home, ".claude.json")
		},
		mcpFormat: formatJSONMCPServers,
		skillPath: func(home, cwd, scope string) string {
			if scope == ScopeProject {
				return filepath.Join(cwd, ".claude", "skills", ServerEntryName, "SKILL.md")
			}
			return filepath.Join(home, ".claude", "skills", ServerEntryName, "SKILL.md")
		},
	},
	ClientCodex: {
		id:          ClientCodex,
		displayName: "Codex",
		detect: func(home, _ string) bool {
			return dirExists(filepath.Join(home, ".codex"))
		},
		mcpPath: func(home, cwd, scope string) string {
			if scope == ScopeProject {
				return filepath.Join(cwd, ".codex", "config.toml")
			}
			return filepath.Join(home, ".codex", "config.toml")
		},
		mcpFormat: formatTOMLCodex,
		skillPath: func(home, cwd, scope string) string {
			if scope == ScopeProject {
				return filepath.Join(cwd, ".agents", "skills", ServerEntryName, "SKILL.md")
			}
			return filepath.Join(home, ".codex", "skills", ServerEntryName, "SKILL.md")
		},
	},
	ClientCopilot: {
		id:          ClientCopilot,
		displayName: "GitHub Copilot (VS Code)",
		detect: func(home, _ string) bool {
			return dirExists(vscodeUserDir(home)) || dirExists(filepath.Join(home, ".copilot"))
		},
		mcpPath: func(home, cwd, scope string) string {
			if scope == ScopeProject {
				return filepath.Join(cwd, ".vscode", "mcp.json")
			}
			return filepath.Join(vscodeUserDir(home), "mcp.json")
		},
		mcpFormat: formatJSONVSCode,
		skillPath: func(home, cwd, scope string) string {
			if scope == ScopeProject {
				return filepath.Join(cwd, ".agents", "skills", ServerEntryName, "SKILL.md")
			}
			return filepath.Join(home, ".agents", "skills", ServerEntryName, "SKILL.md")
		},
	},
}

func resolveSetupPaths(opts SetupOptions) (home, cwd, scope string, err error) {
	scope, err = ParseScope(opts.Scope)
	if err != nil {
		return "", "", "", err
	}
	home = strings.TrimSpace(opts.HomeDir)
	if home == "" {
		home, err = os.UserHomeDir()
		if err != nil {
			return "", "", "", fmt.Errorf("resolve home directory: %w", err)
		}
	}
	cwd = strings.TrimSpace(opts.WorkDir)
	if cwd == "" {
		cwd, err = os.Getwd()
		if err != nil {
			return "", "", "", fmt.Errorf("resolve working directory: %w", err)
		}
	}
	return home, cwd, scope, nil
}

func resolveCommand(opts SetupOptions, scope string) string {
	if strings.TrimSpace(opts.BinaryPath) != "" {
		return strings.TrimSpace(opts.BinaryPath)
	}
	// Project-level files may be committed to Git; keep them portable.
	if scope == ScopeProject {
		return "san"
	}
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && strings.TrimSpace(resolved) != "" {
			return resolved
		}
		return exe
	}
	return "san"
}

func serverArgsFor(client ClientID, autoJoin bool) []string {
	args := []string{"desk", "mcp", "serve"}
	if client != "" {
		args = append(args, "--agent", string(client))
	}
	if autoJoin {
		args = append(args, "--auto-join")
	}
	return args
}

// DetectInstalledClients returns built-in clients whose local config directory
// is detected on this machine.
func DetectInstalledClients(opts SetupOptions) ([]ClientID, error) {
	home, cwd, _, err := resolveSetupPaths(opts)
	if err != nil {
		return nil, err
	}
	var out []ClientID
	for _, id := range SupportedClients() {
		if clientSpecs[id].detect(home, cwd) {
			out = append(out, id)
		}
	}
	return out, nil
}

// StatusAll inspects detection and installation status for every supported client.
func StatusAll(opts SetupOptions) ([]ClientStatus, error) {
	home, cwd, _, err := resolveSetupPaths(opts)
	if err != nil {
		return nil, err
	}
	out := make([]ClientStatus, 0, len(SupportedClients()))
	for _, id := range SupportedClients() {
		spec := clientSpecs[id]
		st := ClientStatus{
			Client:        id,
			Detected:      spec.detect(home, cwd),
			UserMCPPath:   spec.mcpPath(home, cwd, ScopeUser),
			UserSkillPath: spec.skillPath(home, cwd, ScopeUser),
			ProjMCPPath:   spec.mcpPath(home, cwd, ScopeProject),
			ProjSkillPath: spec.skillPath(home, cwd, ScopeProject),
		}
		if st.UserMCPPath != "" {
			st.UserMCPInstalled = mcpEntryInstalled(st.UserMCPPath, spec.mcpFormat)
		}
		if st.UserSkillPath != "" {
			st.UserSkillFound = fileExists(st.UserSkillPath)
		}
		if st.ProjMCPPath != "" {
			st.ProjMCPInstalled = mcpEntryInstalled(st.ProjMCPPath, spec.mcpFormat)
		}
		if st.ProjSkillPath != "" {
			st.ProjSkillFound = fileExists(st.ProjSkillPath)
		}
		out = append(out, st)
	}
	return out, nil
}

// InstallClient connects a supported external agent to San Desk at the given scope.
func InstallClient(id ClientID, opts SetupOptions) (SetupResult, error) {
	spec, ok := clientSpecs[id]
	if !ok {
		return SetupResult{}, fmt.Errorf("unsupported client %q", id)
	}
	home, cwd, scope, err := resolveSetupPaths(opts)
	if err != nil {
		return SetupResult{}, err
	}
	if scope == ScopeProject && filepath.Clean(cwd) == filepath.Clean(home) {
		return SetupResult{}, fmt.Errorf("project scope cannot be used from your home directory %s (use --scope user)", home)
	}
	res := SetupResult{Client: id, Scope: scope}

	mcpPath := spec.mcpPath(home, cwd, scope)
	skillPath := spec.skillPath(home, cwd, scope)
	if mcpPath == "" && (opts.NoSkill || skillPath == "") {
		return res, fmt.Errorf("%s does not support %s-scope MCP configuration (use --scope user)", spec.displayName, scope)
	}

	command := resolveCommand(opts, scope)
	args := serverArgsFor(id, opts.AutoJoin)

	if mcpPath != "" {
		action, err := installMCPEntry(mcpPath, spec.mcpFormat, scope, command, args, opts.DryRun)
		if err != nil {
			return res, err
		}
		res.Changes = append(res.Changes, FileChange{
			Action: action,
			Path:   mcpPath,
			Detail: fmt.Sprintf("MCP server %q (%s %s)", ServerEntryName, command, strings.Join(args, " ")),
		})
	} else {
		userMCP := spec.mcpPath(home, cwd, ScopeUser)
		if userMCP != "" && !mcpEntryInstalled(userMCP, spec.mcpFormat) {
			res.Changes = append(res.Changes, FileChange{
				Action: "note",
				Path:   userMCP,
				Detail: fmt.Sprintf("%s MCP config is user-global; also run `san desk setup %s --scope user` so the MCP server is registered", spec.displayName, id),
			})
		}
	}

	if !opts.NoSkill && skillPath != "" {
		action, detail, err := installManagedSkill(skillPath, opts.DryRun)
		if err != nil {
			return res, err
		}
		res.Changes = append(res.Changes, FileChange{
			Action: action,
			Path:   skillPath,
			Detail: detail,
		})
	}
	return res, nil
}

// RemoveClient cleanly uninstalls San Desk integration for a client at the given
// scope and prunes any offline Desk session directories left by that agent.
func RemoveClient(id ClientID, opts SetupOptions) (SetupResult, error) {
	spec, ok := clientSpecs[id]
	if !ok {
		return SetupResult{}, fmt.Errorf("unsupported client %q", id)
	}
	home, cwd, scope, err := resolveSetupPaths(opts)
	if err != nil {
		return SetupResult{}, err
	}
	if scope == ScopeProject && filepath.Clean(cwd) == filepath.Clean(home) {
		return SetupResult{}, fmt.Errorf("project scope cannot be used from your home directory %s (use --scope user)", home)
	}
	res := SetupResult{Client: id, Scope: scope}

	if mcpPath := spec.mcpPath(home, cwd, scope); mcpPath != "" {
		action, err := removeMCPEntry(mcpPath, spec.mcpFormat, scope, opts.DryRun)
		if err != nil {
			return res, err
		}
		res.Changes = append(res.Changes, FileChange{
			Action: action,
			Path:   mcpPath,
			Detail: fmt.Sprintf("MCP server %q", ServerEntryName),
		})
	}

	if !opts.NoSkill {
		if skillPath := spec.skillPath(home, cwd, scope); skillPath != "" {
			if other := sharedSkillStillInUse(id, skillPath, home, cwd, scope); other != "" {
				res.Changes = append(res.Changes, FileChange{
					Action: "unchanged",
					Path:   skillPath,
					Detail: fmt.Sprintf("kept (still used by %s)", other),
				})
			} else {
				action, detail, err := removeManagedSkill(skillPath, scope, opts.DryRun)
				if err != nil {
					return res, err
				}
				res.Changes = append(res.Changes, FileChange{
					Action: action,
					Path:   skillPath,
					Detail: detail,
				})
			}
		}
	}

	if id == ClientAntigravity && scope == ScopeUser {
		legacyDir := filepath.Join(home, ".gemini", "antigravity")
		if antigravityUserConfigDir(home) != legacyDir {
			legacyMCP := filepath.Join(legacyDir, "mcp_config.json")
			if mcpEntryInstalled(legacyMCP, spec.mcpFormat) {
				action, err := removeMCPEntry(legacyMCP, spec.mcpFormat, scope, opts.DryRun)
				if err != nil {
					return res, err
				}
				if action == "removed" {
					res.Changes = append(res.Changes, FileChange{
						Action: action,
						Path:   legacyMCP,
						Detail: fmt.Sprintf("legacy MCP server %q", ServerEntryName),
					})
				}
			}
			if !opts.NoSkill {
				legacySkill := filepath.Join(legacyDir, "skills", ServerEntryName, "SKILL.md")
				if fileExists(legacySkill) {
					action, detail, err := removeManagedSkill(legacySkill, scope, opts.DryRun)
					if err != nil {
						return res, err
					}
					if action == "removed" {
						res.Changes = append(res.Changes, FileChange{
							Action: action,
							Path:   legacySkill,
							Detail: "legacy " + detail,
						})
					}
				}
			}
		}
	}

	// Only prune global ~/.san/desk/sessions/ during user-scope uninstall so
	// project-scope uninstall never mutates user-global Desk state.
	if scope == ScopeUser {
		if opts.DryRun {
			offline := desk.OfflineAgentMembersIn(home, string(id))
			sort.Strings(offline)
			if len(offline) > 0 {
				res.Changes = append(res.Changes, FileChange{
					Action: "pruned",
					Path:   "~/.san/desk/sessions/",
					Detail: fmt.Sprintf("offline %s sessions: %s", id, strings.Join(offline, ", ")),
				})
			}
		} else if pruned := desk.PruneAgentIn(home, string(id)); len(pruned) > 0 {
			sort.Strings(pruned)
			res.Changes = append(res.Changes, FileChange{
				Action: "pruned",
				Path:   "~/.san/desk/sessions/",
				Detail: fmt.Sprintf("removed offline %s sessions: %s", id, strings.Join(pruned, ", ")),
			})
		}
	}

	return res, nil
}

func sharedSkillStillInUse(excluding ClientID, skillPath, home, cwd, scope string) ClientID {
	if skillPath == "" {
		return ""
	}
	for _, other := range SupportedClients() {
		if other == excluding {
			continue
		}
		spec := clientSpecs[other]
		if spec.skillPath(home, cwd, scope) != skillPath {
			continue
		}
		if mcpPath := spec.mcpPath(home, cwd, scope); mcpPath != "" && mcpEntryInstalled(mcpPath, spec.mcpFormat) {
			return other
		}
	}
	return ""
}

func filePermForScope(scope string) os.FileMode {
	if scope == ScopeProject {
		return 0o644
	}
	return 0o600
}

// FormatGenericConfig returns a standard MCP JSON configuration snippet that
// can be pasted into any MCP-compatible client.
func FormatGenericConfig(opts SetupOptions) (string, error) {
	_, _, scope, err := resolveSetupPaths(opts)
	if err != nil {
		return "", err
	}
	cmd := resolveCommand(opts, scope)
	args := serverArgsFor("", opts.AutoJoin)
	payload := map[string]any{
		"mcpServers": map[string]any{
			ServerEntryName: map[string]any{
				"command": cmd,
				"args":    args,
			},
		},
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data) + "\n", nil
}

func mcpEntryInstalled(path string, format configFormat) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	switch format {
	case formatJSONMCPServers:
		return jsonEntryExists(data, "mcpServers", ServerEntryName)
	case formatJSONVSCode:
		return jsonEntryExists(data, "servers", ServerEntryName)
	case formatTOMLCodex:
		return tomlEntryExists(string(data))
	default:
		return false
	}
}

func jsonEntryExists(data []byte, topKey, entry string) bool {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return false
	}
	servers, ok := root[topKey].(map[string]any)
	if !ok {
		return false
	}
	_, exists := servers[entry]
	return exists
}

func installMCPEntry(path string, format configFormat, scope, command string, args []string, dryRun bool) (string, error) {
	switch format {
	case formatJSONMCPServers:
		entry := map[string]any{
			"command": command,
			"args":    args,
		}
		return upsertJSONEntry(path, "mcpServers", ServerEntryName, scope, entry, dryRun)
	case formatJSONVSCode:
		entry := map[string]any{
			"type":    "stdio",
			"command": command,
			"args":    args,
		}
		return upsertJSONEntry(path, "servers", ServerEntryName, scope, entry, dryRun)
	case formatTOMLCodex:
		return upsertTOMLCodexEntry(path, scope, command, args, dryRun)
	default:
		return "", fmt.Errorf("unsupported config format %q", format)
	}
}

func removeMCPEntry(path string, format configFormat, scope string, dryRun bool) (string, error) {
	switch format {
	case formatJSONMCPServers:
		return deleteJSONEntry(path, "mcpServers", ServerEntryName, scope, dryRun)
	case formatJSONVSCode:
		return deleteJSONEntry(path, "servers", ServerEntryName, scope, dryRun)
	case formatTOMLCodex:
		return deleteTOMLCodexEntry(path, scope, dryRun)
	default:
		return "", fmt.Errorf("unsupported config format %q", format)
	}
}

func upsertJSONEntry(path, topKey, entryKey, scope string, entry map[string]any, dryRun bool) (string, error) {
	root := map[string]any{}
	existed := false
	if data, err := os.ReadFile(path); err == nil {
		existed = true
		if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 {
			if err := json.Unmarshal(trimmed, &root); err != nil {
				return "", fmt.Errorf("parse %s: %w", path, err)
			}
			if root == nil {
				root = map[string]any{}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	var servers map[string]any
	if raw, exists := root[topKey]; exists && raw != nil {
		m, ok := raw.(map[string]any)
		if !ok {
			return "", fmt.Errorf("parse %s: %q is not a JSON object", path, topKey)
		}
		servers = m
	} else {
		servers = map[string]any{}
		root[topKey] = servers
	}

	prevJSON, _ := json.Marshal(servers[entryKey])
	nextJSON, _ := json.Marshal(entry)
	if existed && bytes.Equal(prevJSON, nextJSON) {
		return "unchanged", nil
	}
	servers[entryKey] = entry

	action := "updated"
	if !existed {
		action = "created"
	}
	if dryRun {
		return action, nil
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	out = append(out, '\n')
	if err := atomicfile.WriteFile(path, out, filePermForScope(scope)); err != nil {
		return "", err
	}
	return action, nil
}

func deleteJSONEntry(path, topKey, entryKey, scope string, dryRun bool) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "unchanged", nil
		}
		return "", err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return "unchanged", nil
	}
	var root map[string]any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	if root == nil {
		return "unchanged", nil
	}
	servers, ok := root[topKey].(map[string]any)
	if !ok {
		return "unchanged", nil
	}
	if _, exists := servers[entryKey]; !exists {
		return "unchanged", nil
	}
	delete(servers, entryKey)
	if len(servers) == 0 {
		delete(root, topKey)
	}
	if dryRun {
		return "removed", nil
	}
	if len(root) == 0 && scope == ScopeProject {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		switch filepath.Base(filepath.Dir(path)) {
		case ".vscode", ".agents":
			_ = os.Remove(filepath.Dir(path))
		}
		return "removed", nil
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	out = append(out, '\n')
	if err := atomicfile.WriteFile(path, out, filePermForScope(scope)); err != nil {
		return "", err
	}
	return "removed", nil
}

func formatTOMLCodexBlock(command string, args []string) string {
	quotedArgs := make([]string, len(args))
	for i, a := range args {
		quotedArgs[i] = fmt.Sprintf("%q", a)
	}
	var b strings.Builder
	b.WriteString(tomlBeginMarker + "\n")
	b.WriteString("[mcp_servers.san-desk]\n")
	b.WriteString(fmt.Sprintf("command = %q\n", command))
	b.WriteString(fmt.Sprintf("args = [%s]\n", strings.Join(quotedArgs, ", ")))
	b.WriteString(tomlEndMarker + "\n")
	return b.String()
}

func stripTOMLComment(line string) string {
	var inSingle, inDouble, escaped bool
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
		} else if ch == '\'' && !inDouble {
			inSingle = !inSingle
		} else if ch == '#' && !inSingle && !inDouble {
			return strings.TrimSpace(line[:i])
		}
	}
	return strings.TrimSpace(line)
}

func isTOMLSectionHeader(line string) bool {
	cleaned := stripTOMLComment(line)
	return strings.HasPrefix(cleaned, "[") && strings.HasSuffix(cleaned, "]")
}

func isSanDeskTOMLHeader(line string) bool {
	cleaned := stripTOMLComment(line)
	if !strings.HasPrefix(cleaned, "[") || !strings.HasSuffix(cleaned, "]") {
		return false
	}
	inner := strings.TrimSpace(cleaned[1 : len(cleaned)-1])
	for _, prefix := range []string{
		`mcp_servers.san-desk`,
		`mcp_servers."san-desk"`,
		`mcp_servers.'san-desk'`,
	} {
		if inner == prefix || strings.HasPrefix(inner, prefix+".") {
			return true
		}
	}
	return false
}

func tomlEntryExists(content string) bool {
	if strings.Contains(content, tomlBeginMarker) {
		return true
	}
	for _, line := range strings.Split(content, "\n") {
		if isSanDeskTOMLHeader(strings.TrimSpace(line)) {
			return true
		}
	}
	return false
}

func stripTOMLCodexBlock(content string) (string, bool) {
	// First check explicit managed markers.
	if start := strings.Index(content, tomlBeginMarker); start >= 0 {
		if end := strings.Index(content[start:], tomlEndMarker); end >= 0 {
			endIdx := start + end + len(tomlEndMarker)
			if endIdx+1 < len(content) && content[endIdx] == '\r' && content[endIdx+1] == '\n' {
				endIdx += 2
			} else if endIdx < len(content) && content[endIdx] == '\n' {
				endIdx++
			}
			before := strings.TrimRight(content[:start], "\r\n")
			after := strings.TrimLeft(content[endIdx:], "\r\n")
			switch {
			case before == "" && after == "":
				return "", true
			case before == "":
				return after, true
			case after == "":
				return before + "\n", true
			default:
				return before + "\n\n" + after, true
			}
		}
	}

	// Fallback: strip an unmarked [mcp_servers.san-desk] table and its subtables
	// up to the next unrelated [section].
	lines := strings.Split(content, "\n")
	var out []string
	skipping := false
	removed := false
	for _, line := range lines {
		if isSanDeskTOMLHeader(line) {
			skipping = true
			removed = true
			continue
		}
		if skipping && isTOMLSectionHeader(line) {
			skipping = false
		}
		if !skipping {
			out = append(out, line)
		}
	}
	if !removed {
		return content, false
	}
	cleaned := strings.TrimSpace(strings.Join(out, "\n"))
	if cleaned != "" {
		cleaned += "\n"
	}
	return cleaned, true
}

func upsertTOMLCodexEntry(path, scope, command string, args []string, dryRun bool) (string, error) {
	block := formatTOMLCodexBlock(command, args)
	existed := false
	existing := ""
	if data, err := os.ReadFile(path); err == nil {
		existed = true
		existing = string(data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	stripped, _ := stripTOMLCodexBlock(existing)
	var next string
	if strings.TrimSpace(stripped) == "" {
		next = block
	} else {
		next = strings.TrimRight(stripped, "\r\n") + "\n\n" + block
	}
	if existed && next == existing {
		return "unchanged", nil
	}

	action := "updated"
	if !existed {
		action = "created"
	}
	if dryRun {
		return action, nil
	}
	if err := atomicfile.WriteFile(path, []byte(next), filePermForScope(scope)); err != nil {
		return "", err
	}
	return action, nil
}

func deleteTOMLCodexEntry(path, scope string, dryRun bool) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "unchanged", nil
		}
		return "", err
	}
	next, removed := stripTOMLCodexBlock(string(data))
	if !removed {
		return "unchanged", nil
	}
	if dryRun {
		return "removed", nil
	}
	if strings.TrimSpace(next) == "" && scope == ScopeProject {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		_ = os.Remove(filepath.Dir(path))
		return "removed", nil
	}
	if err := atomicfile.WriteFile(path, []byte(next), filePermForScope(scope)); err != nil {
		return "", err
	}
	return "removed", nil
}

const managedSkillContent = `---
name: san-desk
description: Coordinate this coding session with San Desk (local multi-agent control room). Use when starting a task to stay visible on San Desk, reporting milestones, checking for user/Desk directives, or going on standby for Desk dispatch.
metadata:
  managed-by: san-desk
---

# San Desk Coordination

You have access to the ` + "`san-desk`" + ` MCP server. Use it to stay visible in the user's local San Desk control room alongside San and other agents:

1. **Start of task**: Call ` + "`desk_register`" + ` with your current workspace ` + "`cwd`" + ` and a short ` + "`role`" + ` describing the task. Remember the returned ` + "`name`" + `.
2. **While working**: Call ` + "`desk_update`" + ` with ` + "`state: \"working\"`" + `, a short ` + "`detail`" + `, and ` + "`recent_files`" + ` when editing files so San Desk can detect cross-agent file overlaps.
3. **Milestone or completion**: Call ` + "`desk_report`" + ` with a concise Markdown summary, and set ` + "`state: \"idle\"`" + ` with ` + "`summary`" + ` via ` + "`desk_update`" + `.
4. **Incoming directives**: Every ` + "`desk_update`" + ` and ` + "`desk_report`" + ` also returns any queued ` + "`<desk-message>`" + ` directives. You can also call ` + "`desk_poll`" + ` at any time.
5. **Standby mode**: When the user asks you to stay on Desk standby or wait for instructions from San Desk, call ` + "`desk_wait`" + `, execute received directives, report back with ` + "`desk_report`" + `, and wait again.
6. **Finishing up**: Call ` + "`desk_leave`" + ` when the task is completely finished.
`

func installManagedSkill(path string, dryRun bool) (action, detail string, err error) {
	existed := false
	if data, err := os.ReadFile(path); err == nil {
		existed = true
		if string(data) == managedSkillContent {
			return "unchanged", "San Desk coordination skill", nil
		}
		if !strings.Contains(string(data), skillManagedMarker) {
			return "unchanged", "skipped (not managed by san-desk)", nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	action = "updated"
	if !existed {
		action = "created"
	}
	if dryRun {
		return action, "San Desk coordination skill", nil
	}
	if err := atomicfile.WriteFile(path, []byte(managedSkillContent), 0o644); err != nil {
		return "", "", err
	}
	return action, "San Desk coordination skill", nil
}

func removeManagedSkill(path, scope string, dryRun bool) (action, detail string, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "unchanged", "skill not installed", nil
		}
		return "", "", err
	}
	if !strings.Contains(string(data), skillManagedMarker) {
		return "unchanged", "skipped (not managed by san-desk)", nil
	}
	if dryRun {
		return "removed", "managed San Desk skill", nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	_ = os.Remove(filepath.Dir(path))
	if scope == ScopeProject {
		skillsDir := filepath.Dir(filepath.Dir(path))
		if os.Remove(skillsDir) == nil {
			parent := filepath.Dir(skillsDir)
			switch filepath.Base(parent) {
			case ".agents", ".agent", ".claude":
				_ = os.Remove(parent)
			}
		}
	}
	return "removed", "managed San Desk skill", nil
}

func antigravityUserConfigDir(home string) string {
	modern := filepath.Join(home, ".gemini", "config")
	legacy := filepath.Join(home, ".gemini", "antigravity")
	if !dirExists(modern) && fileExists(filepath.Join(legacy, "mcp_config.json")) {
		return legacy
	}
	return modern
}

func vscodeUserDir(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Code", "User")
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			if userHome, err := os.UserHomeDir(); err == nil && filepath.Clean(home) == filepath.Clean(userHome) {
				return filepath.Join(appData, "Code", "User")
			}
		}
		return filepath.Join(home, "AppData", "Roaming", "Code", "User")
	default:
		return filepath.Join(home, ".config", "Code", "User")
	}
}

func dirExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
