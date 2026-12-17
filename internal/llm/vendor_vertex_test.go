package llm

import (
	"context"
	"errors"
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
		"SSH_CONNECTION",
		"SSH_TTY",
	} {
		t.Setenv(key, "")
	}
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)
	return home
}

func writeWellKnownADC(t *testing.T, home, body string) string {
	t.Helper()
	var dir string
	if runtime.GOOS == "windows" {
		dir = filepath.Join(os.Getenv("APPDATA"), "gcloud")
	} else {
		dir = filepath.Join(home, ".config", "gcloud")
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

	// Explicit GOOGLE_APPLICATION_CREDENTIALS pointing to a missing file overrides well-known file.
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
	// Anthropic Vertex inherits GOOGLE_CLOUD_PROJECT when ANTHROPIC_VERTEX_PROJECT_ID is unset.
	if got := ResolveVertexProject("ANTHROPIC_VERTEX_PROJECT_ID"); got != "google-env-proj" {
		t.Fatalf("anthropic fallback = %q, want google-env-proj", got)
	}

	t.Setenv("ANTHROPIC_VERTEX_PROJECT_ID", "anthropic-env-proj")
	if got := ResolveVertexProject("ANTHROPIC_VERTEX_PROJECT_ID"); got != "anthropic-env-proj" {
		t.Fatalf("from ANTHROPIC_VERTEX_PROJECT_ID = %q, want anthropic-env-proj", got)
	}
}

func TestVertexIsReadyAndInteractiveLogin(t *testing.T) {
	home := isolateVertexEnv(t)

	origLookPath, origLocalUI, origRun := lookPathGcloud, hasLocalUI, runGcloudLogin
	t.Cleanup(func() {
		lookPathGcloud = origLookPath
		hasLocalUI = origLocalUI
		runGcloudLogin = origRun
	})

	meta := Meta{Provider: Google, AuthMethod: AuthVertex, EnvVars: []string{"GOOGLE_CLOUD_PROJECT"}}

	// No ADC, no gcloud -> not ready, no interactive login.
	lookPathGcloud = func() (string, error) { return "", errors.New("not found") }
	hasLocalUI = func() bool { return true }
	if IsReady(meta) {
		t.Fatal("IsReady() = true without ADC or project")
	}
	if SupportsInteractiveLogin(Google, AuthVertex) {
		t.Fatal("SupportsInteractiveLogin() = true when gcloud is missing")
	}

	// gcloud installed on desktop without ADC -> interactive login available.
	lookPathGcloud = func() (string, error) { return "/usr/bin/gcloud", nil }
	if !SupportsInteractiveLogin(Google, AuthVertex) {
		t.Fatal("SupportsInteractiveLogin() = false with gcloud on local desktop and no ADC")
	}

	// Login invokes gcloud and notifies onPrompt without a URL (gcloud opens browser itself).
	var prompted, ran bool
	runGcloudLogin = func(_ context.Context, path string) error {
		if path != "/usr/bin/gcloud" {
			t.Errorf("gcloudPath = %q", path)
		}
		ran = true
		writeWellKnownADC(t, home, `{"type":"authorized_user","quota_project_id":"logged-in-proj"}`)
		return nil
	}
	if err := Login(context.Background(), Google, AuthVertex, func(p LoginPrompt) {
		prompted = true
		if p.URL != "" || p.UserCode != "" {
			t.Errorf("expected empty prompt for gcloud login, got %+v", p)
		}
	}); err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if !prompted || !ran {
		t.Fatalf("prompted=%v ran=%v", prompted, ran)
	}

	// After ADC + project exist: ready, and interactive login turns off so Enter connects directly.
	if !IsReady(meta) {
		t.Fatal("IsReady() = false after ADC and project are present")
	}
	if SupportsInteractiveLogin(Google, AuthVertex) {
		t.Fatal("SupportsInteractiveLogin() = true even though ADC already exists")
	}

	// Logout must not delete system-wide gcloud ADC.
	if err := Logout(Google, AuthVertex); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if !HasVertexADC() {
		t.Fatal("Logout() deleted user's gcloud ADC file")
	}
}

func TestListModelsPropagatesAuthErrors(t *testing.T) {
	t.Run("vertex without ADC returns auth error", func(t *testing.T) {
		isolateVertexEnv(t)
		t.Setenv("GOOGLE_CLOUD_PROJECT", "test-proj")

		p, err := GetProvider(context.Background(), Google, AuthVertex)
		if err != nil {
			t.Fatalf("GetProvider() error = %v", err)
		}
		_, err = p.ListModels(context.Background())
		if err == nil {
			t.Fatal("ListModels() succeeded without ADC; expected auth error")
		}
		if !isAuthError(err) {
			t.Fatalf("expected ai.KindAuth error, got %T: %v", err, err)
		}
	})

	t.Run("direct API 401 returns auth error instead of static fallback", func(t *testing.T) {
		vendor, ok := catalog.Find("anthropic")
		if !ok {
			t.Fatal("missing anthropic catalog vendor")
		}
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusUnauthorized,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"authentication_error","message":"invalid api key"}}`)),
				}, nil
			}),
		}
		p := newVendorProvider("anthropic:api_key", vendor, endpoint.Config{
			APIKey:     "bad-key",
			BaseURL:    "https://example.invalid",
			HTTPClient: client,
		})
		_, err := p.ListModels(context.Background())
		if err == nil {
			t.Fatal("ListModels() succeeded on HTTP 401; expected auth error")
		}
		if !isAuthError(err) {
			t.Fatalf("expected ai.KindAuth error, got %T: %v", err, err)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
