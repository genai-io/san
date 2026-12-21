package llm

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/genai-io/san/internal/setting"
)

type autoPoolCandidate struct {
	cfg        setting.ModelConfig
	modelClass int
	score      int
}

func (r *Router) autoPoolEntries() []setting.AutoModelEntry {
	if r == nil || r.settings == nil {
		return nil
	}
	data := r.settings()
	if data == nil {
		return nil
	}
	return data.Auto
}

func (r *Router) lookupAutoPool(name string) ([]setting.AutoModelEntry, bool) {
	if !strings.EqualFold(strings.TrimSpace(name), setting.AutoRouteName) {
		return nil, false
	}
	entries := r.autoPoolEntries()
	if len(entries) == 0 {
		return nil, false
	}
	return entries, true
}

func (r *Router) resolveAutoPool(ctx context.Context, routeName string, pool []setting.AutoModelEntry, outerCfg setting.ModelConfig, req RouteRequest, fallback ResolvedModel, localOnly bool) (ResolvedModel, error) {
	expanded := expandAutoPool(pool)
	if len(expanded) == 0 {
		err := fmt.Errorf("auto pool is empty")
		if localOnly || outerCfg.Strict || fallback.Provider == nil {
			return ResolvedModel{}, err
		}
		out := fallback
		out.FellBack = true
		out.FallbackReason = err.Error()
		out.RouteName = routeName
		out.RouteKind = "auto"
		out.RouteReason = "fallback-main"
		return out, nil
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

	desiredIdx := selectAutoPoolIndex(expanded, complexity)
	desiredTier := expanded[desiredIdx].score
	matchedReason := classReason

	if st := req.Hints.Session; st != nil && st.RouteName == routeName && (st.RouteKind == "" || st.RouteKind == "auto") &&
		st.Active.Provider != nil && st.Active.ModelID != "" && !st.Compacted && !st.LastInferenceAt.IsZero() {
		if r.candidateFits(st.Active, req.Hints.HasImages, estTokens, localOnly) && r.activeInAutoPool(st, expanded) {
			prefix := st.PrefixTokens
			if req.Hints.PrefixTokens > prefix {
				prefix = req.Hints.PrefixTokens
			}
			elapsed := now.Sub(st.LastInferenceAt)
			warm := elapsed >= 0 && elapsed < setting.DefaultRouteCacheTTL && prefix >= setting.DefaultRouteCacheMinTokens
			if warm && desiredTier <= st.ActiveTier {
				kept := st.Active
				kept.RouteName = routeName
				kept.RouteKind = "auto"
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

	order := autoPoolWalkOrder(len(expanded), desiredIdx, complexity)
	var lastErr error
	for step, idx := range order {
		cand := expanded[idx]
		effectiveCand := cand.cfg
		if effectiveCand.Effort == "" && outerCfg.Effort != "" {
			effectiveCand.Effort = outerCfg.Effort
		}
		effectiveCand.Strict = true

		if localOnly {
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
		if localOnly && !r.isLocalTarget(res) {
			lastErr = fmt.Errorf("route %q is localOnly: remote target %s/%s rejected", routeName, res.ProviderID, res.ModelID)
			continue
		}
		if !r.candidateFits(res, req.Hints.HasImages, estTokens, localOnly) {
			lastErr = fmt.Errorf("candidate %s/%s cannot satisfy request capabilities or context window", res.ProviderID, res.ModelID)
			continue
		}
		res.RouteName = routeName
		res.RouteKind = "auto"
		res.RouteTier = cand.score
		res.RouteCandidate = cand.cfg
		if step == 0 {
			res.RouteReason = matchedReason
		} else {
			res.RouteReason = "fallback"
		}
		res.Strict = outerCfg.Strict || localOnly
		return res, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("auto pool has no usable models")
	}
	if localOnly || outerCfg.Strict || fallback.Provider == nil {
		return ResolvedModel{}, lastErr
	}
	out := fallback
	out.FellBack = true
	out.FallbackReason = lastErr.Error()
	out.RouteName = routeName
	out.RouteKind = "auto"
	out.RouteReason = "fallback-main"
	out.RouteTier = desiredTier
	out.ThinkingEffort = r.resolveEffort(out, fallback, "", req.DefaultLowestEffort)
	return out, nil
}

func expandAutoPool(pool []setting.AutoModelEntry) []autoPoolCandidate {
	var out []autoPoolCandidate
	seen := make(map[string]bool, len(pool)*2)
	for _, raw := range pool {
		entry := raw.Normalized()
		if entry.IsZero() {
			continue
		}
		if len(entry.Efforts) == 0 {
			key := entry.Model + "\x00"
			if seen[key] {
				continue
			}
			seen[key] = true
			mc, sc := autoCandidateScore(entry.Model, "")
			out = append(out, autoPoolCandidate{
				cfg:        setting.ModelConfig{Model: entry.Model},
				modelClass: mc,
				score:      sc,
			})
			continue
		}
		for _, eff := range entry.Efforts {
			key := entry.Model + "\x00" + eff
			if seen[key] {
				continue
			}
			seen[key] = true
			mc, sc := autoCandidateScore(entry.Model, eff)
			out = append(out, autoPoolCandidate{
				cfg:        setting.ModelConfig{Model: entry.Model, Effort: eff},
				modelClass: mc,
				score:      sc,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].score < out[j].score
	})
	return out
}

func selectAutoPoolIndex(expanded []autoPoolCandidate, complexity TaskComplexity) int {
	n := len(expanded)
	if n <= 1 {
		return 0
	}
	switch complexity {
	case ComplexitySimple:
		return 0
	case ComplexityComplex:
		return n - 1
	default:
		if n == 2 {
			if expanded[0].modelClass >= 2 {
				return 0
			}
			return 1
		}
		idx := (n - 1) / 2
		if expanded[idx].modelClass == 1 && idx+1 < n-1 {
			idx++
		}
		return idx
	}
}

func autoPoolWalkOrder(n, start int, complexity TaskComplexity) []int {
	order := make([]int, 0, n)
	switch complexity {
	case ComplexitySimple:
		for i := start; i < n; i++ {
			order = append(order, i)
		}
		for i := start - 1; i >= 0; i-- {
			order = append(order, i)
		}
	case ComplexityComplex:
		for i := start; i >= 0; i-- {
			order = append(order, i)
		}
		for i := start + 1; i < n; i++ {
			order = append(order, i)
		}
	default:
		order = append(order, start)
		for delta := 1; start+delta < n || start-delta >= 0; delta++ {
			if start+delta < n {
				order = append(order, start+delta)
			}
			if start-delta >= 0 {
				order = append(order, start-delta)
			}
		}
	}
	return order
}

func (r *Router) activeInAutoPool(st *RouteSessionState, expanded []autoPoolCandidate) bool {
	if st == nil {
		return false
	}
	norm := normalizeResolvedModel(st.Active)
	for _, cand := range expanded {
		if !st.ActiveCandidate.IsZero() && cand.cfg == st.ActiveCandidate {
			return true
		}
		parsed, err := ParseModelRef(cand.cfg.Model)
		if err != nil || parsed.ModelID == "" {
			continue
		}
		if !strings.EqualFold(parsed.ModelID, norm.ModelID) {
			continue
		}
		if parsed.Provider != "" && parsed.Provider != norm.ProviderID {
			continue
		}
		if parsed.AuthMethod != "" && norm.AuthMethod != "" && parsed.AuthMethod != norm.AuthMethod {
			continue
		}
		if cand.cfg.Effort != "" {
			eff := cand.cfg.Effort
			if norm.Provider != nil && r != nil {
				eff = ResolveThinkingEffortForModel(norm.Provider, r.store, norm.CurrentModelInfo(), cand.cfg.Effort)
			}
			if !strings.EqualFold(eff, norm.ThinkingEffort) {
				continue
			}
		}
		return true
	}
	return false
}

var lightweightModelTokens = []string{
	"flash", "mini", "haiku", "nano", "lite", "small", "fast", "instant", "tiny",
	"3b", "7b", "8b", "14b",
}

var flagshipModelTokens = []string{
	"opus", "ultra", "neon", "o1", "o3", "o4", "r1", "reasoner", "gpt-5", "pro", "max", "codex",
}

func autoCandidateScore(modelRef, effort string) (int, int) {
	modelID := strings.ToLower(strings.TrimSpace(modelRef))
	if parsed, err := ParseModelRef(modelRef); err == nil && parsed.ModelID != "" {
		modelID = strings.ToLower(parsed.ModelID)
	}
	modelClass := 2
	switch {
	case containsModelToken(modelID, lightweightModelTokens):
		modelClass = 1
	case containsModelToken(modelID, flagshipModelTokens):
		modelClass = 3
	}
	effortRank := 2
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "minimal":
		effortRank = 0
	case "low":
		effortRank = 1
	case "":
		if modelClass == 1 {
			effortRank = 1
		}
	case "medium":
		effortRank = 2
	case "high":
		effortRank = 3
	case "xhigh", "max":
		effortRank = 4
	}
	return modelClass, modelClass*10 + effortRank
}

func containsModelToken(modelID string, tokens []string) bool {
	for _, tok := range tokens {
		if containsWordPhrase(modelID, tok) {
			return true
		}
	}
	return false
}
