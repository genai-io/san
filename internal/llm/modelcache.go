package llm

import (
	"strings"
	"time"
)

// What San remembers about models: each provider's listing, cached because
// fetching it is a network round-trip, and what San concludes from it.
//
// Above all the context window, which is the denominator of every "how full is
// the context" question — the status bar's percentage and the agent's
// auto-compaction trigger. Both must get the same answer, so both go through
// EffectiveContextWindow. Issue #338 was the two disagreeing.

// modelCacheTTL is how long a provider's listing is trusted before it is
// fetched again.
const modelCacheTTL = 24 * time.Hour

// modelCache is one provider's listing, as of when it was fetched.
type modelCache struct {
	CachedAt time.Time   `json:"cachedAt"`
	Models   []ModelInfo `json:"models"`
}

// contextLimit is the window and output cap the user set by hand for a
// model, via /context limit. It outranks anything a provider published.
type contextLimit struct {
	ContextWindow int `json:"inputTokenLimit"`
	MaxOutput     int `json:"outputTokenLimit"`
}

// CacheModels saves model information for a provider.
func (s *Store) CacheModels(provider ProviderID, authMethod AuthMethod, models []ModelInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := providerKey(provider, authMethod)
	s.data.Models[key] = modelCache{
		CachedAt: time.Now(),
		Models:   models,
	}

	return s.save()
}

func (s *Store) setCachedModels(provider ProviderID, authMethod AuthMethod, models []ModelInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.initMaps()
	s.data.Models[providerKey(provider, authMethod)] = modelCache{
		CachedAt: time.Now(),
		Models:   models,
	}
}

// CachedModels returns cached models if they exist and are not expired
func (s *Store) CachedModels(provider ProviderID, authMethod AuthMethod) ([]ModelInfo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	cache, ok := s.data.Models[providerKey(provider, authMethod)]
	if !ok {
		return nil, false
	}
	if time.Since(cache.CachedAt) > modelCacheTTL {
		return nil, false
	}

	return cache.Models, true
}

// CachedModelsByProvider returns every cached listing, keyed by
// provider:auth_method.
//
// Fresh entries win; the expired ones are handed back only when nothing is
// fresh, which is what lets the picker draw immediately from a stale cache
// instead of blocking on a refresh. Both halves are gathered in one locked
// pass, so the two answers cannot come from two different moments — and an
// empty listing counts as nothing either way, whatever its age.
func (s *Store) CachedModelsByProvider() map[string][]ModelInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	fresh := make(map[string][]ModelInfo)
	stale := make(map[string][]ModelInfo)
	for key, cache := range s.data.Models {
		if len(cache.Models) == 0 {
			continue
		}
		if time.Since(cache.CachedAt) > modelCacheTTL {
			stale[key] = cache.Models
		} else {
			fresh[key] = cache.Models
		}
	}
	if len(fresh) > 0 {
		return fresh
	}
	return stale
}

// RemoveCachedModels removes cached models for a provider and auth method.
func (s *Store) RemoveCachedModels(provider ProviderID, authMethod AuthMethod) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.data.Models, providerKey(provider, authMethod))
	return s.save()
}

// CachedModelDisplayName returns the display name for a model ID found in any
// cached provider list, ignoring TTL. Returns "" if the ID isn't cached.
//
// The same model can be cached under several provider/auth keys (e.g. a model
// offered both directly and via an aggregator). One provider may list a real
// display name ("DeepSeek V4 Pro") while another only echoes the raw ID
// ("deepseek-v4-pro"). Returning whichever entry we hit first would make the
// status bar flicker between the two, because Go randomizes map iteration
// order between renders. So we prefer a real display name — one that differs
// from the ID — choosing the lexically first when providers disagree — and
// only fall back to the raw name/ID when no real name exists. Scans in place
// without allocating, since it runs on every render.
func (s *Store) CachedModelDisplayName(id string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	raw, displayName := "", ""
	for _, cache := range s.data.Models {
		for _, m := range cache.Models {
			if m.ID != id {
				continue
			}
			name := m.DisplayName
			if name == "" {
				name = m.Name
			}
			if name != "" && name != id {
				if displayName == "" || name < displayName {
					displayName = name
				}
			} else if name != "" {
				raw = name
			}
		}
	}
	if displayName != "" {
		return displayName
	}
	return raw
}

// cachedModel returns one model's cached record from a single provider/auth
// listing, ignoring TTL.
//
// Provider-scoped on purpose: the same model ID can be served by several auth
// methods with different windows and different capabilities (gpt-5.5 at 400k
// via the API, 272k via the ChatGPT subscription), so a lookup that scanned
// every cache could answer differently between two renders. TTL is ignored
// equally on purpose — a context window rarely changes, and a stale-but-real
// figure beats falling back to a cross-provider guess once the cache expires.
func (s *Store) cachedModel(provider ProviderID, authMethod AuthMethod, id string, match func(ModelInfo) bool) (ModelInfo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// A missing key yields the zero modelCache, whose nil Models ranges zero
	// times — no separate absence check needed.
	for _, m := range s.data.Models[providerKey(provider, authMethod)].Models {
		if m.ID == id && match(m) {
			return m, true
		}
	}
	return ModelInfo{}, false
}

// CachedModelLimitsForProvider returns a model's token limits from one
// provider's listing, or (0, 0) when it states no window.
func (s *Store) CachedModelLimitsForProvider(provider ProviderID, authMethod AuthMethod, id string) (contextWindow, maxOutput int) {
	m, ok := s.cachedModel(provider, authMethod, id, func(m ModelInfo) bool { return m.ContextWindow > 0 })
	if !ok {
		return 0, 0
	}
	return m.ContextWindow, m.MaxOutput
}

// CachedModelLimits returns the token limits for a model ID found in any
// cached provider list, ignoring TTL. Returns (0, 0) when no cached entry
// reports a context window for the ID.
//
// The companion to CachedModelDisplayName, and for the same reason: the same
// model can be cached under several provider/auth keys, and only some report a
// context window. An OpenAI-compatible aggregator often echoes the raw model ID
// with no context length (limit 0), while the model's native provider knows the
// real window (e.g. DeepSeek V4 Pro at 1M). Resolving the limit from only the
// current provider's cache would then render "--" even though another cache
// knows the answer. So we scan all caches for the ID. When several report a
// non-zero window we keep the largest, both because it best reflects the
// model's real capability and because a fixed choice is deterministic — Go
// randomizes map iteration order, so returning the first hit would flicker the
// status bar between providers. Scans in place without allocating, since it
// feeds the status bar on every render.
func (s *Store) CachedModelLimits(id string) (contextWindow, maxOutput int) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, cache := range s.data.Models {
		for _, m := range cache.Models {
			if m.ID == id && m.ContextWindow > contextWindow {
				contextWindow, maxOutput = m.ContextWindow, m.MaxOutput
			}
		}
	}
	return contextWindow, maxOutput
}

// CachedModelReasoningForProvider returns a model's reasoning ladder from one
// provider's listing. The capability was normalized by NewReasoningCapability
// at write time, so it is handed back as-is rather than re-normalized on every
// (hot-path) lookup; callers treat it as read-only.
func (s *Store) CachedModelReasoningForProvider(provider ProviderID, authMethod AuthMethod, id string) (*ReasoningCapability, bool) {
	m, ok := s.cachedModel(provider, authMethod, id, func(m ModelInfo) bool { return m.Reasoning != nil })
	if !ok {
		return nil, false
	}
	return m.Reasoning, true
}

// SetContextLimit overrides a model's context window and max output by hand. It
// outranks every cached listing (see EffectiveContextWindow), so the cache is
// left alone and ClearContextLimit restores what the provider said.
func (s *Store) SetContextLimit(modelID string, contextWindow, maxOutput int) error {
	return s.SetContextLimitFor("", "", modelID, contextWindow, maxOutput)
}

// SetContextLimitFor overrides context limits scoped to (provider, auth, modelID).
func (s *Store) SetContextLimitFor(provider ProviderID, auth AuthMethod, modelID string, contextWindow, maxOutput int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.initMaps()
	auth = s.resolvePrefAuthLocked(provider, auth)
	key := modelPrefKey(provider, auth, modelID)
	if key == modelID {
		suffix := "/" + modelID
		for existing := range s.data.ContextLimits {
			if strings.HasSuffix(existing, suffix) {
				delete(s.data.ContextLimits, existing)
			}
		}
	}
	s.data.ContextLimits[key] = contextLimit{ContextWindow: contextWindow, MaxOutput: maxOutput}
	return s.save()
}

// ClearContextLimit drops a model's hand-set override.
func (s *Store) ClearContextLimit(modelID string) error {
	return s.ClearContextLimitFor("", "", modelID)
}

// ClearContextLimitFor drops a model's hand-set override for (provider, auth, modelID)
// as well as any legacy bare modelID override.
func (s *Store) ClearContextLimitFor(provider ProviderID, auth AuthMethod, modelID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	auth = s.resolvePrefAuthLocked(provider, auth)
	key := modelPrefKey(provider, auth, modelID)
	delete(s.data.ContextLimits, key)
	if key != modelID {
		delete(s.data.ContextLimits, modelID)
	} else {
		suffix := "/" + modelID
		for existing := range s.data.ContextLimits {
			if strings.HasSuffix(existing, suffix) {
				delete(s.data.ContextLimits, existing)
			}
		}
	}
	return s.save()
}

// ContextLimit returns custom token limits for a model.
func (s *Store) ContextLimit(modelID string) (contextWindow, maxOutput int, ok bool) {
	return s.ContextLimitFor("", "", modelID)
}

// ContextLimitFor returns custom token limits for (provider, auth, modelID),
// falling back to any legacy bare modelID entry.
func (s *Store) ContextLimitFor(provider ProviderID, auth AuthMethod, modelID string) (contextWindow, maxOutput int, ok bool) {
	if s == nil || modelID == "" {
		return 0, 0, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	auth = s.resolvePrefAuthLocked(provider, auth)
	if key := modelPrefKey(provider, auth, modelID); key != modelID {
		if override, exists := s.data.ContextLimits[key]; exists {
			return override.ContextWindow, override.MaxOutput, true
		}
	}
	override, exists := s.data.ContextLimits[modelID]
	if !exists {
		return 0, 0, false
	}
	return override.ContextWindow, override.MaxOutput, true
}

// EffectiveContextWindow resolves a model's context window from configuration
// and cache, returning 0 when it cannot be determined. There is deliberately no
// default: a guessed window is acted on silently. An unknown one skips
// proactive compaction, leaves the prompt-too-long retry to recover, and the
// status bar reads "--" instead of a percentage of a guess.
//
// Order: the user's /context limit override, then this
// provider+auth's cached figure, then the largest figure cached for the ID
// under any provider (an aggregator may serve a model without publishing its
// window while the native provider knows it).
//
// auth disambiguates a model ID cached under several auth methods with
// different windows (gpt-5.5: 400k via the API, 272k via a subscription).
func (s *Store) EffectiveContextWindow(provider ProviderID, auth AuthMethod, modelID string) int {
	if s == nil || modelID == "" {
		return 0
	}
	if in, _, ok := s.ContextLimitFor(provider, auth, modelID); ok && in > 0 {
		return in
	}
	if in, _ := s.CachedModelLimitsForProvider(provider, auth, modelID); in > 0 {
		return in
	}
	in, _ := s.CachedModelLimits(modelID)
	return in
}

// EffectiveMaxOutput resolves a model's output token limit from configuration
// and cache, returning 0 when unknown. Mirrors EffectiveContextWindow's lookup
// order so resumed sessions and /context overrides stay consistent.
func (s *Store) EffectiveMaxOutput(provider ProviderID, auth AuthMethod, modelID string) int {
	if s == nil || modelID == "" {
		return 0
	}
	if _, out, ok := s.ContextLimitFor(provider, auth, modelID); ok && out > 0 {
		return out
	}
	if _, out := s.CachedModelLimitsForProvider(provider, auth, modelID); out > 0 {
		return out
	}
	_, out := s.CachedModelLimits(modelID)
	return out
}

// EffectiveMaxPromptTokens returns a provider's explicit prompt token ceiling
// when cached for (provider, auth, modelID). A manual /context limit override
// takes precedence and clears the provider ceiling.
func (s *Store) EffectiveMaxPromptTokens(provider ProviderID, auth AuthMethod, modelID string) int {
	if s == nil || modelID == "" {
		return 0
	}
	if in, _, ok := s.ContextLimitFor(provider, auth, modelID); ok && in > 0 {
		return 0
	}
	m, ok := s.cachedModel(provider, auth, modelID, func(m ModelInfo) bool { return m.MaxPromptTokens > 0 })
	if !ok {
		return 0
	}
	return m.MaxPromptTokens
}
