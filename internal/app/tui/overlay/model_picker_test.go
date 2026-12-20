package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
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

func TestModelPickerMultiAuthGroupsAndRolesTab(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 30}}

	roles := []RoleAssignment{
		{Slot: setting.SlotMain, Label: "Main", Description: "Primary model", Effective: "session (gpt-5)", Inherited: true, Efforts: []string{"low", "high"}},
		{Slot: setting.SlotSubagent, Label: "Subagent", Description: "Worker model", Effective: "session (gpt-5)", Inherited: true, Efforts: []string{"low", "high"}},
	}
	var savedSlot setting.ModelSlot
	var savedCfg setting.ModelConfig
	var p *ModelPicker
	p = NewModelPicker(
		[]ModelChoice{
			{ProviderID: "openai", AuthMethod: "api_key", ProviderName: "OpenAI · API Key", ModelID: "gpt-5-mini", Display: "GPT-5 Mini", ContextWindow: 128000},
			{ProviderID: "openai", AuthMethod: "subscription", ProviderName: "OpenAI · Subscription", ModelID: "gpt-5", Display: "GPT-5", ContextWindow: 200000, Current: true},
		},
		nil,
		ModelPickerCallbacks{
			OnSaveRole: func(slot setting.ModelSlot, cfg setting.ModelConfig) {
				savedSlot = slot
				savedCfg = cfg
				for i := range roles {
					if roles[i].Slot == slot {
						roles[i].Config = cfg
						roles[i].Inherited = cfg.Model == ""
						if cfg.Model != "" {
							roles[i].Effective = cfg.Model
						}
					}
				}
				p.SetRoles(roles)
			},
		},
	)
	p.SetRoles(roles)
	p.SetFocused(true)

	// Multi-auth models render under distinct group headers.
	plain := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(plain, "OpenAI · API Key") || !strings.Contains(plain, "OpenAI · Subscription") {
		t.Fatalf("expected separate multi-auth headers:\n%s", plain)
	}
	if !strings.Contains(plain, "ROLES") {
		t.Fatalf("expected ROLES tab:\n%s", plain)
	}

	// Tab twice -> Providers -> Roles; typing "sub" filters cleanly without triggering strict!
	p.HandleKey(term.KeyEvent{Code: term.KeyTab})
	p.HandleKey(term.KeyEvent{Code: term.KeyTab})
	for _, r := range "sub" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	rolesPlain := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(rolesPlain, "subagent") {
		t.Fatalf("expected filtered subagent row on Roles tab:\n%s", rolesPlain)
	}

	// Step effort -> "low", toggle strict with Ctrl+S -> true (preserves effort!).
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if savedSlot != setting.SlotSubagent || savedCfg.Effort != "low" {
		t.Fatalf("step role effort = (%q, %+v)", savedSlot, savedCfg)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	if savedSlot != setting.SlotSubagent || !savedCfg.Strict || savedCfg.Effort != "low" {
		t.Fatalf("toggle role strict = (%q, %+v)", savedSlot, savedCfg)
	}

	// Enter -> Esc preserves selection on subagent.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if p.activeTab != 2 || p.roleRows[p.selected].Slot != setting.SlotSubagent {
		t.Fatalf("Esc did not restore subagent selection: tab=%d sel=%d", p.activeTab, p.selected)
	}

	// Enter -> assign model -> KeyDown from __inherit__ to gpt-5 -> Enter.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if savedSlot != setting.SlotSubagent || savedCfg.Model != "openai:subscription/gpt-5" {
		t.Fatalf("assigned role model = (%q, %+v)", savedSlot, savedCfg)
	}
}
