package llm

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/setting"
)

// What the user connected, and what they chose.
//
// The user store is providers.json in San's config directory. It holds
// connections, the default model, and per-model preferences (token limits,
// thinking effort). A project's providers.json overrides only the current
// model. Provider-supplied metadata lives in modelcache.go.
//
// Several Stores are open at once — the app has one, the /models picker opens
// its own — so a write lands on disk and the others catch up via Reload.

// ConnectionInfo records that a provider is connected, and by which method.
type ConnectionInfo struct {
	AuthMethod  AuthMethod `json:"authMethod"`
	ConnectedAt time.Time  `json:"connectedAt"`
}

// CurrentModelInfo names the model San is inferring through. The provider and
// auth method travel with the ID because the same ID can be served by several
// of them, with different windows and different pricing.
type CurrentModelInfo struct {
	ModelID    string     `json:"modelId"`
	Provider   ProviderID `json:"provider"`
	AuthMethod AuthMethod `json:"authMethod"`
}

// The user-defined OpenAI-compatible provider.
//
// There is one of it, and its ID is fixed: a user-chosen name would add rename
// bookkeeping without distinguishing anything. The two names below are what
// identify it — in the store, in the secret store, and in the Providers tab —
// and they live here beside the config they key rather than in whichever
// package happens to open the connection.
const (
	// CustomProvider is the provider name the user-defined endpoint is
	// registered and stored under.
	CustomProvider ProviderID = "custom"
	// CustomBaseURLEnvVar is the env var and form field for the custom endpoint URL.
	CustomBaseURLEnvVar = "SAN_CUSTOM_BASE_URL"
	// CustomAPIKeyEnvVar is where its optional credential is kept.
	CustomAPIKeyEnvVar = "SAN_CUSTOM_API_KEY"
)

// CustomProviderConfig stores the user-defined OpenAI-compatible provider added
// via the /models Providers tab. The API key is not kept here — it lives in the
// secret store under CustomAPIKeyEnvVar.
type CustomProviderConfig struct {
	ID      string `json:"id"`
	BaseURL string `json:"baseURL"`
}

// storeData is providers.json, as written.
type storeData struct {
	Connections     map[string]ConnectionInfo `json:"connections"`               // key: provider:authMethod
	Models          map[string]modelCache     `json:"models"`                    // key: provider:authMethod
	Current         *CurrentModelInfo         `json:"current"`                   // current model with provider info
	SearchProvider  *string                   `json:"searchProvider,omitempty"`  // search provider name (exa, serper, brave)
	ContextLimits   map[string]contextLimit   `json:"tokenLimits,omitempty"`     // key: provider:authMethod/modelID (or legacy modelID)
	ThinkingEfforts map[string]string         `json:"thinkingEfforts,omitempty"` // key: provider:authMethod/modelID (or legacy modelID)
	CustomProvider  *CustomProviderConfig     `json:"customProvider,omitempty"`  // user-defined OpenAI-compatible provider
}

// modelSelection is the project store; connections and preferences stay user-wide.
type modelSelection struct {
	Current *CurrentModelInfo `json:"current"`
}

// Store holds user preferences and an optional project model override.
// Every accessor locks; the data is unexported.
type Store struct {
	mu             sync.RWMutex
	path           string
	projectPath    string
	data           storeData
	projectCurrent *CurrentModelInfo
}

// NewStore opens the user store without a project override.
func NewStore() (*Store, error) {
	return NewStoreForCwd("")
}

// NewStoreForCwd opens the user store and the current checkout's model override.
// Outside Git, the project is cwd itself. Missing files are a first run.
func NewStoreForCwd(cwd string) (*Store, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	if real, err := filepath.EvalSymlinks(homeDir); err == nil {
		homeDir = real
	}
	configDir := confdir.Dir(homeDir)
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return nil, err
	}

	store := &Store{path: filepath.Join(configDir, "providers.json")}
	if cwd != "" {
		store.projectPath, err = projectModelPath(cwd)
		if err != nil {
			return nil, err
		}
		if store.projectPath == store.path {
			store.projectPath = ""
		}
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func projectModelPath(cwd string) (string, error) {
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	return filepath.Join(confdir.Dir(confdir.RepoRoot(cwd)), "providers.json"), nil
}

// ProjectModelFindings names repository-supplied routing that waits for trust.
// Untracked model files are personal choices, like other local configuration.
func ProjectModelFindings(cwd string) []string {
	path, err := projectModelPath(cwd)
	if err != nil || setting.UntrackedInRepo(path) {
		return nil
	}
	var selection modelSelection
	if atomicfile.ReadJSON(path, &selection) != nil || selection.Current == nil {
		return nil
	}
	current := selection.Current
	file, _ := filepath.Rel(cwd, path)
	return []string{fmt.Sprintf("send prompts to %s (%s, %s)  (%s)", current.ModelID, current.Provider, current.AuthMethod, file)}
}

func (s *Store) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

// loadLocked replaces both snapshots, including fields removed on disk.
func (s *Store) loadLocked() error {
	var data storeData
	if err := atomicfile.ReadJSON(s.path, &data); err != nil {
		return err
	}
	var project modelSelection
	if s.projectPath != "" && (setting.IsWorkspaceTrusted(filepath.Dir(filepath.Dir(s.projectPath))) || setting.UntrackedInRepo(s.projectPath)) {
		if err := atomicfile.ReadJSON(s.projectPath, &project); err != nil {
			return err
		}
	}
	s.data, s.projectCurrent = data, project.Current
	s.initMaps()
	s.normalizeLocked()
	return nil
}

// normalizeLocked migrates legacy providers.json entries in memory:
//   - bare provider connection keys ("openai") -> "openai:<authMethod>"
//   - deprecated "anthropic:vertex" connections, cached models, and current selections -> "google:vertex"
func (s *Store) normalizeLocked() {
	if len(s.data.Connections) > 0 {
		normalized := make(map[string]ConnectionInfo, len(s.data.Connections))
		for rawKey, conn := range s.data.Connections {
			pid, keyAuth := ParseProviderKey(rawKey)
			auth := keyAuth
			if auth == "" {
				auth = conn.AuthMethod
			}
			pid, auth = NormalizeProviderAuth(pid, auth)
			conn.AuthMethod = auth
			key := providerKey(pid, auth)
			if existing, ok := normalized[key]; !ok || conn.ConnectedAt.After(existing.ConnectedAt) {
				normalized[key] = conn
			}
		}
		s.data.Connections = normalized
	}

	legacyVertexKey := providerKey(Anthropic, AuthVertex)
	if legacyCache, ok := s.data.Models[legacyVertexKey]; ok {
		googleVertexKey := providerKey(Google, AuthVertex)
		if existing, hasGoogle := s.data.Models[googleVertexKey]; !hasGoogle {
			s.data.Models[googleVertexKey] = legacyCache
		} else {
			seen := make(map[string]struct{}, len(existing.Models))
			for _, m := range existing.Models {
				seen[m.ID] = struct{}{}
			}
			merged := slices.Clone(existing.Models)
			for _, m := range legacyCache.Models {
				if _, dup := seen[m.ID]; !dup {
					seen[m.ID] = struct{}{}
					merged = append(merged, m)
				}
			}
			existing.Models = merged
			s.data.Models[googleVertexKey] = existing
		}
		delete(s.data.Models, legacyVertexKey)
	}

	normalizeCurrentModel(s.data.Current)
	normalizeCurrentModel(s.projectCurrent)
}

func normalizeCurrentModel(cur *CurrentModelInfo) {
	if cur == nil {
		return
	}
	pid, keyAuth := ParseProviderKey(string(cur.Provider))
	auth := cur.AuthMethod
	if auth == "" {
		auth = keyAuth
	}
	cur.Provider, cur.AuthMethod = NormalizeProviderAuth(pid, auth)
}

// Reload re-reads the store from disk, refreshing this instance's in-memory
// caches with data written by another Store instance.
//
// The provider selector operates on its own Store (a separate NewStore), so the
// model metadata it caches — display names and context-window limits — and the
// current-model choice it persists land on disk but not in the shared app-level
// Store the status bar reads. Reloading after a model switch lets the status bar
// pick up the new model's name and limit instead of falling back to the raw ID
// and "--". A missing file is not an error: nothing has been persisted yet.
func (s *Store) Reload() error {
	return s.load()
}

// initMaps fills in the maps an older file — or a hand-edited one — may not
// have, so every writer can assign without checking first.
func (s *Store) initMaps() {
	if s.data.Connections == nil {
		s.data.Connections = make(map[string]ConnectionInfo)
	}
	if s.data.Models == nil {
		s.data.Models = make(map[string]modelCache)
	}
	if s.data.ContextLimits == nil {
		s.data.ContextLimits = make(map[string]contextLimit)
	}
	if s.data.ThinkingEfforts == nil {
		s.data.ThinkingEfforts = make(map[string]string)
	}
}

// save writes user metadata without reverting a default selected by another
// Store. Model selection writes use their own read-modify-write path.
func (s *Store) save() error {
	return atomicfile.WithLock(s.path+".lock", func() error {
		var latest modelSelection
		if err := atomicfile.ReadJSON(s.path, &latest); err != nil {
			return err
		}
		s.data.Current = latest.Current
		return atomicfile.WriteJSON(s.path, s.data, 0o644)
	})
}

// Connect records that a provider is connected by this auth method.
// Multiple auth methods of the same provider coexist independently.
func (s *Store) Connect(provider ProviderID, authMethod AuthMethod) error {
	provider, authMethod = NormalizeProviderAuth(provider, authMethod)
	s.mu.Lock()
	defer s.mu.Unlock()

	s.initMaps()
	s.data.Connections[providerKey(provider, authMethod)] = ConnectionInfo{
		AuthMethod:  authMethod,
		ConnectedAt: time.Now(),
	}

	return s.save()
}

// IsConnected reports whether a provider is connected by this auth method.
func (s *Store) IsConnected(provider ProviderID, authMethod AuthMethod) bool {
	provider, authMethod = NormalizeProviderAuth(provider, authMethod)
	s.mu.RLock()
	defer s.mu.RUnlock()

	_, ok := s.data.Connections[providerKey(provider, authMethod)]
	return ok
}

// Connection returns a provider's connection for authMethod, or its preferred
// connected auth when authMethod is empty.
func (s *Store) Connection(provider ProviderID, authMethod AuthMethod) (ConnectionInfo, bool) {
	provider, authMethod = NormalizeProviderAuth(provider, authMethod)
	s.mu.RLock()
	defer s.mu.RUnlock()

	if authMethod != "" {
		conn, ok := s.data.Connections[providerKey(provider, authMethod)]
		return conn, ok
	}
	conns := s.providerConnectionsLocked(provider)
	if len(conns) == 0 {
		return ConnectionInfo{}, false
	}
	methods := make([]AuthMethod, len(conns))
	for i, conn := range conns {
		methods[i] = conn.AuthMethod
	}
	want := preferredAuthMethod(methods)
	for _, conn := range conns {
		if conn.AuthMethod == want {
			return conn, true
		}
	}
	return conns[0], true
}

// ProviderConnections returns every connected auth method for a provider,
// sorted deterministically by auth method.
func (s *Store) ProviderConnections(provider ProviderID) []ConnectionInfo {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.providerConnectionsLocked(provider)
}

func (s *Store) providerConnectionsLocked(provider ProviderID) []ConnectionInfo {
	var out []ConnectionInfo
	for key, conn := range s.data.Connections {
		pid, auth := ParseProviderKey(key)
		if pid != provider {
			continue
		}
		if conn.AuthMethod == "" {
			conn.AuthMethod = auth
		}
		out = append(out, conn)
	}
	slices.SortFunc(out, func(a, b ConnectionInfo) int {
		return strings.Compare(string(a.AuthMethod), string(b.AuthMethod))
	})
	return out
}

// ResolveAuthMethod returns the model's own auth method, falling back to its
// provider's stored connection when the model doesn't carry one. Provider-scoped
// cache lookups (token limits, reasoning) key on provider+auth, so they resolve
// the auth this way to avoid missing the cache for a model selected without an
// explicit method.
func (s *Store) ResolveAuthMethod(current *CurrentModelInfo) AuthMethod {
	if current == nil {
		return ""
	}
	if current.AuthMethod != "" {
		return current.AuthMethod
	}
	return s.ConnectionAuthMethod(current.Provider)
}

// ConnectionAuthMethod returns a provider's active connection auth method, or
// "" when it has none. Nil-receiver safe.
func (s *Store) ConnectionAuthMethod(provider ProviderID) AuthMethod {
	if s == nil {
		return ""
	}
	if conn, ok := s.Connection(provider, ""); ok {
		return conn.AuthMethod
	}
	return ""
}

// Connections returns a copy of every connection, keyed by "provider:authMethod".
func (s *Store) Connections() map[string]ConnectionInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make(map[string]ConnectionInfo, len(s.data.Connections))
	maps.Copy(result, s.data.Connections)
	return result
}

// Disconnect removes a specific provider/auth-method connection. Passing an
// empty authMethod disconnects all connections for that provider.
func (s *Store) Disconnect(provider ProviderID, authMethod AuthMethod) error {
	provider, authMethod = NormalizeProviderAuth(provider, authMethod)
	s.mu.Lock()
	defer s.mu.Unlock()

	if authMethod != "" {
		delete(s.data.Connections, providerKey(provider, authMethod))
	} else {
		for key := range s.data.Connections {
			if pid, _ := ParseProviderKey(key); pid == provider {
				delete(s.data.Connections, key)
			}
		}
	}
	return s.save()
}

// ClearCurrentModel removes the effective selection, revealing the user default
// when a project override is cleared.
func (s *Store) ClearCurrentModel() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.loadLocked(); err != nil {
		return err
	}
	if s.projectCurrent != nil {
		return s.saveProjectModel(nil)
	}
	return s.saveUserModel(nil)
}

// SetCurrentModel seeds an unset user default; later choices apply only to the
// project. A user-only store always writes the user default.
func (s *Store) SetCurrentModel(modelID string, provider ProviderID, authMethod AuthMethod) error {
	provider, authMethod = NormalizeProviderAuth(provider, authMethod)
	s.mu.Lock()
	defer s.mu.Unlock()

	// Another store may have established the user default since this one opened.
	if err := s.loadLocked(); err != nil {
		return err
	}
	current := &CurrentModelInfo{
		ModelID:    modelID,
		Provider:   provider,
		AuthMethod: authMethod,
	}
	if s.data.Current != nil && s.projectPath != "" {
		return s.saveProjectModel(current)
	}

	return atomicfile.WithLock(s.path+".lock", func() error {
		// Recheck first-run scope after waiting for another store's write.
		if err := s.loadLocked(); err != nil {
			return err
		}
		if s.data.Current != nil && s.projectPath != "" {
			return s.saveProjectModel(current)
		}
		if err := s.saveUserModelLocked(current); err != nil {
			return err
		}
		if s.projectCurrent != nil {
			return s.saveProjectModel(nil)
		}
		return nil
	})
}

// SetUserDefaultModel changes only the user default, preserving any project override.
func (s *Store) SetUserDefaultModel(modelID string, provider ProviderID, authMethod AuthMethod) error {
	provider, authMethod = NormalizeProviderAuth(provider, authMethod)
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.saveUserModel(&CurrentModelInfo{ModelID: modelID, Provider: provider, AuthMethod: authMethod})
}

// saveUserModel preserves the latest user metadata. Caller holds the store lock.
func (s *Store) saveUserModel(current *CurrentModelInfo) error {
	return atomicfile.WithLock(s.path+".lock", func() error {
		return s.saveUserModelLocked(current)
	})
}

// saveUserModelLocked requires both the store mutex and the file lock.
func (s *Store) saveUserModelLocked(current *CurrentModelInfo) error {
	var next storeData
	if err := atomicfile.ReadJSON(s.path, &next); err != nil {
		return err
	}
	next.Current = current
	if err := atomicfile.WriteJSON(s.path, next, 0o644); err != nil {
		return err
	}
	s.data = next
	s.initMaps()
	return nil
}

// UserDefaultModel returns a copy of the loaded user default, or nil.
func (s *Store) UserDefaultModel() *CurrentModelInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.data.Current == nil {
		return nil
	}
	current := *s.data.Current
	return &current
}

// HasProjectModel reports whether a loaded project override is effective.
func (s *Store) HasProjectModel() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.projectCurrent != nil
}

// saveProjectModel commits memory only after persistence succeeds. Caller locks.
func (s *Store) saveProjectModel(current *CurrentModelInfo) error {
	var existing modelSelection
	if err := atomicfile.ReadJSON(s.projectPath, &existing); err != nil {
		return err
	}
	if err := atomicfile.WriteJSON(s.projectPath, modelSelection{Current: current}, 0o644); err != nil {
		return err
	}
	s.projectCurrent = current
	return nil
}

// CurrentModel returns the project model, falling back to the user default.
func (s *Store) CurrentModel() *CurrentModelInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	current := s.projectCurrent
	if current == nil {
		current = s.data.Current
	}
	if current == nil {
		return nil
	}
	copy := *current
	return &copy
}

// SearchProvider returns the chosen web-search backend, or "" for the default.
func (s *Store) SearchProvider() string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.data.SearchProvider == nil {
		return "" // Will use default (exa)
	}
	return *s.data.SearchProvider
}

// SetSearchProvider records the web-search backend to use.
func (s *Store) SetSearchProvider(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.data.SearchProvider = &name
	return s.save()
}

func (s *Store) resolvePrefAuthLocked(provider ProviderID, auth AuthMethod) AuthMethod {
	if provider == "" || auth != "" {
		return auth
	}
	conns := s.providerConnectionsLocked(provider)
	for _, conn := range conns {
		if conn.AuthMethod == AuthAPIKey {
			return conn.AuthMethod
		}
	}
	if len(conns) > 0 {
		return conns[0].AuthMethod
	}
	return ""
}

func modelPrefKey(provider ProviderID, auth AuthMethod, modelID string) string {
	provider, auth = NormalizeProviderAuth(provider, auth)
	if provider != "" && auth != "" {
		return providerKey(provider, auth) + "/" + modelID
	}
	return modelID
}

// ThinkingEffort returns the persisted thinking effort for modelID,
// or "" when no preference has been saved (fall back to provider default).
func (s *Store) ThinkingEffort(modelID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.ThinkingEfforts[modelID]
}

// ThinkingEffortFor returns the persisted thinking effort for a specific
// (provider, auth, modelID), falling back to any legacy bare modelID entry.
func (s *Store) ThinkingEffortFor(provider ProviderID, auth AuthMethod, modelID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	auth = s.resolvePrefAuthLocked(provider, auth)
	if key := modelPrefKey(provider, auth, modelID); key != modelID {
		if effort, ok := s.data.ThinkingEfforts[key]; ok {
			return effort
		}
	}
	return s.data.ThinkingEfforts[modelID]
}

// SetThinkingEffort saves the thinking effort for modelID.
// Passing "" deletes the entry so future loads fall back to the provider default.
func (s *Store) SetThinkingEffort(modelID, effort string) error {
	return s.SetThinkingEffortFor("", "", modelID, effort)
}

// SetThinkingEffortFor saves the thinking effort scoped to (provider, auth, modelID).
func (s *Store) SetThinkingEffortFor(provider ProviderID, auth AuthMethod, modelID, effort string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.initMaps()
	auth = s.resolvePrefAuthLocked(provider, auth)
	key := modelPrefKey(provider, auth, modelID)
	if key == modelID {
		suffix := "/" + modelID
		for existing := range s.data.ThinkingEfforts {
			if strings.HasSuffix(existing, suffix) {
				delete(s.data.ThinkingEfforts, existing)
			}
		}
	}
	if effort == "" {
		delete(s.data.ThinkingEfforts, key)
		if key != modelID {
			delete(s.data.ThinkingEfforts, modelID)
		}
	} else {
		s.data.ThinkingEfforts[key] = effort
	}
	return s.save()
}

// CustomProvider returns the stored custom provider config, or nil when the
// user hasn't defined one. Returns a copy so callers can't mutate the store.
func (s *Store) CustomProvider() *CustomProviderConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.data.CustomProvider == nil {
		return nil
	}
	cfg := *s.data.CustomProvider
	return &cfg
}

// SetCustomProvider saves the custom provider config.
func (s *Store) SetCustomProvider(cfg CustomProviderConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.data.CustomProvider = &cfg
	return s.save()
}

// ClearCustomProvider removes the stored custom provider config.
func (s *Store) ClearCustomProvider() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.data.CustomProvider = nil
	return s.save()
}

// ResolveCustomBaseURL returns the configured base URL for the custom provider,
// following San's standard precedence: SAN_CUSTOM_BASE_URL env var > providers.json > secrets store.
func ResolveCustomBaseURL(store *Store) string {
	if envURL := strings.TrimRight(strings.TrimSpace(os.Getenv(CustomBaseURLEnvVar)), "/"); envURL != "" {
		return envURL
	}
	if store != nil {
		if cp := store.CustomProvider(); cp != nil {
			if baseURL := strings.TrimRight(strings.TrimSpace(cp.BaseURL), "/"); baseURL != "" {
				return baseURL
			}
		}
	}
	if sec := secret.Default(); sec != nil {
		return strings.TrimRight(strings.TrimSpace(sec.Get(CustomBaseURLEnvVar)), "/")
	}
	return ""
}

// ValidateCustomBaseURL checks and normalizes a user-supplied custom endpoint URL.
func ValidateCustomBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", fmt.Errorf("%s is required", CustomBaseURLEnvVar)
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid base URL %q: expected http:// or https:// URL without query or fragment", trimmed)
	}
	return trimmed, nil
}
