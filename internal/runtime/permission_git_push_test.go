package runtime

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
)

func TestAutopilotGitPushIsOneShot(t *testing.T) {
	const command = "git push --no-follow-tags --recurse-submodules=no origin HEAD:refs/heads/feat/preview"
	for _, tc := range []struct {
		name, command, branch, retarget     string
		paused, pauseOnReview, noRemoteHEAD bool
		extraPushURL, wantTarget, wantAllow bool
	}{
		{name: "current mission", command: command, wantTarget: true, wantAllow: true},
		{name: "paused mission", command: command, paused: true},
		{name: "missing remote HEAD", command: command, noRemoteHEAD: true},
		{name: "remote changed while reviewing", command: command, retarget: "git@example.test:another/fork.git", wantTarget: true},
		{name: "SSH user changed with same label", command: command, retarget: "other@example.test:team/fork.git", wantTarget: true},
		{name: "mission paused while reviewing", command: command, pauseOnReview: true, wantTarget: true},
		{name: "explicit force", command: strings.Replace(command, "push ", "push --force-with-lease ", 1)},
		{name: "unknown remote", command: strings.Replace(command, "origin", "other", 1)},
		{name: "checked default branch", command: strings.Replace(command, "feat/preview", "custom-default", 1), branch: "custom-default"},
		{name: "HEAD names another branch", command: command, branch: "feat/other"},
		{name: "multiple configured destinations", command: command, extraPushURL: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = cwd
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git fixture: %s: %v", out, err)
				}
			}
			git("init", "--quiet")
			branch := tc.branch
			if branch == "" {
				branch = "feat/preview"
			}
			git("symbolic-ref", "HEAD", "refs/heads/"+branch)
			git("remote", "add", "origin", "git@example.test:team/fork.git")
			if !tc.noRemoteHEAD {
				git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/custom-default")
			}
			if tc.extraPushURL {
				git("config", "--add", "remote.origin.pushurl", "git@example.test:team/fork.git")
				git("config", "--add", "remote.origin.pushurl", "git@example.test:another/fork.git")
			}

			permissions := &setting.SessionPermissions{Mode: setting.ModeAutoPilot}
			policy := PermissionPolicy{Settings: setting.NewData(), Session: permissions}
			running := !tc.paused
			calls := 0
			snapshot := JudgeSnapshot{Engaged: true, Enabled: true, CWD: cwd, UnderGit: true,
				Intent: judge.Intent{MissionState: "running", Mission: "Push feat/preview to origin (example.test/team/fork)"}, MissionCurrent: func() bool { return running },
				Judge: func(_ context.Context, req judge.Request) (judge.Verdict, error) {
					calls++
					if (req.GitPush != nil) != tc.wantTarget {
						t.Fatalf("publication target = %+v", req.GitPush)
					}
					if req.GitPush == nil {
						why := "Git push scope is unverified under the running mission"
						if !running {
							why = "Git push has no running mission"
						}
						if req.Reason != "review; "+why {
							t.Fatalf("wrong review reason: %q", req.Reason)
						}
					}
					if req.GitPush != nil && *req.GitPush != (judge.GitPushTarget{Remote: "origin", Repository: "example.test/team/fork", Branch: "feat/preview"}) {
						t.Fatalf("wrong publication target: %+v", req.GitPush)
					}
					if tc.retarget != "" {
						git("remote", "set-url", "origin", tc.retarget)
					}
					if tc.pauseOnReview {
						running = false
					}
					// Even an Allow verdict cannot waive the structural or lifecycle checks.
					return judge.Verdict{Allow: true, Reason: "user authorized this task branch"}, nil
				},
			}
			args := map[string]any{"command": tc.command}
			if tc.wantAllow {
				gate := NewPermissionGate(policy.Decide)
				defer gate.Close()
				gate.SetJudge(func(ctx context.Context, name string, args map[string]any, reason string) PermJudgeResult {
					return policy.Judge(ctx, name, args, reason, snapshot)
				})
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				if got := gate.Resolve(ctx, "Bash", args, false, ""); got.Decision != "allow" || got.By != "judge" || got.Scope != "once" {
					t.Fatalf("not a one-shot approval: %+v", got)
				}
			} else if got := policy.Judge(t.Context(), "Bash", args, "review", snapshot); got.Allow || got.Revise || got.Err != nil {
				t.Fatalf("expected human fallback: %+v", got)
			}
			if calls != 1 || len(permissions.Snapshot().AllowedPatterns) != 0 || policy.Decide("Bash", args).Decision != perm.Prompt {
				t.Fatal("the decision did not go through review, or created a reusable grant")
			}
		})
	}
}
