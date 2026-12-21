// Package llm is San's connection to a language model: the registry of every
// provider it can reach, the store of what the user connected and chose, the
// Client the agent loop infers through, and the adapter serving every vendor
// over github.com/genai-io/sdk-go (see vendor.go).
package llm

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
)

// Conn is the handle to the active LLM: the connected Provider, the current
// model, and the Store. Fields are unexported so every access goes through the
// locked accessors; Default() returns the package-level singleton.
type Conn struct {
	mu           sync.RWMutex
	store        *Store
	provider     Provider
	currentModel *CurrentModelInfo
}

// defaultConn is the package-level singleton, populated by Initialize().
var defaultConn = &Conn{}

// Default returns the package-level *Conn.
func Default() *Conn { return defaultConn }

// Initialize discovers and connects to the best available LLM provider, then
// records the provider/model/store on the package-level *Conn.
func Initialize() {
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	store, _ := NewStoreForCwd(cwd)
	if store == nil {
		return
	}

	defaultConn.mu.Lock()
	defaultConn.store = store
	defaultConn.currentModel = store.CurrentModel()
	defaultConn.mu.Unlock()

	if resolved, ok := ResolveProvider(context.Background(), store); ok {
		defaultConn.SetProvider(resolved.Provider)
	}
}

func (c *Conn) Provider() Provider {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.provider
}

func (c *Conn) SetProvider(p Provider) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.provider = p
}

// ModelID returns the current model ID, or empty string if none.
func (c *Conn) ModelID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.currentModel != nil {
		return c.currentModel.ModelID
	}
	return ""
}

func (c *Conn) CurrentModel() *CurrentModelInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.currentModel
}

func (c *Conn) SetCurrentModel(info *CurrentModelInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.currentModel = info
}

func (c *Conn) Store() *Store {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.store
}

// ResolvedProvider is a connected provider plus the identity used to reach it.
// ModelID carries the saved current model when one is set, and is empty when
// resolution fell back to a connection without a saved model — in that case the
// caller picks a model (see setting.DefaultModel).
type ResolvedProvider struct {
	Provider   Provider
	ModelID    string
	AuthMethod AuthMethod
}

// ResolveProvider connects to the best available provider recorded in the
// store: the saved current model's provider first, then any other connected
// provider. It reports ok=false when no provider can be connected. This is the
// single resolution order shared by Initialize (interactive startup) and the
// one-shot print / headless entry points, so they can never drift apart.
func ResolveProvider(ctx context.Context, store *Store) (ResolvedProvider, bool) {
	if store == nil {
		return ResolvedProvider{}, false
	}
	if current := store.CurrentModel(); current != nil {
		if p, err := GetProvider(ctx, current.Provider, current.AuthMethod); err == nil {
			return ResolvedProvider{Provider: p, ModelID: current.ModelID, AuthMethod: current.AuthMethod}, true
		}
	}
	conns := store.Connections()
	keys := slices.Collect(maps.Keys(conns))
	slices.SortFunc(keys, func(a, b string) int {
		_, authA := ParseProviderKey(a)
		if authA == "" {
			authA = conns[a].AuthMethod
		}
		_, authB := ParseProviderKey(b)
		if authB == "" {
			authB = conns[b].AuthMethod
		}
		if pa, pb := authMethodPriority(authA), authMethodPriority(authB); pa != pb {
			return pa - pb
		}
		return strings.Compare(a, b)
	})
	for _, key := range keys {
		pid, auth := ParseProviderKey(key)
		if auth == "" {
			auth = conns[key].AuthMethod
		}
		if p, err := GetProvider(ctx, pid, auth); err == nil {
			return ResolvedProvider{Provider: p, AuthMethod: auth}, true
		}
	}
	return ResolvedProvider{}, false
}

// ProviderPool hands out a live Provider for a connected vendor, opening each
// vendor's connection once and reusing it. A session that routes work across
// vendors — say a planner on Anthropic and a coder on DeepSeek — shares one
// pool so every subagent on the same vendor talks through the same client.
type ProviderPool struct {
	store *Store
	mu    sync.Mutex
	byKey map[string]Provider // providerKey(vendor, authMethod)
}

// NewProviderPool returns a pool backed by the given connection store.
func NewProviderPool(store *Store) *ProviderPool {
	return &ProviderPool{store: store, byKey: make(map[string]Provider)}
}

// Reset drops all cached provider endpoints so updated credentials take effect.
func (p *ProviderPool) Reset() {
	if p == nil {
		return
	}
	p.mu.Lock()
	clear(p.byKey)
	p.mu.Unlock()
}

// Resolve returns a cached Provider for a connected vendor (and optional auth
// method). When auth is explicit, that exact connection must be active. When
// auth is empty and multiple auth methods are connected for the vendor,
// modelID disambiguates via the cached model listings; ties and uncached models
// prefer flat-rate subscriptions (subscription, coding) over metered api_key.
func (p *ProviderPool) Resolve(ctx context.Context, vendor ProviderID, auth AuthMethod, modelID string) (Provider, error) {
	if p == nil || p.store == nil {
		return nil, fmt.Errorf("provider pool is not configured")
	}

	vendor, auth = NormalizeProviderAuth(vendor, auth)
	if auth != "" {
		if !p.store.IsConnected(vendor, auth) {
			return nil, fmt.Errorf("provider %q (%s) is not connected", vendor, auth)
		}
	} else {
		var err error
		auth, err = p.selectAuth(vendor, modelID)
		if err != nil {
			return nil, err
		}
	}
	key := providerKey(vendor, auth)

	p.mu.Lock()
	defer p.mu.Unlock()
	if existing, ok := p.byKey[key]; ok {
		return existing, nil
	}
	provider, err := GetProvider(ctx, vendor, auth)
	if err != nil {
		return nil, err
	}
	p.byKey[key] = provider
	return provider, nil
}

func (p *ProviderPool) selectAuth(vendor ProviderID, modelID string) (AuthMethod, error) {
	conns := p.store.ProviderConnections(vendor)
	if len(conns) == 0 {
		return "", fmt.Errorf("provider %q is not connected", vendor)
	}
	if len(conns) == 1 {
		return conns[0].AuthMethod, nil
	}
	if modelID != "" {
		var matched []AuthMethod
		for _, conn := range conns {
			if _, ok := p.store.cachedModel(vendor, conn.AuthMethod, modelID, func(ModelInfo) bool { return true }); ok {
				matched = append(matched, conn.AuthMethod)
			}
		}
		if len(matched) > 0 {
			return preferredAuthMethod(matched), nil
		}
	}
	all := make([]AuthMethod, len(conns))
	for i, conn := range conns {
		all[i] = conn.AuthMethod
	}
	return preferredAuthMethod(all), nil
}

// authMethodPriority ranks flat-rate subscriptions ahead of metered API keys
// so omitting :auth never silently bills an API key while a subscription is connected.
func authMethodPriority(auth AuthMethod) int {
	switch auth {
	case AuthSubscription:
		return 0
	case AuthCoding:
		return 1
	case AuthAPIKey:
		return 2
	default:
		return 3
	}
}

func preferredAuthMethod(methods []AuthMethod) AuthMethod {
	best := methods[0]
	bestPrio := authMethodPriority(best)
	for _, m := range methods[1:] {
		if p := authMethodPriority(m); p < bestPrio || (p == bestPrio && string(m) < string(best)) {
			best = m
			bestPrio = p
		}
	}
	return best
}
