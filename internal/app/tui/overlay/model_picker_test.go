package overlay

import (
	"fmt"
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

func TestModelPickerAutoVirtualProviderAutoTabAndSlotsTab(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 30}}

	var activatedAuto bool
	var lastPool []setting.AutoModelEntry
	updatedSlots := map[setting.ModelSlot]setting.ModelConfig{}

	choices := []ModelChoice{
		{
			ProviderID:    "google",
			AuthMethod:    "vertex",
			ProviderName:  "Google · Vertex AI",
			ModelID:       "gemini-2.5-flash",
			Display:       "Gemini 2.5 Flash",
			ContextWindow: 1_000_000,
		},
		{
			ProviderID:    "google",
			AuthMethod:    "vertex",
			ProviderName:  "Google · Vertex AI",
			ModelID:       "gemini-4-neon",
			Display:       "Gemini 4 Neon",
			ContextWindow: 1_000_000,
			Efforts:       []string{"low", "medium", "high"},
			Effort:        "medium",
			Current:       true,
		},
	}
	providers := []ProviderEntry{
		{
			ID:   "google",
			Name: "Google",
			AuthMethods: []AuthMethodEntry{
				{ProviderID: "google", AuthMethod: llm.AuthVertex, DisplayName: "Vertex AI", Status: llm.StatusConnected},
			},
		},
	}

	p := NewModelPicker(choices, providers, ModelPickerCallbacks{
		OnActivateAuto: func() { activatedAuto = true },
		OnUpdateAutoPool: func(entries []setting.AutoModelEntry) {
			lastPool = entries
		},
		OnUpdateModelSlot: func(slot setting.ModelSlot, cfg setting.ModelConfig) {
			updatedSlots[slot] = cfg
		},
	})
	p.SetFocused(true)
	p.SetAutoConfig(AutoPoolConfig{
		Entries: []setting.AutoModelEntry{
			{Model: "google:vertex/gemini-2.5-flash"},
			{Model: "google:vertex/gemini-4-neon", Efforts: []string{"low", "high"}},
		},
		MainActive:   false,
		MainSlotAuto: false,
		SubagentAuto: true,
		MainLabel:    "Gemini 4 Neon (medium)",
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotSubagent: {Model: setting.AutoRouteName},
		},
	})

	// 1. Models tab shows MODELS, AUTO, and SLOTS tabs plus Auto · Virtual Provider.
	modelsView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(modelsView, "MODELS") || !strings.Contains(modelsView, "AUTO") || !strings.Contains(modelsView, "SLOTS") {
		t.Fatalf("expected MODELS, AUTO, and SLOTS tabs:\n%s", modelsView)
	}
	if !strings.Contains(modelsView, "Auto · Virtual Provider") || !strings.Contains(modelsView, "low / high") {
		t.Fatalf("expected Auto virtual provider section with pool models:\n%s", modelsView)
	}

	// Navigate to Auto pool row while inactive -> Enter activates Auto.
	for p.rows[p.selected].kind != rowKindAutoPoolModel {
		p.HandleKey(term.KeyEvent{Code: term.KeyUp})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !activatedAuto {
		t.Fatal("Enter on inactive Auto pool row should invoke OnActivateAuto")
	}

	// When Auto is active, Enter on an Auto pool row jumps directly into the Auto tab focused on that model.
	p.SetAutoConfig(AutoPoolConfig{
		Entries: []setting.AutoModelEntry{
			{Model: "google:vertex/gemini-2.5-flash"},
			{Model: "google:vertex/gemini-4-neon", Efforts: []string{"low", "high"}},
		},
		MainActive:   true,
		MainSlotAuto: true,
		SubagentAuto: true,
		MainLabel:    "◈ auto → Gemini 4 Neon (low)",
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotSubagent: {Model: setting.AutoRouteName},
		},
	})
	for p.rows[p.selected].kind != rowKindAutoPoolModel || p.rows[p.selected].autoEntry.Model != "google:vertex/gemini-4-neon" {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if p.activeTab != modelTabAuto {
		t.Fatalf("expected Enter on active Auto pool model to open Auto tab, activeTab = %d", p.activeTab)
	}
	autoView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(autoView, "Auto Pool") || !strings.Contains(autoView, "used by Main, Subagents") {
		t.Fatalf("expected pure Auto Pool header with used-by summary:\n%s", autoView)
	}

	// Step → to "low", → to "medium", press Enter to add "medium" to Gemini 4 Neon's allowed efforts.
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if len(lastPool) != 2 || strings.Join(lastPool[1].Efforts, ",") != "low,medium,high" {
		t.Fatalf("lastPool after adding medium effort = %+v, want [low medium high]", lastPool)
	}

	// Pasting on Auto tab must not corrupt hidden Models search query.
	p.HandlePaste(term.PasteEvent{Text: "should-ignore"})
	if len(p.query) != 0 {
		t.Fatalf("paste on Auto tab polluted search query: %q", string(p.query))
	}

	// Tab from Auto goes to Slots tab; Main pinned + Subagents Auto stay completely independent.
	p.SetAutoConfig(AutoPoolConfig{
		Entries: []setting.AutoModelEntry{
			{Model: "google:vertex/gemini-2.5-flash"},
			{Model: "google:vertex/gemini-4-neon", Efforts: []string{"low", "high"}},
		},
		MainActive: false,
		MainLabel:  "Gemini 4 Neon (medium)",
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotSubagent: {Model: setting.AutoRouteName},
		},
	})
	p.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if p.activeTab != modelTabSlots {
		t.Fatalf("expected Tab from Auto to switch to Slots tab, activeTab = %d", p.activeTab)
	}
	slotsView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(slotsView, "Main: Gemini 4 Neon (medium)") || !strings.Contains(slotsView, "Subagents") || !strings.Contains(slotsView, "◈ auto") {
		t.Fatalf("expected independent Main summary and Subagents auto row in Slots tab:\n%s", slotsView)
	}

	// Quick 's' toggles strict on Subagents (auto -> auto strict), and 'a' toggles Auto off (back to inherit).
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's'})
	if got := updatedSlots[setting.SlotSubagent]; got.Model != setting.AutoRouteName || !got.Strict {
		t.Fatalf("Subagent after 's' = %+v, want auto+strict", got)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'a'})
	if got := updatedSlots[setting.SlotSubagent]; !got.IsZero() {
		t.Fatalf("Subagent after 'a' toggle off = %+v, want zero/inherit", got)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'a'})
	if got := updatedSlots[setting.SlotSubagent]; got.Model != setting.AutoRouteName {
		t.Fatalf("Subagent after 'a' toggle on = %+v, want auto", got)
	}

	// Move down to Compaction, open inline Slot Picker, filter for "neon", select Gemini 4 Neon, then step → effort.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !p.slotPicker.active || p.slotPicker.meta.slot != setting.SlotCompaction {
		t.Fatalf("expected Compaction slot picker open, got active=%v slot=%q", p.slotPicker.active, p.slotPicker.meta.slot)
	}
	for _, r := range "neon" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	pickView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(pickView, "Assign Compaction") || !strings.Contains(pickView, "Gemini 4 Neon") {
		t.Fatalf("expected filtered Compaction slot picker:\n%s", pickView)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if p.slotPicker.active {
		t.Fatal("expected slot picker to close after Enter")
	}
	if got := updatedSlots[setting.SlotCompaction]; got.Model != "google:vertex/gemini-4-neon" {
		t.Fatalf("Compaction after pick = %+v, want google:vertex/gemini-4-neon", got)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if got := updatedSlots[setting.SlotCompaction]; got.Effort != "low" {
		t.Fatalf("Compaction after → effort = %+v, want effort=low", got)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	if got := updatedSlots[setting.SlotCompaction]; !got.IsZero() {
		t.Fatalf("Compaction after Backspace reset = %+v, want zero", got)
	}

	// Child slot (Reflect -> Memory) offers both "Inherit from Reflect" and "Follow Main session" when Reflect is set.
	p.applySlotConfig(setting.SlotReflect, setting.ModelConfig{Model: "google:vertex/gemini-2.5-flash"})
	for p.slotRows[p.slotSelected].meta.slot != setting.SlotReflectMemory {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	childPickView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(childPickView, "Inherit from Reflect") || !strings.Contains(childPickView, "Follow Main session") {
		t.Fatalf("expected parent & main inheritance choices on reflect.memory:\n%s", childPickView)
	}
	// Pick "Follow Main session" (second row) -> writes explicit "inherit".
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if got := updatedSlots[setting.SlotReflectMemory]; !got.IsInherit() {
		t.Fatalf("reflect.memory after Follow Main = %+v, want inherit", got)
	}

	// Shift+Tab cycles back from Slots -> Auto -> Models.
	p.HandleKey(term.KeyEvent{Code: term.KeyTab, Mod: term.ModShift})
	if p.activeTab != modelTabAuto {
		t.Fatalf("Shift+Tab from Slots = %d, want Auto", p.activeTab)
	}

	// Disconnected Auto pool entries appear in Auto tab and can be removed via Space/Enter.
	p.SetAutoConfig(AutoPoolConfig{
		Entries: []setting.AutoModelEntry{
			{Model: "google:vertex/gemini-2.5-flash"},
			{Model: "openai:subscription/removed-model"},
		},
	})
	discView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(discView, "Disconnected") || !strings.Contains(discView, "openai:subscription/removed-model") {
		t.Fatalf("expected disconnected pool entry in Auto tab:\n%s", discView)
	}
	for p.autoRows[p.autoSelected].ref != "openai:subscription/removed-model" {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if len(lastPool) != 1 || lastPool[0].Model != "google:vertex/gemini-2.5-flash" {
		t.Fatalf("lastPool after removing disconnected model = %+v", lastPool)
	}

	// Opening /models when Auto is already active must land initial focus on the active Auto row.
	choicesNoCur := append([]ModelChoice(nil), choices...)
	choicesNoCur[1].Current = false
	pActive := NewModelPicker(choicesNoCur, providers, ModelPickerCallbacks{})
	pActive.SetAutoConfig(AutoPoolConfig{
		Entries: []setting.AutoModelEntry{
			{Model: "google:vertex/gemini-2.5-flash"},
			{Model: "google:vertex/gemini-4-neon", Efforts: []string{"low", "high"}},
		},
		MainActive:   true,
		MainSlotAuto: true,
	})
	if pActive.rows[pActive.selected].kind != rowKindAutoPoolModel {
		t.Fatalf("initial focused row when Auto active = %v, want rowKindAutoPoolModel", pActive.rows[pActive.selected].kind)
	}
}
