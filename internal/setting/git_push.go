package setting

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// GitPushScope names the sole destination of a syntactically bounded push.
// It does not establish that the remote and branch are authorized.
type GitPushScope struct {
	Remote   string
	Branch   string
	FromHEAD bool
}

// InspectGitPush identifies explicit Git pushes, including ones in compound
// commands. Only a standalone foreground push to one named branch can get a
// non-empty scope for Autopilot review.
func InspectGitPush(toolName string, args map[string]any) (GitPushScope, bool) {
	cmd, _ := args["command"].(string)
	switch toolName {
	case "Bash":
		file := parseBashAST(cmd)
		if file == nil || !slices.ContainsFunc(extractCommandsAST(file), func(c parsedCommand) bool {
			return isGitPush(c.Name, c.Args)
		}) {
			return GitPushScope{}, false
		}
	case "PowerShell":
		found := false
		for _, statement := range powerShellStatements(cmd) {
			for i, word := range statement {
				name := filepath.Base(strings.ReplaceAll(unquote(word), `\`, "/"))
				if isGitPush(name, statement[i+1:]) {
					found = true
				}
			}
		}
		if !found {
			return GitPushScope{}, false
		}
	default:
		return GitPushScope{}, false
	}
	if run := args["run_in_background"]; run != nil && run != false {
		return GitPushScope{}, true
	}
	if mode := args["execution_mode"]; mode != nil && mode != "foreground" {
		return GitPushScope{}, true
	}
	return scopedGitPush(toolName, cmd), true
}

func isGitPush(name string, args []string) bool {
	if commandName(name) != "git" {
		return false
	}
	subcommand, _ := gitSubcommandAndArgs(args)
	return unquote(subcommand) == "push" || subcommand == "" && slices.ContainsFunc(args, func(arg string) bool { return unquote(arg) == "push" })
}

var (
	gitRemoteName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	gitBranchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`)
)

// Accept a deliberately literal form, without env changes, Git config flags,
// shell operators or implicit refspecs. The two negative flags bound the
// update even when Git is configured to follow tags or push submodules.
func scopedGitPush(toolName, cmd string) GitPushScope {
	words := strings.FieldsFunc(cmd, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(words) < 4 || words[1] != "push" || words[0] != "git" && (toolName != "PowerShell" || !strings.EqualFold(words[0], "git.exe")) {
		return GitPushScope{}
	}
	var noTags, noSubmodules bool
	args := words[2:]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "--no-follow-tags":
			noTags = true
		case "--recurse-submodules=no", "--no-recurse-submodules":
			noSubmodules = true
		case "-u", "--set-upstream":
		default:
			return GitPushScope{}
		}
		args = args[1:]
	}
	if !noTags || !noSubmodules || len(args) != 2 || !gitRemoteName.MatchString(args[0]) {
		return GitPushScope{}
	}
	source, target, ok := strings.Cut(args[1], ":")
	branch, branchOK := strings.CutPrefix(target, "refs/heads/")
	if !ok || !branchOK || source != "HEAD" && source != target || !gitBranchName.MatchString(branch) {
		return GitPushScope{}
	}
	for part := range strings.SplitSeq(strings.ToLower(branch), "/") {
		switch part {
		case "main", "master", "trunk", "develop", "development", "release", "stable", "production", "prod", "staging":
			return GitPushScope{}
		}
	}
	return GitPushScope{Remote: args[0], Branch: branch, FromHEAD: source == "HEAD"}
}
