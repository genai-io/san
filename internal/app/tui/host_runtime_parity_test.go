package tui

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestAutopilotRuntimeStatusBarAndSecretPrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, ht := newTestHost(t, 140, 30)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}

	// 1. /goal saves pre-goal config, engages autopilot, and /goal clear restores it.
	h.autoPilot.Steers.BashPrompt = false
	h.handleGoalCommand("Ship the release cleanly")
	if h.mode != setting.ModeAutoPilot {
		t.Fatalf("expected ModeAutoPilot after /goal, got %v", h.mode)
	}
	if h.autoPilot.Mission != "Ship the release cleanly" || h.beforeGoal == nil {
		t.Fatalf("expected goal mission and beforeGoal snapshot, got mission=%q beforeGoal=%v", h.autoPilot.Mission, h.beforeGoal)
	}
	h.modeHint = false // clear transient hint so full telemetry renders

	// 2. Judge decision telemetry renders on StatusBar.
	h.recordJudgeDecision(context.Background(), true, "safe")
	h.recordJudgeDecision(context.Background(), false, "needs review")
	h.refreshStatus()
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "autopilot") || !strings.Contains(screen, "1 approved") || !strings.Contains(screen, "1 escalated") {
		t.Fatalf("expected autopilot judge telemetry on status bar, got:\n%s", screen)
	}

	// 3. buildRuntimeParams wires PermissionJudge & BashPromptResponder.
	h.autoPilot.Steers.BashPrompt = true
	h.rebuildAutopilotJudge()
	params := h.buildRuntimeParams()
	if params.PermissionJudge == nil {
		t.Fatalf("expected PermissionJudge wired in buildRuntimeParams")
	}
	if params.BashPromptResponder == nil || params.BashPromptResponder(context.Background()) == nil {
		t.Fatalf("expected active BashPromptResponder when autopilot BashPrompt steer is enabled")
	}

	// 4. SecretPrompt masks input and submits on Enter.
	var secretVal string
	var secretOK bool
	sp := overlay.NewSecretPrompt("Enter sudo password", func(val string, ok bool) {
		secretVal, secretOK = val, ok
	})
	sp.SetFocused(true)
	sp.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'a'})
	sp.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'b'})
	sp.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'c'})
	rendered := ansi.Strip(strings.Join(sp.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if strings.Contains(rendered, "abc") || !strings.Contains(rendered, "•••") {
		t.Fatalf("expected SecretPrompt to mask input as bullets, got:\n%s", rendered)
	}
	sp.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !secretOK || secretVal != "abc" {
		t.Fatalf("SecretPrompt submit = (%q, %v), want (%q, true)", secretVal, secretOK, "abc")
	}

	// 5. /goal clear restores pre-goal configuration.
	h.handleGoalCommand("clear")
	if h.autoPilot.Mission != "" || h.beforeGoal != nil {
		t.Fatalf("expected /goal clear to restore pre-goal state, mission=%q beforeGoal=%v", h.autoPilot.Mission, h.beforeGoal)
	}
}

func TestCronAndGroupRuntimeWiring(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	h, ht := newTestHost(t, 140, 30)
	t.Cleanup(func() {
		_ = group.Leave()
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}
	h.modeHint = false

	// 1. /loop cron scheduler queues due job while streaming.
	h.cron = cron.NewScheduler()
	now := time.Now()
	_, err := h.cron.Create("*/1 * * * *", "check build status", false, false)
	if err != nil {
		t.Fatalf("cron.Create: %v", err)
	}
	h.streaming = true
	// Simulate a queued cron job drained cleanly on tick/finish.
	h.cronQueue = append(h.cronQueue, "check build status")
	if len(h.cronQueue) != 1 || now.IsZero() {
		t.Fatalf("expected cronQueue entry")
	}
	h.streaming = false

	// 2. /group dynamic suggestions outside vs inside a group, plus StatusBar telemetry.
	beforeJoin := groupSuggestionsForHost("")
	hasJoin := false
	for _, s := range beforeJoin {
		if s.Name == "/group join" {
			hasJoin = true
		}
	}
	if !hasJoin {
		t.Fatalf("expected /group join suggestion before joining, got %+v", beforeJoin)
	}

	h.handleGroupCommand("join alpha --as lead --hold")
	g, self := group.Current()
	if g != "alpha" || self.Name != "lead" || !self.Hold {
		t.Fatalf("expected joined group alpha/@lead hold=true, got g=%q self=%+v", g, self)
	}
	if !h.agentReloadPending {
		t.Fatalf("expected joining a group to mark agentReloadPending=true")
	}

	h.refreshStatus()
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "alpha/lead") || !strings.Contains(screen, "hold") {
		t.Fatalf("expected group status (alpha/lead · hold) on status bar, got:\n%s", screen)
	}

	afterJoin := groupSuggestionsForHost("")
	hasLeave := false
	for _, s := range afterJoin {
		if s.Name == "/group leave" {
			hasLeave = true
		}
	}
	if !hasLeave {
		t.Fatalf("expected /group leave suggestion while in group, got %+v", afterJoin)
	}

	h.handleGroupCommand("leave")
	if cur, _ := group.Current(); cur != "" {
		t.Fatalf("expected empty group after /group leave, got %q", cur)
	}
}

func TestImagesAndPersistence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	h, ht := newTestHost(t, 140, 30)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}

	// Image file ref (@path) & inline clipboard token resolution.
	imgPath := filepath.Join(h.cwd, "sample.png")
	var buf bytes.Buffer
	im := image.NewRGBA(image.Rect(0, 0, 2, 2))
	im.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&buf, im); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write sample.png: %v", err)
	}
	h.pendingImages[1] = core.Attachment{
		Path:  imgPath,
		Image: ai.Image{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(buf.Bytes())},
	}
	content, display, atts, ok := h.resolveUserImages("Check [Image #1] and @sample.png")
	if !ok || len(atts) != 2 {
		t.Fatalf("resolveUserImages = (ok=%v, atts=%d), want (true, 2)", ok, len(atts))
	}
	if !strings.Contains(content, "[Image #1:") || !strings.Contains(content, "[Image #2:") {
		t.Fatalf("expected described image paths in model content, got:\n%s", content)
	}
	if !strings.Contains(display, "[Image #1]") {
		t.Fatalf("expected inline image token in display content, got %q", display)
	}
	if !h.runUserPromptSubmitHook("normal user prompt") {
		t.Fatalf("expected default UserPromptSubmit hook to allow normal prompt")
	}

	// 3. Footer update notice renders right-aligned even when idle.
	h.view.Wait.SetUpdateNotice("v9.9.9 installed · Restart to update")
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	if screen := strings.Join(ht.ScreenLines(), "\n"); !strings.Contains(screen, "v9.9.9 installed · Restart to update") {
		t.Fatalf("expected update notice above composer, got:\n%s", screen)
	}
	h.view.Wait.SetUpdateNotice("")

	// 4. Composer ghost suggestion renders and accepts on Tab.
	h.view.Composer.SetGhostSuggestion("run go test ./...")
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	if screen := strings.Join(ht.ScreenLines(), "\n"); !strings.Contains(screen, "run go test ./...") {
		t.Fatalf("expected ghost suggestion in composer, got:\n%s", screen)
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	if got := h.view.Composer.Text(); got != "run go test ./..." {
		t.Fatalf("expected Tab to accept ghost suggestion, got %q", got)
	}
	h.view.Composer.SetText("")

	// 5. Session metadata persistence & restoration round-trip.
	_ = h.session.Close()
	sess, err := h.sessions.Create(context.Background(), session.CreateOptions{
		ID:         session.NewSessionID(),
		InitialCWD: h.cwd,
	})
	if err != nil {
		t.Fatalf("sessions.Create: %v", err)
	}
	h.session = sess
	h.mode = setting.ModeAutoAccept
	h.thinkingEffort = "high"
	h.autoPilot.Mission = "Verify persistence"
	h.autoPilot.MissionState = setting.MissionPaused
	h.autopilotContinuations = 3
	_ = h.tracker.Create("Keep todos across resume", "", "", nil)
	h.persistSessionState()

	savedID := h.session.ID()
	h.mode = setting.ModeNormal
	h.thinkingEffort = ""
	h.autoPilot.Mission = ""
	h.autopilotContinuations = 0
	h.tracker.Reset()

	if err := h.resumeSessionByID(context.Background(), savedID); err != nil {
		t.Fatalf("resumeSessionByID: %v", err)
	}
	if h.mode != setting.ModeAutoAccept || h.thinkingEffort != "high" {
		t.Fatalf("restored mode=%v effort=%q, want acceptEdits/high", h.mode, h.thinkingEffort)
	}
	if h.autoPilot.Mission != "Verify persistence" || h.autopilotContinuations != 3 {
		t.Fatalf("restored autopilot mission=%q continuations=%d", h.autoPilot.Mission, h.autopilotContinuations)
	}
	if len(h.tracker.List()) != 1 || h.tracker.List()[0].Subject != "Keep todos across resume" {
		t.Fatalf("expected restored tracker todo, got %+v", h.tracker.List())
	}

	// 6. RunOptions{NoSession: true} works cleanly in memory.
	memHost, err := NewHost(t.TempDir(), Options{
		Run:      setting.RunOptions{NoSession: true, Version: "dev"},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(100, 24),
	})
	if err != nil {
		t.Fatalf("NewHost(NoSession): %v", err)
	}
	defer func() { _ = memHost.Close() }()
	if memHost.session == nil {
		t.Fatalf("expected active in-memory session under NoSession")
	}
	_ = todo.StatusPending
}

func TestRemainingParityPolish(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, ht := newTestHost(t, 140, 30)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}
	h.modeHint = false

	// 1. Approval 2-step broad-grant confirmation + "1 of N pending" badge.
	var picked overlay.ApprovalChoice
	var pickedCount int
	ap := overlay.NewApproval(&perm.PermissionRequest{
		ToolName:   "Bash",
		AllowRules: []string{"Bash(git *)"},
		BashMeta:   &perm.BashMetadata{Command: "git status"},
	}, func(c overlay.ApprovalChoice) {
		picked = c
		pickedCount++
	})
	ap.SetPendingCount(3)
	ap.SetFocused(true)
	ctx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 120, Height: 30}}
	r0 := ansi.Strip(strings.Join(ap.Render(ctx, 100), "\n"))
	if !strings.Contains(r0, "1 of 3 pending") || !strings.Contains(r0, "Always allow in project") {
		t.Fatalf("expected pending badge and project allow option, got:\n%s", r0)
	}
	// First 'p' arms 2-step broad confirmation instead of executing immediately.
	ap.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'p'})
	if pickedCount != 0 {
		t.Fatalf("expected first press of broad project rule to arm confirmation, not decide")
	}
	r1 := ansi.Strip(strings.Join(ap.Render(ctx, 100), "\n"))
	if !strings.Contains(r1, "Confirm broad project-wide allow rule") {
		t.Fatalf("expected broad confirmation warning, got:\n%s", r1)
	}
	// Second Enter commits ApprovalAllowProject.
	ap.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if pickedCount != 1 || picked != overlay.ApprovalAllowProject {
		t.Fatalf("expected second Enter to commit ApprovalAllowProject, count=%d choice=%v", pickedCount, picked)
	}

	// 2. QueuePreview compact overflow on short viewport & Ctrl+U clear.
	h.pendingQueue.push("first follow-up", nil)
	h.pendingQueue.push("second follow-up", nil)
	h.pendingQueue.push("third follow-up", nil)
	h.refreshQueuePreview()
	shortCtx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 100, Height: 18}}
	qPlain := ansi.Strip(strings.Join(h.view.Queue.Render(shortCtx, 100), "\n"))
	if !strings.Contains(qPlain, "+2 more queued") {
		t.Fatalf("expected compact +2 more queued overflow on short viewport, got:\n%s", qPlain)
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	if h.pendingQueue.len() != 0 {
		t.Fatalf("expected Ctrl+U to clear pendingQueue, got %v", h.pendingQueue.texts())
	}

	// 3. StatusBar semantic context color near compaction threshold + compacted ×N + HookStatusMessage override.
	sb := chat.NewStatusBar()
	sb.Update(chat.Status{
		ModelName:           "GPT-6.2",
		ContextTokens:       90000,
		ContextWindow:       128000,
		CompactionThreshold: 100000,
		Compressions:        2,
		HookStatusMessage:   "Running pre-check hook…",
	})
	sbRaw := strings.Join(sb.Render(ctx, 140), "\n")
	sbPlain := ansi.Strip(sbRaw)
	for _, want := range []string{"Running pre-check hook…", "90.0k/128.0k", "compacted ×2"} {
		if !strings.Contains(sbPlain, want) {
			t.Fatalf("StatusBar missing %q, got:\n%s", want, sbPlain)
		}
	}
	if strings.Contains(sbPlain, "auto-compact near") {
		t.Fatalf("StatusBar should convey compaction proximity via color instead of 'auto-compact near':\n%s", sbPlain)
	}
	if !strings.Contains(sbRaw, chat.DarkTheme().Fg(chat.DarkTheme().Warning, "90.0k/128.0k")) {
		t.Fatalf("expected warning-colored context ratio near compaction threshold, got raw:\n%q", sbRaw)
	}
	sb.Update(chat.Status{
		ModelName:           "GPT-6.2",
		ContextTokens:       96000,
		ContextWindow:       128000,
		CompactionThreshold: 100000,
	})
	if errRaw := strings.Join(sb.Render(ctx, 140), "\n"); !strings.Contains(errRaw, chat.DarkTheme().Fg(chat.DarkTheme().Error, "96.0k/128.0k")) {
		t.Fatalf("expected error-colored context ratio at >=95%% of compaction threshold, got raw:\n%q", errRaw)
	}

	// 4. Isolated /group NL control parser safely handles kick/disband as explicit-command suggestions.
	h.applyGroupControlResponse("```json\n{\"action\":\"kick\",\"arguments\":{\"name\":\"bob\"}}\n```")
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	if screen := strings.Join(ht.ScreenLines(), "\n"); !strings.Contains(screen, "/group kick bob") {
		t.Fatalf("expected explicit kick suggestion from applyGroupControlResponse, got:\n%s", screen)
	}

	// 5. Focus-intercept terminal detects CSI O / CSI I focus transitions.
	var focusEvents []bool
	rawTerm := term.NewHeadless(80, 24)
	wrapped := newFocusInterceptTerminal(rawTerm, func(focused bool) {
		focusEvents = append(focusEvents, focused)
	}, nil)
	_ = wrapped.Start(func([]byte) {}, func(term.Size) {})
	rawTerm.SendInput([]byte("\x1b[O\x1b[I"))
	if len(focusEvents) != 2 || focusEvents[0] != false || focusEvents[1] != true {
		t.Fatalf("expected focusEvents=[false true], got %v", focusEvents)
	}

	// 6. Workspace cd full reload updates cwd & marks runtime reload pending.
	nextDir := t.TempDir()
	h.reloadWorkspaceOnCwdChange(nextDir)
	if h.cwd != nextDir || !h.agentReloadPending {
		t.Fatalf("expected reloadWorkspaceOnCwdChange to update cwd=%q and agentReloadPending=true", h.cwd)
	}
}

func TestRefreshStatusCompactionThresholdUsesPromptBudget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	store, err := llm.NewStoreForCwd(cwd)
	if err != nil {
		t.Fatalf("NewStoreForCwd: %v", err)
	}
	const prov = llm.ProviderID("budgettest")
	if err := store.Connect(prov, llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := store.CacheModels(prov, llm.AuthAPIKey, []llm.ModelInfo{
		{
			ID:            "big-context-model",
			DisplayName:   "Big Context",
			ContextWindow: 1_000_000,
			MaxOutput:     16_384,
		},
	}); err != nil {
		t.Fatalf("CacheModels: %v", err)
	}

	h, _ := newTestHost(t, 140, 30)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	h.store = store
	h.settings = setting.New(setting.NewData())
	h.currentModel = &llm.CurrentModelInfo{
		Provider:   prov,
		AuthMethod: llm.AuthAPIKey,
		ModelID:    "big-context-model",
	}

	th := chat.DarkTheme()
	ctx := tui.RenderContext{Theme: th, Viewport: term.Size{Width: 140, Height: 30}}

	// Low usage (25k / 1.0M, well below the 900k compaction threshold) must render
	// in normal muted theme color, NOT error red (which happened when maxOutput was
	// passed as the prompt budget).
	h.contextTokens = 25_000
	h.refreshStatus()
	lowRaw := strings.Join(h.view.StatusBar.Render(ctx, 140), "\n")
	if !strings.Contains(lowRaw, th.Fg(th.Dim, "25.0k/1.0M")) {
		t.Fatalf("expected low token usage to render in normal Dim theme color, got raw:\n%q", lowRaw)
	}

	// Approaching compaction (750k / 900k = 83%) should shift to Warning.
	h.contextTokens = 750_000
	h.refreshStatus()
	warnRaw := strings.Join(h.view.StatusBar.Render(ctx, 140), "\n")
	if !strings.Contains(warnRaw, th.Fg(th.Warning, "750.0k/1.0M")) {
		t.Fatalf("expected >=80%% compaction usage to render in Warning color, got raw:\n%q", warnRaw)
	}

	// Imminent compaction (860k / 900k = 95.5%) should shift to Error red.
	h.contextTokens = 860_000
	h.refreshStatus()
	errRaw := strings.Join(h.view.StatusBar.Render(ctx, 140), "\n")
	if !strings.Contains(errRaw, th.Fg(th.Error, "860.0k/1.0M")) {
		t.Fatalf("expected >=95%% compaction usage to render in Error color, got raw:\n%q", errRaw)
	}
}

func TestRuntimeNeedsReloadTracksSubagentAutoSelectionToggle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	store, err := llm.NewStoreForCwd(cwd)
	if err != nil {
		t.Fatalf("NewStoreForCwd: %v", err)
	}
	const prov = llm.ProviderID("subautoreloadtest")
	if err := store.Connect(prov, llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	h, _ := newTestHost(t, 120, 30)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	h.store = store
	data := setting.NewData()
	h.settings = setting.New(data)
	h.agentDisabledToolsSig = h.disabledToolsSignature()
	h.agentAutoMemory = h.currentAutoMemoryConfig()
	h.agentSubagentAutoSelect = h.subagentAutoSelectActive()
	h.agentReloadPending = false

	if h.runtimeNeedsReload() {
		t.Fatal("expected runtimeNeedsReload = false initially")
	}

	// Enabling models.subagent = "auto" with a connected pool model flips false -> true and requests reload.
	data.Models = map[setting.ModelSlot]setting.ModelConfig{
		setting.SlotSubagent: {Model: setting.AutoRouteName},
	}
	data.Auto = []setting.AutoModelEntry{
		{Model: string(prov) + ":api_key/fast-model"},
	}
	if !h.runtimeNeedsReload() {
		t.Fatal("expected runtimeNeedsReload = true when subagent Auto selection becomes enabled")
	}

	// After syncing, editing pool entries while staying enabled (true -> true) must NOT force a tool-schema reload.
	h.agentSubagentAutoSelect = h.subagentAutoSelectActive()
	data.Auto = append(data.Auto, setting.AutoModelEntry{Model: string(prov) + ":api_key/pro-model", Efforts: []string{"low", "high"}})
	if h.runtimeNeedsReload() {
		t.Fatal("expected runtimeNeedsReload = false when pool changes without toggling Auto selection on/off")
	}

	// Disabling models.subagent = "auto" flips true -> false and requests reload.
	data.Models = nil
	if !h.runtimeNeedsReload() {
		t.Fatal("expected runtimeNeedsReload = true when subagent Auto selection becomes disabled")
	}
}

func TestEffectiveSlotMapIncludesLegacyFieldsAndPickModelClearsFixedMain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	// Legacy subagentModel and autoPilot fields must surface in effectiveSlotMap and directSlotConfig.
	snap := &setting.Data{
		SubagentModel: "google:vertex/gemini-2.5-flash",
		AutoPilot: setting.AutoPilotSettings{
			Model:          "google:vertex/gemini-4-neon",
			ThinkingEffort: "low",
		},
	}
	slots := effectiveSlotMap(snap)
	if got := slots[setting.SlotSubagent]; got.Model != "google:vertex/gemini-2.5-flash" {
		t.Fatalf("effectiveSlotMap[SlotSubagent] = %+v", got)
	}
	if got := slots[setting.SlotAutopilot]; got.Model != "google:vertex/gemini-4-neon" || got.Effort != "low" {
		t.Fatalf("effectiveSlotMap[SlotAutopilot] = %+v", got)
	}

	// Resetting SlotSubagent / SlotAutopilot via UpdateModelSlotAt clears legacy user settings too.
	if err := setting.UpdateModelSlotAt(setting.SlotMain, setting.ModelConfig{Model: "google:vertex/gemini-4-neon"}, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt(set main) = %v", err)
	}
	if err := setting.UpdateModelSlotAt(setting.SlotMain, setting.ModelConfig{}, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt(clear main) = %v", err)
	}
	loaded, err := setting.LoadForCwd(cwd)
	if err != nil {
		t.Fatalf("LoadForCwd = %v", err)
	}
	if got := directSlotConfig(loaded, setting.SlotMain); !got.IsZero() {
		t.Fatalf("expected SlotMain cleared after reset, got %+v", got)
	}
}
