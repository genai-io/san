package llm

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/setting"
)

var errRouteCycle = errors.New("route alias depth exceeded")

// RouteSessionState tracks the active physical model and KV-cache warmth for a
// conversation so cache-sticky routes avoid thrashing across turns.
type RouteSessionState struct {
	RouteName       string
	Active          ResolvedModel
	ActiveTier      int
	LastInferenceAt time.Time
	PrefixTokens    int
	Compacted       bool
}

// RouteHints carries per-request context used by rule-based virtual models.
type RouteHints struct {
	Prompt       string
	HasImages    bool
	PrefixTokens int
	Now          time.Time
	Session      *RouteSessionState
}

const maxRouteDepth = 4

// HasRoute reports whether name is defined under settings.routes.
func (r *Resolver) HasRoute(name string) bool {
	_, ok := r.lookupRoute(strings.TrimSpace(name))
	return ok
}

func (r *Resolver) lookupRoute(name string) (setting.RouteConfig, bool) {
	if r == nil || r.settings == nil || name == "" {
		return setting.RouteConfig{}, false
	}
	data := r.settings()
	if data == nil || len(data.Routes) == 0 {
		return setting.RouteConfig{}, false
	}
	rc, ok := data.Routes[name]
	return rc, ok
}

func (r *Resolver) resolveRoute(ctx context.Context, routeName string, route setting.RouteConfig, outerCfg setting.ModelConfig, req ResolveRequest, fallback ResolvedModel, depth int) (ResolvedModel, error) {
	if depth >= maxRouteDepth {
		return ResolvedModel{}, fmt.Errorf("route %q: %w (%d)", routeName, errRouteCycle, maxRouteDepth)
	}

	now := req.Hints.Now
	if now.IsZero() {
		now = time.Now()
	}
	estTokens := req.Hints.PrefixTokens
	if estTokens == 0 && req.Hints.Session != nil {
		estTokens = req.Hints.Session.PrefixTokens
	}
	if req.Hints.Prompt != "" {
		estTokens += len(req.Hints.Prompt) / 4
	}
	complexity, classReason := ClassifyTask(req.Hints.Prompt, req.Hints.HasImages, estTokens)

	// 1. Evaluate ordered rules to pick the desired primary target and tier.
	desiredTarget := route.Default
	desiredTier := 2
	matchedReason := classReason
	for _, rule := range route.Rules {
		if matchRouteCondition(rule.When, req.Slot, complexity, req.Hints.HasImages, estTokens, req.Hints.Prompt) {
			desiredTarget = rule.Target
			desiredTier = inferRuleTier(rule)
			if rule.Name != "" {
				matchedReason = rule.Name
			} else {
				matchedReason = string(complexity)
			}
			break
		}
	}

	// 2. Apply session/cache stickiness before switching away from a warm model.
	sticky := route.EffectiveSticky()
	if st := req.Hints.Session; st != nil && st.RouteName == routeName && st.Active.Provider != nil && st.Active.ModelID != "" && !st.Compacted {
		if r.candidateFits(st.Active, req.Hints.HasImages, estTokens, route.LocalOnly) {
			switch sticky {
			case setting.RouteStickySession:
				kept := st.Active
				kept.RouteName = routeName
				kept.RouteReason = "session-sticky"
				kept.RouteTier = st.ActiveTier
				return kept, nil
			case setting.RouteStickyCache:
				prefix := st.PrefixTokens
				if req.Hints.PrefixTokens > prefix {
					prefix = req.Hints.PrefixTokens
				}
				elapsed := time.Duration(0)
				if !st.LastInferenceAt.IsZero() {
					elapsed = now.Sub(st.LastInferenceAt)
				}
				warm := !st.LastInferenceAt.IsZero() && elapsed >= 0 && elapsed < route.EffectiveCacheTTL() && prefix >= route.EffectiveCacheMinTokens()
				if warm && desiredTier <= st.ActiveTier {
					// Keep the warm physical model AND its thinking effort so
					// provider prompt caches (including Anthropic thinking prefix)
					// stay 100% hot instead of cold-rebuilding on a cheaper tier.
					kept := st.Active
					kept.RouteName = routeName
					kept.RouteReason = fmt.Sprintf("cache-sticky (%dk tok)", max(1, prefix/1000))
					kept.RouteTier = st.ActiveTier
					return kept, nil
				}
				if warm && desiredTier > st.ActiveTier {
					matchedReason = "escalate:" + matchedReason
				}
			}
		}
	}

	// 3. Build ordered candidate list: primary -> route.Default (if different) -> route.Fallback.
	candidates := make([]setting.ModelConfig, 0, 2+len(route.Fallback))
	if !desiredTarget.IsZero() {
		candidates = append(candidates, desiredTarget)
	}
	if !route.Default.IsZero() && route.Default != desiredTarget {
		candidates = append(candidates, route.Default)
	}
	candidates = append(candidates, route.Fallback...)

	var lastErr error
	for i, cand := range candidates {
		// Merge outer effort/strict onto candidate when candidate omitted effort.
		effectiveCand := cand
		if effectiveCand.Effort == "" && outerCfg.Effort != "" {
			effectiveCand.Effort = outerCfg.Effort
		}
		effectiveCand.Strict = true // enforce candidate availability while walking the fallback chain

		// Allow route-to-route alias targets with depth guard.
		if nested, ok := r.lookupRoute(effectiveCand.Model); ok {
			if route.LocalOnly && !nested.LocalOnly {
				nested.LocalOnly = true
			}
			res, err := r.resolveRoute(ctx, effectiveCand.Model, nested, effectiveCand, req, fallback, depth+1)
			if err != nil {
				if errors.Is(err, errRouteCycle) {
					return ResolvedModel{}, err
				}
				lastErr = err
				continue
			}
			res.RouteName = routeName
			if i > 0 {
				res.RouteReason = "fallback:" + res.RouteReason
			}
			res.RouteTier = desiredTier
			return res, nil
		}

		if route.LocalOnly {
			if err := r.checkLocalOnlyRef(effectiveCand.Model, fallback); err != nil {
				lastErr = err
				continue
			}
		}

		res, err := r.resolveDirect(ctx, effectiveCand, req, fallback)
		if err != nil {
			lastErr = err
			continue
		}
		if route.LocalOnly && !r.isLocalTarget(res) {
			lastErr = fmt.Errorf("route %q is localOnly: remote target %s/%s rejected", routeName, res.ProviderID, res.ModelID)
			continue
		}
		if !r.candidateFits(res, req.Hints.HasImages, estTokens, route.LocalOnly) {
			lastErr = fmt.Errorf("candidate %s/%s cannot satisfy request capabilities or context window", res.ProviderID, res.ModelID)
			continue
		}
		res.RouteName = routeName
		res.RouteTier = desiredTier
		if i > 0 {
			res.RouteReason = "fallback"
		} else {
			res.RouteReason = matchedReason
		}
		res.Strict = outerCfg.Strict || route.LocalOnly
		return res, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("route %q has no usable targets", routeName)
	}
	if route.LocalOnly || outerCfg.Strict || fallback.Provider == nil {
		return ResolvedModel{}, lastErr
	}
	if route.LocalOnly && !r.isLocalTarget(fallback) {
		return ResolvedModel{}, lastErr
	}
	out := fallback
	out.FellBack = true
	out.FallbackReason = lastErr.Error()
	out.RouteName = routeName
	out.RouteReason = "fallback-main"
	out.ThinkingEffort = r.resolveEffort(out, fallback, "", req.DefaultLowestEffort)
	return out, nil
}

func matchRouteCondition(cond setting.RouteCondition, slot setting.ModelSlot, complexity TaskComplexity, hasImages bool, estTokens int, prompt string) bool {
	if len(cond.Complexity) > 0 {
		matched := false
		for _, c := range cond.Complexity {
			if strings.EqualFold(strings.TrimSpace(c), string(complexity)) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(cond.Slots) > 0 {
		matched := slices.Contains(cond.Slots, slot)
		if !matched {
			parent := setting.ParentModelSlot(slot)
			matched = parent != "" && slices.Contains(cond.Slots, parent)
		}
		if !matched {
			return false
		}
	}
	if cond.HasImages != nil && *cond.HasImages != hasImages {
		return false
	}
	if cond.MinTokens > 0 && estTokens < cond.MinTokens {
		return false
	}
	if cond.MaxTokens > 0 && estTokens > cond.MaxTokens {
		return false
	}
	if len(cond.Keywords) > 0 {
		lower := strings.ToLower(prompt)
		matched := false
		for _, kw := range cond.Keywords {
			if kw = strings.ToLower(strings.TrimSpace(kw)); kw != "" && strings.Contains(lower, kw) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func inferRuleTier(rule setting.RouteRule) int {
	if rule.Tier > 0 {
		return rule.Tier
	}
	for _, c := range rule.When.Complexity {
		switch TaskComplexity(strings.ToLower(strings.TrimSpace(c))) {
		case ComplexityComplex:
			return 3
		case ComplexitySimple:
			return 1
		}
	}
	if rule.When.MinTokens >= 100_000 {
		return 3
	}
	return 2
}

func (r *Resolver) candidateFits(target ResolvedModel, hasImages bool, estTokens int, localOnly bool) bool {
	if target.Provider == nil || target.ModelID == "" {
		return false
	}
	if localOnly && !r.isLocalTarget(target) {
		return false
	}
	if r == nil || r.store == nil {
		return true
	}
	pid, auth := NormalizeProviderAuth(target.ProviderID, target.AuthMethod)
	if hasImages {
		if info, ok := r.store.cachedModel(pid, auth, target.ModelID, func(ModelInfo) bool { return true }); ok && info.TextOnly {
			return false
		}
	}
	if estTokens > 0 {
		if win := r.store.EffectiveContextWindow(pid, auth, target.ModelID); win > 0 {
			// Require at least 15% headroom for response + tool outputs.
			if estTokens > (win*85)/100 {
				return false
			}
		}
	}
	return true
}

func (r *Resolver) checkLocalOnlyRef(ref string, fallback ResolvedModel) error {
	parsed, err := ParseModelRef(ref)
	if err != nil {
		return err
	}
	if parsed.Inherit {
		if !r.isLocalTarget(fallback) {
			return fmt.Errorf("localOnly route cannot inherit remote provider %q", fallback.ProviderID)
		}
		return nil
	}
	if parsed.Provider != "" {
		if !isLocalProviderID(parsed.Provider, r.store) {
			return fmt.Errorf("localOnly route rejects remote provider %q", parsed.Provider)
		}
		return nil
	}
	if !r.isLocalTarget(fallback) {
		return fmt.Errorf("localOnly route rejects bare model %q on remote provider %q", parsed.ModelID, fallback.ProviderID)
	}
	return nil
}

func (r *Resolver) isLocalTarget(target ResolvedModel) bool {
	norm := normalizeResolvedModel(target)
	return isLocalProviderID(norm.ProviderID, r.store)
}

func isLocalProviderID(pid ProviderID, _ *Store) bool {
	if pid != Ollama {
		return false
	}
	baseURL := strings.TrimSpace(setting.Getenv("OLLAMA_BASE_URL"))
	return baseURL == "" || isLocalURL(baseURL)
}

func isLocalURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
