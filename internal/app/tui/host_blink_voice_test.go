package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/blink"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

type stubVoiceSession struct {
	audio     []byte
	mime      string
	stopErr   error
	stopped   bool
	cancelled bool
}

func (s *stubVoiceSession) Stop() ([]byte, string, error) {
	s.stopped = true
	return s.audio, s.mime, s.stopErr
}

func (s *stubVoiceSession) Cancel() error {
	s.cancelled = true
	return nil
}

type stubVoiceRecorder struct {
	avail    bool
	startErr error
	session  *stubVoiceSession
	starts   int
}

func (r *stubVoiceRecorder) Available() bool     { return r.avail }
func (r *stubVoiceRecorder) BackendName() string { return "stub" }
func (r *stubVoiceRecorder) Start(context.Context) (blink.RecordingSession, error) {
	r.starts++
	if r.startErr != nil {
		return nil, r.startErr
	}
	return r.session, nil
}

type stubVoiceTranscriber struct {
	text  string
	err   error
	calls int
}

func (tr *stubVoiceTranscriber) Transcribe(context.Context, []byte, string) (string, string, error) {
	tr.calls++
	return tr.text, "gemini-2.5-flash", tr.err
}

type stubVoiceSpeaker struct {
	avail  bool
	spoken []string
	stops  int
}

func (sp *stubVoiceSpeaker) Available() bool { return sp.avail }
func (sp *stubVoiceSpeaker) Speak(_ context.Context, text string) error {
	sp.spoken = append(sp.spoken, text)
	return nil
}
func (sp *stubVoiceSpeaker) Stop() { sp.stops++ }

func TestHostBlinkVoicePushToTalkFlowAndBargeIn(t *testing.T) {
	backend := &stubBlinkBackend{
		idleFn: func(_ context.Context, req blink.IdleRequest, cb blink.StreamCallbacks) (blink.Decision, error) {
			if cb.OnDirective != nil {
				cb.OnDirective(blink.ActionReply, 0, "")
			}
			return blink.Decision{Action: blink.ActionReply, Text: "Go 1.21 added sync.OnceFunc."}, nil
		},
	}
	h := newBlinkTestHost(t, backend)
	sess := &stubVoiceSession{audio: []byte("RIFF-fake-wav-data-123456789012345678901234567890"), mime: "audio/wav"}
	rec := &stubVoiceRecorder{avail: true, session: sess}
	tr := &stubVoiceTranscriber{text: "What Go version added sync.OnceFunc?"}
	sp := &stubVoiceSpeaker{avail: true}
	h.voiceRecorder = rec
	h.voiceTranscriber = tr
	h.voiceSpeaker = sp

	// Preserve existing composer draft during voice side query.
	h.view.Composer.SetText("draft text")

	// First Ctrl+Y starts recording and interrupts any active speech.
	if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}) {
		t.Fatal("Ctrl+Y should be handled")
	}
	if h.voiceState != voiceRecording || rec.starts != 1 || sp.stops != 1 {
		t.Fatalf("after start: state=%v starts=%d stops=%d", h.voiceState, rec.starts, sp.stops)
	}
	recOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if !strings.Contains(recOut, "REC 00:") || !strings.Contains(recOut, "Listening…") {
		t.Fatalf("expected live voice indicator inside composer, got %q", recOut)
	}
	// Stray typing while recording must not mutate preserved draft.
	if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'x'}) {
		t.Fatal("stray rune while recording should be consumed")
	}

	// Second Ctrl+Y stops recording, transcribes, runs Blink REPLY; TTS stays silent by default.
	if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}) {
		t.Fatal("second Ctrl+Y should stop & send")
	}
	if !sess.stopped || tr.calls != 1 || h.voiceState != voiceIdle {
		t.Fatalf("after stop: stopped=%v trCalls=%d state=%v", sess.stopped, tr.calls, h.voiceState)
	}
	if len(sp.spoken) != 0 {
		t.Fatalf("spoken = %v, want silent by default when blink.speak is unset", sp.spoken)
	}
	if got := h.view.Composer.Text(); got != "draft text" {
		t.Fatalf("composer draft = %q, want preserved", got)
	}
	idleOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if strings.Contains(idleOut, "REC") || !strings.Contains(idleOut, "draft text") {
		t.Fatalf("expected composer to restore draft after voice ends, got %q", idleOut)
	}

	// Opt-in via /voice speak on speaks voice-triggered replies, while typed replies stay silent.
	if err := setting.UpdateBlinkEnabledAt(true, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateBlinkEnabledAt: %v", err)
	}
	if err := setting.UpdateModelSlotAt(setting.SlotBlink, setting.ModelConfig{Model: "blinktest:api_key/fast-1", Effort: "low"}, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt: %v", err)
	}
	h.handleVoiceCommand("speak on")
	sess2 := &stubVoiceSession{audio: []byte("RIFF-fake-wav-data-123456789012345678901234567890"), mime: "audio/wav"}
	rec.session = sess2
	h.toggleBlinkVoice()
	h.toggleBlinkVoice()
	if len(sp.spoken) != 1 || sp.spoken[0] != "Go 1.21 added sync.OnceFunc." {
		t.Fatalf("spoken = %v, want reply spoken once after /voice speak on", sp.spoken)
	}

	// Typed Blink reply must stay silent (no TTS) even when /voice speak is on.
	h.Submit("What Go version added sync.OnceFunc?")
	if len(sp.spoken) != 1 {
		t.Fatalf("typed Blink reply should not speak aloud, spoken=%v", sp.spoken)
	}
}

func TestHostBlinkVoiceCancelSpeakToggleAndBusyMode(t *testing.T) {
	t.Run("Esc cancels recording without interrupting busy System 2 turn", func(t *testing.T) {
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.voiceRecorder = &stubVoiceRecorder{avail: true, session: sess}
		h.voiceTranscriber = &stubVoiceTranscriber{text: "hi"}
		h.streaming = true

		h.toggleBlinkVoice()
		if h.voiceState != voiceRecording {
			t.Fatalf("state = %v, want recording", h.voiceState)
		}
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyEscape}) {
			t.Fatal("Esc while recording should be handled")
		}
		if !sess.cancelled || h.voiceState != voiceIdle || !h.streaming {
			t.Fatalf("cancelled=%v state=%v streaming=%v", sess.cancelled, h.voiceState, h.streaming)
		}
	})

	t.Run("busy voice reply stays silent by default and speaks after /voice speak on", func(t *testing.T) {
		backend := &stubBlinkBackend{
			busyFn: func(_ context.Context, _ blink.BusyRequest, _ blink.StreamCallbacks) (blink.Decision, error) {
				return blink.Decision{Action: blink.ActionReply, Text: "Currently editing host_blink.go."}, nil
			},
		}
		h := newBlinkTestHost(t, backend)
		if err := setting.UpdateBlinkEnabledAt(true, setting.ScopeUser); err != nil {
			t.Fatalf("UpdateBlinkEnabledAt: %v", err)
		}
		if err := setting.UpdateModelSlotAt(setting.SlotBlink, setting.ModelConfig{Model: "blinktest:api_key/fast-1", Effort: "low"}, setting.ScopeUser); err != nil {
			t.Fatalf("UpdateModelSlotAt: %v", err)
		}
		h.streaming = true
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.voiceRecorder = &stubVoiceRecorder{avail: true, session: sess}
		h.voiceTranscriber = &stubVoiceTranscriber{text: "which file are you editing?"}
		sp := &stubVoiceSpeaker{avail: true}
		h.voiceSpeaker = sp

		if h.blinkSpeakEnabled() {
			t.Fatal("expected voice speak off by default")
		}

		// Enter stops recording & sends while recording (silent by default).
		h.toggleBlinkVoice()
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyEnter}) {
			t.Fatal("Enter while recording should stop & send")
		}
		if len(sp.spoken) != 0 {
			t.Fatalf("default muted speaker should not speak, got %v", sp.spoken)
		}

		// Turn speak on via /voice speak on and verify busy reply is spoken.
		h.handleVoiceCommand("speak on")
		sess2 := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.voiceRecorder = &stubVoiceRecorder{avail: true, session: sess2}
		h.toggleBlinkVoice()
		h.toggleBlinkVoice()
		if len(sp.spoken) != 1 || sp.spoken[0] != "Currently editing host_blink.go." {
			t.Fatalf("expected busy voice reply spoken, got %v", sp.spoken)
		}
	})

	t.Run("transcription error surfaces warning annotation cleanly", func(t *testing.T) {
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		h.voiceRecorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		h.voiceTranscriber = &stubVoiceTranscriber{err: errors.New("quota exceeded")}
		h.toggleBlinkVoice()
		h.toggleBlinkVoice()
		found := false
		for _, child := range h.view.Document.Children() {
			if _, ok := child.(*chat.Annotation); ok {
				found = true
				break
			}
		}
		if !found || h.voiceState != voiceIdle {
			t.Fatalf("expected warning annotation and idle state, found=%v state=%v", found, h.voiceState)
		}
	})

	t.Run("Close cancels active recording and stops speaker", func(t *testing.T) {
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		sp := &stubVoiceSpeaker{avail: true}
		h.voiceRecorder = &stubVoiceRecorder{avail: true, session: sess}
		h.voiceTranscriber = &stubVoiceTranscriber{text: "hi"}
		h.voiceSpeaker = sp

		h.toggleBlinkVoice()
		h.stopAllBlinkVoice()
		if !sess.cancelled || sp.stops < 2 || h.voiceState != voiceIdle {
			t.Fatalf("cleanup failed: cancelled=%v stops=%d state=%v", sess.cancelled, sp.stops, h.voiceState)
		}
	})

	t.Run("text-only fast model hides voice mode while Gemini fast model enables it", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "test-key")
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		h.voiceRecorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		// Default newBlinkTestHost uses blinktest:api_key/fast-1 (non-audio) with no custom stub transcriber.
		if h.blinkVoiceAvailable() {
			t.Fatal("expected text-only fast model not to enable voice")
		}
		h.syncVoiceComposer()
		out := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if strings.Contains(out, "Ctrl+Y voice") {
			t.Fatalf("text-only fast model should not show voice hint, got %q", out)
		}
		if h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}) {
			t.Fatal("Ctrl+Y should not trigger recording for a text-only fast model")
		}

		// Switch Fast model (System 1) to Gemini: requires google connected in store.
		snap := h.settings.Snapshot()
		snap.Models[setting.SlotBlink] = setting.ModelConfig{Model: "google:api_key/gemini-2.5-flash"}
		h.settings = setting.New(snap)
		if h.blinkVoiceAvailable() {
			t.Fatal("disconnected google provider must not advertise voice even when GOOGLE_API_KEY is set")
		}
		if err := h.store.Connect(llm.ProviderID("google"), llm.AuthAPIKey); err != nil {
			t.Fatalf("Connect google: %v", err)
		}
		if !h.blinkVoiceAvailable() {
			t.Fatal("expected connected Gemini fast model to enable voice")
		}
		h.syncVoiceComposer()
		outVoice := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if !strings.Contains(outVoice, "◎ Ctrl+Y voice") {
			t.Fatalf("Gemini fast model should show right-aligned voice hint in composer, got %q", outVoice)
		}
		if idx := strings.Index(outVoice, "◎ Ctrl+Y voice"); idx < 50 {
			t.Fatalf("expected ◎ Ctrl+Y voice right-aligned near right edge (width 80), got index %d in %q", idx, outVoice)
		}
		// Long user text gracefully hides the right-aligned badge to avoid collision.
		h.view.Composer.SetText(strings.Repeat("a", 70))
		longOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if strings.Contains(longOut, "Ctrl+Y voice") {
			t.Fatalf("expected right-aligned hint to yield when input nears right edge, got %q", longOut)
		}
		h.view.Composer.SetText("")

		// Calling voiceTranscriberInstance must NOT latch capability true after switching back to text-only.
		_ = h.voiceTranscriberInstance()
		snap2 := h.settings.Snapshot()
		snap2.Models[setting.SlotBlink] = setting.ModelConfig{Model: "anthropic:api_key/claude-haiku-4-5"}
		h.settings = setting.New(snap2)
		if h.blinkVoiceAvailable() {
			t.Fatal("capability gating latched true after switching away from Gemini")
		}
	})

	t.Run("Tab while recording fills transcript into composer and /voice toggles recording", func(t *testing.T) {
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.voiceRecorder = &stubVoiceRecorder{avail: true, session: sess}
		h.voiceTranscriber = &stubVoiceTranscriber{text: "fix router nil pointer"}
		h.view.Composer.SetText("please")

		if !isSideCommand("/voice") {
			t.Fatal("/voice should be registered as a side command")
		}
		h.handleVoiceCommand("")
		if h.voiceState != voiceRecording {
			t.Fatalf("expected /voice to start recording, state=%v", h.voiceState)
		}
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyTab}) {
			t.Fatal("Tab while recording should be handled")
		}
		if h.voiceState != voiceIdle {
			t.Fatalf("state after Tab fill = %v, want idle", h.voiceState)
		}
		if got := h.view.Composer.Text(); got != "please fix router nil pointer" {
			t.Fatalf("composer text after Tab fill = %q, want %q", got, "please fix router nil pointer")
		}
	})

	t.Run("recording blocks paste/mouse while transcribing restores composer and spins Wait above", func(t *testing.T) {
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		h.view.Composer.SetText("important draft")
		h.voiceState = voiceRecording
		h.syncVoiceComposer()

		// Paste and mouse drag must be ignored while recording indicator is active.
		if !h.view.Composer.HandlePaste(term.PasteEvent{Text: "injected"}) {
			t.Fatal("HandlePaste should consume paste while recording is active")
		}
		if got := h.view.Composer.Text(); got != "important draft" {
			t.Fatalf("draft mutated by paste during recording: %q", got)
		}
		_ = h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80)
		h.view.Composer.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 0, Y: 0})
		h.view.Composer.HandleMouse(term.MouseEvent{Type: term.MouseDrag, Button: term.MouseLeft, X: 10, Y: 0})
		if sel := h.view.Composer.Selection(); sel != "" {
			t.Fatalf("mouse drag selected voice indicator text: %q", sel)
		}

		// Transitioning to voiceTranscribing immediately restores the normal composer
		// and shows the spinner in view.Wait above the separator.
		h.voiceState = voiceTranscribing
		h.syncVoiceComposer()
		h.startVoiceWait(false)
		compOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if strings.Contains(compOut, "Transcribing") || !strings.Contains(compOut, "important draft") {
			t.Fatalf("composer should return to normal draft during transcribing, got %q", compOut)
		}
		if !h.view.Wait.Active() || !h.view.Wait.HasExplicitLabel() {
			t.Fatal("expected view.Wait spinner active with Transcribing label")
		}
		// Esc cancels transcription and stops view.Wait cleanly.
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyEscape}) {
			t.Fatal("Esc during voiceTranscribing should cancel")
		}
		if h.voiceState != voiceIdle || h.view.Wait.Active() {
			t.Fatalf("expected idle state and stopped Wait after Esc, state=%v waitActive=%v", h.voiceState, h.view.Wait.Active())
		}
	})

	t.Run("docked prompt opening mid-recording cancels hot mic", func(t *testing.T) {
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.voiceRecorder = &stubVoiceRecorder{avail: true, session: sess}
		h.voiceTranscriber = &stubVoiceTranscriber{text: "hi"}

		h.toggleBlinkVoice()
		if h.voiceState != voiceRecording {
			t.Fatalf("state = %v, want recording", h.voiceState)
		}
		// Simulate opening a docked approval prompt (engine is nil in unit test so
		// exercise the cancellation path directly via cancelBlinkVoice / overlay guard).
		h.view.Prompt.Set(chat.NewAnnotation(chat.AnnotationInfo, "approve?"))
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}) {
			t.Fatal("Ctrl+Y should cancel active recording even when docked prompt is active")
		}
		if !sess.cancelled || h.voiceState != voiceIdle {
			t.Fatalf("expected hot mic cancelled: cancelled=%v state=%v", sess.cancelled, h.voiceState)
		}
	})

	t.Run("Desk isolates blink.enabled and blink.speak from project settings", func(t *testing.T) {
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		h.runOpts.DeskMode = setting.DeskModeHost
		if err := setting.UpdateBlinkEnabledAt(true, setting.ScopeUser); err != nil {
			t.Fatalf("UpdateBlinkEnabledAt: %v", err)
		}
		if err := setting.UpdateBlinkSpeakAt(true, setting.ScopeUser); err != nil {
			t.Fatalf("UpdateBlinkSpeakAt: %v", err)
		}
		projDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(projDir, ".san"), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(projDir, ".san", "settings.json"), []byte(`{"blink":{"enabled":false,"speak":false}}`), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		t.Chdir(projDir)
		reloaded, err := setting.LoadForCwd(projDir)
		if err != nil {
			t.Fatalf("LoadForCwd: %v", err)
		}
		h.settings = setting.New(reloaded)
		if !h.blinkEnabled() || !h.blinkSpeakEnabled() {
			t.Fatalf("Desk leaked project blink override: enabled=%v speak=%v", h.blinkEnabled(), h.blinkSpeakEnabled())
		}
	})

	t.Run("voice wait does not clobber compaction and overlay deflects transcript to input", func(t *testing.T) {
		h := newBlinkTestHost(t, &stubBlinkBackend{})
		h.compacting = true
		h.view.Wait.Start("Compacting context…")
		h.startVoiceWait(false)
		if got := h.view.Wait.Label(); got != "Compacting context…" {
			t.Fatalf("startVoiceWait clobbered compaction label: %q", got)
		}
		h.clearVoiceWait()
		if !h.view.Wait.Active() || h.view.Wait.Label() != "Compacting context…" {
			t.Fatalf("clearVoiceWait clobbered active compaction wait: active=%v label=%q", h.view.Wait.Active(), h.view.Wait.Label())
		}

		// With an active docked prompt, voice transcript lands in composer instead of dispatching.
		h.compacting = false
		h.view.Wait.Stop()
		h.view.Prompt.Set(chat.NewAnnotation(chat.AnnotationInfo, "approve?"))
		h.updateSlashSuggestions("/mod")
		h.submitVoiceTranscript("check the logs")
		if got := h.view.Composer.Text(); got != "check the logs" {
			t.Fatalf("composer = %q, want voice transcript placed in input", got)
		}
		if h.view.Suggestions.Visible() {
			t.Fatal("stale slash suggestions should be cleared after filling voice transcript")
		}
		if h.streaming {
			t.Fatal("should not dispatch turn underneath active docked prompt")
		}
	})
}
