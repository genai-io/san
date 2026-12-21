package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/setting"
)

const (
	// DefaultAutoRoutingInstruction is the default model-selection policy shared
	// by the Auto router classifier and the Main agent's Subagent Auto reminder.
	DefaultAutoRoutingInstruction = "Pick a lighter model for fast search or summary tasks and a stronger model or higher effort for complex reasoning, debugging, or code review."

	defaultAutoRouterTimeout = 8 * time.Second
	maxAutoRouterPromptRunes = 2000
)

// RouteSessionState tracks the active physical model and KV-cache warmth for a
// conversation so Auto routing avoids cache-busting downgrades across turns.
type RouteSessionState struct {
	RouteName       string
	Active          ResolvedModel
	ActiveTier      int
	ActiveCandidate setting.ModelConfig
	LastInferenceAt time.Time
	PrefixTokens    int
	Compacted       bool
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
	cfg        setting.ModelConfig
	modelClass int
	score      int
}

// HasAutoPool reports whether settings.auto has at least one usable model entry.
func (r *Router) HasAutoPool() bool {
	return len(expandAutoPool(r.autoPoolEntries())) > 0
}

// HasAutoRouter reports whether models.router is configured to a concrete model.
func (r *Router) HasAutoRouter() bool {
	if r == nil || r.settings == nil {
		return false
	}
	data := r.settings()
	if data == nil {
		return false
	}
	cfg := data.ResolveModelConfig(setting.SlotRouter)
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
	_, bestScore := autoCandidateScore("", best)
	for _, e := range efforts[1:] {
		_, score := autoCandidateScore("", e)
		if score < bestScore {
			best = e
			bestScore = score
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

func (r *Router) resolveAutoPool(ctx context.Context, routeName string, pool []setting.AutoModelEntry, outerCfg setting.ModelConfig, req RouteRequest, fallback ResolvedModel) (ResolvedModel, error) {
	expanded := expandAutoPool(pool)
	if len(expanded) == 0 {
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
		err := fmt.Errorf("auto mode requires a Router model (configure in /models → Auto)")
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

	// Skip the router LLM call if a warm session is already at the top tier
	// (no escalation is possible) and still fits the current request.
	if st := req.Hints.Session; st != nil && st.RouteName == routeName &&
		st.Active.Provider != nil && st.Active.ModelID != "" && !st.Compacted && !st.LastInferenceAt.IsZero() &&
		st.ActiveTier >= expanded[len(expanded)-1].score {
		if r.candidateFits(st.Active, req.Hints.HasImages, estTokens) && r.activeInAutoPool(st, expanded) {
			prefix := st.PrefixTokens
			if req.Hints.PrefixTokens > prefix {
				prefix = req.Hints.PrefixTokens
			}
			elapsed := now.Sub(st.LastInferenceAt)
			if elapsed >= 0 && elapsed < setting.DefaultAutoCacheTTL && prefix >= setting.DefaultAutoCacheMinTokens {
				kept := st.Active
				kept.RouteName = routeName
				kept.RouteReason = fmt.Sprintf("sticky %dk", max(1, prefix/1000))
				kept.RouteTier = st.ActiveTier
				kept.RouteCandidate = st.ActiveCandidate
				return kept, nil
			}
		}
	}

	desiredIdx := 0
	matchedReason := "default"
	if len(expanded) > 1 && (strings.TrimSpace(req.Hints.Prompt) != "" || req.Hints.HasImages) {
		if idx, reason, ok := r.classifyWithRouter(ctx, expanded, req.Hints.Prompt, req.Hints.HasImages); ok {
			desiredIdx = idx
			matchedReason = reason
		} else {
			matchedReason = "fallback"
		}
	}
	desiredTier := expanded[desiredIdx].score

	if st := req.Hints.Session; st != nil && st.RouteName == routeName &&
		st.Active.Provider != nil && st.Active.ModelID != "" && !st.Compacted && !st.LastInferenceAt.IsZero() {
		if r.candidateFits(st.Active, req.Hints.HasImages, estTokens) && r.activeInAutoPool(st, expanded) {
			prefix := st.PrefixTokens
			if req.Hints.PrefixTokens > prefix {
				prefix = req.Hints.PrefixTokens
			}
			elapsed := now.Sub(st.LastInferenceAt)
			warm := elapsed >= 0 && elapsed < setting.DefaultAutoCacheTTL && prefix >= setting.DefaultAutoCacheMinTokens
			if warm && desiredTier <= st.ActiveTier {
				kept := st.Active
				kept.RouteName = routeName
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

	order := autoPoolWalkOrder(len(expanded), desiredIdx)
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
		if !r.candidateFits(res, req.Hints.HasImages, estTokens) {
			lastErr = fmt.Errorf("candidate %s/%s cannot satisfy request capabilities or context window", res.ProviderID, res.ModelID)
			continue
		}
		res.RouteName = routeName
		res.RouteTier = cand.score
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
	out.RouteName = routeName
	out.RouteReason = "fallback-main"
	out.RouteTier = desiredTier
	out.ThinkingEffort = r.resolveEffort(out, fallback, "", req.DefaultLowestEffort)
	return out, nil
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

func expandAutoPool(pool []setting.AutoModelEntry) []autoPoolCandidate {
	var out []autoPoolCandidate
	seen := make(map[string]bool, len(pool)*2)
	for _, raw := range pool {
		entry := raw.Normalized()
		if entry.IsZero() || setting.IsAutoModel(entry.Model) {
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

func autoPoolWalkOrder(n, start int) []int {
	order := make([]int, 0, n)
	order = append(order, start)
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

func (r *Router) activeInAutoPool(st *RouteSessionState, expanded []autoPoolCandidate) bool {
	if st == nil {
		return false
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
	for _, cand := range expanded {
		if !st.ActiveCandidate.IsZero() && cand.cfg == st.ActiveCandidate {
			if effortMatches(cand.cfg.Effort) {
				return true
			}
			continue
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
		if !effortMatches(cand.cfg.Effort) {
			continue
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
		if containsWordToken(modelID, tok) {
			return true
		}
	}
	return false
}

func containsWordToken(s, phrase string) bool {
	if phrase == "" || len(s) < len(phrase) {
		return false
	}
	for offset := 0; offset <= len(s)-len(phrase); {
		idx := strings.Index(s[offset:], phrase)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(phrase)
		leftOK := start == 0 || !isASCIIWordByte(s[start-1])
		rightOK := end == len(s) || !isASCIIWordByte(s[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func (r *Router) classifyWithRouter(ctx context.Context, expanded []autoPoolCandidate, prompt string, hasImages bool) (int, string, bool) {
	if r == nil || r.settings == nil || len(expanded) <= 1 {
		return 0, "", false
	}
	trimmedPrompt := strings.TrimSpace(prompt)
	if trimmedPrompt == "" && !hasImages {
		return 0, "", false
	}
	data := r.settings()
	if data == nil {
		return 0, "", false
	}
	routerCfg := data.ResolveModelConfig(setting.SlotRouter)
	if routerCfg.IsZero() || routerCfg.IsInherit() || setting.IsAutoModel(routerCfg.Model) {
		return 0, "", false
	}

	callCtx, cancel := context.WithTimeout(ctx, defaultAutoRouterTimeout)
	defer cancel()

	routerModel, err := r.resolveDirect(callCtx, routerCfg, RouteRequest{
		Slot:                setting.SlotRouter,
		DefaultLowestEffort: true,
	}, ResolvedModel{})
	if err != nil || routerModel.Provider == nil || routerModel.ModelID == "" {
		return 0, "", false
	}
	client := routerModel.Client(r.store, 128)
	if client == nil {
		return 0, "", false
	}

	sysPrompt := r.buildAutoRouterSystemPrompt(expanded)
	userText := truncateRunes(trimmedPrompt, maxAutoRouterPromptRunes)
	if hasImages {
		userText += "\n\n[attachments: images]"
	}
	resp, err := client.CompleteUncached(callCtx, sysPrompt, []core.Message{core.UserMessage(userText, nil)}, nil, 128)
	if err != nil {
		return 0, "", false
	}
	idx, reason, ok := parseAutoRouterChoice(resp.Text(), len(expanded))
	if !ok {
		return 0, "", false
	}
	if reason == "" {
		reason = "router"
	}
	return idx, reason, true
}

func (r *Router) buildAutoRouterSystemPrompt(expanded []autoPoolCandidate) string {
	var sb strings.Builder
	sb.WriteString("You are a model router. Choose the best candidate from the numbered list below for the user's request.\n\n")
	sb.WriteString("Routing policy:\n")
	sb.WriteString(r.AutoRoutingInstruction())
	sb.WriteString("\n\nCandidates (ordered from lightest to strongest):\n")
	for i, cand := range expanded {
		fmt.Fprintf(&sb, "%d: %s", i+1, cand.cfg.Model)
		if cand.cfg.Effort != "" {
			fmt.Fprintf(&sb, " (effort: %s)", cand.cfg.Effort)
		}
		sb.WriteByte('\n')
	}
	sb.WriteString("\nReply with ONLY a JSON object: {\"choice\": <1-based integer>, \"reason\": \"<1-3 word label>\"}")
	return sb.String()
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
