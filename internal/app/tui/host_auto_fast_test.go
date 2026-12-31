package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/filecache"
	"github.com/genai-io/san/internal/infra/git"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

type stubFastBackend struct {
	idleFn func(context.Context, auto.IdleRequest, auto.StreamCallbacks) (auto.Decision, error)
	busyFn func(context.Context, auto.BusyRequest, auto.StreamCallbacks) (auto.Decision, error)
}

func (s *stubFastBackend) DecideIdle(ctx context.Context, req auto.IdleRequest, cb auto.StreamCallbacks) (auto.Decision, error) {
	if s.idleFn != nil {
		return s.idleFn(ctx, req, cb)
	}
	return auto.Decision{Action: auto.ActionDelegate}, nil
}

func (s *stubFastBackend) DecideBusy(ctx context.Context, req auto.BusyRequest, cb auto.StreamCallbacks) (auto.Decision, error) {
	if s.busyFn != nil {
		return s.busyFn(ctx, req, cb)
	}
	return auto.Decision{Action: auto.ActionSteer}, nil
}

type fastStubProvider struct{}

func (fastStubProvider) Name() string { return "fasttest" }
func (fastStubProvider) Client(modelID string, _ map[string]string) (*ai.Client, error) {
	return nil, errors.New("not used")
}
func (fastStubProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }

func newFastTestHost(t *testing.T, backend auto.Backend) *Host {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	pid := llm.ProviderID("fasttest")
	llm.RegisterProviderDisplay(pid, llm.ProviderDisplay{Name: "FastTest", Order: 999})
	llm.Register(llm.Meta{
		Provider:    pid,
		AuthMethod:  llm.AuthAPIKey,
		DisplayName: "FastTest",
	}, func(context.Context) (llm.Provider, error) {
		return fastStubProvider{}, nil
	})
	t.Cleanup(func() { llm.Unregister(pid, llm.AuthAPIKey) })
	data := setting.NewData()
	data.Models = map[setting.ModelSlot]setting.ModelConfig{
		setting.SlotFast: {Model: "fasttest:api_key/fast-1", Effort: "low"},
	}

	store, err := llm.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Connect(llm.ProviderID("fasttest"), llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	h := &Host{
		view:        newView(nil, chat.ComposerOptions{}),
		settings:    setting.New(data),
		store:       store,
		runtime:     &runtime.Runtime{},
		reminders:   reminder.NewQueue(),
		activeRoute: setting.AutoRouteName,
		provider:    fastStubProvider{},
		currentModel: &llm.CurrentModelInfo{
			Provider:   llm.ProviderID("fasttest"),
			AuthMethod: llm.AuthAPIKey,
			ModelID:    "main-1",
		},
		autoFast: autoFastState{
			backendFactory: func(llm.ResolvedModel) auto.Backend { return backend },
		},
	}
	return h
}

func TestHostIdleFastReplyAndAntiAmnesiaBridge(t *testing.T) {
	backend := &stubFastBackend{
		idleFn: func(_ context.Context, req auto.IdleRequest, cb auto.StreamCallbacks) (auto.Decision, error) {
			if cb.OnDirective != nil {
				cb.OnDirective(auto.ActionReply, 0, "")
			}
			if cb.OnDelta != nil {
				cb.OnDelta("Go 1.21 introduced sync.OnceFunc.")
			}
			return auto.Decision{
				Action: auto.ActionReply,
				Text:   "Go 1.21 introduced sync.OnceFunc.",
			}, nil
		},
	}
	h := newFastTestHost(t, backend)

	delegated := false
	handled := h.tryIdleFast("What Go version added sync.OnceFunc?", "What Go version added sync.OnceFunc?", nil, func(*llm.ResolvedModel) {
		delegated = true
	})
	if !handled {
		t.Fatal("expected Auto fast model to handle idle question")
	}
	if delegated {
		t.Fatal("expected REPLY not to delegate to System 2")
	}
	if h.streaming {
		t.Fatal("host should return to idle after fast REPLY")
	}
	hasUser, hasAssistant := false, false
	for _, child := range h.view.Document.Children() {
		if _, ok := child.(*chat.UserMessage); ok {
			hasUser = true
		}
		if _, ok := child.(*chat.AssistantMessage); ok {
			hasAssistant = true
		}
	}
	if !hasUser || !hasAssistant {
		t.Fatalf("expected native UserMessage + AssistantMessage turn in document (user=%v assistant=%v)", hasUser, hasAssistant)
	}
	if len(h.autoFast.exchanges) != 1 {
		t.Fatalf("autoFast.exchanges = %d, want 1", len(h.autoFast.exchanges))
	}

	h.attachFastReminder()
	if len(h.autoFast.exchanges) != 0 {
		t.Fatalf("autoFast.exchanges should drain after attachFastReminder")
	}
	msg := h.reminders.PrepareInput(ai.UserMessage("now update a.go"))
	if !strings.Contains(msg.Content.Text(), "sync.OnceFunc") || !strings.Contains(msg.Content.Text(), "<system-reminder>") {
		t.Fatalf("expected fast reminder attached to next turn, got:\n%s", msg.Content.Text())
	}
}

func TestHostIdleFastDelegateAndFallback(t *testing.T) {
	backend := &stubFastBackend{
		idleFn: func(_ context.Context, _ auto.IdleRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
			return auto.Decision{Action: auto.ActionDelegate, Reason: "needs code"}, nil
		},
	}
	h := newFastTestHost(t, backend)

	delegated := false
	handled := h.tryIdleFast("Why does this function return nil?", "Why does this function return nil?", nil, func(*llm.ResolvedModel) {
		delegated = true
	})
	if !handled || !delegated {
		t.Fatalf("handled=%v delegated=%v, want both true", handled, delegated)
	}
}

func TestHostIdleFastUnifiedAutoPoolDelegate(t *testing.T) {
	var sawPoolCount int
	backend := &stubFastBackend{
		idleFn: func(_ context.Context, req auto.IdleRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
			if req.AutoPlan != nil {
				sawPoolCount = len(req.AutoPlan.Candidates)
			}
			return auto.Decision{
				Action: auto.ActionDelegate,
				Choice: 2,
				Reason: "complex-task",
			}, nil
		},
	}
	h := newFastTestHost(t, backend)
	snap := h.settings.Snapshot()
	snap.Auto = []setting.AutoModelEntry{
		{Model: "fasttest:api_key/fast-1"},
		{Model: "fasttest:api_key/pro-1"},
	}
	h.settings = setting.New(snap)
	h.activeRoute = setting.AutoRouteName
	_ = h.store.Connect(llm.ProviderID("fasttest"), llm.AuthAPIKey)

	var gotResolved *llm.ResolvedModel
	handled := h.tryIdleFast("Explain how the whole scheduler works in this repo", "Explain how the whole scheduler works in this repo", nil, func(pre *llm.ResolvedModel) {
		gotResolved = pre
	})
	if !handled {
		t.Fatal("expected Auto fast model to handle idle question")
	}
	if sawPoolCount != 2 {
		t.Fatalf("AutoPlan candidates = %d, want 2", sawPoolCount)
	}
	if gotResolved == nil || gotResolved.ModelID != "pro-1" {
		t.Fatalf("preRouted = %+v, want pro-1 (candidate #2)", gotResolved)
	}
}

func TestHostAutoFastActiveOnlyInAutoMode(t *testing.T) {
	h := newFastTestHost(t, &stubFastBackend{})
	h.activeRoute = ""
	if h.autoFastEnabled() {
		t.Fatal("pinned model should not run Auto System 1")
	}
	h.activeRoute = setting.AutoRouteName
	if !h.autoFastEnabled() {
		t.Fatal("Auto mode should activate System 1")
	}
}

func TestHostIdleFastInterruptCleansUpPendingTurn(t *testing.T) {
	var h *Host
	backend := &stubFastBackend{
		idleFn: func(ctx context.Context, _ auto.IdleRequest, cb auto.StreamCallbacks) (auto.Decision, error) {
			if cb.OnDirective != nil {
				cb.OnDirective(auto.ActionReply, 0, "")
			}
			if cb.OnDelta != nil {
				cb.OnDelta("partial answer")
			}
			h.Interrupt()
			return auto.Decision{Action: auto.ActionDelegate, Fallback: true}, context.Canceled
		},
	}
	h = newFastTestHost(t, backend)

	delegated := false
	if !h.tryIdleFast("What Go version added sync.OnceFunc?", "What Go version added sync.OnceFunc?", nil, func(*llm.ResolvedModel) {
		delegated = true
	}) {
		t.Fatal("expected tryIdleFast to claim idle question")
	}
	if delegated {
		t.Fatal("interrupted fast turn must not delegate")
	}
	for _, child := range h.view.Document.Children() {
		switch child.(type) {
		case *chat.UserMessage, *chat.AssistantMessage, *chat.SideNote:
			t.Fatal("expected interrupted fast turn nodes to be removed from document")
		}
	}
}

func TestHostIdleFastErrorInAutoModePreRoutesFallback(t *testing.T) {
	backend := &stubFastBackend{
		idleFn: func(_ context.Context, _ auto.IdleRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
			return auto.Decision{Action: auto.ActionDelegate, Fallback: true}, errors.New("timeout")
		},
	}
	h := newFastTestHost(t, backend)
	snap := h.settings.Snapshot()
	snap.Auto = []setting.AutoModelEntry{
		{Model: "fasttest:api_key/fast-1"},
		{Model: "fasttest:api_key/pro-1"},
	}
	h.settings = setting.New(snap)
	h.activeRoute = setting.AutoRouteName

	var gotResolved *llm.ResolvedModel
	if !h.tryIdleFast("Explain how the scheduler works", "Explain how the scheduler works", nil, func(pre *llm.ResolvedModel) {
		gotResolved = pre
	}) {
		t.Fatal("expected tryIdleFast to claim idle question")
	}
	if gotResolved == nil || gotResolved.ModelID != "fast-1" {
		t.Fatalf("preRouted on error = %+v, want fast-1 fallback without second router call", gotResolved)
	}
}

func TestHostBusyFastReplySteerAndFallback(t *testing.T) {
	t.Run("busy reply does not enqueue", func(t *testing.T) {
		backend := &stubFastBackend{
			busyFn: func(_ context.Context, _ auto.BusyRequest, cb auto.StreamCallbacks) (auto.Decision, error) {
				if cb.OnDirective != nil {
					cb.OnDirective(auto.ActionReply, 0, "")
				}
				return auto.Decision{Action: auto.ActionReply, Text: "Currently editing router_auto.go."}, nil
			},
		}
		h := newFastTestHost(t, backend)
		h.streaming = true
		if !h.handleBusyFast("which file are you editing?") {
			t.Fatal("expected busy fast model to handle input")
		}
		if !h.pendingQueue.empty() {
			t.Fatal("busy REPLY must not enqueue prompt")
		}
		hasUser, hasAssistant := false, false
		for _, child := range h.view.Document.Children() {
			if _, ok := child.(*chat.UserMessage); ok {
				hasUser = true
			}
			if _, ok := child.(*chat.AssistantMessage); ok {
				hasAssistant = true
			}
		}
		if !hasUser || !hasAssistant {
			t.Fatalf("expected native UserMessage + AssistantMessage for busy fast reply (user=%v assistant=%v)", hasUser, hasAssistant)
		}
	})

	t.Run("busy steer queues prompt", func(t *testing.T) {
		backend := &stubFastBackend{
			busyFn: func(_ context.Context, _ auto.BusyRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
				return auto.Decision{Action: auto.ActionSteer}, nil
			},
		}
		h := newFastTestHost(t, backend)
		h.streaming = true
		if !h.handleBusyFast("also add unit tests") {
			t.Fatal("expected busy fast model to handle input")
		}
		if got, ok := h.pendingQueue.peek(); !ok || got != "also add unit tests" {
			t.Fatalf("pendingQueue = (%q, %v), want queued prompt", got, ok)
		}
	})

	t.Run("busy error fails safe to queue", func(t *testing.T) {
		backend := &stubFastBackend{
			busyFn: func(_ context.Context, _ auto.BusyRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
				return auto.Decision{Action: auto.ActionSteer, Fallback: true}, errors.New("timeout")
			},
		}
		h := newFastTestHost(t, backend)
		h.streaming = true
		if !h.handleBusyFast("keep going") {
			t.Fatal("expected busy fast model to handle input")
		}
		if got, ok := h.pendingQueue.peek(); !ok || got != "keep going" {
			t.Fatalf("pendingQueue = (%q, %v), want fail-safe queued prompt", got, ok)
		}
	})

	t.Run("busy fast skipped while routing or with pending images", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		h.streaming = true
		h.routing = true
		if h.handleBusyFast("second message") {
			t.Fatal("expected busy fast to skip while routing is active")
		}
		h.routing = false
		h.pendingImages = map[int]core.Attachment{1: {}}
		if h.handleBusyFast("look at [Image #1]") {
			t.Fatal("expected busy fast to skip prompts referencing pending images")
		}
		if len(h.pendingImages) != 1 {
			t.Fatalf("pendingImages should remain intact, got %d", len(h.pendingImages))
		}
	})

	t.Run("busy interrupt prepends queue and skips double fast triage", func(t *testing.T) {
		var idleInputs []string
		backend := &stubFastBackend{
			idleFn: func(_ context.Context, req auto.IdleRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
				idleInputs = append(idleInputs, req.Input)
				return auto.Decision{Action: auto.ActionDelegate}, nil
			},
			busyFn: func(_ context.Context, _ auto.BusyRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
				return auto.Decision{Action: auto.ActionInterrupt}, nil
			},
		}
		h := newFastTestHost(t, backend)
		h.runtime = nil
		h.streaming = true
		h.pendingQueue.push("earlier follow-up", nil)
		if !h.handleBusyFast("stop, switch to approach B") {
			t.Fatal("expected busy fast to handle input")
		}
		if len(h.pendingQueue.items) != 2 ||
			h.pendingQueue.items[0].text != "stop, switch to approach B" ||
			!h.pendingQueue.items[0].skipIdleFast ||
			h.pendingQueue.items[1].text != "earlier follow-up" ||
			h.pendingQueue.items[1].skipIdleFast {
			t.Fatalf("pendingQueue.items = %+v, want interrupt prompt first with skipIdleFast=true", h.pendingQueue.items)
		}
		h.streaming = false
		h.activeRoute = setting.AutoRouteName
		if !h.drainPendingQueue() {
			t.Fatal("expected drainPendingQueue to dispatch interrupted prompt")
		}
		for _, in := range idleInputs {
			if in == "stop, switch to approach B" {
				t.Fatalf("interrupted prompt unexpectedly re-entered idle fast triage: %v", idleInputs)
			}
		}
		found := false
		for _, child := range h.view.Document.Children() {
			if _, ok := child.(*chat.Annotation); ok {
				found = true
				break
			}
		}
		if !found {
			t.Fatal("expected interrupt annotation in document")
		}
	})
}

func TestDeskModelIsolationAndFastSupport(t *testing.T) {
	h := newFastTestHost(t, &stubFastBackend{})
	h.runOpts.DeskMode = setting.DeskModeHost

	if !h.autoFastEnabled() {
		t.Fatal("Auto System 1 should be enabled inside san desk when Auto is active")
	}
	if h.activeProfile().commandDisabled("voice") {
		t.Fatal("/voice must not be disabled in deskRuntimeProfile")
	}
	if h.activeMainSlot() != setting.SlotDesk {
		t.Fatalf("activeMainSlot() = %q, want %q", h.activeMainSlot(), setting.SlotDesk)
	}

	if err := h.store.SetCurrentModel("project-main-model", llm.ProviderID("fasttest"), llm.AuthAPIKey); err != nil {
		t.Fatalf("SetCurrentModel: %v", err)
	}
	if err := setting.UpdateModelSlotAt(setting.SlotMain, setting.ModelConfig{Model: "fasttest:api_key/project-main-model"}, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt SlotMain: %v", err)
	}

	if err := h.switchModelErr(overlay.ModelChoice{
		ProviderID: "fasttest",
		AuthMethod: string(llm.AuthAPIKey),
		ModelID:    "desk-fast-model",
		Effort:     "low",
	}); err != nil {
		t.Fatalf("switchModelErr in Desk: %v", err)
	}
	if got := h.store.CurrentModel(); got == nil || got.ModelID != "project-main-model" {
		t.Fatalf("Desk switch overwrote store.CurrentModel: %+v", got)
	}
	if got := setting.UserModelSlot(setting.SlotMain); got.Model != "fasttest:api_key/project-main-model" {
		t.Fatalf("Desk switch overwrote SlotMain: %+v", got)
	}
	if got := setting.UserModelSlot(setting.SlotDesk); got.Model != "fasttest:api_key/desk-fast-model" || got.Effort != "low" {
		t.Fatalf("SlotDesk = %+v, want desk-fast-model (low)", got)
	}

	if err := setting.UpdateModelSlotAt(setting.SlotFast, setting.ModelConfig{Model: "fasttest:api_key/user-fast-model"}, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt SlotFast: %v", err)
	}
	projDir := t.TempDir()
	projSanDir := filepath.Join(projDir, ".san")
	if err := os.MkdirAll(projSanDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	projSettings := `{"models":{"desk":{"model":"fasttest:api_key/project-hijack-desk"},"main":{"model":"fasttest:api_key/project-hijack-main"},"fast":{"model":"fasttest:api_key/project-hijack-fast"}}}`
	if err := os.WriteFile(filepath.Join(projSanDir, "settings.json"), []byte(projSettings), 0o644); err != nil {
		t.Fatalf("WriteFile settings.json: %v", err)
	}
	projProviders := `{"current_model":{"provider":"fasttest","auth_method":"api_key","model_id":"project-hijack-provider"}}`
	if err := os.WriteFile(filepath.Join(projSanDir, "providers.json"), []byte(projProviders), 0o644); err != nil {
		t.Fatalf("WriteFile providers.json: %v", err)
	}
	t.Chdir(projDir)

	reloaded, err := setting.LoadForCwd(projDir)
	if err != nil {
		t.Fatalf("setting.LoadForCwd: %v", err)
	}
	projStore, err := llm.NewStore()
	if err != nil {
		t.Fatalf("NewStore in projDir: %v", err)
	}
	h2 := &Host{
		cwd:       projDir,
		view:      newView(nil, chat.ComposerOptions{}),
		settings:  setting.New(reloaded),
		store:     projStore,
		reminders: reminder.NewQueue(),
		runOpts:   setting.RunOptions{DeskMode: setting.DeskModeHost},
	}
	h2.resolveInitialModel(projStore)
	if h2.currentModel == nil || h2.currentModel.ModelID != "desk-fast-model" {
		t.Fatalf("Desk resolveInitialModel = %+v, want desk-fast-model (ignoring project overlays)", h2.currentModel)
	}
	if fastTarget, ok := h2.resolveFastTarget(); !ok || fastTarget.ModelID != "user-fast-model" {
		t.Fatalf("Desk resolveFastTarget = (%+v, %v), want user-fast-model", fastTarget, ok)
	}
}

func TestHostFastRouteBadgeOnlyOnModelSwitch(t *testing.T) {
	backend := &stubFastBackend{
		idleFn: func(_ context.Context, req auto.IdleRequest, cb auto.StreamCallbacks) (auto.Decision, error) {
			if cb.OnDirective != nil {
				cb.OnDirective(auto.ActionReply, 0, "")
			}
			return auto.Decision{Action: auto.ActionReply, Text: "Quick answer."}, nil
		},
	}
	h := newFastTestHost(t, backend)
	ctx := tui.RenderContext{Theme: chat.DarkTheme()}

	if !h.tryIdleFast("hello", "hello", nil, func(*llm.ResolvedModel) {}) {
		t.Fatal("turn 1 should use Auto fast model")
	}
	if !h.tryIdleFast("what can you do?", "what can you do?", nil, func(*llm.ResolvedModel) {}) {
		t.Fatal("turn 2 should use Auto fast model")
	}

	var userMsgs []*chat.UserMessage
	for _, child := range h.view.Document.Children() {
		if um, ok := child.(*chat.UserMessage); ok {
			userMsgs = append(userMsgs, um)
		}
	}
	if len(userMsgs) != 2 {
		t.Fatalf("userMsgs = %d, want 2", len(userMsgs))
	}
	turn1 := ansi.Strip(strings.Join(userMsgs[0].Render(ctx, 80), "\n"))
	turn2 := ansi.Strip(strings.Join(userMsgs[1].Render(ctx, 80), "\n"))
	if !strings.Contains(turn1, "fast-1") {
		t.Fatalf("turn 1 should display model switch tag, got:\n%s", turn1)
	}
	if strings.Contains(turn2, "fast-1") {
		t.Fatalf("turn 2 should omit repeated tag on same model, got:\n%s", turn2)
	}
}

func TestHostBusyFastOverlapQueuesSafelyAndReplayPreservesModel(t *testing.T) {
	t.Run("overlapping busy fast returns false so caller queues without dropping", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		h.streaming = true
		h.autoFast.busyActive = true
		if h.handleBusyFast("second message") {
			t.Fatal("handleBusyFast should return false when another busy fast triage is already in flight")
		}
	})

	t.Run("tryIdleFast preserves active voice wait indicator", func(t *testing.T) {
		backend := &stubFastBackend{
			idleFn: func(_ context.Context, _ auto.IdleRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
				return auto.Decision{Action: auto.ActionReply, Text: "Done."}, nil
			},
		}
		h := newFastTestHost(t, backend)
		h.autoVoice.phase = voiceTranscribing
		h.startVoiceWait(true)
		if !h.tryIdleFast("hello", "hello", nil, func(*llm.ResolvedModel) {}) {
			t.Fatal("expected tryIdleFast to run")
		}
		if !h.view.Wait.Active() || h.view.Wait.Label() != "Transcribing to input… · Esc cancel" {
			t.Fatalf("tryIdleFast clobbered voice wait: active=%v label=%q", h.view.Wait.Active(), h.view.Wait.Label())
		}
	})

	t.Run("resume replay preserves historical fast model name even after models.fast changes", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		ctx := tui.RenderContext{Theme: chat.DarkTheme()}
		h.appendReplayedChatRowsWithMeta([]core.ChatMessage{
			{
				Role:    core.ChatAnnotation,
				Content: chat.FastAnnotationWithModel("hi", "hello from old flash", "", "Gemini 2.5 Flash", "low"),
			},
		}, true, nil)
		var userMsgs []*chat.UserMessage
		for _, child := range h.view.Document.Children() {
			if um, ok := child.(*chat.UserMessage); ok {
				userMsgs = append(userMsgs, um)
			}
		}
		if len(userMsgs) != 1 {
			t.Fatalf("userMsgs = %d, want 1", len(userMsgs))
		}
		out := ansi.Strip(strings.Join(userMsgs[0].Render(ctx, 80), "\n"))
		if !strings.Contains(out, "Gemini 2.5 Flash") {
			t.Fatalf("replayed fast turn lost historical model attribution, got:\n%s", out)
		}
	})
}

func TestBuildFastSnapshotIncludesRecentFilesAndTodos(t *testing.T) {
	h := newFastTestHost(t, &stubFastBackend{})
	root := t.TempDir()
	h.cwd = root
	h.fileCache = filecache.New()
	h.fileCache.Touch(filepath.Join(root, "internal/auto/audio.go"))
	h.tracker = todo.NewStore()
	h.tracker.Create("Ship single-hop voice", "", "", nil)

	snap := h.buildFastSnapshot(false)
	if len(snap.RecentFiles) != 1 || snap.RecentFiles[0] != filepath.Join("internal", "auto", "audio.go") {
		t.Fatalf("RecentFiles = %v, want relative internal/auto/audio.go", snap.RecentFiles)
	}
	if len(snap.Todos) != 1 || snap.Todos[0].Subject != "Ship single-hop voice" {
		t.Fatalf("Todos = %+v, want todo subject", snap.Todos)
	}
}

func TestBuildFastSnapshotLiveExecutionAndWorkspaceState(t *testing.T) {
	h := newFastTestHost(t, &stubFastBackend{})
	h.hooks = hook.NewEngine(nil, "test-session", "", "")
	h.streaming = true
	h.contextTokens = 42000
	h.currentModel = &llm.CurrentModelInfo{
		Provider: "google",
		ModelID:  "gemini-2.5-pro",
	}
	h.cost = h.cost.Add(llm.Money{Amount: 0.18, Currency: llm.CurrencyUSD})
	h.gitStatus = git.GitStatus{
		Branch:       "feat/auto-live-snapshot",
		Modified:     2,
		Untracked:    1,
		ChangedFiles: []string{"record.go", "host_voice.go"},
	}

	// Simulate active Bash tool start + streaming output tail.
	h.activeTools = map[string]*chat.ToolCall{
		"call-1": chat.NewToolCall("call-1", "Bash", `{"command":"go test ./..."}`, 5, 5),
	}
	h.applyOutboxEvent(sdkagent.ToolStart{
		ID:   "call-1",
		Name: "Bash",
		Args: `{"command":"go test ./..."}`,
	})
	h.applyOutboxEvent(sdkagent.ToolUpdate{
		ID: "call-1",
		Partial: sdkagent.Result{
			Details: toolresult.BashDetails{
				Tail: "ok internal/auto\n\x1b[31mFAIL internal/voice\x1b[0m\nTestRecord failed",
			},
		},
	})

	// Dock an approval prompt.
	approval := overlay.NewApproval(&perm.PermissionRequest{
		ToolName: "Bash",
		BashMeta: &perm.BashMetadata{Command: "git push origin main"},
	}, func(overlay.ApprovalChoice) {})
	h.view.Prompt.Set(approval)

	snap := h.buildFastSnapshot(true)
	if snap.ActiveTool != "Bash" || !strings.Contains(snap.ActiveToolDetail, "go test ./...") {
		t.Fatalf("unexpected active tool snapshot: tool=%q detail=%q", snap.ActiveTool, snap.ActiveToolDetail)
	}
	if !strings.Contains(snap.ActiveToolOutput, "FAIL internal/voice") || strings.Contains(snap.ActiveToolOutput, "\x1b[") {
		t.Fatalf("expected ANSI-free live tool output tail, got %q", snap.ActiveToolOutput)
	}
	if !strings.Contains(snap.BlockedPrompt, "awaiting approval for Bash") || !strings.Contains(snap.BlockedPrompt, "git push origin main") {
		t.Fatalf("unexpected blocked prompt: %q", snap.BlockedPrompt)
	}
	if snap.GitBranch != "feat/auto-live-snapshot" || !strings.Contains(snap.GitSummary, "2 modified, 1 untracked") || !strings.Contains(snap.GitSummary, "record.go") {
		t.Fatalf("unexpected git snapshot: branch=%q summary=%q", snap.GitBranch, snap.GitSummary)
	}
	if snap.ContextTokens != 42000 || snap.SessionCost != "$0.18" {
		t.Fatalf("unexpected usage snapshot: tokens=%d window=%d cost=%q", snap.ContextTokens, snap.ContextWindow, snap.SessionCost)
	}

	// Secret prompt must never leak typed secret bytes.
	secretPrompt := overlay.NewSecretPrompt("API Token:", func(string, bool) {})
	secretPrompt.HandlePaste(term.PasteEvent{Text: "super-secret-value"})
	h.view.Prompt.Set(secretPrompt)
	secretSnap := h.buildFastSnapshot(true)
	if !strings.Contains(secretSnap.BlockedPrompt, "awaiting secret input") || strings.Contains(secretSnap.BlockedPrompt, "super-secret-value") {
		t.Fatalf("secret prompt summary unsafe or missing: %q", secretSnap.BlockedPrompt)
	}

	// Question prompt summary.
	question := overlay.NewQuestion(&tool.QuestionRequest{
		Questions: []tool.Question{{Question: "Deploy to staging?"}},
	}, func(*tool.QuestionResponse) {})
	h.view.Prompt.Set(question)
	if got := h.buildFastSnapshot(true).BlockedPrompt; !strings.Contains(got, "Deploy to staging?") {
		t.Fatalf("unexpected question summary: %q", got)
	}
	h.view.Prompt.Clear()

	// Foreground subagent activity updates liveToolTail.
	h.activeTools["call-2"] = chat.NewToolCall("call-2", "Agent", `{"description":"Review PR"}`, 5, 5)
	h.applyOutboxEvent(sdkagent.ToolStart{
		ID:   "call-2",
		Name: "Agent",
		Args: `{"description":"Review PR"}`,
	})
	h.applyOutboxEvent(sdkagent.ToolUpdate{
		ID: "call-2",
		Partial: sdkagent.Result{
			Details: toolresult.AgentDetails{
				Activity: []string{"Reading voice_panel.go", "Checking hitboxes"},
			},
		},
	})
	if got := h.buildFastSnapshot(true).ActiveToolOutput; !strings.Contains(got, "Checking hitboxes") {
		t.Fatalf("expected foreground subagent activity in ActiveToolOutput, got %q", got)
	}

	// Concurrent tools: finishing call-2 must not wipe call-1's detail or live output.
	h.applyOutboxEvent(sdkagent.ToolEnd{
		ID:     "call-2",
		Name:   "Agent",
		Result: sdkagent.Result{Content: ai.TextContent("ok")},
	})
	afterCall2 := h.buildFastSnapshot(true)
	if afterCall2.ActiveTool != "Bash" || !strings.Contains(afterCall2.ActiveToolDetail, "go test ./...") || !strings.Contains(afterCall2.ActiveToolOutput, "FAIL internal/voice") {
		t.Fatalf("finishing concurrent call-2 lost call-1 state: %+v", afterCall2)
	}

	// Tool error is captured and retained after turn ends, preserved across canceled turns, then cleared after a clean turn.
	h.applyOutboxEvent(sdkagent.ToolEnd{
		ID:     "call-1",
		Name:   "Bash",
		Result: sdkagent.Result{Content: ai.TextContent("exit status 1\nrecord.go:42: undefined: foo")},
		Err:    errors.New("exit status 1"),
	})
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if got := h.buildFastSnapshot(false).LastError; !strings.Contains(got, "Bash:") || !strings.Contains(got, "undefined: foo") {
		t.Fatalf("expected LastError retained after turn with tool failure, got %q", got)
	}

	// A trailing non-streaming finishStreaming (e.g. outbox close) or canceled turn must not clear LastError.
	h.finishStreaming(nil, core.Result{})
	h.streaming = true
	h.finishStreaming(nil, core.Result{StopReason: core.StopCanceled})
	if got := h.buildFastSnapshot(false).LastError; !strings.Contains(got, "undefined: foo") {
		t.Fatalf("expected LastError preserved after canceled/idle finishStreaming, got %q", got)
	}

	// Next clean turn clears stale LastError, RecentError, and adaptive signals.
	h.streaming = true
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if got := h.buildFastSnapshot(false).LastError; got != "" {
		t.Fatalf("expected LastError cleared after clean turn, got %q", got)
	}
	if h.routeState.RecentError || h.routeState.ConsecutiveErrors != 0 || h.routeState.RecentSteer {
		t.Fatalf("expected clean turn to reset error/adaptive signals: recentErr=%v errs=%d steer=%v", h.routeState.RecentError, h.routeState.ConsecutiveErrors, h.routeState.RecentSteer)
	}
}

func TestBusyFastAdaptiveSignalsStatsAndPeers(t *testing.T) {
	action := auto.ActionSteer
	backend := &stubFastBackend{
		busyFn: func(_ context.Context, req auto.BusyRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
			if len(req.Snapshot.Peers) != 1 || req.Snapshot.Peers[0].Name != "backend" {
				t.Fatalf("expected peer summary in busy snapshot, got %+v", req.Snapshot.Peers)
			}
			return auto.Decision{Action: action, Reason: "add test"}, nil
		},
	}
	h := newFastTestHost(t, backend)
	h.hooks = hook.NewEngine(nil, "test-session", "", "")
	h.streaming = true
	h.dsk.cachedPeers = []auto.PeerSummary{
		{Name: "backend", Status: "running", Branch: "feat/api", Detail: "go test ./..."},
	}

	if !h.handleBusyFast("Also add a unit test") {
		t.Fatal("expected handleBusyFast to handle STEER")
	}
	if h.pendingQueue.len() != 1 || !h.routeState.RecentSteer {
		t.Fatalf("expected STEER queued and RecentSteer set: queue=%d steer=%v", h.pendingQueue.len(), h.routeState.RecentSteer)
	}

	// RecentSteer survives the steered turn's clean finishStreaming so the next turn sees it,
	// then resets after a subsequent unsteered clean turn.
	h.pendingQueue = promptQueue{}
	h.streaming = true
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if !h.routeState.RecentSteer {
		t.Fatal("expected RecentSteer to survive the steered turn's finishStreaming")
	}
	h.streaming = true
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if h.routeState.RecentSteer {
		t.Fatal("expected RecentSteer to clear after subsequent clean unsteered turn")
	}

	// INTERRUPT cancels the running turn, preserves RecentSteer for the restarted turn,
	// and ignores late non-context.Canceled ToolEnd arriving after streaming stopped.
	action = auto.ActionInterrupt
	h.streaming = true
	if !h.handleBusyFast("Stop and switch to fix lint") {
		t.Fatal("expected handleBusyFast to handle INTERRUPT")
	}
	if h.streaming || !h.routeState.RecentSteer {
		t.Fatalf("expected INTERRUPT to stop streaming and set RecentSteer: streaming=%v steer=%v", h.streaming, h.routeState.RecentSteer)
	}
	h.applyOutboxEvent(sdkagent.ToolEnd{ID: "late-1", Name: "Bash", Err: errors.New("signal: killed")})
	if h.routeState.RecentError || h.buildFastSnapshot(false).LastError != "" || h.autoFast.hadToolErrorThisTurn {
		t.Fatalf("late post-interrupt ToolEnd must not pollute error state: recentErr=%v lastErr=%q hadToolErr=%v",
			h.routeState.RecentError, h.buildFastSnapshot(false).LastError, h.autoFast.hadToolErrorThisTurn)
	}
	h.finishStreaming(nil, core.Result{StopReason: core.StopCanceled})
	if !h.routeState.RecentSteer {
		t.Fatal("expected RecentSteer preserved after interrupted StopCanceled turn")
	}
	h.pendingQueue = promptQueue{}
	h.streaming = true
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if h.routeState.RecentSteer {
		t.Fatal("expected RecentSteer cleared after restarted clean turn finishes")
	}

	// Turn-level failure must not re-arm hadToolErrorThisTurn for the next clean synthetic turn,
	// and ToolEnd(context.Canceled) must not overwrite LastError.
	h.streaming = true
	h.finishStreaming(errors.New("upstream 502"), core.Result{StopReason: core.StopError})
	if !strings.Contains(h.buildFastSnapshot(false).LastError, "upstream 502") {
		t.Fatalf("expected turn error captured, got %q", h.buildFastSnapshot(false).LastError)
	}
	h.streaming = true
	h.applyOutboxEvent(sdkagent.ToolEnd{ID: "c-cancel", Name: "Bash", Err: context.Canceled})
	if !strings.Contains(h.buildFastSnapshot(false).LastError, "upstream 502") {
		t.Fatalf("context.Canceled clobbered LastError: %q", h.buildFastSnapshot(false).LastError)
	}
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if got := h.buildFastSnapshot(false).LastError; got != "" || h.routeState.RecentError {
		t.Fatalf("clean turn after turn-level error should clear LastError and RecentError, got err=%q recent=%v", got, h.routeState.RecentError)
	}

	// applyTurnRoute tracks delegates / stickyHits / escalations, and reset() clears them.
	h.applyTurnRoute(llm.ResolvedModel{}, 0, llm.ResolvedModel{ModelID: "m1", RouteReason: "router"})
	h.applyTurnRoute(llm.ResolvedModel{ModelID: "m1"}, 1, llm.ResolvedModel{ModelID: "m1", RouteReason: "sticky"})
	h.applyTurnRoute(llm.ResolvedModel{ModelID: "m1"}, 1, llm.ResolvedModel{ModelID: "m1", RouteReason: "escalate:errors"})
	h.autoFast.stats.fastReplies = 2
	if got := h.autoFast.stats.summary(); got != "2 fast · 1 sticky · 1 escalated" {
		t.Fatalf("stats.summary() = %q", got)
	}
	if h.autoFast.stats.delegates != 3 {
		t.Fatalf("expected 3 delegates, got %d", h.autoFast.stats.delegates)
	}
	h.autoFast.reset()
	if got := h.autoFast.stats.summary(); got != "" || h.autoFast.stats.delegates != 0 {
		t.Fatalf("expected reset() to clear routing stats, got %+v", h.autoFast.stats)
	}
}

func TestSummarizePeerMembersAndDeskHostSnapshot(t *testing.T) {
	now := time.Now()
	mkMember := func(m desk.Member, online bool) desk.Member {
		m.Transport = desk.TransportTerminal
		m.Terminal = &desk.TerminalRef{Backend: "rex", PaneID: m.Name}
		m.TerminalAlive = online
		return m
	}
	self := mkMember(desk.Member{Name: "self", SessionID: "s-self", RepoRoot: "/repo"}, true)
	members := []desk.Member{
		self,
		mkMember(desk.Member{Name: "offline", SessionID: "s-off", RepoRoot: "/repo", State: desk.Working}, false),
		mkMember(desk.Member{Name: "other-repo", SessionID: "s-other", RepoRoot: "/other", State: desk.Working}, true),
		mkMember(desk.Member{Name: "alpha-idle", SessionID: "s-a", RepoRoot: "/repo", State: desk.Idle, StateSince: now.Add(-10 * time.Minute)}, true),
		mkMember(desk.Member{Name: "beta-idle", SessionID: "s-b", RepoRoot: "/repo", State: desk.Idle, StateSince: now.Add(-5 * time.Minute)}, true),
		mkMember(desk.Member{Name: "gamma-idle", SessionID: "s-g", RepoRoot: "/repo", State: desk.Idle, StateSince: now.Add(-2 * time.Minute)}, true),
		mkMember(desk.Member{Name: "delta-idle", SessionID: "s-d", RepoRoot: "/repo", State: desk.Idle, StateSince: now.Add(-1 * time.Minute)}, true),
		mkMember(desk.Member{Name: "zeta-work", SessionID: "s-z", RepoRoot: "/repo", State: desk.Working, StatusText: "running tests", Branch: "feat/z", StateSince: now.Add(-3 * time.Minute)}, true),
		mkMember(desk.Member{Name: "omega-appr", SessionID: "s-o", RepoRoot: "/repo", State: desk.Approval, PendingApproval: &desk.PendingApproval{}, LastPrompt: "deploy", StateSince: now.Add(-4 * time.Minute)}, true),
	}

	got := summarizePeerMembers(members, self, true)
	if len(got) != 5 {
		t.Fatalf("expected 5 capped peers, got %d: %+v", len(got), got)
	}
	if got[0].Name != "omega-appr" || got[0].Status != "awaiting approval" || got[0].Detail != "deploy" {
		t.Fatalf("expected awaiting-approval peer first, got %+v", got[0])
	}
	if got[1].Name != "zeta-work" || got[1].Status != string(desk.Working) || got[1].Detail != "running tests" {
		t.Fatalf("expected working peer second, got %+v", got[1])
	}
	for _, p := range got {
		if p.Name == "self" || p.Name == "offline" || p.Name == "other-repo" || p.Name == "alpha-idle" {
			t.Fatalf("unexpected peer in top 5: %+v", got)
		}
	}

	// Disconnect clears cachedPeers when desk.Current() is absent.
	h := newFastTestHost(t, &stubFastBackend{})
	h.dsk.cachedPeers = got
	h.handleDeskWorkerPoll(0, deskWorkerPollResult{})
	if len(h.dsk.cachedPeers) != 0 {
		t.Fatalf("expected cachedPeers cleared on disconnect, got %+v", h.dsk.cachedPeers)
	}

	// Desk Host populates Snapshot.Peers from h.deskMode.members.
	h.runOpts.DeskMode = setting.DeskModeHost
	h.deskMode = &deskHostState{
		members: map[string]desk.Member{
			"api": mkMember(desk.Member{Name: "api", State: desk.Working, StatusText: "go test", Branch: "main"}, true),
		},
	}
	snap := h.buildFastSnapshot(false)
	if len(snap.Peers) != 1 || snap.Peers[0].Name != "api" {
		t.Fatalf("expected Desk Host snapshot peers from deskMode.members, got %+v", snap.Peers)
	}
}
