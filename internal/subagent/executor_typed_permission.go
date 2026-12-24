package subagent

import (
	"context"

	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
)

type childPermission struct {
	available  func(string) bool
	config     *AgentConfig
	mode       PermissionMode
	child      *session.Session
	source     func(context.Context) tool.AgentInteractionSource
	parent     func(*session.Session, bool, tool.AgentInteractionSource) tool.Resolver
	background bool
}

func (p childPermission) CanApproveByHook(string, map[string]any) bool { return false }
func (p childPermission) Check(ctx context.Context, name string, input map[string]any, forced bool, reason string) (bool, string) {
	result := p.Resolve(ctx, name, input, forced, reason)
	return result.Decision == "allow", result.Reason
}
func (p childPermission) Resolve(ctx context.Context, name string, input map[string]any, forced bool, reason string) perm.Resolution {
	if p.available != nil && !p.available(name) {
		return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: "tool outside worker ceiling: " + name}
	}
	// Local policy may narrow the owner, but never supplies an owner's authority.
	var prompt perm.PermissionFunc
	if p.parent != nil {
		prompt = func(context.Context, string, map[string]any) (bool, string) { return true, "owner review" }
	}
	allowed, why := subagentPermissionFuncWithPrompt(p.mode, p.config.AllowTools, p.config.DenyTools, prompt)(ctx, name, input)
	if !allowed {
		return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: why}
	}
	if p.parent != nil {
		var source tool.AgentInteractionSource
		if p.source != nil {
			source = p.source(ctx)
		}
		owner := p.parent(p.child, p.background, source)
		if owner == nil {
			return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: "owner permission resolver unavailable"}
		}
		return owner.Resolve(ctx, name, input, forced, reason)
	}
	if forced {
		return perm.Resolution{Decision: "deny", By: perm.ByHook, Reason: "worker hook requires explicit approval: " + reason}
	}
	return perm.Resolution{Decision: "allow", By: perm.ByPolicy, Reason: why}
}
