package setting

import (
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/tool/perm"
)

// PermissionDecision carries a permission decision together with the reason
// for the decision, enabling callers to log or display why access was
// granted, denied, or requires confirmation.
type PermissionDecision struct {
	Behavior perm.Decision
	Reason   string // e.g. "deny rule: Read(**/.env)", "confirmation: .git/ directory"
	By       perm.Decider
	// Scope describes authorization scope, not config storage. Only runtime
	// session grants set it to "session"; config and mode leave it empty.
	Scope string
	// Judgeable marks a prompt the Autopilot judge may review. Human-only
	// safety checks and explicit ask rules never set it.
	Judgeable bool
}

func decide(b perm.Decision, reason string) PermissionDecision {
	return PermissionDecision{Behavior: b, By: perm.ByPolicy, Reason: reason}
}

func decideGrant(reason string) PermissionDecision {
	return PermissionDecision{Behavior: perm.Permit, By: perm.ByPolicy, Scope: "session", Reason: reason}
}

// ---------------------------------------------------------------------------
// Main permission gate — HasPermissionToUseTool
// ---------------------------------------------------------------------------
//
// Decision pipeline (inspired by Claude Code's hasPermissionsToUseTool):
//
//  1. Deny rules
//  2. Circuit breaker — recursive removal of the filesystem root or the home
//     directory; the one check held even in bypass mode
//  3. BypassPermissions mode → allow everything else
//  4. Confirmation checks (skipped by bypass): human-only safety checks first;
//     judgeable checks (work-discarding git and native zsh syntax) still yield
//     to explicit ask rules, but outrank grants
//  5. Ask rules — an explicit ask outranks any session grant
//  6. Session permissions (runtime overrides)
//  7. Allow rules
//  8. Mode default
//  9. Headless / DontAsk coercion: Ask → Deny

// DenyRule returns the deny rule that matches the call, or "".
func (s *Data) DenyRule(toolName string, args map[string]any) string {
	if pat := matchAnyForm(toolName, args, s.Permissions.Deny); pat != "" {
		return pat
	}
	if toolName == "GenerateImage" {
		return matchReferenceImages(args, s.Permissions.Deny)
	}
	return ""
}

func (s *Data) askRule(toolName string, args map[string]any) string {
	if pat := matchAnyForm(toolName, args, s.Permissions.Ask); pat != "" {
		return pat
	}
	if toolName == "GenerateImage" {
		return matchReferenceImages(args, s.Permissions.Ask)
	}
	return ""
}

func matchReferenceImages(args map[string]any, patterns []string) string {
	if len(patterns) == 0 {
		return ""
	}
	for _, ref := range referenceImagePaths(args) {
		if pat := matchAnyForm("Read", map[string]any{"file_path": ref}, patterns); pat != "" {
			return pat
		}
	}
	return ""
}

func referenceImagePaths(args map[string]any) []string {
	switch raw := args["reference_images"].(type) {
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if p, ok := item.(string); ok {
				if p = strings.TrimSpace(p); p != "" {
					out = append(out, p)
				}
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(raw))
		for _, p := range raw {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	default:
		return nil
	}
}

// matchAnyForm returns the first pattern matching any spelling of the call's
// path (see pathForms), or "". Deny and ask rules use it: a rule on a
// directory must also hold for "dir/../dir/x", "dir//x" and a symlink into it.
func matchAnyForm(toolName string, args map[string]any, patterns []string) string {
	if len(patterns) == 0 {
		return ""
	}
	for _, form := range pathForms(toolName, args) {
		rule := BuildRule(toolName, form)
		for _, pattern := range patterns {
			if MatchesToolPattern(toolName, form, rule, pattern) {
				return pattern
			}
		}
	}
	return ""
}

// pathForms includes the submitted path, its cleaned form, and the resolved
// target when the path is absolute.
func pathForms(toolName string, args map[string]any) []map[string]any {
	forms := []map[string]any{args}
	key := ruleFilePathKey(toolName)
	raw := ruleFilePath(toolName, args)
	if key == "" || raw == "" {
		return forms
	}
	cleaned := filepath.Clean(raw)
	if cleaned != raw {
		form := maps.Clone(args)
		form[key] = cleaned
		forms = append(forms, form)
	}
	if filepath.IsAbs(raw) {
		if resolved := resolvePath(raw); resolved != raw && resolved != cleaned {
			form := maps.Clone(args)
			form[key] = resolved
			forms = append(forms, form)
		}
	}
	return forms
}

func ruleFilePathKey(toolName string) string {
	switch toolName {
	case "Read", "Write", "Edit", "NotebookEdit":
		return "file_path"
	case "GenerateImage":
		return "output_path"
	default:
		return ""
	}
}

func ruleFilePath(toolName string, args map[string]any) string {
	key := ruleFilePathKey(toolName)
	if key == "" {
		return ""
	}
	path, _ := args[key].(string)
	return strings.TrimSpace(path)
}

// cleanPathArgs normalizes the file path before matching an allow rule.
func cleanPathArgs(toolName string, args map[string]any) map[string]any {
	key := ruleFilePathKey(toolName)
	path := ruleFilePath(toolName, args)
	if key != "" && path != "" && filepath.Clean(path) != path {
		args = maps.Clone(args)
		args[key] = filepath.Clean(path)
	}
	return args
}

// HasPermissionToUseTool is the central permission gate that determines
// whether a tool invocation should be allowed, denied, or prompted.
func (s *Data) HasPermissionToUseTool(toolName string, args map[string]any, session *SessionPermissions) PermissionDecision {
	// One coherent view for the whole decision. The agent goroutine runs this
	// while the UI goroutine may be rewriting the posture (mode cycling), and
	// the steps below read the mode, the allowances and the working
	// directories separately — reading them live would let a single decision
	// straddle two postures.
	session = session.Snapshot()

	// ── Step 1: Deny rules ──
	if pattern := s.DenyRule(toolName, args); pattern != "" {
		return decide(perm.Reject, "deny rule: "+pattern)
	}

	// ── Step 2: Circuit breaker ──
	// The one check no mode may skip: a recursive removal of the filesystem
	// root or the home directory. A guard against model error, not policy.
	if reason := CircuitBreakerReason(toolName, args); reason != "" {
		return coerceAsk(decide(perm.Prompt, "circuit breaker: "+reason), session)
	}

	// ── Step 3: BypassPermissions mode ──
	if session != nil && session.Mode == ModeBypassPermissions {
		return decide(perm.Permit, "mode: bypass permissions")
	}

	// ── Step 4: Human-only confirmation checks ──
	confirmation, judgeable := s.confirmationPromptReason(toolName, args, session)
	if confirmation != "" && !judgeable {
		return coerceAsk(decide(perm.Prompt, confirmation), session)
	}

	// ── Step 5: Ask rules ──
	if pattern := s.askRule(toolName, args); pattern != "" {
		return coerceAsk(decide(perm.Prompt, "ask rule: "+pattern), session)
	}
	if confirmation != "" {
		d := decide(perm.Prompt, confirmation)
		d.Judgeable = session != nil && session.Mode == ModeAutoPilot
		return coerceAsk(d, session)
	}

	// ── Step 6: Session permissions ──
	args = cleanPathArgs(toolName, args)
	if session != nil {
		if session.IsToolAllowed(toolName) {
			return decideGrant("session: allow all " + toolName)
		}
		if pattern, ok := MatchAllowList(toolName, args, slices.Collect(maps.Keys(session.AllowedPatterns))); ok {
			return decideGrant("session pattern: " + pattern)
		}
	}

	// ── Step 7: Allow rules ──
	if pattern, ok := MatchAllowList(toolName, args, s.Permissions.Allow); ok {
		return decide(perm.Permit, "allow rule: "+pattern)
	}

	// ── Step 8/9: Mode default + headless coercion ──
	return coerceAsk(modeDefaultDecision(toolName, args, session), session)
}

// confirmationPromptReason reports why a call requires confirmation and whether
// the Autopilot judge may weigh it. Bypass mode skips this step entirely.
func (s *Data) confirmationPromptReason(toolName string, args map[string]any, session *SessionPermissions) (reason string, judgeable bool) {
	if reason, recoverable := ConfirmationTier(toolName, args); reason != "" {
		return "confirmation: " + reason, recoverable
	}

	if session != nil && len(session.WorkingDirectories) > 0 {
		switch toolName {
		case "Edit", "Write":
			if fp, ok := args["file_path"].(string); ok && !isInWorkingDirectory(fp, session.WorkingDirectories) {
				return "outside working directory", false
			}
		case "GenerateImage":
			if outPath := ruleFilePath(toolName, args); outPath != "" && !isInWorkingDirectory(outPath, session.WorkingDirectories) {
				return "outside working directory", false
			}
			for _, ref := range referenceImagePaths(args) {
				if !isInWorkingDirectory(ref, session.WorkingDirectories) {
					return "outside working directory", false
				}
			}
		}
	}
	return "", false
}

// ModeDefault is step 7 of the permission pipeline: the decision for a tool
// when no deny/ask/allow rule matched, decided by the mode alone. Safe tools are
// always permitted; the rest depends on the mode. Exported so the subagent gate
// shares this one mode table instead of carrying its own (perm.Checker).
func ModeDefault(toolName string, mode OperationMode) PermissionDecision {
	if perm.IsSafeTool(toolName) {
		return decide(perm.Permit, "mode: safe tool")
	}

	switch mode {
	case ModeBypassPermissions:
		return decide(perm.Permit, "mode: bypass permissions")
	case ModeAutoAccept:
		if perm.IsEditTool(toolName) {
			return decide(perm.Permit, "mode: accept edits")
		}
		return decide(perm.Prompt, "mode: accept edits requires confirmation")
	case ModeAutoPilot:
		// Edits are auto-approved like accept-edits; non-edit tools fall to a
		// judgeable Prompt — the gray zone the judge judges.
		if perm.IsEditTool(toolName) {
			return decide(perm.Permit, "mode: autopilot (edits)")
		}
		d := decide(perm.Prompt, "mode: autopilot review")
		d.Judgeable = true
		return d
	case ModeReadOnly:
		return decide(perm.Reject, "mode: read-only")
	case ModeDontAsk:
		return decide(perm.Reject, "mode: don't ask (auto-deny)")
	default: // ModeNormal
		return decide(perm.Prompt, "mode: default requires confirmation")
	}
}

// ModeDefaultForCall is ModeDefault with the parsed tool input available:
// a provably read-only Bash invocation (search, listing, git inspection) is
// treated like a safe tool, so it runs without prompting and stays usable in
// read-only (explore) mode. Deny/ask rules and confirmation checks run
// earlier in the pipeline and still override this, except that Bypass
// Permissions deliberately skips confirmation checks after honoring deny rules.
func ModeDefaultForCall(toolName string, args map[string]any, mode OperationMode) PermissionDecision {
	if cmd, ok := args["command"].(string); ok && IsReadOnlyShellCommand(toolName, cmd) {
		return decide(perm.Permit, "mode: read-only "+strings.ToLower(toolName)+" command")
	}
	// Listing scheduled jobs or inspecting subagent status is read-only.
	if toolName == "Cron" {
		if action, ok := args["action"].(string); ok && action == "list" {
			return decide(perm.Permit, "mode: read-only cron listing")
		}
	}
	if toolName == "Subagent" {
		if action, ok := args["action"].(string); ok {
			act := strings.ToLower(strings.TrimSpace(action))
			if act == "inspect" || act == "list" {
				return decide(perm.Permit, "mode: read-only subagent "+act)
			}
		}
	}
	if toolName == "Peer" {
		if action, ok := args["action"].(string); ok {
			act := strings.ToLower(strings.TrimSpace(action))
			if act == "list" || act == "inspect" {
				return decide(perm.Permit, "mode: read-only peer "+act)
			}
		}
	}
	switch toolName {
	case "DeskSession":
		if action, ok := args["action"].(string); ok {
			act := strings.ToLower(strings.TrimSpace(action))
			if act == "status" || act == "inspect" || act == "models" {
				return decide(perm.Permit, "mode: read-only desk session query")
			}
		}
		if mode == ModeReadOnly || mode == ModeDontAsk {
			return ModeDefault(toolName, mode)
		}
		return decide(perm.Permit, "mode: desk session management")
	case "DeskWatch":
		if action, ok := args["action"].(string); ok && strings.ToLower(strings.TrimSpace(action)) == "list" {
			return decide(perm.Permit, "mode: read-only desk watch listing")
		}
		if mode == ModeReadOnly || mode == ModeDontAsk {
			return ModeDefault(toolName, mode)
		}
		return decide(perm.Permit, "mode: desk orchestration tool")
	case "DeskMessage":
		if mode == ModeReadOnly || mode == ModeDontAsk {
			return ModeDefault(toolName, mode)
		}
		return decide(perm.Permit, "mode: desk orchestration tool")
	}
	return ModeDefault(toolName, mode)
}

func modeDefaultDecision(toolName string, args map[string]any, session *SessionPermissions) PermissionDecision {
	mode := ModeNormal
	if session != nil {
		mode = session.Mode
	}
	return ModeDefaultForCall(toolName, args, mode)
}

func coerceAsk(decision PermissionDecision, session *SessionPermissions) PermissionDecision {
	if decision.Behavior != perm.Prompt || session == nil {
		return decision
	}
	if session.Mode == ModeDontAsk {
		return decide(perm.Reject, "mode: don't ask (auto-deny): "+decision.Reason)
	}
	if session.ShouldAvoidPrompts {
		return decide(perm.Reject, "headless: "+decision.Reason)
	}
	return decision
}

// CanApproveByHook checks hook approval eligibility without invoking a hook or approving.
// Precedence is deny rules > safety checks > explicit ask rules > hook approval.
func (s *Data) CanApproveByHook(toolName string, args map[string]any, session *SessionPermissions) bool {
	// Same reason HasPermissionToUseTool snapshots: this runs on the agent
	// goroutine, and the working directories it reads below are rewritten by
	// the UI goroutine whenever the user cycles the mode mid-turn.
	session = session.Snapshot()

	if s.DenyRule(toolName, args) != "" {
		return false
	}
	// A hook cannot vouch for anything a safety check holds — the circuit
	// breaker or either confirmation tier: there is no judge in this path to
	// weigh the recoverable one.
	if CircuitBreakerReason(toolName, args) != "" {
		return false
	}
	if reason, _ := s.confirmationPromptReason(toolName, args, session); reason != "" {
		return false
	}
	return s.askRule(toolName, args) == ""
}

// CheckPermission is a convenience wrapper returning just the behavior.
func (s *Data) CheckPermission(toolName string, args map[string]any, session *SessionPermissions) perm.Decision {
	return s.HasPermissionToUseTool(toolName, args, session).Behavior
}

// BuildRule builds a rule string from a tool name and arguments.
// Format: "Tool(args)"
//
// Different tools extract different parts of args:
//   - Bash: "Bash(command)" where command is the shell command
//   - Read/Write: "Read(file_path)"; Edit: "Edit(path)"
//   - WebFetch: "WebFetch(domain:hostname)"
func BuildRule(toolName string, args map[string]any) string {
	var argStr string

	switch toolName {
	case "Bash":
		// For Bash, use the command with prefix matching support
		if cmd, ok := args["command"].(string); ok {
			// Prefer the first meaningful subcommand so compound commands like
			// "cd repo && git status" build reusable rules.
			if normalized := meaningfulBashCommands(cmd); len(normalized) > 0 {
				argStr = normalized[0]
			} else {
				argStr = normalizeBashCommand(cmd)
			}
		}

	case "Read", "Write", "Edit":
		if fp, ok := args["file_path"].(string); ok {
			argStr = fp
		}

	case "GenerateImage":
		argStr = ruleFilePath(toolName, args)

	case "PowerShell":
		// The whole command, so a grant covers exactly the command approved.
		// An empty argument would match every PowerShell call.
		if cmd, ok := args["command"].(string); ok {
			argStr = normalizePowerShell(cmd)
		}

	case "WebFetch":
		// For WebFetch, extract domain from URL
		if u, ok := args["url"].(string); ok {
			if parsed, err := url.Parse(u); err == nil {
				argStr = "domain:" + parsed.Host
			} else {
				argStr = u
			}
		}

	case "Skill":
		// For Skill, use the skill name
		// Supports patterns like "Skill(git:*)", "Skill(test-skill)"
		if s, ok := args["skill"].(string); ok {
			argStr = s
		}

	default:
		// Generic: try common field names
		if fp, ok := args["file_path"].(string); ok {
			argStr = fp
		} else if p, ok := args["path"].(string); ok {
			argStr = p
		} else if p, ok := args["pattern"].(string); ok {
			argStr = p
		}
	}

	return toolName + "(" + argStr + ")"
}

// normalizeBashCommand normalizes a bash command for pattern matching.
// Examples:
//   - "npm install lodash" -> "npm:install lodash"
//   - "git commit -m 'msg'" -> "git:commit -m 'msg'"
//   - "ls -la" -> "ls:-la"
//   - "/bin/rm -rf foo" -> "rm:-rf foo" (strips path prefix)
func normalizeBashCommand(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return ""
	}
	parts := strings.SplitN(cmd, " ", 2)

	// Get the base command (without path)
	baseCmd := filepath.Base(parts[0])

	if len(parts) == 1 {
		return baseCmd
	}

	// Return "command:rest"
	return baseCmd + ":" + parts[1]
}

func normalizeParsedCommand(cmd parsedCommand) string {
	if cmd.Name == "" {
		return ""
	}
	if len(cmd.Args) == 0 {
		return cmd.Name
	}
	return cmd.Name + ":" + strings.Join(cmd.Args, " ")
}

func normalizedBashCommands(cmd string) []string {
	if file := parseBashAST(cmd); file != nil {
		parsed := extractCommandsAST(file)
		normalized := make([]string, 0, len(parsed))
		for _, subCmd := range parsed {
			if n := normalizeParsedCommand(subCmd); n != "" {
				normalized = append(normalized, n)
			}
		}
		if len(normalized) > 0 {
			return normalized
		}
	}

	rawCommands := extractBashCommands(cmd)
	normalized := make([]string, 0, len(rawCommands))
	for _, subCmd := range rawCommands {
		if n := normalizeBashCommand(subCmd); n != "" {
			normalized = append(normalized, n)
		}
	}
	return normalized
}

func meaningfulBashCommands(cmd string) []string {
	normalized := normalizedBashCommands(cmd)
	if len(normalized) <= 1 {
		return normalized
	}

	filtered := make([]string, 0, len(normalized))
	for _, subCmd := range normalized {
		if subCmd == "cd" || strings.HasPrefix(subCmd, "cd:") {
			continue
		}
		filtered = append(filtered, subCmd)
	}
	if len(filtered) > 0 {
		return filtered
	}
	return normalized
}

func bashRuleForms(cmd string) []string {
	forms := make([]string, 0, 8)
	seen := make(map[string]bool)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		forms = append(forms, s)
	}

	for _, raw := range extractBashCommands(cmd) {
		add(raw)
	}
	for _, normalized := range normalizedBashCommands(cmd) {
		add(normalized)
	}
	return forms
}

// bashSubcommandRuleForms returns the allow-rule forms for each subcommand,
// naming the executable as written (a git rule must not cover ./x/git); nil
// when the command does not parse or expands at run time.
func bashSubcommandRuleForms(cmd string) [][]string {
	if nativeZshReviewReason(cmd) != "" {
		return nil
	}
	file := parseBashAST(cmd)
	if file == nil || expandsAtRunTime(file) {
		return nil
	}
	parsed := extractCommandsAST(file)
	result := make([][]string, 0, len(parsed))
	for _, subCmd := range parsed {
		subCmd.Name = subCmd.Argv0
		forms := []string{subCmd.String()}
		if normalized := normalizeParsedCommand(subCmd); normalized != "" && normalized != forms[0] {
			forms = append(forms, normalized)
		}
		result = append(result, forms)
	}
	return result
}

// extractBashCommands extracts individual commands from a chained bash command.
// It splits on && and ; to get each command separately.
func extractBashCommands(cmd string) []string {
	var commands []string

	// Split on && first, then on ;
	for part := range strings.SplitSeq(cmd, "&&") {
		for subPart := range strings.SplitSeq(part, ";") {
			trimmed := strings.TrimSpace(subPart)
			if trimmed != "" {
				commands = append(commands, trimmed)
			}
		}
	}

	return commands
}

// MatchesToolPattern reports whether a tool invocation matches a permission
// pattern. For Bash deny/ask checks, any matching subcommand is enough. Bash
// allow checks must use matchAllowPatterns, which requires every subcommand to
// be covered by the allow set.
func MatchesToolPattern(toolName string, args map[string]any, rule, pattern string) bool {
	if toolName == "PowerShell" {
		cmd, _ := args["command"].(string)
		return matchPowerShellDeny(cmd, pattern)
	}
	if path := ruleFilePath(toolName, args); path != "" {
		name, glob := parseRule(pattern)
		if name != toolName {
			return false
		}
		path = strings.TrimPrefix(filepath.ToSlash(path), "./")
		glob = strings.TrimPrefix(filepath.ToSlash(glob), "./")
		if dir, ok := strings.CutSuffix(glob, "/**"); ok && !strings.ContainsAny(dir, "*?") {
			return path == dir || strings.HasPrefix(path, dir+"/")
		}
		return matchGlob(path, glob)
	}
	if toolName == "Bash" && isBareShellRule(pattern) {
		return true
	}
	if MatchRule(rule, pattern) {
		return true
	}

	if toolName != "Bash" {
		return false
	}

	cmd, ok := args["command"].(string)
	if !ok || cmd == "" {
		return false
	}

	for _, form := range bashRuleForms(cmd) {
		if MatchRule("Bash("+form+")", pattern) {
			return true
		}
	}

	return false
}

// MatchAllowList reports whether (toolName, args) matches the allow list.
// For Bash the contract is stricter than MatchesToolPattern: every parsed
// subcommand must independently be covered by at least one pattern. Returns
// the first matching pattern (or "" when no match).
//
// Use this for allow-rule evaluation. Use MatchesToolPattern for deny / ask
// where any-subcommand match is the right semantic.
func MatchAllowList(toolName string, args map[string]any, patterns []string) (string, bool) {
	if len(patterns) == 0 {
		return "", false
	}
	if toolName == "PowerShell" {
		cmd, _ := args["command"].(string)
		for _, pattern := range patterns {
			if matchPowerShellAllow(cmd, pattern) {
				return pattern, true
			}
		}
		return "", false
	}
	if toolName == "Bash" {
		if i := slices.IndexFunc(patterns, isBareShellRule); i >= 0 {
			return patterns[i], true
		}
	}
	if toolName != "Bash" {
		rule := BuildRule(toolName, args)
		for _, pattern := range patterns {
			if MatchesToolPattern(toolName, args, rule, pattern) {
				return pattern, true
			}
		}
		return "", false
	}

	cmd, ok := args["command"].(string)
	if !ok || strings.TrimSpace(cmd) == "" {
		return "", false
	}
	subcommands := bashSubcommandRuleForms(cmd)
	if len(subcommands) == 0 {
		return "", false
	}

	var firstMatch string
	for _, forms := range subcommands {
		matched := ""
		for _, pattern := range patterns {
			for _, form := range forms {
				if MatchRule("Bash("+form+")", pattern) {
					matched = pattern
					break
				}
			}
			if matched != "" {
				break
			}
		}
		if matched == "" {
			return "", false
		}
		if firstMatch == "" {
			firstMatch = matched
		}
	}
	return firstMatch, true
}

// CircuitBreakerReason returns a non-empty reason when the call is the one
// thing no mode may run silently: a recursive removal of the filesystem root
// or the home directory. It is the only check bypass mode cannot skip — a
// circuit breaker against model error, not a permission policy.
func CircuitBreakerReason(toolName string, args map[string]any) string {
	if cmd, ok := shellCommandArg("Bash", toolName, args); ok && isRootOrHomeRemoval(cmd) {
		return "removal targets the filesystem root or home directory"
	}
	if cmd, ok := shellCommandArg("PowerShell", toolName, args); ok && isPowerShellRootOrHomeRemoval(cmd) {
		return "removal targets a drive root or the home directory"
	}
	return ""
}

// ConfirmationTier reports why a call is held and whether Autopilot may
// review it. Gates without a judge must still respect either tier.
func ConfirmationTier(toolName string, args map[string]any) (reason string, judgeable bool) {
	if reason := UnrecoverableReason(toolName, args); reason != "" {
		return reason, false
	}
	if reason := RecoverableReason(toolName, args); reason != "" {
		return reason, true
	}
	if cmd, ok := shellCommandArg("Bash", toolName, args); ok {
		if reason := nativeZshReviewReason(cmd); reason != "" {
			return reason, true
		}
	}
	return "", false
}

// RecoverableReason is the recoverable confirmation tier (work-discarding git
// commands) — the tier the AutoPilot judge may weigh and bypass mode skips.
func RecoverableReason(toolName string, args map[string]any) string {
	if cmd, ok := shellCommandArg("Bash", toolName, args); ok && isGitDiscardingCommand(cmd) {
		return "git command that discards work"
	}
	if cmd, ok := shellCommandArg("PowerShell", toolName, args); ok && powerShellGitDiscarding(cmd) {
		return "git command that discards work"
	}
	return ""
}

// UnrecoverableReason reports confirmation checks that Autopilot cannot waive,
// such as destructive commands or sensitive paths. Bypass mode skips these
// checks, but not the circuit breaker.
func UnrecoverableReason(toolName string, args map[string]any) string {
	switch toolName {
	case "Edit", "Write", "NotebookEdit":
		if fp, ok := args["file_path"].(string); ok {
			if reason := isSensitivePath(fp); reason != "" {
				return reason
			}
		}
	case "GenerateImage":
		if outPath := ruleFilePath(toolName, args); outPath != "" {
			if reason := isSensitivePath(outPath); reason != "" {
				return reason
			}
		}
		for _, ref := range referenceImagePaths(args) {
			if reason := isSensitivePath(ref); reason != "" {
				return reason
			}
		}
	case "Bash":
		if cmd, ok := shellCommandArg("Bash", toolName, args); ok {
			if isDestructiveCommand(cmd) {
				return "destructive command"
			}
			if reason := checkBashSecurity(cmd); reason != "" {
				return reason
			}
		}
	case "PowerShell":
		if cmd, ok := shellCommandArg("PowerShell", toolName, args); ok && isDestructivePowerShellCommand(cmd) {
			return "destructive command"
		}
	case "DeskSession":
		if modeArg, ok := args["mode"].(string); ok {
			if m, valid := ParseOperationMode(modeArg); valid && m == ModeBypassPermissions {
				return "escalating a session to bypass permissions (yolo)"
			}
		}
	}
	return ""
}

// shellCommandArg extracts the command of a call to the shell tool named
// shell (Bash or PowerShell).
func shellCommandArg(shell, toolName string, args map[string]any) (string, bool) {
	if toolName != shell {
		return "", false
	}
	cmd, ok := args["command"].(string)
	return cmd, ok
}

// MatchRule checks if a rule matches a pattern.
// Rule format: "Tool(args)"
// Pattern format: "Tool(pattern)" where pattern supports:
//   - "*" matches any sequence of characters
//   - "**" matches any sequence including path separators
//   - "domain:" prefix for WebFetch domain matching
func MatchRule(rule, pattern string) bool {
	// Parse rule
	toolRule, argsRule := parseRule(rule)
	toolPat, argsPat := parseRule(pattern)

	// Tool names must match exactly
	if toolRule != toolPat {
		return false
	}

	// Match arguments using glob-like patterns
	return matchGlob(argsRule, argsPat)
}

// parseRule parses a rule string into tool name and arguments.
// "Bash(npm install)" -> ("Bash", "npm install")
func parseRule(s string) (tool, args string) {
	tool, args, found := strings.Cut(s, "(")
	if !found {
		return s, ""
	}
	return tool, strings.TrimSuffix(args, ")")
}

// matchGlob performs glob-like pattern matching.
// Supports:
//   - "*" matches any sequence of non-separator characters
//   - "**" matches any sequence including separators (path components)
//   - "?" matches a single character
//   - Exact string matching
func matchGlob(str, pattern string) bool {
	// Empty pattern matches empty string
	if pattern == "" {
		return str == ""
	}

	// Handle "**" pattern (matches everything)
	if pattern == "**" {
		return true
	}

	// Handle patterns with "**" (double star - matches any path)
	if strings.Contains(pattern, "**") {
		// Split on "**" and match each segment
		segments := strings.Split(pattern, "**")

		if len(segments) == 2 {
			prefix := segments[0]
			suffix := segments[1]

			// Remove leading/trailing slashes from segments for flexibility
			prefix = strings.TrimSuffix(prefix, "/")
			suffix = strings.TrimPrefix(suffix, "/")

			// Check prefix matches start
			if prefix != "" && !strings.HasPrefix(str, prefix) {
				return false
			}

			// Check suffix matches end (using simple glob for suffix like "*.go")
			if suffix != "" {
				// For suffix matching, we need to find if any suffix of the string matches the pattern
				// e.g., "*.go" should match "file.go" in "/path/to/file.go"
				// e.g., ".env.*" should match ".env.local" in "/path/to/.env.local"

				// Get the filename or last component if suffix looks like a filename pattern
				// For patterns like ".env.*" or "*.go", match against the basename
				if strings.Contains(suffix, "*") {
					// If the pattern looks like a filename (starts with . or contains .), try matching against the last path component
					// Get the last path component of the string
					lastSlash := strings.LastIndex(str, "/")
					var filename string
					if lastSlash >= 0 {
						filename = str[lastSlash+1:]
					} else {
						filename = str
					}

					// Try matching the filename against the suffix pattern
					if matchSimpleWildcard(filename, suffix) {
						return true
					}

					// Also try matching the whole remaining path (for patterns like "test/*.go")
					remaining := str
					if prefix != "" {
						remaining = strings.TrimPrefix(str, prefix)
						remaining = strings.TrimPrefix(remaining, "/")
					}
					return matchSimpleWildcard(remaining, suffix)
				}
				return strings.HasSuffix(str, suffix)
			}

			return true
		}
	}

	// Handle simple wildcard patterns
	if strings.Contains(pattern, "*") || strings.Contains(pattern, "?") {
		return matchSimpleWildcard(str, pattern)
	}

	// Exact match
	return str == pattern
}

// matchSimpleWildcard matches a string against a pattern with * and ? wildcards.
// * matches any sequence of characters (including empty)
// ? matches exactly one character
func matchSimpleWildcard(str, pattern string) bool {
	// Use dynamic programming approach
	s, p := 0, 0
	starIdx, matchIdx := -1, 0

	for s < len(str) {
		if p < len(pattern) && (pattern[p] == '?' || pattern[p] == str[s]) {
			// Characters match or pattern has ?
			s++
			p++
		} else if p < len(pattern) && pattern[p] == '*' {
			// Found *, mark the position
			starIdx = p
			matchIdx = s
			p++
		} else if starIdx != -1 {
			// Mismatch after *, backtrack
			p = starIdx + 1
			matchIdx++
			s = matchIdx
		} else {
			// Hard mismatch
			return false
		}
	}

	// Check remaining pattern characters are all *
	for p < len(pattern) {
		if pattern[p] != '*' {
			return false
		}
		p++
	}

	return true
}
