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

func TestModelPickerVertexReadyAndEdit(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 76, Height: 30}}

	var connectedProvider string
	var connectedAuth llm.AuthMethod
	var connectedSecrets map[string]string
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
					Status:        llm.StatusAvailable,
					EnvVars:       []string{"GOOGLE_CLOUD_PROJECT"},
					InitialValues: map[string]string{"GOOGLE_CLOUD_PROJECT": "my-gcp-project"},
					ReadyDetail:   "my-gcp-project",
					Hint:          "Google ADC detected. Enter your GCP project ID. Region defaults to global.",
				},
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

	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	plain := ansi.Strip(strings.Join(p.Render(ctx, 84), "\n"))
	if !strings.Contains(plain, "ready (my-gcp-project) · Enter to connect") {
		t.Fatalf("expected ready project detail:\n%s", plain)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if connectedProvider != "google" || connectedAuth != llm.AuthVertex || connectedSecrets != nil {
		t.Fatalf("OnConnect = (%q, %q, %v), want (google, vertex, nil)", connectedProvider, connectedAuth, connectedSecrets)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'e'})
	formPlain := ansi.Strip(strings.Join(p.Render(ctx, 72), "\n"))
	if !strings.Contains(formPlain, "my-gcp-project") {
		t.Fatalf("expected prefilled project ID:\n%s", formPlain)
	}
	if !strings.Contains(formPlain, "defaults to global.") {
		t.Fatalf("expected wrapped hint:\n%s", formPlain)
	}
	if !strings.Contains(formPlain, "Type or paste value · Enter save & connect · Esc cancel") {
		t.Fatalf("expected single-field value hint:\n%s", formPlain)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: '2'})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if connectedSecrets["GOOGLE_CLOUD_PROJECT"] != "my-gcp-project2" {
		t.Fatalf("edited secrets = %+v, want GOOGLE_CLOUD_PROJECT=my-gcp-project2", connectedSecrets)
	}
}
