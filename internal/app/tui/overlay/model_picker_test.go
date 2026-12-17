package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

func TestModelPickerVertexReadyAndGcloudSignIn(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 100, Height: 30}}

	t.Run("auto-detected project connects with single Enter", func(t *testing.T) {
		var connectedProvider string
		var connectedAuth llm.AuthMethod
		var connectedSecrets map[string]string
		p := NewModelPicker(nil, []ProviderEntry{
			{
				ID:   "google",
				Name: "Google",
				AuthMethods: []AuthMethodEntry{
					{ProviderID: "google", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusNotConfigured, EnvVars: []string{"GOOGLE_API_KEY"}},
					{ProviderID: "google", AuthMethod: llm.AuthVertex, DisplayName: "Vertex AI", Status: llm.StatusAvailable, EnvVars: []string{"GOOGLE_CLOUD_PROJECT"}, ReadyDetail: "my-gcp-project"},
				},
			},
		}, ModelPickerCallbacks{
			OnConnect: func(pid string, auth llm.AuthMethod, secrets map[string]string) {
				connectedProvider = pid
				connectedAuth = auth
				connectedSecrets = secrets
			},
		})
		p.SetFocused(true)

		// Expand Google, move to Vertex AI, press Enter.
		p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
		plain := ansi.Strip(strings.Join(p.Render(ctx, 84), "\n"))
		if !strings.Contains(plain, "ready (my-gcp-project) · Enter to connect") {
			t.Fatalf("expected ready project detail in Providers tab:\n%s", plain)
		}

		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
		p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
		if connectedProvider != "google" || connectedAuth != llm.AuthVertex || connectedSecrets != nil {
			t.Fatalf("OnConnect = (%q, %q, %v), want (google, vertex, nil)", connectedProvider, connectedAuth, connectedSecrets)
		}
	})

	t.Run("interactive gcloud sign-in triggers OnLogin", func(t *testing.T) {
		var loginProvider string
		var loginAuth llm.AuthMethod
		p := NewModelPicker(nil, []ProviderEntry{
			{
				ID:   "google",
				Name: "Google",
				AuthMethods: []AuthMethodEntry{
					{ProviderID: "google", AuthMethod: llm.AuthVertex, DisplayName: "Vertex AI", Status: llm.StatusNotConfigured, EnvVars: []string{"GOOGLE_CLOUD_PROJECT"}, InteractiveLogin: true},
				},
			},
		}, ModelPickerCallbacks{
			OnLogin: func(pid string, auth llm.AuthMethod) {
				loginProvider = pid
				loginAuth = auth
			},
		})
		p.SetFocused(true)

		// Single auth method row doesn't need expanding; Enter starts gcloud sign-in.
		p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
		if loginProvider != "google" || loginAuth != llm.AuthVertex {
			t.Fatalf("OnLogin = (%q, %q), want (google, vertex)", loginProvider, loginAuth)
		}

		// Multi-method row shows the gcloud sign-in label when expanded.
		p2 := NewModelPicker(nil, []ProviderEntry{
			{
				ID:   "google",
				Name: "Google",
				AuthMethods: []AuthMethodEntry{
					{ProviderID: "google", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusNotConfigured, EnvVars: []string{"GOOGLE_API_KEY"}},
					{ProviderID: "google", AuthMethod: llm.AuthVertex, DisplayName: "Vertex AI", Status: llm.StatusNotConfigured, EnvVars: []string{"GOOGLE_CLOUD_PROJECT"}, InteractiveLogin: true},
				},
			},
		}, ModelPickerCallbacks{})
		p2.SetFocused(true)
		p2.HandleKey(term.KeyEvent{Code: term.KeyEnter})
		plain := ansi.Strip(strings.Join(p2.Render(ctx, 84), "\n"))
		if !strings.Contains(plain, "Enter to sign in with gcloud") {
			t.Fatalf("expected gcloud sign-in label:\n%s", plain)
		}
	})
}

func TestModelPickerCredFormPrefillWrapAndOptionalLabel(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 76, Height: 30}}

	var submitted map[string]string
	p := NewModelPicker(nil, []ProviderEntry{
		{
			ID:   "google",
			Name: "Google",
			AuthMethods: []AuthMethodEntry{
				{ProviderID: "google", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusNotConfigured, EnvVars: []string{"GOOGLE_API_KEY"}},
				{
					ProviderID:    "google",
					AuthMethod:    llm.AuthVertex,
					DisplayName:   "Vertex AI",
					Status:        llm.StatusNotConfigured,
					EnvVars:       []string{"GOOGLE_CLOUD_PROJECT"},
					InitialValues: map[string]string{"GOOGLE_CLOUD_PROJECT": "detected-proj"},
					Hint:          "Uses Google ADC — run `gcloud auth application-default login` first. Region defaults to global.",
				},
			},
		},
	}, ModelPickerCallbacks{
		OnConnect: func(_ string, _ llm.AuthMethod, secrets map[string]string) {
			submitted = secrets
		},
	})
	p.SetFocused(true)

	if !p.OpenCredentialForm("google", llm.AuthVertex) {
		t.Fatal("OpenCredentialForm() = false")
	}
	plain := ansi.Strip(strings.Join(p.Render(ctx, 72), "\n"))
	if !strings.Contains(plain, "Region defaults to global.") {
		t.Fatalf("expected wrapped hint to preserve tail instead of truncating:\n%s", plain)
	}
	if !strings.Contains(plain, "detected-proj") {
		t.Fatalf("expected prefilled project ID in form:\n%s", plain)
	}
	if !strings.Contains(plain, "Type or paste value · Enter save & connect · Esc cancel") {
		t.Fatalf("expected single-field non-secret hint:\n%s", plain)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if submitted["GOOGLE_CLOUD_PROJECT"] != "detected-proj" {
		t.Fatalf("submitted = %+v, want GOOGLE_CLOUD_PROJECT=detected-proj", submitted)
	}

	// Verify optional fields render "(optional)" placeholder.
	p2 := NewModelPicker(nil, []ProviderEntry{
		{
			ID:   "custom",
			Name: "Custom",
			AuthMethods: []AuthMethodEntry{
				{
					ProviderID:      "custom",
					AuthMethod:      llm.AuthVertex,
					DisplayName:     "Vertex",
					Status:          llm.StatusNotConfigured,
					EnvVars:         []string{"PROJECT"},
					OptionalEnvVars: []string{"REGION"},
				},
			},
		},
	}, ModelPickerCallbacks{})
	p2.SetFocused(true)
	p2.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	plain2 := ansi.Strip(strings.Join(p2.Render(ctx, 72), "\n"))
	if !strings.Contains(plain2, "(optional)") {
		t.Fatalf("expected (optional) placeholder for optional field:\n%s", plain2)
	}
	if !strings.Contains(plain2, "Tab next field") {
		t.Fatalf("expected Tab hint for multi-field form:\n%s", plain2)
	}
}
