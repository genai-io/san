package llm

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai/catalog"
	"github.com/genai-io/sdk-go/pkg/ai/endpoint"

	"github.com/genai-io/san/internal/infra/secret"
)

func isolateVertexEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	}
	for _, key := range []string{
		"GOOGLE_CLOUD_PROJECT",
		"ANTHROPIC_VERTEX_PROJECT_ID",
		"GOOGLE_CLOUD_LOCATION",
		"CLOUD_ML_REGION",
		"GCLOUD_PROJECT",
		"CLOUDSDK_CORE_PROJECT",
		"CLOUDSDK_CONFIG",
		"CLOUDSDK_ACTIVE_CONFIG_NAME",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"GCE_METADATA_HOST",
	} {
		t.Setenv(key, "")
	}
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)
	return home
}

func writeWellKnownADC(t *testing.T, home, body string) string {
	t.Helper()
	dir := filepath.Join(home, ".config", "gcloud")
	if runtime.GOOS == "windows" {
		dir = filepath.Join(os.Getenv("APPDATA"), "gcloud")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir gcloud dir: %v", err)
	}
	path := filepath.Join(dir, "application_default_credentials.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write ADC: %v", err)
	}
	return path
}

func TestHasVertexADC(t *testing.T) {
	home := isolateVertexEnv(t)

	if HasVertexADC() {
		t.Fatal("HasVertexADC() = true in empty environment")
	}

	writeWellKnownADC(t, home, `{"type":"authorized_user","quota_project_id":"adc-proj"}`)
	if !HasVertexADC() {
		t.Fatal("HasVertexADC() = false with well-known ADC file")
	}

	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(home, "missing.json"))
	if HasVertexADC() {
		t.Fatal("HasVertexADC() = true when GOOGLE_APPLICATION_CREDENTIALS does not exist")
	}

	saPath := filepath.Join(home, "sa.json")
	if err := os.WriteFile(saPath, []byte(`{"type":"service_account","project_id":"sa-proj"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", saPath)
	if !HasVertexADC() {
		t.Fatal("HasVertexADC() = false with valid GOOGLE_APPLICATION_CREDENTIALS")
	}
}

func TestResolveVertexProjectPrecedence(t *testing.T) {
	home := isolateVertexEnv(t)

	gcloudDir := filepath.Join(home, "custom-gcloud")
	t.Setenv("CLOUDSDK_CONFIG", gcloudDir)
	cfgDir := filepath.Join(gcloudDir, "configurations")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gcloudDir, "active_config"), []byte("work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config_work"), []byte("[compute]\nregion = us-west1\n[core]\n# comment\nproject = gcloud-proj\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "gcloud-proj" {
		t.Fatalf("from gcloud config = %q, want gcloud-proj", got)
	}

	writeWellKnownADC(t, home, `{"type":"service_account","project_id":"adc-project-id"}`)
	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "adc-project-id" {
		t.Fatalf("from ADC project_id = %q, want adc-project-id", got)
	}

	writeWellKnownADC(t, home, `{"type":"authorized_user","quota_project_id":"adc-quota-proj","project_id":"adc-project-id"}`)
	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "adc-quota-proj" {
		t.Fatalf("from ADC quota_project_id = %q, want adc-quota-proj", got)
	}

	t.Setenv("CLOUDSDK_CORE_PROJECT", "sdk-env-proj")
	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "sdk-env-proj" {
		t.Fatalf("from CLOUDSDK_CORE_PROJECT = %q, want sdk-env-proj", got)
	}

	t.Setenv("GCLOUD_PROJECT", "gcloud-env-proj")
	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "gcloud-env-proj" {
		t.Fatalf("from GCLOUD_PROJECT = %q, want gcloud-env-proj", got)
	}

	t.Setenv("GOOGLE_CLOUD_PROJECT", "google-env-proj")
	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "google-env-proj" {
		t.Fatalf("from GOOGLE_CLOUD_PROJECT = %q, want google-env-proj", got)
	}
	if got := ResolveVertexProject("ANTHROPIC_VERTEX_PROJECT_ID"); got != "google-env-proj" {
		t.Fatalf("anthropic fallback = %q, want google-env-proj", got)
	}

	t.Setenv("ANTHROPIC_VERTEX_PROJECT_ID", "anthropic-env-proj")
	if got := ResolveVertexProject("ANTHROPIC_VERTEX_PROJECT_ID"); got != "anthropic-env-proj" {
		t.Fatalf("from ANTHROPIC_VERTEX_PROJECT_ID = %q, want anthropic-env-proj", got)
	}
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	if got := ResolveVertexProject("GOOGLE_CLOUD_PROJECT"); got != "anthropic-env-proj" {
		t.Fatalf("GOOGLE_CLOUD_PROJECT fallback to ANTHROPIC_VERTEX_PROJECT_ID = %q, want anthropic-env-proj", got)
	}
}

func TestGoogleVertexUnifiedProvider(t *testing.T) {
	home := isolateVertexEnv(t)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "unified-proj")
	writeWellKnownADC(t, home, `{"type":"authorized_user","quota_project_id":"unified-proj"}`)

	store, err := NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	status := GetProvidersWithStatus(store)
	for _, am := range status[Anthropic] {
		if am.Meta.AuthMethod == AuthVertex {
			t.Fatal("anthropic:vertex should not be separately registered")
		}
	}
	hasGoogleVertex := false
	for _, am := range status[Google] {
		if am.Meta.AuthMethod == AuthVertex {
			hasGoogleVertex = true
		}
	}
	if !hasGoogleVertex {
		t.Fatal("google:vertex missing from registered providers")
	}

	p, err := GetProvider(context.Background(), Google, AuthVertex)
	if err != nil {
		t.Fatalf("GetProvider(google, vertex): %v", err)
	}
	if p.Name() != "google:vertex" {
		t.Fatalf("Name() = %q, want google:vertex", p.Name())
	}
	vp, ok := p.(*vertexProvider)
	if !ok {
		t.Fatalf("provider type = %T, want *vertexProvider", p)
	}
	if got := vp.forModel("claude-sonnet-4-6"); got != vp.anthropic {
		t.Fatal("claude-sonnet-4-6 did not route to anthropic-vertex backend")
	}
	if got := vp.forModel("gemini-2.5-pro"); got != vp.google {
		t.Fatal("gemini-2.5-pro did not route to google-vertex backend")
	}
	if _, ok := p.(ModelLimitsFetcher); !ok {
		t.Fatal("google:vertex does not implement ModelLimitsFetcher")
	}
	if _, ok := p.(TurnHeaderProvider); !ok {
		t.Fatal("google:vertex does not implement TurnHeaderProvider")
	}

	// Legacy anthropic:vertex lookup normalizes to google:vertex.
	legacy, err := GetProvider(context.Background(), Anthropic, AuthVertex)
	if err != nil {
		t.Fatalf("GetProvider(anthropic, vertex): %v", err)
	}
	if legacy.Name() != "google:vertex" {
		t.Fatalf("legacy Name() = %q, want google:vertex", legacy.Name())
	}

	// Cost estimator prices both Gemini and Claude under google:vertex (and normalized anthropic:vertex).
	usage := Usage{Input: 1_000_000, Output: 100_000}
	if m, ok := EstimateCost(Google, AuthVertex, "gemini-2.5-pro", usage); !ok || m.Amount <= 0 {
		t.Fatalf("EstimateCost(google:vertex, gemini-2.5-pro) = (%+v, %v), want positive cost", m, ok)
	}
	if m, ok := EstimateCost(Google, AuthVertex, "claude-sonnet-4-5@20250929", usage); !ok || m.Amount <= 0 {
		t.Fatalf("EstimateCost(google:vertex, claude-sonnet-4-5@20250929) = (%+v, %v), want positive cost", m, ok)
	}
	if m, ok := EstimateCost(Anthropic, AuthVertex, "claude-sonnet-4-5@20250929", usage); !ok || m.Amount <= 0 {
		t.Fatalf("EstimateCost(anthropic:vertex, claude-sonnet-4-5@20250929) = (%+v, %v), want positive cost", m, ok)
	}
}

func TestVertexIsReady(t *testing.T) {
	home := isolateVertexEnv(t)
	meta := Meta{Provider: Google, AuthMethod: AuthVertex, EnvVars: []string{"GOOGLE_CLOUD_PROJECT"}}

	if IsReady(meta) {
		t.Fatal("IsReady() = true without ADC or project")
	}

	writeWellKnownADC(t, home, `{"type":"authorized_user"}`)
	if IsReady(meta) {
		t.Fatal("IsReady() = true without project")
	}

	writeWellKnownADC(t, home, `{"type":"authorized_user","quota_project_id":"adc-proj"}`)
	if !IsReady(meta) {
		t.Fatal("IsReady() = false with ADC and project")
	}
}

func TestListModelsPropagatesAuthErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider ProviderID
	}{
		{"google vertex without ADC", Google},
		{"anthropic vertex without ADC", Anthropic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateVertexEnv(t)
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(home, "missing.json"))
			t.Setenv("GOOGLE_CLOUD_PROJECT", "test-proj")

			p, err := GetProvider(context.Background(), tc.provider, AuthVertex)
			if err != nil {
				t.Fatalf("GetProvider() error = %v", err)
			}
			_, err = p.ListModels(context.Background())
			if err == nil {
				t.Fatal("ListModels() succeeded without ADC; expected auth error")
			}
			if !isAuthError(err) {
				t.Fatalf("expected auth error, got %T: %v", err, err)
			}
		})
	}

	vendor, ok := catalog.Find("anthropic")
	if !ok {
		t.Fatal("missing anthropic catalog vendor")
	}

	t.Run("direct API 401 returns auth error", func(t *testing.T) {
		p := newVendorProvider("anthropic:api_key", vendor, endpoint.Config{
			APIKey:  "bad-key",
			BaseURL: "https://example.invalid",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"authentication_error","message":"invalid api key"}}`)),
					}, nil
				}),
			},
		})
		_, err := p.ListModels(context.Background())
		if err == nil || !isAuthError(err) {
			t.Fatalf("ListModels() err = %v, want auth error", err)
		}
	})

	t.Run("direct API 403 falls back to static catalog", func(t *testing.T) {
		p := newVendorProvider("anthropic:api_key", vendor, endpoint.Config{
			APIKey:  "restricted-key",
			BaseURL: "https://example.invalid",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusForbidden,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"permission_error","message":"models scope missing"}}`)),
					}, nil
				}),
			},
		})
		models, err := p.ListModels(context.Background())
		if err != nil {
			t.Fatalf("ListModels() on 403 error = %v, want static fallback", err)
		}
		if len(models) == 0 {
			t.Fatal("ListModels() on 403 returned empty catalog")
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
