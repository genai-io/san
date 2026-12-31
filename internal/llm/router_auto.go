package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/setting"
	"go.uber.org/zap"
)

const (
	// DefaultAutoRoutingInstruction is the default model-selection policy shared
	// by the Auto router classifier and the Main agent's Subagent Auto reminder.
	DefaultAutoRoutingInstruction = "Match model capability and thinking effort to task complexity: use a lighter model for simple tasks; for substantive engineering or reasoning tasks, prefer a capable model with moderate-to-high effort to avoid rework, reserving top-tier models and maximum effort for genuinely complex or high-stakes work."

	defaultAutoRouterTimeout = 12 * time.Second
	autoRouterMaxTokens      = 2048
	maxAutoRouterPromptRunes = 2000
)

// RouteSessionState tracks the active physical model and KV-cache warmth for a
// conversation so Auto routing avoids cache-busting downgrades across turns.
type RouteSessionState struct {
	RouteName         string
	Active            ResolvedModel
	ActiveTier        int
	ActiveCandidate   setting.ModelConfig
	LastInferenceAt   time.Time
	PrefixTokens      int
	Compacted         bool
	TurnCount         int
	RecentError       bool
	ConsecutiveErrors int
	RecentSteer       bool
}

// RouteHints carries per-request context used by Auto pool routing.
type RouteHints struct {
	Prompt       string
	HasImages    bool
	PrefixTokens int
	Now          time.Time
	Session      *RouteSessionState
}

type autoPoolCandidate struct {
	cfg            setting.ModelConfig
	canonicalModel string
	displayName    string
	note           string
	priceKnown     bool
	currency       Currency
	inputPerM      float64
	outputPerM     float64
	blendedPrice   float64
	effortRank     int
	orderIdx       int
	tier           int
}

// HasAutoPool reports whether settings.auto has at least one usable model entry.
func (r *Router) HasAutoPool() bool {
	expanded, _ := r.expandAutoPool(r.autoPoolEntries())
	return len(expanded) > 0
}

// HasAutoRouter reports whether the Fast model slot (models.fast) is
// configured to a concrete model.
func (r *Router) HasAutoRouter() bool {
	if r == nil || r.settings == nil {
		return false
	}
	data := r.settings()
	if data == nil {
		return false
	}
	cfg := data.ResolveModelConfig(setting.SlotFast)
	return !cfg.IsZero() && !cfg.IsInherit() && !setting.IsAutoModel(cfg.Model)
}

// SubagentAutoModelSelectionEnabled reports whether models.subagent is "auto"
// and settings.auto contains at least one usable model entry.
func (r *Router) SubagentAutoModelSelectionEnabled() bool {
	if r == nil || r.settings == nil {
		return false
	}
	data := r.settings()
	if data == nil {
		return false
	}
	return setting.IsAutoModel(data.ResolveModelConfig(setting.SlotSubagent).Model) && len(r.selectableAutoPoolEntries()) > 0
}

func (r *Router) selectableAutoPoolEntries() []setting.AutoModelEntry {
	raw := r.autoPoolEntries()
	if len(raw) == 0 {
		return nil
	}
	out := make([]setting.AutoModelEntry, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, entry := range raw {
		n := entry.Normalized()
		if n.IsZero() || setting.IsAutoModel(n.Model) || seen[n.Model] {
			continue
		}
		parsed, err := ParseModelRef(n.Model)
		if err != nil || parsed.Inherit || parsed.ModelID == "" {
			continue
		}
		if r.store != nil && parsed.Provider != "" {
			auth := parsed.AuthMethod
			if auth == "" {
				auth = r.store.ConnectionAuthMethod(parsed.Provider)
			}
			if !r.store.IsConnected(parsed.Provider, auth) {
				continue
			}
		}
		seen[n.Model] = true
		out = append(out, n)
	}
	return out
}

// AutoRoutingInstruction returns the effective Auto routing policy (project
// .san/autoInstruction.md > user ~/.san/autoInstruction.md >
// settings.autoInstruction > built-in default).
func (r *Router) AutoRoutingInstruction() string {
	var settingsInst string
	if r != nil && r.settings != nil {
		if data := r.settings(); data != nil {
			settingsInst = data.AutoInstruction
		}
	}
	if custom, _ := setting.ResolveAutoInstruction("", settingsInst); custom != "" {
		return custom
	}
	return DefaultAutoRoutingInstruction
}

// SubagentAutoPoolReminder formats a concise system-reminder listing the user's
// whitelisted subagent Auto pool models and allowed thinking efforts. Returns
// "" when subagent Auto selection is disabled or no pool models are available.
func (r *Router) SubagentAutoPoolReminder() string {
	if !r.SubagentAutoModelSelectionEnabled() {
		return ""
	}
	entries := r.selectableAutoPoolEntries()
	if len(entries) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Subagent Auto model pool (optional `model` and `effort` arguments on Agent; omit to route automatically):\n")
	for _, e := range entries {
		sb.WriteString("- ")
		sb.WriteString(e.Model)
		if len(e.Efforts) > 0 {
			sb.WriteString(" (efforts: ")
			sb.WriteString(strings.Join(e.Efforts, ", "))
			sb.WriteString(")")
		}
		if note := sanitizeCandidateNote(e.Note); note != "" {
			sb.WriteString(" — ")
			sb.WriteString(note)
		}
		sb.WriteByte('\n')
	}
	sb.WriteString(r.AutoRoutingInstruction())
	sb.WriteString(" Only models and efforts listed above are allowed.")
	return sb.String()
}

// ValidateSubagentAutoModel verifies that (model, effort) is permitted by the
// user's settings.auto pool when models.subagent is "auto", returning the
// canonical pool model ref and normalized effort.
func (r *Router) ValidateSubagentAutoModel(model, effort string) (string, string, error) {
	model = strings.TrimSpace(model)
	effort = strings.ToLower(strings.TrimSpace(effort))
	if model == "" && effort == "" {
		return "", "", nil
	}
	if !r.SubagentAutoModelSelectionEnabled() {
		return "", "", fmt.Errorf("subagent Auto model pool is not enabled")
	}
	if model == "" {
		return "", "", fmt.Errorf("Agent effort requires specifying a model from the subagent Auto pool")
	}
	entries := r.selectableAutoPoolEntries()
	allowedModels := make([]string, 0, len(entries))
	for _, e := range entries {
		allowedModels = append(allowedModels, e.Model)
	}

	var matched *setting.AutoModelEntry
	for i := range entries {
		if strings.EqualFold(entries[i].Model, model) {
			matched = &entries[i]
			break
		}
	}
	if matched == nil {
		reqParsed, err := ParseModelRef(model)
		if err == nil && reqParsed.ModelID != "" {
			var candidates []*setting.AutoModelEntry
			for i := range entries {
				ep, perr := ParseModelRef(entries[i].Model)
				if perr != nil || !strings.EqualFold(ep.ModelID, reqParsed.ModelID) {
					continue
				}
				if reqParsed.Provider != "" && reqParsed.Provider != ep.Provider {
					continue
				}
				if reqParsed.AuthMethod != "" {
					entryAuth := ep.AuthMethod
					if entryAuth == "" && r.store != nil && ep.Provider != "" {
						entryAuth = r.store.ConnectionAuthMethod(ep.Provider)
					}
					if entryAuth != reqParsed.AuthMethod {
						continue
					}
				}
				candidates = append(candidates, &entries[i])
			}
			if len(candidates) == 1 {
				matched = candidates[0]
			} else if len(candidates) > 1 {
				refs := make([]string, 0, len(candidates))
				for _, c := range candidates {
					refs = append(refs, c.Model)
				}
				return "", "", fmt.Errorf("ambiguous Agent model %q; specify one of: %s", model, strings.Join(refs, ", "))
			}
		}
	}
	if matched == nil {
		return "", "", fmt.Errorf("Agent model %q is not in the subagent Auto pool; allowed: %s", model, strings.Join(allowedModels, ", "))
	}

	if len(matched.Efforts) > 0 {
		if effort == "" {
			effort = lowestAllowedEffort(matched.Efforts)
		} else if !slices.Contains(matched.Efforts, effort) {
			return "", "", fmt.Errorf("Agent effort %q is not allowed for %s; allowed: %s", effort, matched.Model, strings.Join(matched.Efforts, ", "))
		}
	} else if effort != "" && r.store != nil {
		if ep, err := ParseModelRef(matched.Model); err == nil && ep.Provider != "" {
			auth := ep.AuthMethod
			if auth == "" {
				auth = r.store.ConnectionAuthMethod(ep.Provider)
			}
			if capInfo, ok := r.store.CachedModelReasoningForProvider(ep.Provider, auth, ep.ModelID); ok && capInfo != nil && len(capInfo.SupportedEfforts) > 0 {
				if !slices.Contains(capInfo.SupportedEfforts, effort) {
					return "", "", fmt.Errorf("Agent effort %q is not supported by %s; supported: %s", effort, matched.Model, strings.Join(capInfo.SupportedEfforts, ", "))
				}
			} else if models, ok := r.store.CachedModels(ep.Provider, auth); ok {
				for _, m := range models {
					if strings.EqualFold(m.ID, ep.ModelID) {
						if m.Reasoning == nil || len(m.Reasoning.SupportedEfforts) == 0 {
							return "", "", fmt.Errorf("Agent model %s does not support thinking effort", matched.Model)
						}
						break
					}
				}
			}
		}
	}
	return matched.Model, effort, nil
}

func lowestAllowedEffort(efforts []string) string {
	best := efforts[0]
	bestRank := effortRankFor(best)
	for _, e := range efforts[1:] {
		if rank := effortRankFor(e); rank < bestRank {
			best = e
			bestRank = rank
		}
	}
	return best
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

// AutoPoolCandidateInfo describes one expanded candidate in settings.auto for
// unified Auto System 1 -> System 2 routing.
type AutoPoolCandidateInfo struct {
	Index           int
	Model           string
	DisplayName     string
	Effort          string
	Price           string
	Note            string
	SameModelHigher []int
}

// AutoPoolPlan captures the expanded Auto candidate list and warm-cache state
// so both Router.resolveAutoPool and Auto System 1 share one source of truth.
type AutoPoolPlan struct {
	RouteName          string
	Candidates         []AutoPoolCandidateInfo
	PoolOrdered        bool
	Warm               bool
	WarmActiveIdx      int
	WarmPrefixTokens   int
	WarmAtTopTier      bool
	RoutingInstruction string

	expanded  []autoPoolCandidate
	estTokens int
}

// PrepareAutoPool builds the AutoPoolPlan for routeName/req without invoking
// any LLM. Returns ok=false when the pool is empty or unconfigured.
func (r *Router) PrepareAutoPool(routeName string, req RouteRequest) (AutoPoolPlan, bool) {
	pool := r.autoPoolEntries()
	expanded, poolOrdered := r.expandAutoPool(pool)
	if len(expanded) == 0 {
		return AutoPoolPlan{}, false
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

	activeIdx := -1
	warm := false
	warmPrefix := 0
	if st := req.Hints.Session; st != nil && st.RouteName == routeName &&
		st.Active.Provider != nil && st.Active.ModelID != "" && !st.Compacted && !st.LastInferenceAt.IsZero() {
		if idx := r.activeAutoPoolIndex(st, expanded); idx >= 0 && r.candidateFits(st.Active, req.Hints.HasImages, estTokens) {
			activeIdx = idx
			warmPrefix = max(st.PrefixTokens, req.Hints.PrefixTokens)
			elapsed := now.Sub(st.LastInferenceAt)
			warm = elapsed >= 0 && elapsed < setting.DefaultAutoCacheTTL && warmPrefix >= setting.DefaultAutoCacheMinTokens
		}
	}

	cands := make([]AutoPoolCandidateInfo, len(expanded))
	for i, cand := range expanded {
		info := AutoPoolCandidateInfo{
			Index:       i + 1,
			Model:       cand.cfg.Model,
			DisplayName: cand.displayName,
			Effort:      cand.cfg.Effort,
			Note:        cand.note,
		}
		if cand.priceKnown {
			info.Price = formatCandidatePrice(cand.inputPerM, cand.outputPerM, cand.currency)
		}
		cands[i] = info
	}
	if warm && activeIdx >= 0 && activeIdx < len(expanded) {
		active := expanded[activeIdx]
		for i, cand := range expanded {
			if i != activeIdx && cand.canonicalModel != "" && cand.canonicalModel == active.canonicalModel && cand.effortRank > active.effortRank {
				cands[activeIdx].SameModelHigher = append(cands[activeIdx].SameModelHigher, i+1)
			}
		}
		sort.SliceStable(cands[activeIdx].SameModelHigher, func(i, j int) bool {
			ai := cands[activeIdx].SameModelHigher[i] - 1
			aj := cands[activeIdx].SameModelHigher[j] - 1
			return expanded[ai].effortRank < expanded[aj].effortRank
		})
	}

	return AutoPoolPlan{
		RouteName:          routeName,
		Candidates:         cands,
		PoolOrdered:        poolOrdered,
		Warm:               warm,
		WarmActiveIdx:      activeIdx,
		WarmPrefixTokens:   warmPrefix,
		WarmAtTopTier:      warm && poolOrdered && expanded[activeIdx].tier >= expanded[len(expanded)-1].tier,
		RoutingInstruction: r.AutoRoutingInstruction(),
		expanded:           expanded,
		estTokens:          estTokens,
	}, true
}

// ResolveAutoPoolChoice applies warm-cache stickiness and fallback walking to
// a 0-based desiredIdx chosen by Auto routing.
func (r *Router) ResolveAutoPoolChoice(ctx context.Context, plan AutoPoolPlan, outerCfg setting.ModelConfig, req RouteRequest, fallback ResolvedModel, desiredIdx int, matchedReason string, classified bool) (ResolvedModel, error) {
	expanded := plan.expanded
	if len(expanded) == 0 {
		return ResolvedModel{}, fmt.Errorf("auto pool is empty")
	}
	if desiredIdx < 0 || desiredIdx >= len(expanded) {
		desiredIdx = 0
		classified = false
		matchedReason = "fallback"
	}
	desiredTier := expanded[desiredIdx].tier

	if plan.Warm && req.Hints.Session != nil && plan.WarmActiveIdx >= 0 && plan.WarmActiveIdx < len(expanded) {
		st := req.Hints.Session
		activeIdx := plan.WarmActiveIdx
		keepSticky := !classified || desiredIdx == activeIdx
		if !keepSticky && plan.PoolOrdered {
			keepSticky = desiredTier <= expanded[activeIdx].tier
		} else if !keepSticky {
			if cmp, ok := compareComparableCandidates(expanded[desiredIdx], expanded[activeIdx]); ok && cmp <= 0 {
				keepSticky = true
			}
		}
		if keepSticky {
			// When consecutive turns have failed, bump one effort step on the
			// same model (preserving prompt cache) before giving up on escalation.
			if st.ConsecutiveErrors >= 2 && activeIdx < len(plan.Candidates) && len(plan.Candidates[activeIdx].SameModelHigher) > 0 {
				nextIdx := plan.Candidates[activeIdx].SameModelHigher[0] - 1
				if nextIdx >= 0 && nextIdx < len(expanded) {
					desiredIdx = nextIdx
					matchedReason = "escalate:errors"
					keepSticky = false
				}
			}
		}
		if keepSticky {
			kept := st.Active
			kept.RouteName = plan.RouteName
			kept.RouteReason = fmt.Sprintf("sticky %dk", max(1, plan.WarmPrefixTokens/1000))
			kept.RouteTier = expanded[activeIdx].tier
			kept.RouteCandidate = st.ActiveCandidate
			return kept, nil
		}
		if !strings.HasPrefix(matchedReason, "escalate:") {
			matchedReason = "escalate:" + matchedReason
		}
	}

	order := autoPoolWalkOrder(len(expanded), desiredIdx, plan.PoolOrdered)
	var lastErr error
	for step, idx := range order {
		cand := expanded[idx]
		effectiveCand := cand.cfg
		if effectiveCand.Effort == "" && outerCfg.Effort != "" {
			effectiveCand.Effort = outerCfg.Effort
		}
		effectiveCand.Strict = true

		res, err := r.resolveDirect(ctx, effectiveCand, req, fallback)
		if err != nil {
			lastErr = err
			continue
		}
		if !r.candidateFits(res, req.Hints.HasImages, plan.estTokens) {
			lastErr = fmt.Errorf("candidate %s/%s cannot satisfy request capabilities or context window", res.ProviderID, res.ModelID)
			continue
		}
		res.RouteName = plan.RouteName
		res.RouteTier = cand.tier
		res.RouteCandidate = cand.cfg
		if step == 0 {
			res.RouteReason = matchedReason
		} else {
			res.RouteReason = "fallback"
		}
		res.Strict = outerCfg.Strict
		return res, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("auto pool has no usable models")
	}
	if outerCfg.Strict || fallback.Provider == nil {
		return ResolvedModel{}, lastErr
	}
	out := fallback
	out.FellBack = true
	out.FallbackReason = lastErr.Error()
	out.RouteName = plan.RouteName
	out.RouteReason = "fallback-main"
	out.RouteTier = desiredTier
	out.ThinkingEffort = r.resolveEffort(out, fallback, "", req.DefaultLowestEffort)
	return out, nil
}

func (r *Router) resolveAutoPool(ctx context.Context, routeName string, pool []setting.AutoModelEntry, outerCfg setting.ModelConfig, req RouteRequest, fallback ResolvedModel) (ResolvedModel, error) {
	plan, ok := r.PrepareAutoPool(routeName, req)
	if !ok {
		err := fmt.Errorf("auto pool is empty")
		if outerCfg.Strict || fallback.Provider == nil {
			return ResolvedModel{}, err
		}
		out := fallback
		out.FellBack = true
		out.FallbackReason = err.Error()
		out.RouteName = routeName
		out.RouteReason = "fallback-main"
		out.ThinkingEffort = r.resolveEffort(out, fallback, "", req.DefaultLowestEffort)
		return out, nil
	}
	if !r.HasAutoRouter() {
		err := fmt.Errorf("auto mode requires a Fast model (configure in /models → Auto)")
		if outerCfg.Strict || fallback.Provider == nil {
			return ResolvedModel{}, err
		}
		out := fallback
		out.FellBack = true
		out.FallbackReason = err.Error()
		out.RouteName = routeName
		out.RouteReason = "fallback-main"
		out.ThinkingEffort = r.resolveEffort(out, fallback, "", req.DefaultLowestEffort)
		return out, nil
	}

	if plan.WarmAtTopTier {
		st := req.Hints.Session
		kept := st.Active
		kept.RouteName = routeName
		kept.RouteReason = fmt.Sprintf("sticky %dk", max(1, plan.WarmPrefixTokens/1000))
		kept.RouteTier = plan.expanded[plan.WarmActiveIdx].tier
		kept.RouteCandidate = st.ActiveCandidate
		return kept, nil
	}

	desiredIdx := 0
	matchedReason := "default"
	classified := false
	if len(plan.expanded) > 1 && (strings.TrimSpace(req.Hints.Prompt) != "" || req.Hints.HasImages) {
		warmPromptIdx := -1
		if plan.Warm {
			warmPromptIdx = plan.WarmActiveIdx
		}
		if idx, reason, ok := r.classifyWithRouter(ctx, plan.expanded, plan.PoolOrdered, warmPromptIdx, plan.WarmPrefixTokens, req.Hints, plan.estTokens); ok {
			desiredIdx = idx
			matchedReason = reason
			classified = true
		} else {
			matchedReason = "fallback"
		}
	}
	return r.ResolveAutoPoolChoice(ctx, plan, outerCfg, req, fallback, desiredIdx, matchedReason, classified)
}

func (r *Router) candidateFits(target ResolvedModel, hasImages bool, estTokens int) bool {
	if target.Provider == nil || target.ModelID == "" {
		return false
	}
	if r == nil || r.store == nil {
		return true
	}
	norm := normalizeResolvedModel(target)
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
			if estTokens > (win*85)/100 {
				return false
			}
		}
	}
	return true
}

const priceProbeTokens = 1_000

func (r *Router) expandAutoPool(pool []setting.AutoModelEntry) ([]autoPoolCandidate, bool) {
	var out []autoPoolCandidate
	seen := make(map[string]bool, len(pool)*2)
	addCandidate := func(modelRef, eff, userNote string) {
		canonical := strings.ToLower(strings.TrimSpace(modelRef))
		var (
			parsed ProviderID
			auth   AuthMethod
			modID  string
		)
		if ref, err := ParseModelRef(modelRef); err == nil && ref.ModelID != "" {
			parsed = ref.Provider
			auth = ref.AuthMethod
			modID = ref.ModelID
			if parsed != "" {
				if auth == "" && r != nil && r.store != nil {
					auth = r.store.ConnectionAuthMethod(parsed)
				}
				parsed, auth = NormalizeProviderAuth(parsed, auth)
				canonical = strings.ToLower(FormatModelRef(parsed, auth, modID))
			} else {
				canonical = strings.ToLower(modID)
			}
		}

		key := canonical + "\x00" + eff
		if seen[key] {
			return
		}
		seen[key] = true
		cand := autoPoolCandidate{
			cfg:            setting.ModelConfig{Model: modelRef, Effort: eff},
			canonicalModel: canonical,
			note:           sanitizeCandidateNote(userNote),
			effortRank:     effortRankFor(eff),
			orderIdx:       len(out),
		}
		if parsed != "" && modID != "" {
			const scale = 1_000_000 / float64(priceProbeTokens)
			if inM, inOK := EstimateCost(parsed, auth, modID, Usage{Input: priceProbeTokens}); inOK && inM.Currency != "" {
				if outM, outOK := EstimateCost(parsed, auth, modID, Usage{Output: priceProbeTokens}); outOK &&
					inM.Currency == outM.Currency && (inM.Amount > 0 || outM.Amount > 0) {
					inPerM := math.Round(inM.Amount*scale*1e6) / 1e6
					outPerM := math.Round(outM.Amount*scale*1e6) / 1e6
					cand.priceKnown = true
					cand.currency = inM.Currency
					cand.inputPerM = inPerM
					cand.outputPerM = outPerM
					cand.blendedPrice = inPerM + 3*outPerM
				}
			}
			if r != nil && r.store != nil {
				if info, ok := r.store.cachedModel(parsed, auth, modID, func(ModelInfo) bool { return true }); ok {
					if name := strings.TrimSpace(info.DisplayName); name != "" {
						cand.displayName = name
					}
					if cand.note == "" && !cand.priceKnown {
						cand.note = sanitizeCandidateNote(info.Description)
					}
				}
			}
		}
		out = append(out, cand)
	}

	for _, raw := range pool {
		entry := raw.Normalized()
		if entry.IsZero() || setting.IsAutoModel(entry.Model) {
			continue
		}
		if len(entry.Efforts) == 0 {
			addCandidate(entry.Model, "", entry.Note)
			continue
		}
		efforts := slices.Clone(entry.Efforts)
		sort.SliceStable(efforts, func(i, j int) bool {
			return effortRankFor(efforts[i]) < effortRankFor(efforts[j])
		})
		for _, eff := range efforts {
			addCandidate(entry.Model, eff, entry.Note)
		}
	}
	if len(out) == 0 {
		return nil, false
	}

	allPricedSameCurrency := true
	allSameModel := true
	firstCurrency := out[0].currency
	firstModel := out[0].canonicalModel
	for _, c := range out {
		if !c.priceKnown || c.currency != firstCurrency {
			allPricedSameCurrency = false
		}
		if c.canonicalModel != firstModel {
			allSameModel = false
		}
	}

	if allPricedSameCurrency {
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].blendedPrice != out[j].blendedPrice {
				return out[i].blendedPrice < out[j].blendedPrice
			}
			if out[i].effortRank != out[j].effortRank {
				return out[i].effortRank < out[j].effortRank
			}
			return out[i].orderIdx < out[j].orderIdx
		})
		tier := 1
		out[0].tier = tier
		for i := 1; i < len(out); i++ {
			if out[i].blendedPrice > out[i-1].blendedPrice || out[i].effortRank > out[i-1].effortRank {
				tier++
			}
			out[i].tier = tier
		}
		return out, true
	}

	if allSameModel {
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].effortRank != out[j].effortRank {
				return out[i].effortRank < out[j].effortRank
			}
			return out[i].orderIdx < out[j].orderIdx
		})
		for i := range out {
			out[i].tier = out[i].effortRank + 1
		}
		return out, true
	}

	return out, false
}

func compareComparableCandidates(a, b autoPoolCandidate) (int, bool) {
	if a.canonicalModel != "" && a.canonicalModel == b.canonicalModel {
		switch {
		case a.effortRank < b.effortRank:
			return -1, true
		case a.effortRank > b.effortRank:
			return 1, true
		default:
			return 0, true
		}
	}
	if a.priceKnown && b.priceKnown && a.currency == b.currency {
		switch {
		case a.blendedPrice < b.blendedPrice:
			return -1, true
		case a.blendedPrice > b.blendedPrice:
			return 1, true
		case a.effortRank < b.effortRank:
			return -1, true
		case a.effortRank > b.effortRank:
			return 1, true
		default:
			return 0, true
		}
	}
	return 0, false
}

func effortRankFor(effort string) int {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "off", "none":
		return 0
	case "minimal":
		return 1
	case "low":
		return 2
	case "", "medium":
		return 3
	case "high":
		return 4
	case "xhigh":
		return 5
	case "max":
		return 6
	default:
		return 3
	}
}

func formatCandidatePrice(inPerM, outPerM float64, cur Currency) string {
	prefix := string(cur) + " "
	switch cur {
	case CurrencyUSD:
		prefix = "$"
	case CurrencyCNY:
		prefix = "¥"
	}
	formatRate := func(v float64) string {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return fmt.Sprintf("%s%s/%s%s", prefix, formatRate(inPerM), prefix, formatRate(outPerM))
}

func autoPoolWalkOrder(n, start int, preferUpward bool) []int {
	order := make([]int, 0, n)
	order = append(order, start)
	if preferUpward {
		for i := start + 1; i < n; i++ {
			order = append(order, i)
		}
		for i := start - 1; i >= 0; i-- {
			order = append(order, i)
		}
		return order
	}
	for delta := 1; start+delta < n || start-delta >= 0; delta++ {
		if start+delta < n {
			order = append(order, start+delta)
		}
		if start-delta >= 0 {
			order = append(order, start-delta)
		}
	}
	return order
}

func (r *Router) activeAutoPoolIndex(st *RouteSessionState, expanded []autoPoolCandidate) int {
	if st == nil {
		return -1
	}
	norm := normalizeResolvedModel(st.Active)
	effortMatches := func(candEffort string) bool {
		if candEffort == "" {
			return true
		}
		eff := candEffort
		if norm.Provider != nil && r != nil {
			eff = ResolveThinkingEffortForModel(norm.Provider, r.store, norm.CurrentModelInfo(), candEffort)
		}
		return strings.EqualFold(eff, norm.ThinkingEffort)
	}
	if !st.ActiveCandidate.IsZero() {
		for i, cand := range expanded {
			if cand.cfg == st.ActiveCandidate && effortMatches(cand.cfg.Effort) {
				return i
			}
		}
	}
	for i, cand := range expanded {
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
		if !effortMatches(cand.cfg.Effort) {
			continue
		}
		return i
	}
	return -1
}

func (r *Router) classifyWithRouter(ctx context.Context, expanded []autoPoolCandidate, poolOrdered bool, warmActiveIdx int, warmPrefixTokens int, hints RouteHints, estTokens int) (int, string, bool) {
	if r == nil || r.settings == nil || len(expanded) <= 1 {
		return 0, "", false
	}
	trimmedPrompt := strings.TrimSpace(hints.Prompt)
	if trimmedPrompt == "" && !hints.HasImages {
		return 0, "", false
	}
	data := r.settings()
	if data == nil {
		return 0, "", false
	}
	routerCfg := data.ResolveModelConfig(setting.SlotFast)
	if routerCfg.IsZero() || routerCfg.IsInherit() || setting.IsAutoModel(routerCfg.Model) {
		return 0, "", false
	}

	callCtx, cancel := context.WithTimeout(ctx, defaultAutoRouterTimeout)
	defer cancel()

	routerModel, err := r.resolveDirect(callCtx, routerCfg, RouteRequest{
		Slot:                setting.SlotFast,
		DefaultLowestEffort: true,
	}, ResolvedModel{})
	if err != nil || routerModel.Provider == nil || routerModel.ModelID == "" {
		log.Logger().Debug("auto router: resolve failed", zap.String("model", routerCfg.Model), zap.Error(err))
		return 0, "", false
	}
	client := routerModel.Client(r.store, autoRouterMaxTokens)
	if client == nil {
		return 0, "", false
	}

	sysPrompt := r.buildAutoRouterSystemPrompt(expanded, poolOrdered, warmActiveIdx, warmPrefixTokens)
	userText := buildAutoRouterUserMessage(trimmedPrompt, hints, estTokens)
	resp, err := client.CompleteUncached(callCtx, sysPrompt, []core.Message{core.UserMessage(userText, nil)}, nil, autoRouterMaxTokens)
	if err != nil {
		log.Logger().Debug("auto router: completion failed", zap.String("model", routerModel.ModelID), zap.String("effort", routerModel.ThinkingEffort), zap.Error(err))
		return 0, "", false
	}
	idx, reason, ok := parseAutoRouterChoice(resp.Text(), len(expanded))
	if !ok {
		log.Logger().Debug("auto router: unparseable response", zap.String("model", routerModel.ModelID), zap.String("effort", routerModel.ThinkingEffort), zap.String("text", resp.Text()), zap.String("stop_reason", string(resp.StopReason)), zap.Int("output_tokens", resp.Usage.Output))
		return 0, "", false
	}
	if reason == "" {
		reason = "router"
	}
	log.Logger().Debug("auto router: selected", zap.String("model", routerModel.ModelID), zap.Int("choice", idx+1), zap.String("target", expanded[idx].cfg.Model), zap.String("target_effort", expanded[idx].cfg.Effort), zap.String("reason", reason))
	return idx, reason, true
}

func buildAutoRouterUserMessage(trimmedPrompt string, hints RouteHints, estTokens int) string {
	userText := truncateRunes(trimmedPrompt, maxAutoRouterPromptRunes)
	var meta []string
	if hints.HasImages {
		meta = append(meta, "attachments: images")
	}
	if estTokens >= 1000 {
		meta = append(meta, fmt.Sprintf("context: ~%dk tokens", estTokens/1000))
	}
	if hints.Session != nil {
		if hints.Session.TurnCount > 0 {
			meta = append(meta, fmt.Sprintf("turn: %d", hints.Session.TurnCount+1))
		}
		if hints.Session.ConsecutiveErrors >= 2 {
			meta = append(meta, fmt.Sprintf("%d consecutive turns had errors/tool failures — consider escalating effort or model", hints.Session.ConsecutiveErrors))
		} else if hints.Session.RecentError {
			meta = append(meta, "previous turn had errors/tool failures")
		}
		if hints.Session.RecentSteer {
			meta = append(meta, "user recently steered/interrupted the previous turn")
		}
	}
	if len(meta) == 0 {
		return userText
	}
	if userText == "" {
		return "[" + strings.Join(meta, "; ") + "]"
	}
	return userText + "\n\n[" + strings.Join(meta, "; ") + "]"
}

func (r *Router) buildAutoRouterSystemPrompt(expanded []autoPoolCandidate, poolOrdered bool, warmActiveIdx int, warmPrefixTokens int) string {
	var sb strings.Builder
	sb.WriteString("You are a model router. Choose the best candidate from the numbered list below for the user's request.\n\n")
	sb.WriteString("Routing policy:\n")
	sb.WriteString(r.AutoRoutingInstruction())
	if poolOrdered {
		sb.WriteString("\n\nCandidates (ordered from lightest to strongest):\n")
	} else {
		sb.WriteString("\n\nCandidates (not ordered by strength; judge each model's capability and effort yourself):\n")
	}
	for i, cand := range expanded {
		fmt.Fprintf(&sb, "%d: %s", i+1, cand.cfg.Model)
		if cand.displayName != "" && !strings.EqualFold(cand.displayName, cand.cfg.Model) {
			fmt.Fprintf(&sb, " [%s]", cand.displayName)
		}
		if cand.cfg.Effort != "" {
			fmt.Fprintf(&sb, " (effort: %s)", cand.cfg.Effort)
		}
		if cand.priceKnown {
			fmt.Fprintf(&sb, " (%s per 1M in/out)", formatCandidatePrice(cand.inputPerM, cand.outputPerM, cand.currency))
		}
		if cand.note != "" {
			fmt.Fprintf(&sb, " — %s", cand.note)
		}
		sb.WriteByte('\n')
	}
	if warmActiveIdx >= 0 && warmActiveIdx < len(expanded) {
		active := expanded[warmActiveIdx]
		var sameModelHigherIdx []int
		for i, cand := range expanded {
			if i != warmActiveIdx && cand.canonicalModel != "" && cand.canonicalModel == active.canonicalModel && cand.effortRank > active.effortRank {
				sameModelHigherIdx = append(sameModelHigherIdx, i)
			}
		}
		sort.SliceStable(sameModelHigherIdx, func(i, j int) bool {
			return expanded[sameModelHigherIdx[i]].effortRank < expanded[sameModelHigherIdx[j]].effortRank
		})
		sameModelHigher := make([]string, 0, len(sameModelHigherIdx))
		for _, idx := range sameModelHigherIdx {
			sameModelHigher = append(sameModelHigher, fmt.Sprintf("#%d", idx+1))
		}
		fmt.Fprintf(&sb, "\nWarm session context:\nThe conversation currently uses #%d with a warm prompt cache (~%dk tokens). Keep #%d unless the new request clearly requires stronger capability.",
			warmActiveIdx+1, max(1, warmPrefixTokens/1000), warmActiveIdx+1)
		if len(sameModelHigher) > 0 {
			fmt.Fprintf(&sb, " If escalation is needed, prefer raising effort on the same model (%s) before switching to a different model (which invalidates the prompt cache).\n",
				strings.Join(sameModelHigher, ", "))
		} else {
			sb.WriteString(" Switching to a different model invalidates the prompt cache.\n")
		}
	}
	sb.WriteString("\nReply with ONLY a JSON object: {\"choice\": <1-based integer>, \"reason\": \"<1-3 word label>\"}")
	return sb.String()
}

func sanitizeCandidateNote(s string) string {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) == 0 {
		return ""
	}
	return strings.TrimSpace(truncateRunes(strings.Join(fields, " "), 80))
}

func parseAutoRouterChoice(raw string, count int) (int, string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || count <= 0 {
		return 0, "", false
	}
	if start := strings.IndexByte(trimmed, '{'); start >= 0 {
		if end := strings.LastIndexByte(trimmed, '}'); end > start {
			var parsed struct {
				Choice int    `json:"choice"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal([]byte(trimmed[start:end+1]), &parsed); err == nil {
				if parsed.Choice >= 1 && parsed.Choice <= count {
					return parsed.Choice - 1, sanitizeRouterReason(parsed.Reason), true
				}
			}
		}
	}
	if n, err := strconv.Atoi(strings.Fields(trimmed)[0]); err == nil && n >= 1 && n <= count {
		return n - 1, "", true
	}
	return 0, "", false
}

func sanitizeRouterReason(s string) string {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) == 0 {
		return ""
	}
	if len(fields) > 3 {
		fields = fields[:3]
	}
	out := strings.Join(fields, " ")
	out = strings.TrimSpace(truncateRunes(out, 24))
	return out
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}
