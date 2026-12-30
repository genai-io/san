package llm

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/setting"
)

func TestProviderPoolResolveMultiAuth(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const testVendor ProviderID = "pool-multi-test"
	apiProv := selectionProvider{name: providerKey(testVendor, AuthAPIKey)}
	subProv := selectionProvider{name: providerKey(testVendor, AuthSubscription)}

	RegisterProviderDisplay(testVendor, ProviderDisplay{Name: "Pool Test"})
	Register(Meta{Provider: testVendor, AuthMethod: AuthAPIKey}, func(context.Context) (Provider, error) { return apiProv, nil })
	Register(Meta{Provider: testVendor, AuthMethod: AuthSubscription}, func(context.Context) (Provider, error) { return subProv, nil })
	t.Cleanup(func() {
		Unregister(testVendor, AuthAPIKey)
		Unregister(testVendor, AuthSubscription)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(testVendor, AuthAPIKey); err != nil {
		t.Fatal(err)
	}
	if err := store.Connect(testVendor, AuthSubscription); err != nil {
		t.Fatal(err)
	}
	if err := store.CacheModels(testVendor, AuthAPIKey, []ModelInfo{{ID: "api-only-model"}, {ID: "shared-model"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CacheModels(testVendor, AuthSubscription, []ModelInfo{{ID: "sub-only-model"}, {ID: "shared-model"}}); err != nil {
		t.Fatal(err)
	}

	pool := NewProviderPool(store)
	ctx := context.Background()

	// Explicit auth resolves exact connection.
	p, err := pool.Resolve(ctx, testVendor, AuthSubscription, "any-model")
	if err != nil || p.Name() != subProv.Name() {
		t.Fatalf("explicit subscription Resolve = (%v, %v), want %q", p, err, subProv.Name())
	}
	p, err = pool.Resolve(ctx, testVendor, AuthAPIKey, "any-model")
	if err != nil || p.Name() != apiProv.Name() {
		t.Fatalf("explicit api_key Resolve = (%v, %v), want %q", p, err, apiProv.Name())
	}

	// Unspecified auth disambiguates via cached model listing.
	p, err = pool.Resolve(ctx, testVendor, "", "sub-only-model")
	if err != nil || p.Name() != subProv.Name() {
		t.Fatalf("model-disambiguated Resolve(sub-only-model) = (%v, %v), want %q", p, err, subProv.Name())
	}
	p, err = pool.Resolve(ctx, testVendor, "", "api-only-model")
	if err != nil || p.Name() != apiProv.Name() {
		t.Fatalf("model-disambiguated Resolve(api-only-model) = (%v, %v), want %q", p, err, apiProv.Name())
	}

	// Unspecified auth with shared or unknown model prefers subscription over metered api_key.
	p, err = pool.Resolve(ctx, testVendor, "", "shared-model")
	if err != nil || p.Name() != subProv.Name() {
		t.Fatalf("shared-model Resolve = (%v, %v), want %q", p, err, subProv.Name())
	}
	p, err = pool.Resolve(ctx, testVendor, "", "unknown-model")
	if err != nil || p.Name() != subProv.Name() {
		t.Fatalf("ambiguous Resolve = (%v, %v), want %q", p, err, subProv.Name())
	}
	if got := store.ConnectionAuthMethod(testVendor); got != AuthSubscription {
		t.Fatalf("ConnectionAuthMethod = %q, want %q", got, AuthSubscription)
	}
	if resolved, ok := ResolveProvider(ctx, store); !ok || resolved.AuthMethod != AuthSubscription {
		t.Fatalf("ResolveProvider = (%+v, %v), want subscription first", resolved, ok)
	}

	// Disconnecting api_key causes explicit api_key Resolve to fail (never falls back to subscription).
	if err := store.Disconnect(testVendor, AuthAPIKey); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Resolve(ctx, testVendor, AuthAPIKey, "api-only-model"); err == nil {
		t.Fatal("expected error for disconnected explicit auth method")
	}
	// Empty auth now resolves to the sole remaining connection (subscription).
	p, err = pool.Resolve(ctx, testVendor, "", "any-model")
	if err != nil || p.Name() != subProv.Name() {
		t.Fatalf("sole-connection Resolve = (%v, %v), want %q", p, err, subProv.Name())
	}
}

func TestProviderPoolResolveEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)

	const (
		testVendor ProviderID = "pool-env-test"
		envVar                = "SAN_POOL_ENV_TEST_KEY"
	)
	apiProv := selectionProvider{name: providerKey(testVendor, AuthAPIKey)}
	codingProv := selectionProvider{name: providerKey(testVendor, AuthCoding)}
	subProv := selectionProvider{name: providerKey(testVendor, AuthSubscription)}

	RegisterProviderDisplay(testVendor, ProviderDisplay{Name: "Pool Env Test"})
	Register(Meta{Provider: testVendor, AuthMethod: AuthAPIKey, EnvVars: []string{envVar}}, func(context.Context) (Provider, error) { return apiProv, nil })
	Register(Meta{Provider: testVendor, AuthMethod: AuthCoding, EnvVars: []string{envVar}}, func(context.Context) (Provider, error) { return codingProv, nil })
	Register(Meta{Provider: testVendor, AuthMethod: AuthSubscription}, func(context.Context) (Provider, error) { return subProv, nil })
	t.Cleanup(func() {
		Unregister(testVendor, AuthAPIKey)
		Unregister(testVendor, AuthCoding)
		Unregister(testVendor, AuthSubscription)
	})

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	providersPath := filepath.Join(confdir.Dir(home), "providers.json")

	// 1. Key only in secrets.json (e.g. left over after disconnecting) must NOT enable env-only resolution.
	t.Setenv(envVar, "")
	if err := secret.Default().Set(envVar, "sk-saved-only"); err != nil {
		t.Fatal(err)
	}
	pool := NewProviderPool(store)
	if _, err := pool.Resolve(ctx, testVendor, "", "m"); err == nil {
		t.Fatal("secret-only key unexpectedly resolved disconnected provider")
	}
	if _, err := pool.Resolve(ctx, testVendor, AuthAPIKey, "m"); err == nil {
		t.Fatal("secret-only key unexpectedly resolved explicit disconnected auth")
	}

	// 2. Process env var allows explicit vendor/model in-memory without writing providers.json.
	t.Setenv(envVar, "sk-from-env")
	p, err := pool.Resolve(ctx, testVendor, "", "m")
	if err != nil || p.Name() != apiProv.Name() {
		t.Fatalf("env-only Resolve = (%v, %v), want %q (api_key ahead of coding)", p, err, apiProv.Name())
	}
	if _, err := os.Stat(providersPath); !os.IsNotExist(err) {
		t.Fatalf("env-only Resolve mutated disk: stat(%s) err = %v", providersPath, err)
	}
	if store.IsConnected(testVendor, AuthAPIKey) {
		t.Fatal("env-only Resolve mutated store connections")
	}

	// Implicit ResolveProvider (no vendor specified) still stays disconnected.
	if resolved, ok := ResolveProvider(ctx, store); ok {
		t.Fatalf("ResolveProvider unexpectedly selected env-only provider: %+v", resolved)
	}

	// Explicit :coding auth selects AuthCoding when env var is set.
	p, err = pool.Resolve(ctx, testVendor, AuthCoding, "m")
	if err != nil || p.Name() != codingProv.Name() {
		t.Fatalf("explicit env-only coding Resolve = (%v, %v), want %q", p, err, codingProv.Name())
	}

	// Works even with nil store (read-only $HOME container).
	nilPool := NewProviderPool(nil)
	p, err = nilPool.Resolve(ctx, testVendor, "", "m")
	if err != nil || p.Name() != apiProv.Name() {
		t.Fatalf("nil-store env-only Resolve = (%v, %v), want %q", p, err, apiProv.Name())
	}

	// Router.Route with explicit vendor/model succeeds env-only without fallback.
	router := NewRouter(nil, nil)
	resolved, err := router.Route(ctx, RouteRequest{
		Slot:     setting.SlotMain,
		Override: setting.ModelConfig{Model: string(testVendor) + "/nested/model", Strict: true},
	})
	if err != nil || resolved.Provider == nil || resolved.Provider.Name() != apiProv.Name() || resolved.ModelID != "nested/model" {
		t.Fatalf("Router.Route(env-only) = (%+v, %v)", resolved, err)
	}

	// 3. Once providers.json has a connection, ambient resolution stays on connected providers
	// (never silently pulling in disconnected env keys), while explicit AllowEnvOnly (--model) still works.
	if err := store.Connect(testVendor, AuthSubscription); err != nil {
		t.Fatal(err)
	}
	pool.Reset()
	p, err = pool.Resolve(ctx, testVendor, "", "m")
	if err != nil || p.Name() != subProv.Name() {
		t.Fatalf("connected-sub Resolve = (%v, %v), want %q", p, err, subProv.Name())
	}
	if _, err := pool.Resolve(ctx, testVendor, AuthAPIKey, "m"); err == nil {
		t.Fatal("disconnected explicit auth unexpectedly bypassed non-empty providers.json without AllowEnv")
	}
	// Explicit CLI --model (AllowEnv: true) can still opt into an env-ready provider.
	envRouter := NewRouter(store, nil)
	gotExplicit, err := envRouter.Route(ctx, RouteRequest{
		Slot:     setting.SlotMain,
		Override: setting.ModelConfig{Model: providerKey(testVendor, AuthAPIKey) + "/m", Strict: true},
		AllowEnv: true,
	})
	if err != nil || gotExplicit.Provider == nil || gotExplicit.Provider.Name() != apiProv.Name() {
		t.Fatalf("AllowEnv explicit api_key Route = (%+v, %v), want %q", gotExplicit, err, apiProv.Name())
	}

	// Nil-store Router.Route + ResolvedModel.Client stays safe without providers.json.
	if client := resolved.Client(nil, 0); client == nil || client.model != "nested/model" {
		t.Fatalf("ResolvedModel.Client(nil, 0) = %v, want valid client", client)
	}
}

func TestProviderPoolResolveGoogleAndVertexEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("ANTHROPIC_VERTEX_PROJECT_ID", "")
	t.Setenv("GCLOUD_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("GCE_METADATA_HOST", "")

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	pool := NewProviderPool(store)
	ctx := context.Background()

	// Stale GOOGLE_API_KEY in secrets.json must not override process-env GEMINI_API_KEY.
	if err := secret.Default().Set("GOOGLE_API_KEY", "stale-secret-key"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Resolve(ctx, Google, AuthAPIKey, "gemini-2.5-flash"); err == nil {
		t.Fatal("stale GOOGLE_API_KEY in secrets.json unexpectedly enabled env-only google:api_key")
	}
	t.Setenv("GEMINI_API_KEY", "env-gemini-key")
	p, err := pool.Resolve(ctx, Google, "", "gemini-2.5-flash")
	if err != nil || p.Name() != providerKey(Google, AuthAPIKey) {
		t.Fatalf("GEMINI_API_KEY Resolve = (%v, %v), want google:api_key", p, err)
	}
	if vp, ok := p.(*vendorProvider); !ok || vp.endpoint.ConfigFor(vp.model("gemini-2.5-flash")).APIKey != "env-gemini-key" {
		t.Fatalf("resolved google provider used wrong key instead of GEMINI_API_KEY")
	}

	// Vertex env-only requires ADC + process-env project (not secrets.json project).
	t.Setenv("GEMINI_API_KEY", "")
	if err := secret.Default().Set("GOOGLE_CLOUD_PROJECT", "stale-secret-proj"); err != nil {
		t.Fatal(err)
	}
	adcPath := filepath.Join(home, "adc.json")
	if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","quota_project_id":"adc-proj"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
	pool.Reset()
	p, err = pool.Resolve(ctx, Anthropic, AuthVertex, "claude-sonnet-4")
	if err != nil || p.Name() != providerKey(Google, AuthVertex) {
		t.Fatalf("anthropic:vertex env-only Resolve = (%v, %v), want google:vertex", p, err)
	}
	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "adc-proj" {
		t.Fatalf("ResolveVertexProject with ADC env = %q, want adc-proj (not stale secret)", got)
	}
	t.Setenv("GCLOUD_PROJECT", "env-gcloud-proj")
	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "env-gcloud-proj" {
		t.Fatalf("ResolveVertexProject with GCLOUD_PROJECT = %q, want env-gcloud-proj", got)
	}
}

type limitsProvider struct {
	selectionProvider
	models []ModelInfo
}

func (p limitsProvider) ListModels(context.Context) ([]ModelInfo, error) { return p.models, nil }

func TestResolveModelLimitsKeepsUnconnectedInMemory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	prevStore := defaultConn.Store()
	defaultConn.mu.Lock()
	defaultConn.store = store
	defaultConn.mu.Unlock()
	t.Cleanup(func() {
		defaultConn.mu.Lock()
		defaultConn.store = prevStore
		defaultConn.mu.Unlock()
	})

	const testVendor ProviderID = "limits-unconnected-test"
	prov := limitsProvider{
		selectionProvider: selectionProvider{name: providerKey(testVendor, AuthAPIKey)},
		models:            []ModelInfo{{ID: "m", ContextWindow: 128000, MaxOutput: 8192}},
	}
	ctxWin, maxOut, answered := resolveModelLimits(prov, "m")
	if !answered || ctxWin != 128000 || maxOut != 8192 {
		t.Fatalf("resolveModelLimits = (%d, %d, %v), want (128000, 8192, true)", ctxWin, maxOut, answered)
	}
	providersPath := filepath.Join(confdir.Dir(home), "providers.json")
	if _, err := os.Stat(providersPath); !os.IsNotExist(err) {
		t.Fatalf("resolveModelLimits wrote providers.json for unconnected provider: stat err = %v", err)
	}
}
