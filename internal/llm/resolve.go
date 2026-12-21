package llm

import (
	"context"
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// ResolvedModel is one concrete, ready-to-use model target.
type ResolvedModel struct {
	Provider       Provider
	ProviderID     ProviderID
	AuthMethod     AuthMethod
	ModelID        string
	ThinkingEffort string
	Strict         bool
	FellBack       bool
	FallbackReason string
	RouteName      string
	RouteKind      string
	RouteReason    string
	RouteTier      int
	RouteCandidate setting.ModelConfig
}

// SameTarget reports whether r and other point to the same provider, auth
// method, and model ID. Callers that share the main prompt cache prefix
// (/btw, recap, memory update) use this to decide whether prefix reuse applies.
func (r ResolvedModel) SameTarget(other ResolvedModel) bool {
	if r.ModelID == "" || r.ModelID != other.ModelID {
		return false
	}
	nr := normalizeResolvedModel(r)
	no := normalizeResolvedModel(other)
	if nr.ProviderID == "" || no.ProviderID == "" || nr.ProviderID != no.ProviderID {
		return false
	}
	if nr.AuthMethod != "" && no.AuthMethod != "" && nr.AuthMethod != no.AuthMethod {
		return false
	}
	return true
}

// CurrentModelInfo converts r into the store metadata shape.
func (r ResolvedModel) CurrentModelInfo() *CurrentModelInfo {
	if r.ModelID == "" && r.ProviderID == "" {
		return nil
	}
	return &CurrentModelInfo{
		Provider:   r.ProviderID,
		AuthMethod: r.AuthMethod,
		ModelID:    r.ModelID,
	}
}

// Client constructs a configured *Client for r. When maxTokens <= 0 and store
// is non-nil, the store's effective output cap is applied.
func (r ResolvedModel) Client(store *Store, maxTokens int) *Client {
	if r.Provider == nil || r.ModelID == "" {
		return nil
	}
	if maxTokens <= 0 && store != nil {
		if maxOut := store.EffectiveMaxOutput(r.ProviderID, r.AuthMethod, r.ModelID); maxOut > 0 {
			maxTokens = OutputCap(maxOut)
		}
	}
	c := NewClient(r.Provider, r.ModelID, maxTokens)
	if r.ThinkingEffort != "" {
		c.SetThinkingEffort(r.ThinkingEffort)
	}
	return c
}

// RouteRequest describes one model lookup.
type RouteRequest struct {
	Slot                setting.ModelSlot
	Override            setting.ModelConfig
	Fallback            ResolvedModel
	DefaultLowestEffort bool
	Hints               RouteHints
}

// Router routes any AI slot or model reference to a concrete ResolvedModel,
// caching open provider endpoints internally.
type Router struct {
	store    *Store
	pool     *ProviderPool
	settings func() *setting.Data
}

// NewRouter constructs a Router backed by store and a live settings getter.
func NewRouter(store *Store, settings func() *setting.Data) *Router {
	return &Router{
		store:    store,
		pool:     NewProviderPool(store),
		settings: settings,
	}
}

// Store returns the router's backing connection/model store.
func (r *Router) Store() *Store {
	if r == nil {
		return nil
	}
	return r.store
}

// Reset clears cached provider endpoints after credentials change.
func (r *Router) Reset() {
	if r == nil || r.pool == nil {
		return
	}
	r.pool.Reset()
}

type failingProvider struct {
	err error
}

func (p failingProvider) Client(string, map[string]string) (*ai.Client, error) { return nil, p.err }
func (p failingProvider) ListModels(context.Context) ([]ModelInfo, error)      { return nil, p.err }
func (p failingProvider) Name() string                                         { return "strict-error" }

// NewFailingClient returns a *Client whose inferences always fail with err.
// Callers use it to keep strict slot resolution errors fail-closed.
func NewFailingClient(err error) *Client {
	return NewClient(failingProvider{err: err}, "strict-error", 1)
}

// FailingResolvedModel returns a ResolvedModel whose provider always fails with err.
func FailingResolvedModel(err error) ResolvedModel {
	return ResolvedModel{
		Provider:   failingProvider{err: err},
		ProviderID: "strict-error",
		ModelID:    "strict-error",
		Strict:     true,
	}
}

// ResolveProvider returns a cached Provider for (vendor, auth, modelID).
func (r *Router) ResolveProvider(ctx context.Context, vendor ProviderID, auth AuthMethod, modelID string) (Provider, error) {
	if r == nil || r.pool == nil {
		return nil, fmt.Errorf("model router is not configured")
	}
	return r.pool.Resolve(ctx, vendor, auth, modelID)
}

// Route routes req into a concrete ResolvedModel. When a configured target
// names a virtual model under settings.routes, Route evaluates its rules and
// stickiness policy. When a configured target cannot be reached, Route falls
// back to req.Fallback unless Strict (or a localOnly route) is set.
func (r *Router) Route(ctx context.Context, req RouteRequest) (ResolvedModel, error) {
	fallback := normalizeResolvedModel(req.Fallback)
	cfg := r.effectiveConfig(req.Slot, req.Override)
	if routeName := strings.TrimSpace(cfg.Model); routeName != "" && !cfg.IsInherit() {
		if route, ok := r.lookupRoute(routeName); ok {
			return r.resolveRoute(ctx, routeName, route, cfg, req, fallback, 0)
		}
		if strings.EqualFold(routeName, setting.AutoRouteName) {
			return r.resolveAutoPool(ctx, routeName, r.autoPoolEntries(), cfg, req, fallback, false)
		}
	}
	return r.resolveDirect(ctx, cfg, req, fallback)
}

func (r *Router) resolveDirect(ctx context.Context, cfg setting.ModelConfig, req RouteRequest, fallback ResolvedModel) (ResolvedModel, error) {

	failOrFallback := func(err error) (ResolvedModel, error) {
		if cfg.Strict || fallback.Provider == nil {
			return ResolvedModel{}, err
		}
		out := fallback
		out.FellBack = true
		out.FallbackReason = err.Error()
		out.ThinkingEffort = r.resolveEffort(out, fallback, "", req.DefaultLowestEffort)
		return out, nil
	}

	parsed, err := ParseModelRef(cfg.Model)
	if err != nil {
		return failOrFallback(err)
	}

	var out ResolvedModel
	switch {
	case parsed.Inherit:
		if fallback.Provider == nil {
			return ResolvedModel{}, fmt.Errorf("no model configured for %q", req.Slot)
		}
		out = fallback
		out.Strict = cfg.Strict
	case parsed.Provider != "":
		if r == nil || r.pool == nil {
			return failOrFallback(fmt.Errorf("provider %q cannot be resolved: store unavailable", parsed.Provider))
		}
		p, err := r.pool.Resolve(ctx, parsed.Provider, parsed.AuthMethod, parsed.ModelID)
		if err != nil || p == nil {
			if err == nil {
				err = fmt.Errorf("provider %q is unavailable", parsed.Provider)
			}
			return failOrFallback(err)
		}
		pid, auth := ParseProviderKey(p.Name())
		if pid == "" {
			pid = parsed.Provider
		}
		if auth == "" {
			auth = parsed.AuthMethod
		}
		out = ResolvedModel{
			Provider:   p,
			ProviderID: pid,
			AuthMethod: auth,
			ModelID:    parsed.ModelID,
			Strict:     cfg.Strict,
		}
	default:
		if fallback.Provider == nil {
			return ResolvedModel{}, fmt.Errorf("no provider available for model %q", parsed.ModelID)
		}
		out = ResolvedModel{
			Provider:   fallback.Provider,
			ProviderID: fallback.ProviderID,
			AuthMethod: fallback.AuthMethod,
			ModelID:    parsed.ModelID,
			Strict:     cfg.Strict,
		}
	}

	out.ThinkingEffort = r.resolveEffort(out, fallback, cfg.Effort, req.DefaultLowestEffort)
	return out, nil
}

func (r *Router) effectiveConfig(slot setting.ModelSlot, override setting.ModelConfig) setting.ModelConfig {
	var slotCfg setting.ModelConfig
	if r != nil && r.settings != nil && slot != "" {
		if data := r.settings(); data != nil {
			slotCfg = data.ResolveModelConfig(slot)
		}
	}
	if override.IsZero() {
		return slotCfg
	}
	if override.IsInherit() {
		return setting.ModelConfig{
			Model:  "inherit",
			Effort: strings.TrimSpace(override.Effort),
			Strict: override.Strict,
		}
	}
	if strings.TrimSpace(override.Model) != "" {
		return setting.ModelConfig{
			Model:  strings.TrimSpace(override.Model),
			Effort: strings.TrimSpace(override.Effort),
			Strict: override.Strict,
		}
	}
	// Override specified only effort/strict: inherit the slot's model target.
	out := slotCfg
	if e := strings.TrimSpace(override.Effort); e != "" {
		out.Effort = e
	}
	if override.Strict {
		out.Strict = true
	}
	return out
}

func (r *Router) resolveEffort(target, fallback ResolvedModel, configured string, defaultLowest bool) string {
	var store *Store
	if r != nil {
		store = r.store
	}
	info := target.CurrentModelInfo()
	if configured != "" {
		return ResolveThinkingEffortForModel(target.Provider, store, info, configured)
	}
	if defaultLowest {
		if efforts := ThinkingEffortsForModel(target.Provider, store, info); len(efforts) > 0 {
			return efforts[0]
		}
		return ""
	}
	if target.SameTarget(fallback) && fallback.ThinkingEffort != "" {
		return fallback.ThinkingEffort
	}
	return ""
}

func normalizeResolvedModel(m ResolvedModel) ResolvedModel {
	if m.Provider != nil && (m.ProviderID == "" || m.AuthMethod == "") {
		pid, auth := ParseProviderKey(m.Provider.Name())
		if m.ProviderID == "" {
			m.ProviderID = pid
		}
		if m.AuthMethod == "" {
			m.AuthMethod = auth
		}
	}
	m.ProviderID, m.AuthMethod = NormalizeProviderAuth(m.ProviderID, m.AuthMethod)
	return m
}
