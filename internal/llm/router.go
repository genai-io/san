package llm

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai/catalog"
)

var errRouteCycle = errors.New("route alias depth exceeded")

// RouteSessionState tracks the active physical model and KV-cache warmth for a
// conversation so cache-sticky routes avoid thrashing across turns.
type RouteSessionState struct {
	RouteName       string
	RouteKind       string
	Active          ResolvedModel
	ActiveTier      int
	ActiveCandidate setting.ModelConfig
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

// HasRoute reports whether name is defined under settings.routes or resolves
// to the built-in settings.auto model pool.
func (r *Router) HasRoute(name string) bool {
	trimmed := strings.TrimSpace(name)
	if _, ok := r.lookupRoute(trimmed); ok {
		return true
	}
	_, ok := r.lookupAutoPool(trimmed)
	return ok
}

func (r *Router) lookupRoute(name string) (setting.RouteConfig, bool) {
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

type routeCandidate struct {
	cfg       setting.ModelConfig
	tier      int
	isPrimary bool
}

func (r *Router) resolveRoute(ctx context.Context, routeName string, route setting.RouteConfig, outerCfg setting.ModelConfig, req RouteRequest, fallback ResolvedModel, depth int) (ResolvedModel, error) {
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
	if st := req.Hints.Session; st != nil && st.RouteName == routeName && (st.RouteKind == "" || st.RouteKind == "route") &&
		st.Active.Provider != nil && st.Active.ModelID != "" && !st.Compacted && !st.LastInferenceAt.IsZero() {
		if r.candidateFits(st.Active, req.Hints.HasImages, estTokens, route.LocalOnly) && r.activeInRouteTargets(st.Active, route) {
			switch sticky {
			case setting.RouteStickySession:
				kept := st.Active
				kept.RouteName = routeName
				kept.RouteKind = "route"
				kept.RouteReason = "session"
				kept.RouteTier = st.ActiveTier
				kept.RouteCandidate = st.ActiveCandidate
				return kept, nil
			case setting.RouteStickyCache:
				prefix := st.PrefixTokens
				if req.Hints.PrefixTokens > prefix {
					prefix = req.Hints.PrefixTokens
				}
				elapsed := now.Sub(st.LastInferenceAt)
				warm := elapsed >= 0 && elapsed < route.EffectiveCacheTTL() && prefix >= route.EffectiveCacheMinTokens()
				if warm && desiredTier <= st.ActiveTier {
					// Keep the warm physical model AND its thinking effort so
					// provider prompt caches (including Anthropic thinking prefix)
					// stay 100% hot instead of cold-rebuilding on a cheaper tier.
					kept := st.Active
					kept.RouteName = routeName
					kept.RouteKind = "route"
					kept.RouteReason = fmt.Sprintf("sticky %dk", max(1, prefix/1000))
					kept.RouteTier = st.ActiveTier
					kept.RouteCandidate = st.ActiveCandidate
					return kept, nil
				}
				if warm && desiredTier > st.ActiveTier {
					matchedReason = "escalate:" + matchedReason
				}
			}
		}
	}

	// 3. Build deduplicated candidate chain: primary -> route.Default -> route.Fallback.
	candidates := make([]routeCandidate, 0, 2+len(route.Fallback))
	seen := make(map[setting.ModelConfig]bool, 2+len(route.Fallback))
	addCandidate := func(cfg setting.ModelConfig, tier int, isPrimary bool) {
		if cfg.IsZero() || seen[cfg] {
			return
		}
		seen[cfg] = true
		candidates = append(candidates, routeCandidate{cfg: cfg, tier: tier, isPrimary: isPrimary})
	}
	addCandidate(desiredTarget, desiredTier, true)
	addCandidate(route.Default, 2, false)
	for _, fb := range route.Fallback {
		addCandidate(fb, 2, false)
	}

	var lastErr error
	for _, cand := range candidates {
		effectiveCand := cand.cfg
		if effectiveCand.Effort == "" && outerCfg.Effort != "" {
			effectiveCand.Effort = outerCfg.Effort
		}
		effectiveCand.Strict = true // enforce candidate availability while walking the fallback chain

		// Allow route-to-route alias targets (including built-in "auto" pool) with depth guard.
		if nestedName := strings.TrimSpace(effectiveCand.Model); nestedName != "" {
			if nested, ok := r.lookupRoute(nestedName); ok {
				if route.LocalOnly && !nested.LocalOnly {
					nested.LocalOnly = true
				}
				res, err := r.resolveRoute(ctx, nestedName, nested, effectiveCand, req, fallback, depth+1)
				if err != nil {
					if errors.Is(err, errRouteCycle) {
						return ResolvedModel{}, err
					}
					lastErr = err
					continue
				}
				res.RouteName = routeName
				res.RouteKind = "route"
				if !cand.isPrimary {
					res.RouteReason = "fallback:" + res.RouteReason
				}
				if res.RouteTier == 0 {
					res.RouteTier = cand.tier
				}
				return res, nil
			}
			if strings.EqualFold(nestedName, setting.AutoRouteName) {
				res, err := r.resolveAutoPool(ctx, nestedName, r.autoPoolEntries(), effectiveCand, req, fallback, route.LocalOnly)
				if err != nil {
					lastErr = err
					continue
				}
				res.RouteName = routeName
				res.RouteKind = "route"
				if !cand.isPrimary {
					res.RouteReason = "fallback:" + res.RouteReason
				}
				res.RouteTier = cand.tier
				res.Strict = outerCfg.Strict || route.LocalOnly
				return res, nil
			}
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
		res.RouteKind = "route"
		res.RouteTier = cand.tier
		res.RouteCandidate = cand.cfg
		if !cand.isPrimary {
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
	out := fallback
	out.FellBack = true
	out.FallbackReason = lastErr.Error()
	out.RouteName = routeName
	out.RouteKind = "route"
	out.RouteReason = "fallback-main"
	out.RouteTier = 2
	out.ThinkingEffort = r.resolveEffort(out, fallback, "", req.DefaultLowestEffort)
	return out, nil
}

func (r *Router) activeInRouteTargets(active ResolvedModel, route setting.RouteConfig) bool {
	targets := make([]setting.ModelConfig, 0, 1+len(route.Rules)+len(route.Fallback))
	for _, rule := range route.Rules {
		if !rule.Target.IsZero() {
			targets = append(targets, rule.Target)
		}
	}
	if !route.Default.IsZero() {
		targets = append(targets, route.Default)
	}
	targets = append(targets, route.Fallback...)
	if len(targets) == 0 {
		return false
	}
	norm := normalizeResolvedModel(active)
	for _, t := range targets {
		ref := strings.TrimSpace(t.Model)
		if ref == "" {
			continue
		}
		if _, ok := r.lookupRoute(ref); ok {
			return true
		}
		if strings.EqualFold(ref, setting.AutoRouteName) {
			if r.activeInAutoPool(&RouteSessionState{Active: norm}, expandAutoPool(r.autoPoolEntries())) {
				return true
			}
			continue
		}
		if parsed, err := ParseModelRef(ref); err == nil && parsed.ModelID != "" {
			if !strings.EqualFold(parsed.ModelID, norm.ModelID) {
				continue
			}
			if parsed.Provider != "" && parsed.Provider != norm.ProviderID {
				continue
			}
			if parsed.AuthMethod != "" && norm.AuthMethod != "" && parsed.AuthMethod != norm.AuthMethod {
				continue
			}
			return true
		}
	}
	return false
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

func (r *Router) candidateFits(target ResolvedModel, hasImages bool, estTokens int, localOnly bool) bool {
	if target.Provider == nil || target.ModelID == "" {
		return false
	}
	norm := normalizeResolvedModel(target)
	if localOnly && !r.isLocalTarget(norm) {
		return false
	}
	if r == nil || r.store == nil {
		return true
	}
	pid, auth := norm.ProviderID, norm.AuthMethod
	if auth == "" && pid != "" {
		auth = r.store.ConnectionAuthMethod(pid)
	}
	if pid != "" && !r.store.IsConnected(pid, auth) {
		return false
	}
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

func (r *Router) checkLocalOnlyRef(ref string, fallback ResolvedModel) error {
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

func (r *Router) isLocalTarget(target ResolvedModel) bool {
	norm := normalizeResolvedModel(target)
	return isLocalProviderID(norm.ProviderID, r.store)
}

func isLocalProviderID(pid ProviderID, _ *Store) bool {
	if pid != Ollama {
		return false
	}
	if vendor, ok := catalog.Find("ollama"); ok {
		baseURL, err := vendor.BaseURLFromEnv(secret.Resolve)
		if err != nil {
			return false
		}
		return strings.TrimSpace(baseURL) == "" || isLocalURL(baseURL)
	}
	baseURL := secret.Resolve("OLLAMA_BASE_URL")
	return strings.TrimSpace(baseURL) == "" || isLocalURL(baseURL)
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
