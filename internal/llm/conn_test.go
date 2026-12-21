package llm

import (
	"context"
	"testing"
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
