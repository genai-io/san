package runtime

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/git"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// PermissionSettings is the live rule source shared by interactive and print runs.
type PermissionSettings interface {
	HasPermissionToUseTool(string, map[string]any, *setting.SessionPermissions) setting.PermissionDecision
	CanApproveByHook(string, map[string]any, *setting.SessionPermissions) bool
}

// PermissionPolicy binds execution authorization to one session. Callers serialize
// decisions with human grant changes and retire the policy with its runtime.
type PermissionPolicy struct {
	Settings PermissionSettings
	Session  *setting.SessionPermissions
}

func (p PermissionPolicy) Decide(name string, args map[string]any) PermDecisionResult {
	if p.Settings == nil || p.Session == nil {
		return PermDecisionResult{Decision: perm.Reject, By: perm.ByPolicy, Reason: "permission policy unavailable"}
	}
	d := p.Settings.HasPermissionToUseTool(name, args, p.Session)
	if d.Behavior == perm.Permit || d.Behavior == perm.Reject {
		return PermDecisionResult{Decision: d.Behavior, By: d.By, Scope: d.Scope, Reason: d.Reason}
	}
	return PermDecisionResult{Decision: perm.Prompt, Reason: d.Reason, ToolName: name,
		Description: d.Reason, RequestID: core.NewMessageID(), Judgeable: d.Judgeable}
}

// CanApproveByHook checks hook approval eligibility; it does not invoke a hook or approve.
func (p PermissionPolicy) CanApproveByHook(name string, args map[string]any) bool {
	return p.Settings != nil && p.Session != nil && p.Settings.CanApproveByHook(name, args, p.Session)
}

// JudgeSnapshot is a live snapshot supplied for each gray-zone decision.
// Observe retains tool-call context for UI annotations without owning presentation.
type JudgeSnapshot struct {
	Engaged  bool
	Enabled  bool
	CWD      string
	UnderGit bool
	judge.Intent
	// Current fences verdicts from a replaced or disabled steering snapshot.
	Current func() bool
	// MissionCurrent confirms that this same mission is still running. A saved
	// or paused mission can guide routine work but cannot authorize publication.
	MissionCurrent func() bool
	Judge          func(context.Context, judge.Request) (judge.Verdict, error)
	Observe        func(context.Context, bool, string)
	Recording      *session.Session
}

func (r JudgeSnapshot) hasRunningMission() bool {
	return r.MissionState == string(setting.MissionRunning) && r.MissionCurrent != nil && strings.TrimSpace(r.Mission) != "" && r.MissionCurrent()
}

func (r JudgeSnapshot) gitPushDestination(ctx context.Context, push setting.GitPushScope) *git.GitPushDestination {
	if push.Remote == "" || !r.UnderGit || !r.hasRunningMission() {
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	dst, ok := git.ReadGitPushDestination(checkCtx, r.CWD, push.Remote)
	if !ok || strings.EqualFold(dst.DefaultBranch, push.Branch) || push.FromHEAD && dst.CurrentBranch != push.Branch || checkCtx.Err() != nil || !r.hasRunningMission() {
		return nil
	}
	return &dst
}

func (p PermissionPolicy) Judge(ctx context.Context, name string, args map[string]any, reason string, r JudgeSnapshot) PermJudgeResult {
	if !r.Engaged || p.Settings == nil || p.Session == nil || ctx.Err() != nil {
		return PermJudgeResult{}
	}
	observe := func(allow bool, reason string) {
		if r.Observe != nil {
			r.Observe(ctx, allow, reason)
		}
	}
	if reason := setting.CircuitBreakerReason(name, args); reason != "" {
		observe(false, reason)
		return PermJudgeResult{}
	}
	if reason := setting.UnrecoverableReason(name, args); reason != "" {
		observe(false, reason)
		return PermJudgeResult{}
	}
	if !r.Enabled {
		return PermJudgeResult{}
	}
	if r.Judge == nil {
		observe(false, "autopilot unavailable — asking you")
		return PermJudgeResult{}
	}
	judgeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	push, isPush := setting.InspectGitPush(name, args)
	destination := r.gitPushDestination(judgeCtx, push)
	var target *judge.GitPushTarget
	if destination != nil {
		target = &judge.GitPushTarget{Remote: push.Remote, Repository: destination.Repository, Branch: push.Branch}
	} else if isPush {
		pushReason := "Git push scope is unverified under the running mission"
		if !r.hasRunningMission() {
			pushReason = "Git push has no running mission"
		}
		if reason != "" {
			reason += "; "
		}
		reason += pushReason
	}
	scope := r.Recording.Completion(session.PurposeJudge)
	verdict, err := r.Judge(judgeCtx, judge.Request{ToolName: name, Args: args, Reason: reason,
		CWD: r.CWD, Intent: r.Intent, UnderGit: r.UnderGit, GitPush: target, Admission: scope.Admission()})
	// A provider may return after cancellation; do not apply that verdict.
	if err == nil {
		err = judgeCtx.Err()
	}
	if err == nil && r.Current != nil && !r.Current() {
		err = errors.New("Autopilot review is no longer current")
	}
	allow := err == nil && verdict.Allow && !verdict.Revise
	revise := err == nil && verdict.Revise && !verdict.Allow
	if allow && isPush {
		// Neither a model verdict nor stale mission/remote evidence can turn a
		// broader push into a publishable one.
		if current := r.gitPushDestination(judgeCtx, push); destination == nil || current == nil || *destination != *current {
			allow = false
			verdict.Reason = "Git push needs confirmation for this destination"
		}
	}
	log.Logger().Debug("judge verdict", zap.String("tool", name),
		zap.Bool("allow", allow), zap.Bool("revise", revise), zap.String("reason", verdict.Reason), zap.Error(err))
	if !allow && !revise {
		closeErr := scope.Close()
		var admission *ai.AdmissionError
		var recording *llm.RecordingError
		if closeErr != nil || errors.As(err, &admission) || errors.As(err, &recording) {
			return PermJudgeResult{Err: errors.Join(err, closeErr)}
		}
		reason := verdict.Reason
		if err != nil || reason == "" {
			reason = "autopilot unavailable — asking you"
		}
		observe(false, reason)
		return PermJudgeResult{}
	}
	if revise {
		result := PermJudgeResult{Revise: true, Reason: "autopilot: revise this call — " + verdict.Reason}
		if scope != nil {
			result.Finish = scope.FinishPermission
		}
		return result
	}
	approve := func() {
		if !isPush {
			for _, rule := range setting.ExactAllowRules(name, args) {
				p.Session.AllowPattern(rule)
			}
		}
		observe(true, verdict.Reason)
	}
	result := PermJudgeResult{Allow: true, Reason: "autopilot: " + verdict.Reason}
	if isPush {
		result.Scope = "once" // Never reuse authorization to publish on another call.
	}
	if scope == nil {
		approve()
	} else {
		result.Finish = func(ctx context.Context, resolved perm.Resolution) error {
			if err := scope.FinishPermission(ctx, resolved); err != nil {
				return err
			}
			if resolved.Decision == "allow" && resolved.By == perm.ByJudge {
				approve()
			} else {
				observe(false, resolved.Reason)
			}
			return nil
		}
	}
	return result
}
