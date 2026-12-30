package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/blink"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type stubBlinkBackend struct {
	idleFn func(context.Context, blink.IdleRequest, blink.StreamCallbacks) (blink.Decision, error)
	busyFn func(context.Context, blink.BusyRequest, blink.StreamCallbacks) (blink.Decision, error)
}

func (s *stubBlinkBackend) DecideIdle(ctx context.Context, req blink.IdleRequest, cb blink.StreamCallbacks) (blink.Decision, error) {
	if s.idleFn != nil {
		return s.idleFn(ctx, req, cb)
	}
	return blink.Decision{Action: blink.ActionDelegate}, nil
}

func (s *stubBlinkBackend) DecideBusy(ctx context.Context, req blink.BusyRequest, cb blink.StreamCallbacks) (blink.Decision, error) {
	if s.busyFn != nil {
		return s.busyFn(ctx, req, cb)
	}
	return blink.Decision{Action: blink.ActionSteer}, nil
}

type blinkStubProvider struct{}

func (blinkStubProvider) Name() string { return "blinktest" }
func (blinkStubProvider) Client(modelID string, _ map[string]string) (*ai.Client, error) {
	return nil, errors.New("not used")
}
func (blinkStubProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }

func newBlinkTestHost(t *testing.T, backend blink.Backend) *Host {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	pid := llm.ProviderID("blinktest")
	llm.RegisterProviderDisplay(pid, llm.ProviderDisplay{Name: "BlinkTest", Order: 999})
	llm.Register(llm.Meta{
		Provider:    pid,
		AuthMethod:  llm.AuthAPIKey,
		DisplayName: "BlinkTest",
	}, func(context.Context) (llm.Provider, error) {
		return blinkStubProvider{}, nil
	})
	t.Cleanup(func() { llm.Unregister(pid, llm.AuthAPIKey) })
	enabled := true
	data := setting.NewData()
	data.Blink.Enabled = &enabled
	data.Models = map[setting.ModelSlot]setting.ModelConfig{
		setting.SlotBlink: {Model: "blinktest:api_key/fast-1", Effort: "low"},
	}

	store, err := llm.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Connect(llm.ProviderID("blinktest"), llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	h := &Host{
		view:      newView(nil, chat.ComposerOptions{}),
		settings:  setting.New(data),
		store:     store,
		runtime:   &runtime.Runtime{},
		reminders: reminder.NewQueue(),
		provider:  blinkStubProvider{},
		currentModel: &llm.CurrentModelInfo{
			Provider:   llm.ProviderID("blinktest"),
			AuthMethod: llm.AuthAPIKey,
			ModelID:    "main-1",
		},
		blinkBackendFactory: func(llm.ResolvedModel) blink.Backend { return backend },
	}
	return h
}

func TestHostIdleBlinkReplyAndAntiAmnesiaBridge(t *testing.T) {
	backend := &stubBlinkBackend{
		idleFn: func(_ context.Context, req blink.IdleRequest, cb blink.StreamCallbacks) (blink.Decision, error) {
			if cb.OnDirective != nil {
				cb.OnDirective(blink.ActionReply, 0, "")
			}
			if cb.OnDelta != nil {
				cb.OnDelta("Go 1.21 introduced sync.OnceFunc.")
			}
			return blink.Decision{
				Action: blink.ActionReply,
				Text:   "Go 1.21 introduced sync.OnceFunc.",
			}, nil
		},
	}
	h := newBlinkTestHost(t, backend)

	delegated := false
	handled := h.tryIdleBlink("What Go version added sync.OnceFunc?", "What Go version added sync.OnceFunc?", nil, func(*llm.ResolvedModel) {
		delegated = true
	})
	if !handled {
		t.Fatal("expected Blink to handle idle question")
	}
	if delegated {
		t.Fatal("expected REPLY not to delegate to System 2")
	}
	if h.streaming {
		t.Fatal("host should return to idle after Blink REPLY")
	}
	if len(h.activeSideNotes) != 1 {
		t.Fatalf("activeSideNotes = %d, want 1", len(h.activeSideNotes))
	}
	if len(h.blinkExchanges) != 1 {
		t.Fatalf("blinkExchanges = %d, want 1", len(h.blinkExchanges))
	}

	// Next System 2 turn should receive the anti-amnesia reminder and drain the buffer.
	h.attachBlinkReminder()
	if len(h.blinkExchanges) != 0 {
		t.Fatalf("blinkExchanges should drain after attachBlinkReminder")
	}
	msg := h.reminders.PrepareInput(ai.UserMessage("now update a.go"))
	if !strings.Contains(msg.Content.Text(), "sync.OnceFunc") || !strings.Contains(msg.Content.Text(), "<system-reminder>") {
		t.Fatalf("expected blink reminder attached to next turn, got:\n%s", msg.Content.Text())
	}
}

func TestHostIdleBlinkDelegateAndFallback(t *testing.T) {
	backend := &stubBlinkBackend{
		idleFn: func(_ context.Context, _ blink.IdleRequest, _ blink.StreamCallbacks) (blink.Decision, error) {
			return blink.Decision{Action: blink.ActionDelegate, Reason: "needs code"}, nil
		},
	}
	h := newBlinkTestHost(t, backend)

	delegated := false
	handled := h.tryIdleBlink("Why does this function return nil?", "Why does this function return nil?", nil, func(*llm.ResolvedModel) {
		delegated = true
	})
	if !handled || !delegated {
		t.Fatalf("handled=%v delegated=%v, want both true", handled, delegated)
	}
	if len(h.activeSideNotes) != 0 {
		t.Fatalf("DELEGATE should not leave a Blink card behind, got %d", len(h.activeSideNotes))
	}
}

func TestHostIdleBlinkUnifiedAutoPoolDelegate(t *testing.T) {
	var sawPoolCount int
	backend := &stubBlinkBackend{
		idleFn: func(_ context.Context, req blink.IdleRequest, _ blink.StreamCallbacks) (blink.Decision, error) {
			if req.AutoPlan != nil {
				sawPoolCount = len(req.AutoPlan.Candidates)
			}
			return blink.Decision{
				Action: blink.ActionDelegate,
				Choice: 2,
				Reason: "complex-task",
			}, nil
		},
	}
	h := newBlinkTestHost(t, backend)
	// Add two Auto pool candidates and activate Auto route.
	snap := h.settings.Snapshot()
	snap.Auto = []setting.AutoModelEntry{
		{Model: "blinktest:api_key/fast-1"},
		{Model: "blinktest:api_key/pro-1"},
	}
	h.settings = setting.New(snap)
	h.activeRoute = setting.AutoRouteName
	// Mark provider connected in the store so candidateFits accepts both pool entries.
	_ = h.store.Connect(llm.ProviderID("blinktest"), llm.AuthAPIKey)

	var gotResolved *llm.ResolvedModel
	handled := h.tryIdleBlink("Explain how the whole scheduler works in this repo", "Explain how the whole scheduler works in this repo", nil, func(pre *llm.ResolvedModel) {
		gotResolved = pre
	})
	if !handled {
		t.Fatal("expected unified Blink+Auto to handle idle question")
	}
	if sawPoolCount != 2 {
		t.Fatalf("AutoPlan candidates = %d, want 2", sawPoolCount)
	}
	if gotResolved == nil || gotResolved.ModelID != "pro-1" {
		t.Fatalf("preRouted = %+v, want pro-1 (candidate #2)", gotResolved)
	}
}

func TestHostBusyBlinkReplySteerAndFallback(t *testing.T) {
	t.Run("busy reply does not enqueue", func(t *testing.T) {
		backend := &stubBlinkBackend{
			busyFn: func(_ context.Context, _ blink.BusyRequest, cb blink.StreamCallbacks) (blink.Decision, error) {
				if cb.OnDirective != nil {
					cb.OnDirective(blink.ActionReply, 0, "")
				}
				return blink.Decision{Action: blink.ActionReply, Text: "Currently editing router_auto.go."}, nil
			},
		}
		h := newBlinkTestHost(t, backend)
		h.streaming = true
		if !h.handleBusyBlink("which file are you editing?") {
			t.Fatal("expected busy Blink to handle input")
		}
		if !h.pendingQueue.empty() {
			t.Fatal("busy REPLY must not enqueue prompt")
		}
		if len(h.activeSideNotes) != 1 {
			t.Fatalf("expected 1 Blink SideNote, got %d", len(h.activeSideNotes))
		}
	})

	t.Run("busy steer queues prompt", func(t *testing.T) {
		backend := &stubBlinkBackend{
			busyFn: func(_ context.Context, _ blink.BusyRequest, _ blink.StreamCallbacks) (blink.Decision, error) {
				return blink.Decision{Action: blink.ActionSteer}, nil
			},
		}
		h := newBlinkTestHost(t, backend)
		h.streaming = true
		if !h.handleBusyBlink("also add unit tests") {
			t.Fatal("expected busy Blink to handle input")
		}
		if got, ok := h.pendingQueue.peek(); !ok || got != "also add unit tests" {
			t.Fatalf("pendingQueue = (%q, %v), want queued prompt", got, ok)
		}
	})

	t.Run("busy error fails safe to queue", func(t *testing.T) {
		backend := &stubBlinkBackend{
			busyFn: func(_ context.Context, _ blink.BusyRequest, _ blink.StreamCallbacks) (blink.Decision, error) {
				return blink.Decision{Action: blink.ActionSteer, Fallback: true}, errors.New("timeout")
			},
		}
		h := newBlinkTestHost(t, backend)
		h.streaming = true
		if !h.handleBusyBlink("keep going") {
			t.Fatal("expected busy Blink to handle input")
		}
		if got, ok := h.pendingQueue.peek(); !ok || got != "keep going" {
			t.Fatalf("pendingQueue = (%q, %v), want fail-safe queued prompt", got, ok)
		}
	})

	t.Run("busy interrupt cancels routing and skips double blink", func(t *testing.T) {
		idleCalls := 0
		backend := &stubBlinkBackend{
			idleFn: func(_ context.Context, _ blink.IdleRequest, _ blink.StreamCallbacks) (blink.Decision, error) {
				idleCalls++
				return blink.Decision{Action: blink.ActionDelegate}, nil
			},
			busyFn: func(_ context.Context, _ blink.BusyRequest, _ blink.StreamCallbacks) (blink.Decision, error) {
				return blink.Decision{Action: blink.ActionInterrupt}, nil
			},
		}
		h := newBlinkTestHost(t, backend)
		h.activeRoute = setting.AutoRouteName
		h.streaming = true
		h.routing = true
		cancelled := false
		h.routeCancel = func() { cancelled = true }
		if !h.handleBusyBlink("stop, switch to approach B") {
			t.Fatal("expected busy Blink to handle input")
		}
		if !cancelled {
			t.Fatal("expected active route to be cancelled on INTERRUPT")
		}
		if idleCalls != 0 {
			t.Fatalf("expected INTERRUPT replacement not to re-enter idle Blink, got %d calls", idleCalls)
		}
		found := false
		for _, child := range h.view.Document.Children() {
			if _, ok := child.(*chat.Annotation); ok {
				found = true
				break
			}
		}
		if !found {
			t.Fatal("expected Blink interrupt annotation in document")
		}
	})
}

func TestDeskModelIsolationAndBlinkSupport(t *testing.T) {
	h := newBlinkTestHost(t, &stubBlinkBackend{})
	h.runOpts.DeskMode = setting.DeskModeHost

	if !h.blinkEnabled() {
		t.Fatal("Blink should be enabled inside san desk")
	}
	if h.activeProfile().commandDisabled("blink") {
		t.Fatal("/blink must not be disabled in deskRuntimeProfile")
	}
	if h.activeMainSlot() != setting.SlotDesk {
		t.Fatalf("activeMainSlot() = %q, want %q", h.activeMainSlot(), setting.SlotDesk)
	}

	// Set a distinct project/coding model in store & SlotMain before Desk switches.
	if err := h.store.SetCurrentModel("project-main-model", llm.ProviderID("blinktest"), llm.AuthAPIKey); err != nil {
		t.Fatalf("SetCurrentModel: %v", err)
	}
	if err := setting.UpdateModelSlotAt(setting.SlotMain, setting.ModelConfig{Model: "blinktest:api_key/project-main-model"}, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt SlotMain: %v", err)
	}

	// Switch model inside Desk: must write ONLY models.desk and leave store + SlotMain untouched.
	if err := h.switchModelErr(overlay.ModelChoice{
		ProviderID: "blinktest",
		AuthMethod: string(llm.AuthAPIKey),
		ModelID:    "desk-fast-model",
		Effort:     "low",
	}); err != nil {
		t.Fatalf("switchModelErr in Desk: %v", err)
	}
	if got := h.store.CurrentModel(); got == nil || got.ModelID != "project-main-model" {
		t.Fatalf("Desk switch overwrote store.CurrentModel: %+v", got)
	}
	if got := setting.UserModelSlot(setting.SlotMain); got.Model != "blinktest:api_key/project-main-model" {
		t.Fatalf("Desk switch overwrote SlotMain: %+v", got)
	}
	if got := setting.UserModelSlot(setting.SlotDesk); got.Model != "blinktest:api_key/desk-fast-model" || got.Effort != "low" {
		t.Fatalf("SlotDesk = %+v, want desk-fast-model (low)", got)
	}

	// Desk startup in a new Host (same HOME) must resolve models.desk and ignore project models.main.
	reloaded, err := setting.Load()
	if err != nil {
		t.Fatalf("setting.Load: %v", err)
	}
	h2 := &Host{
		view:      newView(nil, chat.ComposerOptions{}),
		settings:  setting.New(reloaded),
		store:     h.store,
		reminders: reminder.NewQueue(),
		runOpts:   setting.RunOptions{DeskMode: setting.DeskModeHost},
	}
	h2.resolveInitialModel(h.store)
	if h2.currentModel == nil || h2.currentModel.ModelID != "desk-fast-model" {
		t.Fatalf("Desk resolveInitialModel = %+v, want desk-fast-model", h2.currentModel)
	}
}
