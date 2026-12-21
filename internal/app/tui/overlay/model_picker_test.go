package overlay

import (
	"fmt"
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
					ProviderID:   "google",
					AuthMethod:   llm.AuthVertex,
					DisplayName:  "Vertex AI",
					Status:       llm.StatusAvailable,
					StatusDetail: "my-gcp-project",
					EnvVars:      []string{"GOOGLE_CLOUD_PROJECT"},
					EnvDefaults:  map[string]string{"GOOGLE_CLOUD_PROJECT": "my-gcp-project"},
					Hint:         "Google ADC detected. Enter your GCP project ID. Region defaults to global.",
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

	// With 0 connected providers, the connect list auto-expands with Ready methods first.
	plain := ansi.Strip(strings.Join(p.Render(ctx, 84), "\n"))
	if !strings.Contains(plain, "Google · Vertex AI") || !strings.Contains(plain, "ready (my-gcp-project) · Enter to connect") {
		t.Fatalf("expected ready project detail:\n%s", plain)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if connectedProvider != "google" || connectedAuth != llm.AuthVertex || connectedSecrets != nil {
		t.Fatalf("OnConnect = (%q, %q, %v), want (google, vertex, nil)", connectedProvider, connectedAuth, connectedSecrets)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'e', Mod: term.ModCtrl})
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

func TestModelPickerUnifiedMultiAuthSearchAndCredFormScroll(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 22}}

	var refreshedAuth llm.AuthMethod
	disconnected := false
	var choices []ModelChoice
	for i := 0; i < 10; i++ {
		choices = append(choices, ModelChoice{
			ProviderID:    "openai",
			AuthMethod:    "subscription",
			ProviderName:  "OpenAI · ChatGPT Subscription",
			ModelID:       fmt.Sprintf("gpt-5-%d", i),
			Display:       fmt.Sprintf("GPT-5-%d", i),
			ContextWindow: 272000,
			Current:       i == 0,
		})
	}
	choices = append(choices, ModelChoice{
		ProviderID:    "openai",
		AuthMethod:    "api_key",
		ProviderName:  "OpenAI · Direct API",
		ModelID:       "gpt-5-mini",
		Display:       "GPT-5 Mini",
		ContextWindow: 128000,
	})

	p := NewModelPicker(
		choices,
		[]ProviderEntry{
			{
				ID:   "openai",
				Name: "OpenAI",
				AuthMethods: []AuthMethodEntry{
					{ProviderID: "openai", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusConnected, EnvVars: []string{"OPENAI_API_KEY"}},
					{ProviderID: "openai", AuthMethod: llm.AuthSubscription, DisplayName: "ChatGPT Subscription", Status: llm.StatusConnected},
				},
			},
			{
				ID:   "deepseek",
				Name: "DeepSeek",
				AuthMethods: []AuthMethodEntry{
					{ProviderID: "deepseek", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusNotConfigured, EnvVars: []string{"DEEPSEEK_API_KEY"}},
				},
			},
		},
		ModelPickerCallbacks{
			OnRefresh: func(_ string, auth llm.AuthMethod) {
				refreshedAuth = auth
			},
			OnDisconnect: func(_ string, _ llm.AuthMethod) {
				disconnected = true
			},
		},
	)
	p.SetFocused(true)

	tallCtx := ctx
	tallCtx.Viewport.Height = 40
	plain := ansi.Strip(strings.Join(p.Render(tallCtx, 96), "\n"))
	if !strings.Contains(plain, "OpenAI · ChatGPT Subscription") || !strings.Contains(plain, "OpenAI · Direct API") {
		t.Fatalf("expected separate multi-auth headers:\n%s", plain)
	}
	if !strings.Contains(plain, "+ Connect provider (1 available)") {
		t.Fatalf("expected collapsed connect row:\n%s", plain)
	}
	if strings.Contains(plain, "DEEPSEEK_API_KEY") {
		t.Fatalf("unconnected provider should be collapsed by default:\n%s", plain)
	}

	// Move up from current model (GPT-5-0) to its provider header and press Ctrl+R to refresh.
	p.HandleKey(term.KeyEvent{Code: term.KeyUp})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'r', Mod: term.ModCtrl})
	if refreshedAuth != llm.AuthSubscription {
		t.Fatalf("refreshedAuth = %q, want subscription", refreshedAuth)
	}

	// Typing "deep" while focused on a connected provider header must filter, NEVER disconnect!
	for _, r := range "deep" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	if disconnected {
		t.Fatal("typing 'd' in search unexpectedly triggered OnDisconnect")
	}
	filtered := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(filtered, "DeepSeek") || !strings.Contains(filtered, "DEEPSEEK_API_KEY") {
		t.Fatalf("expected matching unconnected provider on filter:\n%s", filtered)
	}

	// Clear query, scroll all the way down to "+ Connect provider", expand, move to DeepSeek,
	// and open inline credential form: the form must stay visible inside the scrolled viewport!
	for i := 0; i < 4; i++ {
		p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyUp}) // wraps from top or lands near bottom
	for p.rows[p.selected].kind != rowKindConnectToggle {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter}) // expand
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})  // DeepSeek
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter}) // open credForm
	credPlain := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(credPlain, "DEEPSEEK_API_KEY:") {
		t.Fatalf("expected bottom inline credForm to stay visible without clipping:\n%s", credPlain)
	}
}
