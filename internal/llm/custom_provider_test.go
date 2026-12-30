package llm

import (
	"context"
	"testing"

	"github.com/genai-io/san/internal/infra/secret"
)

func TestValidateCustomBaseURL(t *testing.T) {
	valid := map[string]string{
		"https://openrouter.ai/api/v1/": "https://openrouter.ai/api/v1",
		"  http://localhost:8000/v1  ":  "http://localhost:8000/v1",
	}
	for in, want := range valid {
		got, err := ValidateCustomBaseURL(in)
		if err != nil || got != want {
			t.Errorf("ValidateCustomBaseURL(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}

	for _, bad := range []string{
		"",
		"   ",
		"/",
		"openrouter.ai/api/v1",
		"ftp://example.com/v1",
		"https://",
		"http://:8000/v1",
		"https://example.com/v1?foo=bar",
		"https://example.com/v1#frag",
	} {
		if got, err := ValidateCustomBaseURL(bad); err == nil {
			t.Errorf("ValidateCustomBaseURL(%q) = %q, want error", bad, got)
		}
	}
}

func TestCustomProviderBaseURLResolutionAndStatus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)
	t.Setenv(CustomBaseURLEnvVar, "")
	t.Setenv(CustomAPIKeyEnvVar, "")

	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}

	statusOf := func() Status {
		for _, am := range GetProvidersWithStatus(store)[CustomProvider] {
			if am.Meta.AuthMethod == AuthAPIKey {
				return am.Status
			}
		}
		t.Fatal("custom provider missing from registry")
		return ""
	}

	// API key alone must not mark Custom as ready without a base URL.
	t.Setenv(CustomAPIKeyEnvVar, "sk-only-key")
	if got := statusOf(); got != StatusNotConfigured {
		t.Fatalf("status with key only = %q, want %q", got, StatusNotConfigured)
	}
	if _, err := customVendor(); err == nil {
		t.Fatal("customVendor succeeded without base URL")
	}

	// Whitespace, slash, or scheme-less env values must not fall through to StatusAvailable.
	for _, bad := range []string{"   ", "/", "localhost:8000/v1"} {
		t.Setenv(CustomBaseURLEnvVar, bad)
		if got := statusOf(); got != StatusNotConfigured {
			t.Fatalf("status with bad URL %q = %q, want %q", bad, got, StatusNotConfigured)
		}
		if _, err := customVendor(); err == nil {
			t.Fatalf("customVendor(%q) succeeded, want validation error", bad)
		}
	}

	// Stored providers.json customProvider.baseURL makes Custom available when env is unset.
	t.Setenv(CustomAPIKeyEnvVar, "")
	t.Setenv(CustomBaseURLEnvVar, "")
	if err := store.SetCustomProvider(CustomProviderConfig{ID: string(CustomProvider), BaseURL: "https://gateway.example/v1/"}); err != nil {
		t.Fatal(err)
	}
	if got := ResolveCustomBaseURL(store); got != "https://gateway.example/v1" {
		t.Fatalf("ResolveCustomBaseURL(store) = %q, want https://gateway.example/v1", got)
	}
	if got := statusOf(); got != StatusAvailable {
		t.Fatalf("status with stored base URL = %q, want %q", got, StatusAvailable)
	}
	vendor, err := customVendor()
	if err != nil || vendor.BaseURL != "https://gateway.example/v1" {
		t.Fatalf("customVendor(store) = (%+v, %v)", vendor, err)
	}

	// SAN_CUSTOM_BASE_URL env var overrides providers.json, matching SAN_CUSTOM_API_KEY precedence.
	t.Setenv(CustomBaseURLEnvVar, "http://localhost:8000/v1/")
	if got := ResolveCustomBaseURL(store); got != "http://localhost:8000/v1" {
		t.Fatalf("ResolveCustomBaseURL(env) = %q, want http://localhost:8000/v1", got)
	}
	vendor, err = customVendor()
	if err != nil || vendor.BaseURL != "http://localhost:8000/v1" {
		t.Fatalf("customVendor(env) = (%+v, %v)", vendor, err)
	}

	// Custom image resolution and discovery also respect SAN_CUSTOM_BASE_URL fallback.
	if err := store.ClearCustomProvider(); err != nil {
		t.Fatal(err)
	}
	if err := store.CacheModels(CustomProvider, AuthAPIKey, []ModelInfo{{ID: "flux-image-1", Name: "Flux Image"}}); err != nil {
		t.Fatal(err)
	}
	avail := AvailableImageModels(store, nil)
	foundCustom := false
	for _, entry := range avail {
		if entry.Ref == "custom:api_key/flux-image-1" {
			foundCustom = true
			break
		}
	}
	if !foundCustom {
		t.Fatalf("expected custom image model via SAN_CUSTOM_BASE_URL, got %+v", avail)
	}
	client, target, err := ResolveImageClient(context.Background(), store, nil, "custom:api_key/flux-image-1")
	if err != nil || client == nil || target.Provider != "custom:api_key" {
		t.Fatalf("ResolveImageClient(custom via env) = (%v, %+v, %v)", client, target, err)
	}

	// Env-only headless resolution works with SAN_CUSTOM_BASE_URL alone (even with nil store).
	pool := NewProviderPool(nil)
	p, err := pool.Resolve(context.Background(), CustomProvider, "", "local-model")
	if err != nil || p.Name() != providerKey(CustomProvider, AuthAPIKey) {
		t.Fatalf("env-only Custom Resolve = (%v, %v), want custom:api_key", p, err)
	}
}
