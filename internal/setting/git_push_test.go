package setting

import (
	"strings"
	"testing"
)

func TestInspectGitPush(t *testing.T) {
	const bounded = "git push --no-follow-tags --recurse-submodules=no origin HEAD:refs/heads/feat/preview"
	for _, tt := range []struct {
		name, tool, command string
		detected, scoped    bool
		background          bool
	}{
		{name: "Bash", tool: "Bash", command: bounded, detected: true, scoped: true},
		{name: "PowerShell", tool: "PowerShell", command: "git.exe" + strings.TrimPrefix(bounded, "git"), detected: true, scoped: true},
		{name: "tracking setup", tool: "Bash", command: strings.Replace(bounded, "push ", "push -u ", 1), detected: true, scoped: true},
		{name: "implicit scope", tool: "Bash", command: "git push origin feat/preview", detected: true},
		{name: "follow tags", tool: "Bash", command: strings.Replace(bounded, "--no-follow-tags ", "", 1), detected: true},
		{name: "force with lease", tool: "Bash", command: strings.Replace(bounded, "push ", "push --force-with-lease ", 1), detected: true},
		{name: "force refspec", tool: "Bash", command: strings.Replace(bounded, "HEAD:", "+HEAD:", 1), detected: true},
		{name: "remote delete", tool: "Bash", command: "git push origin --delete feat/preview", detected: true},
		{name: "main", tool: "Bash", command: strings.Replace(bounded, "feat/preview", "main", 1), detected: true},
		{name: "release branch", tool: "Bash", command: strings.Replace(bounded, "feat/preview", "release/preview", 1), detected: true},
		{name: "tags", tool: "Bash", command: strings.Replace(bounded, "heads/feat", "tags", 1), detected: true},
		{name: "multiple refs", tool: "Bash", command: bounded + " HEAD:refs/heads/feat/other", detected: true},
		{name: "inline URL", tool: "Bash", command: strings.Replace(bounded, "origin", "https://example.test/owner/repo", 1), detected: true},
		{name: "substitution", tool: "Bash", command: strings.Replace(bounded, "origin", "$(printf origin)", 1), detected: true},
		{name: "compound", tool: "Bash", command: "git status && " + bounded, detected: true},
		{name: "PowerShell compound", tool: "PowerShell", command: "git status; " + bounded, detected: true},
		{name: "Git config override", tool: "Bash", command: strings.Replace(bounded, "git ", "git -c push.followTags=true ", 1), detected: true},
		{name: "background", tool: "Bash", command: bounded, detected: true, background: true},
		{name: "ordinary commit", tool: "Bash", command: `git commit -m "push"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{"command": tt.command, "run_in_background": tt.background}
			scope, detected := InspectGitPush(tt.tool, args)
			if detected != tt.detected || (scope.Remote != "") != tt.scoped {
				t.Fatalf("scope=%+v detected=%v; want scoped=%v detected=%v", scope, detected, tt.scoped, tt.detected)
			}
			if tt.scoped && scope != (GitPushScope{Remote: "origin", Branch: "feat/preview", FromHEAD: true}) {
				t.Fatalf("unexpected destination: %+v", scope)
			}
		})
	}
}
