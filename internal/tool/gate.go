package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/tool/perm"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
)

// The gate: the only thing between the model's call and the tool.

// Permission refuses a call the checker will not allow.
//
// It is a gate rather than a wrapper around every tool: a decorator has to be
// applied on every path that hands a tool out, and a set whose members differ
// depending on how you asked for them is a set somebody will read the wrong
// way. The loop asks this once per call, and a refusal reaches the model as a
// tool error it may work around.
//
// Nil check gates nothing. The checker itself decides whether safe tools are
// allowed, so deny and ask rules still apply consistently.
func Permission(check perm.PermissionFunc) core.Gate {
	if check == nil {
		return nil
	}
	return func(ctx context.Context, c sdkagent.PreToolContext) (sdkagent.Decision, error) {
		input, _ := core.ParseToolInput(c.Call.Input)
		effName, effInput, wrapped, valid := unwrapCallTool(c.Call.Name, input)
		if wrapped && !valid {
			return sdkagent.Decision{Block: true, Reason: "ToolCall requires a valid tool name and object arguments"}, nil
		}
		if allow, reason := check(ctx, effName, effInput); !allow {
			return sdkagent.Decision{Block: true, Reason: reason}, nil
		}
		return sdkagent.Decision{}, nil
	}
}

var preAuthorizedAgentCalls sync.Map // callID -> struct{}

func markPreAuthorizedAgentCall(ctx context.Context, callID string) {
	if callID == "" {
		return
	}
	preAuthorizedAgentCalls.Store(callID, struct{}{})
	if ctx != nil {
		context.AfterFunc(ctx, func() {
			preAuthorizedAgentCalls.Delete(callID)
		})
	}
}

// ConsumePreAuthorized reports whether HookedPermission already authorized this
// tool call via policy, judge, or a PreToolUse hook waiver (without user prompt).
func ConsumePreAuthorized(ctx context.Context, toolName string) bool {
	if toolName != ToolSubagent {
		return false
	}
	callID := core.ToolCallIDFromContext(ctx)
	if callID == "" {
		return false
	}
	_, ok := preAuthorizedAgentCalls.LoadAndDelete(callID)
	return ok
}

// HookAwareChecker is the permission check as the hook path needs it: one that
// can be told a hook already asked, and asked whether a hook's "allow" is
// enough on its own.
type HookAwareChecker interface {
	Check(ctx context.Context, name string, input map[string]any, forcePrompt bool, reason string) (bool, string)
	// CanApproveByHook checks eligibility, not approval, and does not invoke hooks.
	// False sends the call through Check even when a hook answered "allow".
	CanApproveByHook(name string, input map[string]any) bool
}

// HookedPermission is Permission with the PreToolUse hooks in front of it.
//
// One gate rather than two chained, because the second half reads the first's
// verdict: a hook's "allow" waives the routine prompt and nothing more, and
// whether the waiver holds is the checker's answer, not the hook's.
//
// A hook may also rewrite the arguments, which comes back as
// Decision.Arguments — the call the tool runs is the one that survived the
// gate, not the one the model sent.
type Resolver interface {
	Resolve(context.Context, string, map[string]any, bool, string) perm.Resolution
}

func HookedPermission(hooks hook.Handler, check HookAwareChecker, record ...perm.RecordDecision) core.Gate {
	if len(record) > 1 {
		return func(context.Context, sdkagent.PreToolContext) (sdkagent.Decision, error) {
			return sdkagent.Decision{}, fmt.Errorf("at most one permission recorder is allowed")
		}
	}
	var recorder perm.RecordDecision
	if len(record) == 1 {
		recorder = record[0]
	}
	if hooks == nil && check == nil && recorder == nil {
		return nil
	}
	return func(ctx context.Context, c sdkagent.PreToolContext) (result sdkagent.Decision, err error) {
		var resolved perm.Resolution
		if recorder != nil {
			if _, ok := check.(Resolver); !ok {
				return result, fmt.Errorf("permission recording requires a structured resolver")
			}
		}
		defer func() {
			if err != nil {
				return
			}
			finish := recorder
			if finish == nil {
				finish = resolved.Finish
			}
			if finish == nil {
				return
			}
			resolved.CallID = c.Call.ID
			if resolved.Decision == "" || resolved.By == "" {
				err = fmt.Errorf("permission resolution is missing authority")
				return
			}
			if (resolved.Finish != nil || resolved.Decision == "allow") && ctx.Err() != nil {
				resolved.Decision, resolved.Reason = "cancelled", ctx.Err().Error()
				result = sdkagent.Decision{Block: true, Reason: resolved.Reason}
			}
			err = finish(context.WithoutCancel(ctx), resolved)
		}()
		input, _ := core.ParseToolInput(c.Call.Input)
		effName, effInput, wrapped, valid := unwrapCallTool(c.Call.Name, input)
		if wrapped && !valid {
			reason := "ToolCall requires a valid tool name and object arguments"
			resolved = perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: reason}
			return sdkagent.Decision{Block: true, Reason: reason}, nil
		}
		edited := false
		allowByHook, forceAsk, permissionReason := false, false, ""

		if hooks != nil && hooks.HasHooks(hook.PreToolUse) {
			out := hooks.Execute(ctx, hook.PreToolUse, hook.HookInput{
				ToolName:  effName,
				ToolInput: effInput,
			})
			var recording *hook.RecordingError
			if errors.As(out.Error, &recording) {
				return sdkagent.Decision{}, out.Error
			}
			if !out.ShouldContinue || out.ShouldBlock {
				resolved = perm.Resolution{Decision: "deny", By: perm.ByHook, Reason: blockReason(out)}
				return sdkagent.Decision{Block: true, Reason: blockReason(out)}, nil
			}
			if out.UpdatedInput != nil {
				effInput, edited = out.UpdatedInput, true
				if wrapped {
					input = map[string]any{"tool": effName, "arguments": effInput}
				} else {
					input = effInput
				}
			}
			allowByHook, forceAsk, permissionReason = out.PermissionAllow, out.ForceAsk, out.PermissionReason
		}

		if check != nil {
			// A hook "allow" waives the routine prompt and nothing more. A hook
			// "ask" outranks it, because prompting is the safe resolution when
			// two hooks disagree; so does a deny rule, the circuit breaker,
			// either confirmation tier or an explicit ask rule, which is what
			// CanApproveByHook reports on.
			waived := allowByHook && !forceAsk && check.CanApproveByHook(effName, effInput)
			if waived {
				resolved = perm.Resolution{Decision: "allow", By: perm.ByHook, Reason: permissionReason}
			}
			if !waived {
				if resolver, ok := check.(Resolver); ok {
					resolved = resolver.Resolve(ctx, effName, effInput, forceAsk, permissionReason)
					if resolved.Err != nil {
						return sdkagent.Decision{}, resolved.Err
					}
					if resolved.Decision != "allow" {
						return sdkagent.Decision{Block: true, Reason: resolved.Reason}, nil
					}
				} else if allow, reason := check.Check(ctx, effName, effInput, forceAsk, permissionReason); !allow {
					return sdkagent.Decision{Block: true, Reason: reason}, nil
				}
			}
		}

		if effName == ToolSubagent && (resolved.By == perm.ByHook || resolved.By == perm.ByJudge || resolved.By == perm.ByPolicy) && resolved.Decision == "allow" {
			markPreAuthorizedAgentCall(ctx, c.Call.ID)
		}
		if !edited {
			return sdkagent.Decision{}, nil
		}
		rewritten, err := json.Marshal(input)
		if err != nil {
			// The hook's edit cannot be expressed, and running the original
			// would run what the hook rejected. Refuse instead.
			resolved.Decision, resolved.By, resolved.Reason = "deny", perm.ByHook, "the hook's arguments could not be encoded"
			return sdkagent.Decision{Block: true, Reason: "the hook's arguments could not be encoded"}, nil
		}
		return sdkagent.Decision{Arguments: string(rewritten)}, nil
	}
}

func blockReason(out hook.HookOutcome) string {
	for _, s := range []string{out.BlockReason, out.AdditionalContext} {
		if s != "" {
			return s
		}
	}
	return "blocked by PreToolUse hook"
}

// GateDeferredTarget rejects ToolCall invocations whose target is not in the
// live deferred catalog before PreToolUse hooks, judges, or approval prompts run.
func GateDeferredTarget(inner core.Gate, available func(string) bool) core.Gate {
	if available == nil {
		return inner
	}
	return func(ctx context.Context, c sdkagent.PreToolContext) (sdkagent.Decision, error) {
		if c.Call.Name == ToolToolCall {
			input, _ := core.ParseToolInput(c.Call.Input)
			target, _, ok := ParseToolCallInput(input)
			if !ok {
				return sdkagent.Decision{Block: true, Reason: "ToolCall requires a valid tool name and object arguments"}, nil
			}
			if !available(target) {
				return sdkagent.Decision{Block: true, Reason: fmt.Sprintf("deferred tool %q is not available; call ToolSearch to inspect available deferred tools", target)}, nil
			}
		}
		if inner == nil {
			return sdkagent.Decision{}, nil
		}
		return inner(ctx, c)
	}
}

// unwrapCallTool resolves ToolCall proxy invocations to their canonical target
// tool name (built-in or mcp__<server>__<tool>) and argument map so hooks,
// permission rules, judges, and approval prompts authorize the real tool.
func unwrapCallTool(name string, input map[string]any) (effName string, effInput map[string]any, wrapped bool, valid bool) {
	if name != ToolToolCall {
		return name, input, false, true
	}
	target, args, ok := ParseToolCallInput(input)
	if !ok {
		return name, input, true, false
	}
	return target, args, true, true
}
