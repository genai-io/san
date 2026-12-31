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

	// 1. Models tab shows MODELS, AUTO, and ROLES tabs with ONLY real providers/models (no Auto · Virtual Provider section).
	modelsView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(modelsView, "MODELS") || !strings.Contains(modelsView, "AUTO") || !strings.Contains(modelsView, "ROLES") {
		t.Fatalf("expected MODELS, AUTO, and ROLES tabs:\n%s", modelsView)
	}
	if strings.Contains(modelsView, "Auto · Virtual Provider") {
		t.Fatalf("Models tab must not duplicate Auto · Virtual Provider section:\n%s", modelsView)
	}

	// Switch to Auto tab -> Enter on top activation row activates Auto.
	p.switchToTab(modelTabAuto)
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !activatedAuto {
		t.Fatal("Enter on Use Auto row should invoke OnActivateAuto")
	}

	// When Auto is active, switchToAutoTab focuses the target model in the right-hand pool list.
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
	p.switchToAutoTab("google:vertex/gemini-4-neon")
	if p.activeTab != modelTabAuto {
		t.Fatalf("expected Auto tab active, activeTab = %d", p.activeTab)
	}
	autoView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(autoView, "Fast model (System 1)") || !strings.Contains(autoView, "Reasoning models (System 2)") || !strings.Contains(autoView, "2 selected") || !strings.Contains(autoView, "│") {
		t.Fatalf("expected split-pane Auto tab with Fast/Reasoning System 1/2 headers:\n%s", autoView)
	}
	if strings.Contains(autoView, "Main · Subagents") {
		t.Fatalf("Auto tab should define the Auto model only and omit role assignments:\n%s", autoView)
	}
	if !strings.Contains(autoView, "Thinking →") || !strings.Contains(autoView, "✓ low") || !strings.Contains(autoView, "✓ high") {
		t.Fatalf("expected dedicated Thinking sub-row under focused checked model:\n%s", autoView)
	}
	if strings.Contains(autoView, "Available") || strings.Contains(autoView, "Allowed efforts:") || strings.Contains(autoView, "Gemini 2.5 Flash  default") {
		t.Fatalf("Auto tab should omit Available header, Allowed efforts footer, and 'default' on non-reasoning models:\n%s", autoView)
	}

	// Folding a provider header on Auto tab hides its models with Space/Enter and unfolds with Space/Enter.
	for p.autoRows[p.autoSelected].kind != autoRowProvider {
		p.HandleKey(term.KeyEvent{Code: term.KeyUp})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	if collapsedView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n")); !strings.Contains(collapsedView, "› Google · Vertex AI") {
		t.Fatalf("expected collapsed provider header on Auto tab:\n%s", collapsedView)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	for p.autoRows[p.autoSelected].ref != "google:vertex/gemini-4-neon" {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}

	// Step → to "low", → to "medium", press Space to toggle "medium" (must NOT uncheck the model!).
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	if len(lastPool) != 2 || strings.Join(lastPool[1].Efforts, ",") != "low,medium,high" {
		t.Fatalf("lastPool after Space-toggling medium effort = %+v, want [low medium high]", lastPool)
	}
	// Enter also toggles the focused chip off cleanly.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if len(lastPool) != 2 || strings.Join(lastPool[1].Efforts, ",") != "low,high" {
		t.Fatalf("lastPool after Enter-toggling medium effort off = %+v, want [low high]", lastPool)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if len(lastPool) != 2 || strings.Join(lastPool[1].Efforts, ",") != "low,medium,high" {
		t.Fatalf("lastPool after re-enabling medium effort = %+v, want [low medium high]", lastPool)
	}

	// Pasting on Auto tab filters Auto models without corrupting hidden Models search query.
	p.HandlePaste(term.PasteEvent{Text: "neon"})
	if string(p.autoQuery) != "neon" || len(p.query) != 0 {
		t.Fatalf("paste on Auto tab = (auto=%q, main=%q), want (neon, \"\")", string(p.autoQuery), string(p.query))
	}
	// While autoQuery is active, stepping → into a thinking chip and pressing Space toggles that chip without inserting a space into autoQuery.
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	if string(p.autoQuery) != "neon" || strings.Join(lastPool[1].Efforts, ",") != "low,high" {
		t.Fatalf("Space on focused chip during Auto filter: query=%q efforts=%v, want neon & [low high]", string(p.autoQuery), lastPool[1].Efforts)
	}
	// Re-toggle medium back on and Esc clears Auto search filter first without closing overlay.
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if len(p.autoQuery) != 0 {
		t.Fatalf("Esc on Auto tab should clear autoQuery, got %q", string(p.autoQuery))
	}

	// Tab from Auto goes to Roles tab; Main pinned + Subagents Auto stay completely independent.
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
		t.Fatalf("expected Tab from Auto to switch to Roles tab, activeTab = %d", p.activeTab)
	}
	rolesRaw := strings.Join(p.Render(ctx, 96), "\n")
	if strings.Contains(rolesRaw, ansi.CursorMarker) {
		t.Fatalf("Roles left pane should not emit search CursorMarker before entering right picker")
	}
	rolesView := ansi.Strip(rolesRaw)
	if !strings.Contains(rolesView, "Press Enter to pick & filter models for Subagents...") {
		t.Fatalf("expected unified top search bar with accurate Enter hint on Roles left pane:\n%s", rolesView)
	}
	if !strings.Contains(rolesView, "Current (Main)  Gemini 4 Neon (medium)") || !strings.Contains(rolesView, "●  Subagents") || !strings.Contains(rolesView, "auto  2 models") {
		t.Fatalf("expected flat Roles tab with Current (Main) row and Subagents auto row:\n%s", rolesView)
	}
	if !strings.Contains(rolesView, "│  Subagents") || !strings.Contains(rolesView, "●  Auto") || !strings.Contains(rolesView, "Gemini 4 Neon") {
		t.Fatalf("expected Roles right-hand live inline model picker pane:\n%s", rolesView)
	}
	if strings.Contains(rolesView, "◈ auto") || strings.Contains(rolesView, "↳") || strings.Contains(rolesView, "Utility") {
		t.Fatalf("expected no ◈ icon on auto, no arrow glyph, and no Utility section in Roles tab:\n%s", rolesView)
	}
	if strings.Contains(rolesView, "Hook") || strings.Contains(rolesView, "Group") {
		t.Fatalf("unset Hook/Group should not clutter Roles tab:\n%s", rolesView)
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
	pickRaw := strings.Join(p.Render(ctx, 96), "\n")
	if !strings.Contains(pickRaw, ansi.CursorMarker) {
		t.Fatalf("expected active right picker to emit CursorMarker in top search bar")
	}
	pickView := ansi.Strip(pickRaw)
	if !strings.Contains(pickView, "│  Compaction") || !strings.Contains(pickView, "neon") || !strings.Contains(pickView, " (1)") || !strings.Contains(pickView, "Gemini 4 Neon") || strings.Contains(pickView, "Assign Compaction") {
		t.Fatalf("expected filtered Compaction slot picker keeping steady title with unified top search bar:\n%s", pickView)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if p.slotPicker.active {
		t.Fatal("expected slot picker to close after Enter")
	}
	if got := updatedSlots[setting.SlotCompaction]; got.Model != "google:vertex/gemini-4-neon" {
		t.Fatalf("Compaction after pick = %+v, want google:vertex/gemini-4-neon", got)
	}
	if focusedDefault := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n")); !strings.Contains(focusedDefault, "Gemini 4 Neon  default ›") {
		t.Fatalf("expected focused default effort stepper 'default ›':\n%s", focusedDefault)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if got := updatedSlots[setting.SlotCompaction]; got.Effort != "low" {
		t.Fatalf("Compaction after → effort = %+v, want effort=low", got)
	}
	if focusedLow := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n")); !strings.Contains(focusedLow, "Gemini 4 Neon  ‹ low ›") {
		t.Fatalf("expected focused low effort stepper '‹ low ›':\n%s", focusedLow)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	if got := updatedSlots[setting.SlotCompaction]; !got.IsZero() {
		t.Fatalf("Compaction after Backspace reset = %+v, want zero", got)
	}

	// Child slot (Reflect -> Memory), when explicitly configured in settings, offers both
	// "Inherit from Reflect" and "Follow Main session" when Reflect is set.
	p.applySlotConfig(setting.SlotReflect, setting.ModelConfig{Model: "google:vertex/gemini-2.5-flash"})
	p.applySlotConfig(setting.SlotReflectMemory, setting.ModelConfig{Model: "google:vertex/gemini-4-neon"})
	for p.slotRows[p.slotSelected].meta.slot != setting.SlotReflectMemory {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	childPickView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(childPickView, "Inherit from Reflect") || !strings.Contains(childPickView, "Follow Main session") {
		t.Fatalf("expected parent & main inheritance choices on reflect.memory:\n%s", childPickView)
	}
	// Pick "Follow Main session" -> writes explicit "inherit".
	for p.slotPicker.rows[p.slotPicker.selected].kind != slotPickFollowMain {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if got := updatedSlots[setting.SlotReflectMemory]; !got.IsInherit() {
		t.Fatalf("reflect.memory after Follow Main = %+v, want inherit", got)
	}

	// Shift+Tab cycles back from Roles -> Auto -> Models.
	p.HandleKey(term.KeyEvent{Code: term.KeyTab, Mod: term.ModShift})
	if p.activeTab != modelTabAuto {
		t.Fatalf("Shift+Tab from Roles = %d, want Auto", p.activeTab)
	}

	// Disconnected Auto pool entries appear in Auto tab and can be removed via Space/Enter.
	p.SetAutoConfig(AutoPoolConfig{
		Entries: []setting.AutoModelEntry{
			{Model: "google:vertex/gemini-2.5-flash"},
			{Model: "openai:subscription/removed-model"},
		},
	})
	discView := ansi.Strip(strings.Join(p.Render(ctx, 96), "\n"))
	if !strings.Contains(discView, "Reasoning models (System 2)") || !strings.Contains(discView, "disconnec") {
		t.Fatalf("expected disconnected pool entry and Reasoning models header in Auto tab:\n%s", discView)
	}
	for p.autoConfigRows[p.autoConfigSelected].kind != autoConfigPoolModel || p.autoConfigRows[p.autoConfigSelected].entry.Model != "openai:subscription/removed-model" {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	if len(lastPool) != 1 || lastPool[0].Model != "google:vertex/gemini-2.5-flash" {
		t.Fatalf("lastPool after removing disconnected model = %+v", lastPool)
	}

	// Opening /models when Auto is already active keeps Models tab clean (concrete models only)
	// and shows Auto as active on the Auto tab.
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
	if pActive.rows[pActive.selected].kind != rowKindModel {
		t.Fatalf("initial focused row on Models tab = %v, want rowKindModel", pActive.rows[pActive.selected].kind)
	}
	pActive.switchToTab(modelTabAuto)
	activeAutoView := ansi.Strip(strings.Join(pActive.Render(ctx, 96), "\n"))
	if !strings.Contains(activeAutoView, "Use Auto") || !strings.Contains(activeAutoView, "active") {
		t.Fatalf("expected active Auto status row in Auto tab:\n%s", activeAutoView)
	}
}

func TestModelPickerSlotsEdgeCasesScrollMousePasteAndMultiAuth(t *testing.T) {
	shortCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 22}}

	cancelled := false
	updates := 0
	var lastSlot setting.ModelSlot
	var lastCfg setting.ModelConfig
	choices := []ModelChoice{
		{
			ProviderID:    "openai",
			AuthMethod:    "api_key",
			ProviderName:  "OpenAI · Direct API",
			ModelID:       "gpt-5",
			Display:       "GPT-5",
			ContextWindow: 272_000,
			Efforts:       []string{"low", "high"},
		},
		{
			ProviderID:    "openai",
			AuthMethod:    "subscription",
			ProviderName:  "OpenAI · ChatGPT Subscription",
			ModelID:       "gpt-5",
			Display:       "GPT-5",
			ContextWindow: 272_000,
			Efforts:       []string{"low", "high"},
		},
	}
	providers := []ProviderEntry{
		{
			ID:   "openai",
			Name: "OpenAI",
			AuthMethods: []AuthMethodEntry{
				{ProviderID: "openai", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusConnected},
				{ProviderID: "openai", AuthMethod: llm.AuthSubscription, DisplayName: "ChatGPT Subscription", Status: llm.StatusConnected},
			},
		},
	}

	var refreshed int
	p := NewModelPicker(choices, providers, ModelPickerCallbacks{
		OnCancel: func() { cancelled = true },
		OnRefresh: func(string, llm.AuthMethod) {
			refreshed++
		},
		OnUpdateModelSlot: func(slot setting.ModelSlot, cfg setting.ModelConfig) {
			updates++
			lastSlot = slot
			lastCfg = cfg
		},
	})
	p.SetFocused(true)
	p.SetAutoConfig(AutoPoolConfig{
		Entries: []setting.AutoModelEntry{
			{Model: "openai:subscription/gpt-5"},
		},
		MainLabel: "GPT-5 (low)",
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotSubagent:      {Model: "openai/gpt-5", Effort: "low", Strict: true},
			setting.SlotCompaction:    {Effort: "low"}, // effort-only override
			setting.SlotBtw:           {Model: setting.AutoRouteName},
			setting.SlotReflect:       {Model: "inherit"},
			setting.SlotReflectMemory: {Model: "inherit"},
			setting.SlotAutopilot:     {Model: "openai:subscription/gpt-5", Effort: "max"}, // unknown effort preserved
		},
	})

	// Click ROLES tab via mouse.
	p.Render(shortCtx, 96)
	rolesSpan := p.tabSpans[modelTabSlots]
	p.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: rolesSpan.StartX, Y: cardTabRowY})
	if p.activeTab != modelTabSlots {
		t.Fatalf("mouse click on ROLES tab gave activeTab=%d, want %d", p.activeTab, modelTabSlots)
	}

	tallCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 40}}
	slotsPlain := ansi.Strip(strings.Join(p.Render(tallCtx, 96), "\n"))
	// Multi-auth shorthand "openai/gpt-5" must NOT be shown as disconnected.
	if strings.Contains(slotsPlain, "disconnected") {
		t.Fatalf("multi-auth shorthand falsely marked disconnected:\n%s", slotsPlain)
	}
	// Effort-only config must render cleanly as Main  (low), not empty/disconnected.
	if !strings.Contains(slotsPlain, "Main  (low)") {
		t.Fatalf("expected effort-only slot rendering:\n%s", slotsPlain)
	}
	// Singular "1 model" (without ◈ icon) and preserved unknown effort ("max") render accurately.
	if !strings.Contains(slotsPlain, "auto  1 model") || !strings.Contains(slotsPlain, "GPT-5  max") {
		t.Fatalf("expected singular '1 model' and preserved unknown effort 'max':\n%s", slotsPlain)
	}
	if strings.Contains(slotsPlain, "◈ auto") {
		t.Fatalf("expected no ◈ icon before auto in Roles tab:\n%s", slotsPlain)
	}
	// Parent="inherit" + child="inherit" must NOT say "(override)".
	if strings.Contains(slotsPlain, "(override)") {
		t.Fatalf("parent inherit + child inherit falsely showed (override):\n%s", slotsPlain)
	}

	// Open slotPicker on Subagents (multi-auth shorthand): only ONE row (subscription) is marked ● active,
	// and pressing Enter on the already-active row preserves Effort/Strict without firing a wipe.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	activeBullets := 0
	for _, r := range p.slotPicker.rows {
		if r.kind == slotPickModel && r.active {
			activeBullets++
			if r.choice.AuthMethod != "subscription" {
				t.Fatalf("expected subscription preference for multi-auth shorthand, got %q", r.choice.AuthMethod)
			}
		}
	}
	if activeBullets != 1 {
		t.Fatalf("expected exactly 1 active bullet for multi-auth shorthand, got %d", activeBullets)
	}
	// Reload while slotPicker is open must preserve current selection instead of resetting to row 0.
	p.HandleKey(term.KeyEvent{Code: term.KeyUp})
	beforeSel := p.slotPicker.rows[p.slotPicker.selected]
	p.Reload(choices, providers)
	if afterSel := p.slotPicker.rows[p.slotPicker.selected]; afterSel.kind != beforeSel.kind || afterSel.ref != beforeSel.ref {
		t.Fatalf("Reload reset slotPicker focus from %+v to %+v", beforeSel, afterSel)
	}
	// Move back to the active row and press Enter -> must NOT wipe Effort/Strict.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if updates != 0 || lastSlot != "" || !lastCfg.IsZero() {
		t.Fatalf("re-selecting active row unexpectedly mutated slot: updates=%d slot=%q cfg=%+v", updates, lastSlot, lastCfg)
	}

	// Open slotPicker again: Paste writes to slotPicker.query (not Models query), and Esc exits slotPicker without cancelling overlay.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	p.HandlePaste(term.PasteEvent{Text: "gpt"})
	if string(p.slotPicker.query) != "gpt" || len(p.query) != 0 {
		t.Fatalf("slotPicker paste = (%q, main=%q), want (gpt, \"\")", string(p.slotPicker.query), string(p.query))
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if p.slotPicker.active || cancelled {
		t.Fatalf("Esc inside slotPicker: active=%v cancelled=%v, want (false, false)", p.slotPicker.active, cancelled)
	}

	// Clicking the active ROLES tab while slotPicker is open exits slotPicker cleanly.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	p.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: rolesSpan.StartX, Y: cardTabRowY})
	if p.slotPicker.active {
		t.Fatal("clicking active ROLES tab should exit slotPicker")
	}

	// Scroll down past row 0 in short viewport, then wrap/scroll back to first slot: row 0 ("Main:") must reappear!
	for range 12 {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
		p.Render(shortCtx, 96)
	}
	for p.slotRows[p.slotSelected].meta.slot != setting.SlotSubagent {
		p.HandleKey(term.KeyEvent{Code: term.KeyUp})
	}
	topPlain := ansi.Strip(strings.Join(p.Render(shortCtx, 96), "\n"))
	if !strings.Contains(topPlain, "Current (Main)") || !strings.Contains(topPlain, "GPT-5 (low)") {
		t.Fatalf("row 0 Main banner stuck off-screen after scrolling back up:\n%s", topPlain)
	}

	// Models tab provider header folds with ←/→/Space, refreshes with Enter/Ctrl+R, and auto-expands on search.
	p.HandleKey(term.KeyEvent{Code: term.KeyTab})
	for p.rows[p.selected].kind != rowKindProviderHeader {
		p.HandleKey(term.KeyEvent{Code: term.KeyUp})
	}
	folded := p.rows[p.selected]
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if refreshed != 1 {
		t.Fatalf("Enter on connected provider header refreshed=%d, want 1", refreshed)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyLeft})
	foldedPlain := ansi.Strip(strings.Join(p.Render(tallCtx, 96), "\n"))
	if !strings.Contains(foldedPlain, "› "+folded.vendor) {
		t.Fatalf("expected folded provider header with › chevron after ←:\n%s", foldedPlain)
	}
	if strings.Contains(foldedPlain, "Ctrl+R refresh · Ctrl+E edit") && strings.Contains(foldedPlain, "Connected provider —") {
		t.Fatalf("provider header still repeats Ctrl shortcuts in multiple places:\n%s", foldedPlain)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	unfoldedPlain := ansi.Strip(strings.Join(p.Render(tallCtx, 96), "\n"))
	if !strings.Contains(unfoldedPlain, "▾ "+folded.vendor) {
		t.Fatalf("expected unfolded provider header with ▾ chevron after →:\n%s", unfoldedPlain)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	spaceFolded := ansi.Strip(strings.Join(p.Render(tallCtx, 96), "\n"))
	if !strings.Contains(spaceFolded, "› "+folded.vendor) {
		t.Fatalf("expected Space to fold provider header:\n%s", spaceFolded)
	}
	// Typing search auto-expands folded provider models.
	for _, r := range "gpt-5" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	searchPlain := ansi.Strip(strings.Join(p.Render(tallCtx, 96), "\n"))
	if !strings.Contains(searchPlain, "GPT-5") {
		t.Fatalf("search did not surface models inside folded provider:\n%s", searchPlain)
	}

	// Auto tab: clean unchecked rows (no effort wall), search (including disconnected entries + Backspace + Esc clear),
	// narrow single-column fallback (w < 80), and short Selected pane overflow ("↓ N more") without clipping.
	p.SetAutoConfig(AutoPoolConfig{
		Entries: []setting.AutoModelEntry{
			{Model: "openai:subscription/gpt-5"},
			{Model: "google:vertex/removed-model"},
			{Model: "google:vertex/gemini-2.5-flash"},
			{Model: "google:vertex/gemini-4-neon"},
		},
		Slots: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotHook:           {Model: "openai:subscription/gpt-5"},
			setting.SlotAutopilot:      {Model: "openai:subscription/gpt-5", Strict: true},
			setting.SlotAutopilotJudge: {Model: "openai:api_key/gpt-5"},
			setting.SlotReflect:        {Model: setting.AutoRouteName},
			setting.SlotReflectRecall:  {Model: "inherit"},
		},
	})
	p.switchToTab(modelTabAuto)
	wideAuto := ansi.Strip(strings.Join(p.Render(tallCtx, 120), "\n"))
	// Unchecked Direct API GPT-5 row must NOT render effort chips ("low high").
	for _, line := range strings.Split(wideAuto, "\n") {
		if strings.Contains(line, "[ ]") && strings.Contains(line, "GPT-5") && strings.Contains(line, "low") {
			t.Fatalf("unchecked Auto model row unexpectedly rendered effort chips:\n%s", line)
		}
	}
	// Enter Pooling editor on the right pane, then search for a disconnected entry.
	for p.autoConfigRows[p.autoConfigSelected].kind != autoConfigAddModels {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	for _, r := range "removed" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	discAuto := ansi.Strip(strings.Join(p.Render(tallCtx, 120), "\n"))
	if !strings.Contains(discAuto, "removed-model") || !strings.Contains(discAuto, "Esc clear") || strings.Contains(discAuto, "Space/Enter") {
		t.Fatalf("Auto search for disconnected entry or hints mismatch:\n%s", discAuto)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	if string(p.autoQuery) != "remove" {
		t.Fatalf("Auto Backspace left query=%q, want remove", string(p.autoQuery))
	}
	for _, r := range "zzz" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	emptyAuto := ansi.Strip(strings.Join(p.Render(tallCtx, 120), "\n"))
	if !strings.Contains(emptyAuto, "No models match the filter.") {
		t.Fatalf("expected empty Auto filter message:\n%s", emptyAuto)
	}
	// switchToAutoTab with a focusRef clears stale autoQuery so the target entry is focused.
	p.switchToAutoTab("openai:subscription/gpt-5")
	if len(p.autoQuery) != 0 {
		t.Fatalf("switchToAutoTab(focusRef) did not clear stale autoQuery: %q", string(p.autoQuery))
	}
	// Esc clears autoQuery without calling OnCancel.
	cancelled = false
	for _, r := range "gpt" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if len(p.autoQuery) != 0 || cancelled {
		t.Fatalf("Esc in Auto search: query=%q cancelled=%v, want empty & false", string(p.autoQuery), cancelled)
	}

	narrowCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 70, Height: 24}}
	narrowAuto := ansi.Strip(strings.Join(p.Render(narrowCtx, 70), "\n"))
	if strings.Contains(narrowAuto, "│  Selected") || !strings.Contains(narrowAuto, "Auto Pool") {
		t.Fatalf("expected single-column fallback below split width:\n%s", narrowAuto)
	}
	tightSplitCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 18}}
	tightSplit := ansi.Strip(strings.Join(p.Render(tightSplitCtx, 96), "\n"))
	if !strings.Contains(tightSplit, "↑ more above") {
		t.Fatalf("expected tight split Auto pane with scroll overflow indicator:\n%s", tightSplit)
	}

	// Roles tab: narrow fallback (w < 88) restores footer desc; wide split embeds live picker with strict indicator and parent override.
	p.switchToTab(modelTabSlots)
	narrowRoles := ansi.Strip(strings.Join(p.Render(narrowCtx, 70), "\n"))
	if strings.Contains(narrowRoles, "  │  ") || strings.Contains(narrowRoles, "Inherit from Main") || !strings.Contains(narrowRoles, "spawned subagents") {
		t.Fatalf("expected narrow Roles single-column fallback with footer description:\n%s", narrowRoles)
	}
	for p.slotRows[p.slotSelected].meta.slot != setting.SlotAutopilotJudge {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	planDetail := ansi.Strip(strings.Join(p.Render(tallCtx, 96), "\n"))
	if !strings.Contains(planDetail, "· strict") || !strings.Contains(planDetail, "Inherit from Autopilot") {
		t.Fatalf("expected child of strict parent to show strict badge and parent choice in Roles right picker:\n%s", planDetail)
	}
	for p.slotRows[p.slotSelected].meta.slot != setting.SlotReflectRecall {
		p.HandleKey(term.KeyEvent{Code: term.KeyUp})
	}
	recallDetail := ansi.Strip(strings.Join(p.Render(tallCtx, 110), "\n"))
	if !strings.Contains(recallDetail, "override Reflect") || !strings.Contains(recallDetail, "Follow Main session") {
		t.Fatalf("expected explicit inherit child to display 'override Reflect' in Roles right picker:\n%s", recallDetail)
	}
	// Right arrow on non-effort role focuses the inline right picker directly without leaving the 2-pane layout,
	// Left arrow returns focus when query is empty (and is a no-op while typing), Space commits when query is empty
	// (or appends space while typing), Tab exits right picker and switches top tabs, and narrow mode keeps the top search bar.
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if !p.slotPicker.active {
		t.Fatal("expected → on non-effort role to focus right picker pane")
	}
	tcTallCtx := tui.RenderContext{Theme: theme.DefaultDark().WithProfile(theme.ProfileTrueColor), Viewport: tallCtx.Viewport}
	activeSplitRaw := strings.Join(p.Render(tcTallCtx, 96), "\n")
	activeSplit := ansi.Strip(activeSplitRaw)
	if !strings.Contains(activeSplit, "  │  ") || !strings.Contains(activeSplit, "Reflect · Recall  ") || !strings.Contains(activeSplit, "Type to filter models for Recall...") || strings.Contains(activeSplit, "Assign Reflect") {
		t.Fatalf("expected 2-pane split to keep steady role title with unified top search bar:\n%s", activeSplit)
	}
	if strings.Count(activeSplit, "▎") != 1 || !strings.Contains(activeSplit, "│   ○    Recall") {
		t.Fatalf("expected single ▎ focus bar on active right pane and col-0 │ pin on left role:\n%s", activeSplit)
	}
	// Pinned left role keeps SurfaceBg shading when focus moves to the right pane.
	var pinnedLeftRaw string
	for _, line := range strings.Split(activeSplitRaw, "\n") {
		if strings.Contains(ansi.Strip(line), "│   ○    Recall") {
			if idx := strings.Index(line, "Recall"); idx >= 0 {
				if divIdx := strings.Index(line[idx:], "│"); divIdx >= 0 {
					pinnedLeftRaw = line[:idx+divIdx]
				}
			}
			break
		}
	}
	if !strings.Contains(pinnedLeftRaw, "\x1b[48;") {
		t.Fatalf("expected pinned left role pane to keep SurfaceBg shading when right pane is focused: %q", pinnedLeftRaw)
	}
	// Narrow single-column active picker shows top search bar and keeps ▎ flush at col 0.
	narrowActive := ansi.Strip(strings.Join(p.Render(narrowCtx, 70), "\n"))
	if !strings.Contains(narrowActive, "Type to filter models for") || strings.Contains(narrowActive, "│    ▎") {
		t.Fatalf("expected narrow active slotPicker to show top search bar with flush ▎ focus bar:\n%s", narrowActive)
	}
	// Typing into active slotPicker: Space appends to query and ← does not exit.
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'g'})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	p.HandleKey(term.KeyEvent{Code: term.KeyLeft})
	if !p.slotPicker.active || string(p.slotPicker.query) != "g " {
		t.Fatalf("active slotPicker while typing: active=%v query=%q, want (true, \"g \")", p.slotPicker.active, string(p.slotPicker.query))
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	p.HandleKey(term.KeyEvent{Code: term.KeyLeft})
	if p.slotPicker.active {
		t.Fatal("expected ← with empty filter to return focus to left Roles list")
	}
	// Re-enter right picker and commit with Space when query is empty.
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	if p.slotPicker.active {
		t.Fatal("expected Space with empty filter to commit and return to left Roles list")
	}
	// Tab while right picker is active exits right picker and switches top tab cleanly.
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	p.HandleKey(term.KeyEvent{Code: term.KeyTab})
	if p.slotPicker.active || p.activeTab != modelTabModels {
		t.Fatalf("Tab inside active slotPicker: active=%v tab=%d, want (false, Models)", p.slotPicker.active, p.activeTab)
	}
	p.switchToTab(modelTabSlots)

	// Resetting an optional role (Hook) keeps the row visible for the overlay session so focus does not jump.
	for p.slotRows[p.slotSelected].meta.slot != setting.SlotHook {
		p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	if p.slotRows[p.slotSelected].meta.slot != setting.SlotHook {
		t.Fatalf("resetting Hook unexpectedly jumped focus to %q", p.slotRows[p.slotSelected].meta.slot)
	}

	// Unconnected multi-auth providers keep all their auth methods grouped together (Available first within
	// provider) in both unfiltered and filtered views.
	mp := NewModelPicker(nil, []ProviderEntry{
		{
			ID:   "openai",
			Name: "OpenAI",
			AuthMethods: []AuthMethodEntry{
				{ProviderID: "openai", AuthMethod: llm.AuthSubscription, DisplayName: "ChatGPT Subscription", Status: llm.StatusNotConfigured, InteractiveLogin: true},
				{ProviderID: "openai", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusAvailable, EnvVars: []string{"OPENAI_API_KEY"}},
			},
		},
		{
			ID:   "anthropic",
			Name: "Anthropic",
			AuthMethods: []AuthMethodEntry{
				{ProviderID: "anthropic", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusAvailable, EnvVars: []string{"ANTHROPIC_API_KEY"}},
			},
		},
	}, ModelPickerCallbacks{})
	mp.SetFocused(true)
	unfilteredPlain := ansi.Strip(strings.Join(mp.Render(tallCtx, 110), "\n"))
	apiIdx := strings.Index(unfilteredPlain, "OpenAI · Direct API")
	subIdx := strings.Index(unfilteredPlain, "OpenAI · ChatGPT Subscription")
	anthIdx := strings.Index(unfilteredPlain, "Anthropic")
	if apiIdx < 0 || subIdx < 0 || anthIdx < 0 || !(apiIdx < subIdx && subIdx < anthIdx) {
		t.Fatalf("expected OpenAI Direct API (Available) followed immediately by OpenAI ChatGPT Subscription ahead of Anthropic:\n%s", unfilteredPlain)
	}
	for _, r := range "gpt" {
		mp.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	gptPlain := ansi.Strip(strings.Join(mp.Render(tallCtx, 110), "\n"))
	if !strings.Contains(gptPlain, "OpenAI · Direct API") || !strings.Contains(gptPlain, "OpenAI · ChatGPT Subscription") {
		t.Fatalf("searching 'gpt' should surface all OpenAI auth methods together:\n%s", gptPlain)
	}

	// CardBodyHeightFor clamps maxHeightPct=96 against viewportHeight-2 so tall overlays never clip ╰ on short screens.
	mp.SetMaxHeightPct(96)
	short25 := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 25}}
	rendered25 := mp.Render(short25, 96)
	if len(rendered25) > short25.Viewport.Height-2 {
		t.Fatalf("rendered height %d exceeds viewportHeight-2 (%d)", len(rendered25), short25.Viewport.Height-2)
	}
	if !strings.HasPrefix(ansi.Strip(rendered25[len(rendered25)-1]), "╰") {
		t.Fatalf("bottom border clipped at maxHeightPct=96, Height=25:\n%s", ansi.Strip(strings.Join(rendered25, "\n")))
	}
}

func TestRenderSurfaceRowOverflowAndCardHints(t *testing.T) {
	th := theme.DefaultDark().WithProfile(theme.ProfileTrueColor)

	// Exact span boundary overflow: span 0 fills innerW, span 1 follows -> must emit single "…" and exact width.
	exactBoundary := renderSurfaceRow(th, 8,
		surfaceSpan{text: "12345678", style: th.Style().Fg(th.Text)},
		surfaceSpan{text: "  extra", style: th.Style().Fg(th.Muted)},
	)
	plainExact := ansi.Strip(exactBoundary)
	if ansi.Width(plainExact) != 8 || plainExact != "1234567…" {
		t.Fatalf("exact boundary overflow = %q (w=%d), want %q (w=8)", plainExact, ansi.Width(plainExact), "1234567…")
	}

	// Wide CJK char at boundary: must not emit double "……" or leak subsequent span.
	for _, width := range []int{4, 5} {
		cjkRow := renderSurfaceRow(th, width,
			surfaceSpan{text: "ab中", style: th.Style().Fg(th.Text)},
			surfaceSpan{text: "cd", style: th.Style().Fg(th.Focus)},
		)
		plainCJK := ansi.Strip(cjkRow)
		if ansi.Width(plainCJK) != width || strings.Count(plainCJK, "…") != 1 || strings.Contains(plainCJK, "c") {
			t.Fatalf("wide CJK overflow (w=%d) = %q (got w=%d), want exact width with single … and no leaked span", width, plainCJK, ansi.Width(plainCJK))
		}
	}

	// Width 1 and 0 edges.
	if got := ansi.Strip(renderSurfaceRow(th, 1, surfaceSpan{text: "hello", style: th.Style()})); got != "…" {
		t.Fatalf("innerW=1 overflow = %q, want %q", got, "…")
	}
	if got := renderSurfaceRow(th, 0, surfaceSpan{text: "hello", style: th.Style()}); got != "" {
		t.Fatalf("innerW=0 = %q, want empty", got)
	}

	// Card hints: bold key caps, muted verbs, clean truncation.
	styledHints := renderCardHints(th, "Space fold · Enter refresh · Tab · Esc", 100)
	if ansi.Strip(styledHints) != "Space fold · Enter refresh · Tab · Esc" {
		t.Fatalf("renderCardHints strip mismatch: %q", ansi.Strip(styledHints))
	}
	if !strings.Contains(styledHints, "\x1b[") {
		t.Fatalf("expected ANSI styling in renderCardHints output: %q", styledHints)
	}
	clippedHints := ansi.Strip(renderCardHints(th, "Space fold · Enter refresh · Tab · Esc", 20))
	if ansi.Width(clippedHints) > 20 || !strings.HasSuffix(clippedHints, "…") {
		t.Fatalf("clippedHints = %q (w=%d), want <= 20 ending with …", clippedHints, ansi.Width(clippedHints))
	}

	// Footer hints: provider header uses Space fold + Enter refresh; models show ←/→ thinking only when supported.
	p := NewModelPicker([]ModelChoice{
		{ProviderID: "google", AuthMethod: string(llm.AuthAPIKey), ModelID: "gemini-4-neon", Display: "Gemini 4 Neon", Effort: "low", Efforts: []string{"low", "high"}, Current: true},
		{ProviderID: "google", AuthMethod: string(llm.AuthAPIKey), ModelID: "gemini-2.5-flash", Display: "Gemini 2.5 Flash"},
	}, []ProviderEntry{
		{
			ID:   "google",
			Name: "Google",
			AuthMethods: []AuthMethodEntry{
				{ProviderID: "google", AuthMethod: llm.AuthAPIKey, DisplayName: "Direct API", Status: llm.StatusConnected, EnvVars: []string{"GEMINI_API_KEY"}},
			},
		},
	}, ModelPickerCallbacks{})
	p.SetFocused(true)
	for p.rows[p.selected].kind != rowKindProviderHeader {
		p.HandleKey(term.KeyEvent{Code: term.KeyUp})
	}
	provHints := p.footerHints()
	if !strings.Contains(provHints, "Space fold") || !strings.Contains(provHints, "Enter refresh") || strings.Contains(provHints, "←/→/Space") || strings.Contains(provHints, "Enter/Ctrl+R") {
		t.Fatalf("unexpected provider footer hints: %q", provHints)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if got := p.footerHints(); got != "Enter select · ←/→ thinking · Tab · Esc" {
		t.Fatalf("reasoning model footer hints = %q", got)
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if got := p.footerHints(); got != "Enter select · Tab · Esc" {
		t.Fatalf("non-reasoning model footer hints = %q", got)
	}
}

func TestModelPickerImageSlotSelection(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 116, Height: 30}}
	var savedSlot setting.ModelSlot
	var savedCfg setting.ModelConfig

	p := NewModelPicker(nil, nil, ModelPickerCallbacks{
		OnUpdateModelSlot: func(slot setting.ModelSlot, cfg setting.ModelConfig) {
			savedSlot = slot
			savedCfg = cfg
		},
	})
	p.SetAutoConfig(AutoPoolConfig{
		ImageModels: []llm.ImageModelEntry{
			{
				Ref:                "google:api_key/gemini-2.5-flash-image",
				Provider:           "google:api_key",
				ModelID:            "gemini-2.5-flash-image",
				Name:               "Gemini 2.5 Flash Image",
				SupportsReferences: true,
			},
			{
				Ref:                "openai:api_key/gpt-image-1",
				Provider:           "openai:api_key",
				ModelID:            "gpt-image-1",
				Name:               "GPT Image 1",
				SupportsReferences: true,
			},
		},
	})

	// Switch to Roles tab and move selection to the Image slot.
	p.switchToSlotsTab()
	found := false
	for i, r := range p.slotRows {
		if r.kind == slotRowSlot && r.meta.slot == setting.SlotImage {
			p.slotSelected = i
			found = true
			break
		}
	}
	if !found {
		t.Fatal("Image slot missing from Roles tab")
	}

	// Open picker for Image slot and confirm curated image models render cleanly.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !p.slotPicker.active {
		t.Fatal("expected Image slot picker to open")
	}
	rendered := ansi.Strip(strings.Join(p.Render(ctx, 116), "\n"))
	for _, want := range []string{"auto · Gemini 2.5 Flash", "Auto (best available)", "Gemini 2.5 Flash Image", "GPT Image 1", "gen+edit"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("Image slot picker missing %q:\n%s", want, rendered)
		}
	}

	// Move to the first concrete image model and select it.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if savedSlot != setting.SlotImage || savedCfg.Model != "google:api_key/gemini-2.5-flash-image" {
		t.Fatalf("saved slot=%q cfg=%+v, want image / google:api_key/gemini-2.5-flash-image", savedSlot, savedCfg)
	}

	// Footer hints omit "a auto" on Image slot, and 's' does not toggle Strict.
	if hints := p.slotsFooterHints(); strings.Contains(hints, "a auto") {
		t.Fatalf("Image slot footer hints should omit 'a auto': %q", hints)
	}
	savedCfg = setting.ModelConfig{}
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's'})
	if savedCfg.Strict {
		t.Fatal("Image slot should ignore Strict toggle")
	}

	// Explicit "auto" in models.image displays DefaultImageModel rather than chat pool empty.
	p.SetAutoConfig(AutoPoolConfig{
		Slots:             map[setting.ModelSlot]setting.ModelConfig{setting.SlotImage: {Model: "auto"}},
		DefaultImageModel: "GPT Image 1",
		ImageModels: []llm.ImageModelEntry{
			{Ref: "google:api_key/gemini-2.5-flash-image", Provider: "google:api_key", ModelID: "gemini-2.5-flash-image", Name: "Gemini 2.5 Flash Image"},
			{Ref: "openai:api_key/gpt-image-1", Provider: "openai:api_key", ModelID: "gpt-image-1", Name: "GPT Image 1"},
		},
	})
	autoRendered := ansi.Strip(strings.Join(p.Render(ctx, 116), "\n"))
	if !strings.Contains(autoRendered, "auto · GPT Image 1") || strings.Contains(autoRendered, "pool empty") {
		t.Fatalf("Image slot with model='auto' rendered unexpectedly:\n%s", autoRendered)
	}
}

func TestAutoSwitchRuleEditorScrollUnchangedAndGuards(t *testing.T) {
	var saved []string
	var toggled int
	p := NewModelPicker(nil, nil, ModelPickerCallbacks{
		OnActivateAuto:          func() { toggled++ },
		OnDeactivateAuto:        func() { toggled++ },
		OnUpdateAutoInstruction: func(inst string) { saved = append(saved, inst) },
	})
	p.SetAutoConfig(AutoPoolConfig{
		AutoInstruction: llm.DefaultAutoRoutingInstruction,
	})
	p.switchToAutoTab("")

	// KeyRight on Use Auto row must not toggle Auto.
	p.HandleKey(term.KeyEvent{Code: term.KeyRight})
	if toggled != 0 {
		t.Fatalf("KeyRight on Use Auto toggled %d times, want 0", toggled)
	}

	// Move to Switch rule row and enter edit mode.
	for i, r := range p.autoConfigRows {
		if r.kind == autoConfigInstruction {
			p.autoConfigSelected = i
			break
		}
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !p.autoInstEditing {
		t.Fatal("expected Switch rule editor to open")
	}

	// On a short terminal viewport, the cursor at the end of the default rule must stay visible.
	shortCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 22}}
	rendered := ansi.Strip(strings.Join(p.Render(shortCtx, 96), "\n"))
	if !strings.Contains(rendered, "▏") {
		t.Fatalf("cursor clipped off-screen in short terminal:\n%s", rendered)
	}

	// Mouse wheel must not move selection out of Switch rule while editing.
	selBefore := p.autoConfigSelected
	p.HandleMouse(term.MouseEvent{Type: term.MouseWheel, WheelDelta: -1})
	if p.autoConfigSelected != selBefore || !p.autoInstEditing {
		t.Fatalf("mouse bypassed edit mode: sel=%d (was %d) editing=%v", p.autoConfigSelected, selBefore, p.autoInstEditing)
	}

	// Pressing Enter without changes must not persist built-in default to settings.json.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if p.autoInstEditing {
		t.Fatal("Enter should exit edit mode")
	}
	if len(saved) != 0 {
		t.Fatalf("unchanged Enter leaked default instruction to settings.json: %v", saved)
	}

	// Pressing Enter without changes on an existing custom rule must also be a no-op.
	p.SetAutoConfig(AutoPoolConfig{
		AutoInstruction:       "Keep quick Q&A on Fast.",
		AutoInstructionCustom: "Keep quick Q&A on Fast.",
		AutoInstructionSource: "settings.json",
	})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !p.autoInstEditing {
		t.Fatal("expected Switch rule editor to open for custom rule")
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if p.autoInstEditing {
		t.Fatal("Enter should exit edit mode for custom rule")
	}
	if len(saved) != 0 {
		t.Fatalf("unchanged Enter on custom rule triggered redundant save: %v", saved)
	}
}

func TestModelPickerCustomProviderFormFieldMaskingAndOptionalKey(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 96, Height: 30}}

	var connectedProvider string
	var connectedAuth llm.AuthMethod
	var connectedSecrets map[string]string
	p := NewModelPicker(nil, []ProviderEntry{
		{
			ID:   string(llm.CustomProvider),
			Name: "Custom",
			AuthMethods: []AuthMethodEntry{
				{
					ProviderID:      string(llm.CustomProvider),
					AuthMethod:      llm.AuthAPIKey,
					DisplayName:     "OpenAI-Compatible",
					Status:          llm.StatusNotConfigured,
					EnvVars:         []string{llm.CustomBaseURLEnvVar},
					OptionalEnvVars: []string{llm.CustomAPIKeyEnvVar},
					Hint:            "OpenAI-compatible endpoint. API key is optional.",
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

	// Enter opens the inline form for Custom.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !p.credForm.active {
		t.Fatal("expected custom credential form to open")
	}

	// Submitting empty base URL reports required error instead of calling OnConnect.
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if connectedProvider != "" {
		t.Fatalf("unexpected OnConnect with empty base URL: %+v", connectedSecrets)
	}
	errPlain := ansi.Strip(strings.Join(p.Render(ctx, 92), "\n"))
	if !strings.Contains(errPlain, llm.CustomBaseURLEnvVar+" is required") || !strings.Contains(errPlain, "(optional · blank for none)") {
		t.Fatalf("expected required error and optional placeholder:\n%s", errPlain)
	}

	// Invalid base URL fails inline without closing the form or discarding pasted API key.
	for _, r := range "localhost:8000/v1" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyTab})
	for _, r := range "sk-keep" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !p.credForm.active || connectedProvider != "" {
		t.Fatalf("expected inline validation error to keep form open, active=%v connected=%q", p.credForm.active, connectedProvider)
	}
	badURLPlain := ansi.Strip(strings.Join(p.Render(ctx, 92), "\n"))
	if !strings.Contains(badURLPlain, "invalid base URL") || !strings.Contains(badURLPlain, "•••••••") {
		t.Fatalf("expected inline URL error while keeping API key:\n%s", badURLPlain)
	}

	// Clear invalid URL and enter valid base URL; verify it renders unmasked (plain text).
	for range len("localhost:8000/v1") {
		p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	}
	for _, r := range "http://localhost:8000/v1" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	urlPlain := ansi.Strip(strings.Join(p.Render(ctx, 92), "\n"))
	if !strings.Contains(urlPlain, "http://localhost:8000/v1") {
		t.Fatalf("expected base URL to render unmasked:\n%s", urlPlain)
	}
	if !strings.Contains(urlPlain, "Type or paste value · Tab next field") {
		t.Fatalf("expected value hint on URL field:\n%s", urlPlain)
	}

	// Tab to optional API key and verify key input is masked and hint switches to key.
	p.HandleKey(term.KeyEvent{Code: term.KeyTab})
	for range len("sk-keep") {
		p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	}
	for _, r := range "sk-secret" {
		p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: r})
	}
	keyPlain := ansi.Strip(strings.Join(p.Render(ctx, 92), "\n"))
	if strings.Contains(keyPlain, "sk-secret") || !strings.Contains(keyPlain, "•••••••••") {
		t.Fatalf("expected API key to be masked:\n%s", keyPlain)
	}
	if !strings.Contains(keyPlain, "Type or paste key · Tab next field") {
		t.Fatalf("expected key hint on API key field:\n%s", keyPlain)
	}

	// Clear optional API key and submit with base URL alone.
	for range len("sk-secret") {
		p.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	}
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if connectedProvider != string(llm.CustomProvider) || connectedAuth != llm.AuthAPIKey {
		t.Fatalf("OnConnect = (%q, %q), want (custom, api_key)", connectedProvider, connectedAuth)
	}
	if connectedSecrets[llm.CustomBaseURLEnvVar] != "http://localhost:8000/v1" || connectedSecrets[llm.CustomAPIKeyEnvVar] != "" {
		t.Fatalf("connectedSecrets = %+v, want base URL only", connectedSecrets)
	}
}
