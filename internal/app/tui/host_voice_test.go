package tui

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/infra/filecache"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/voice"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/realtime"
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
	session  voice.RecordingSession
	starts   int
}

func (r *stubVoiceRecorder) Available() bool     { return r.avail }
func (r *stubVoiceRecorder) BackendName() string { return "stub" }
func (r *stubVoiceRecorder) Start(context.Context) (voice.RecordingSession, error) {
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

func enableVoiceMode(h *Host) {
	snap := h.settings.Snapshot()
	on := true
	snap.Voice.Enabled = &on
	h.settings = setting.New(snap)
	h.syncVoiceComposer()
}

func TestHostVoicePushToTalkFlowAndBargeIn(t *testing.T) {
	backend := &stubFastBackend{
		idleFn: func(_ context.Context, req auto.IdleRequest, cb auto.StreamCallbacks) (auto.Decision, error) {
			if cb.OnDirective != nil {
				cb.OnDirective(auto.ActionReply, 0, "")
			}
			return auto.Decision{Action: auto.ActionReply, Text: "Go 1.21 added sync.OnceFunc."}, nil
		},
	}
	h := newFastTestHost(t, backend)
	enableVoiceMode(h)
	sess := &stubVoiceSession{audio: []byte("RIFF-fake-wav-data-123456789012345678901234567890"), mime: "audio/wav"}
	rec := &stubVoiceRecorder{avail: true, session: sess}
	tr := &stubVoiceTranscriber{text: "What Go version added sync.OnceFunc?"}
	sp := &stubVoiceSpeaker{avail: true}
	h.autoVoice.recorder = rec
	h.autoVoice.transcriber = tr
	h.autoVoice.speaker = sp

	h.view.Composer.SetText("draft text")

	if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}) {
		t.Fatal("Ctrl+Y should be handled")
	}
	if h.autoVoice.phase != voiceRecording || rec.starts != 1 || sp.stops != 1 {
		t.Fatalf("after start: state=%v starts=%d stops=%d", h.autoVoice.phase, rec.starts, sp.stops)
	}
	recOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if !strings.Contains(recOut, "● 00:") || !strings.Contains(recOut, "Listening…") {
		t.Fatalf("expected live voice indicator inside composer, got %q", recOut)
	}
	if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'x'}) {
		t.Fatal("stray rune while recording should be consumed")
	}

	if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}) {
		t.Fatal("second Ctrl+Y should stop & send")
	}
	if !sess.stopped || tr.calls != 1 || h.autoVoice.phase != voiceIdle {
		t.Fatalf("after stop: stopped=%v trCalls=%d state=%v", sess.stopped, tr.calls, h.autoVoice.phase)
	}
	if len(sp.spoken) != 0 {
		t.Fatalf("spoken = %v, want silent by default when voice.speak is unset", sp.spoken)
	}
	if got := h.view.Composer.Text(); got != "draft text" {
		t.Fatalf("composer draft = %q, want preserved", got)
	}
	idleOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if strings.Contains(idleOut, "● 00:") || !strings.Contains(idleOut, "draft text") {
		t.Fatalf("expected composer to restore draft after voice ends, got %q", idleOut)
	}

	if err := setting.UpdateModelSlotAt(setting.SlotFast, setting.ModelConfig{Model: "fasttest:api_key/fast-1", Effort: "low"}, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt: %v", err)
	}
	if err := setting.UpdateVoiceEnabledAt(true, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateVoiceEnabledAt: %v", err)
	}
	h.handleVoiceCommand("speak on")
	sess2 := &stubVoiceSession{audio: []byte("RIFF-fake-wav-data-123456789012345678901234567890"), mime: "audio/wav"}
	rec.session = sess2
	h.toggleVoice()
	h.toggleVoice()
	if len(sp.spoken) != 1 || sp.spoken[0] != "Go 1.21 added sync.OnceFunc." {
		t.Fatalf("spoken = %v, want reply spoken once after /voice speak on", sp.spoken)
	}

	h.Submit("What Go version added sync.OnceFunc?")
	if len(sp.spoken) != 1 {
		t.Fatalf("typed fast reply should not speak aloud, spoken=%v", sp.spoken)
	}
}

func TestHostVoiceCancelSpeakToggleAndBusyMode(t *testing.T) {
	t.Run("Esc cancels recording without interrupting busy System 2 turn", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess}
		h.autoVoice.transcriber = &stubVoiceTranscriber{text: "hi"}
		h.streaming = true

		h.toggleVoice()
		if h.autoVoice.phase != voiceRecording {
			t.Fatalf("state = %v, want recording", h.autoVoice.phase)
		}
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyEscape}) {
			t.Fatal("Esc while recording should be handled")
		}
		if !sess.cancelled || h.autoVoice.phase != voiceIdle || !h.streaming {
			t.Fatalf("cancelled=%v state=%v streaming=%v", sess.cancelled, h.autoVoice.phase, h.streaming)
		}
	})

	t.Run("busy voice reply stays silent by default and speaks after /voice speak on", func(t *testing.T) {
		backend := &stubFastBackend{
			busyFn: func(_ context.Context, _ auto.BusyRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
				return auto.Decision{Action: auto.ActionReply, Text: "Currently editing host_auto_fast.go."}, nil
			},
		}
		h := newFastTestHost(t, backend)
		enableVoiceMode(h)
		if err := setting.UpdateModelSlotAt(setting.SlotFast, setting.ModelConfig{Model: "fasttest:api_key/fast-1", Effort: "low"}, setting.ScopeUser); err != nil {
			t.Fatalf("UpdateModelSlotAt: %v", err)
		}
		if err := setting.UpdateVoiceEnabledAt(true, setting.ScopeUser); err != nil {
			t.Fatalf("UpdateVoiceEnabledAt: %v", err)
		}
		h.streaming = true
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess}
		h.autoVoice.transcriber = &stubVoiceTranscriber{text: "which file are you editing?"}
		sp := &stubVoiceSpeaker{avail: true}
		h.autoVoice.speaker = sp

		if h.voiceSpeakEnabled() {
			t.Fatal("expected voice speak off by default")
		}

		h.toggleVoice()
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyEnter}) {
			t.Fatal("Enter while recording should stop & send")
		}
		if len(sp.spoken) != 0 {
			t.Fatalf("default muted speaker should not speak, got %v", sp.spoken)
		}

		h.handleVoiceCommand("speak on")
		sess2 := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess2}
		h.toggleVoice()
		h.toggleVoice()
		if len(sp.spoken) != 1 || sp.spoken[0] != "Currently editing host_auto_fast.go." {
			t.Fatalf("expected busy voice reply spoken, got %v", sp.spoken)
		}
	})

	t.Run("transcription error surfaces warning annotation cleanly", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		h.autoVoice.transcriber = &stubVoiceTranscriber{err: errors.New("quota exceeded")}
		h.toggleVoice()
		h.toggleVoice()
		found := false
		for _, child := range h.view.Document.Children() {
			if _, ok := child.(*chat.Annotation); ok {
				found = true
				break
			}
		}
		if !found || h.autoVoice.phase != voiceIdle {
			t.Fatalf("expected warning annotation and idle state, found=%v state=%v", found, h.autoVoice.phase)
		}
	})

	t.Run("Close cancels active recording and stops speaker", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		sp := &stubVoiceSpeaker{avail: true}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess}
		h.autoVoice.transcriber = &stubVoiceTranscriber{text: "hi"}
		h.autoVoice.speaker = sp

		h.toggleVoice()
		h.stopAllVoice()
		if !sess.cancelled || sp.stops < 2 || h.autoVoice.phase != voiceIdle {
			t.Fatalf("cleanup failed: cancelled=%v stops=%d state=%v", sess.cancelled, sp.stops, h.autoVoice.phase)
		}
	})

	t.Run("text-only fast model hides voice mode while Gemini fast model requires /voice on", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "test-key")
		h := newFastTestHost(t, &stubFastBackend{})
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		if h.voiceAvailable() {
			t.Fatal("expected text-only fast model not to enable voice")
		}
		h.syncVoiceComposer()
		out := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if strings.Contains(out, "speak") || strings.Contains(out, "voice") {
			t.Fatalf("text-only fast model should not show voice prompt, got %q", out)
		}
		if h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}) {
			t.Fatal("Ctrl+Y should not trigger recording for a text-only fast model")
		}

		snap := h.settings.Snapshot()
		snap.Models[setting.SlotFast] = setting.ModelConfig{Model: "google:api_key/gemini-2.5-flash"}
		h.settings = setting.New(snap)
		if h.voiceAvailable() {
			t.Fatal("disconnected google provider must not advertise voice even when GOOGLE_API_KEY is set")
		}
		if err := h.store.Connect(llm.ProviderID("google"), llm.AuthAPIKey); err != nil {
			t.Fatalf("Connect google: %v", err)
		}
		if h.voiceAvailable() {
			t.Fatal("voice mode must stay off by default until enabled via /voice")
		}
		enableVoiceMode(h)
		if !h.voiceAvailable() {
			t.Fatal("expected connected Gemini fast model with voice mode on to enable voice")
		}
		outVoice := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if !strings.Contains(outVoice, "Tap Space to speak, or type a message…") {
			t.Fatalf("empty composer should show inline voice placeholder, got %q", outVoice)
		}
		if idx := strings.Index(outVoice, "Tap Space to speak"); idx > 10 {
			t.Fatalf("expected inline voice placeholder near left cursor, got index %d in %q", idx, outVoice)
		}
		h.view.Composer.SetGhostSuggestion("run the tests")
		ghostOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if !strings.Contains(ghostOut, "run the tests") || !strings.Contains(ghostOut, "Space speak") {
			t.Fatalf("ghost suggestion should take inline slot with Space speak fallback on right, got %q", ghostOut)
		}
		h.view.Composer.SetGhostSuggestion("")
		h.view.Composer.SetText("draft")
		draftOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if !strings.Contains(draftOut, "Ctrl+Y speak") {
			t.Fatalf("non-empty composer should shift hint to Ctrl+Y speak, got %q", draftOut)
		}
		h.view.Composer.SetText("line 1\nline 2")
		multiOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if !strings.Contains(multiOut, "Ctrl+Y speak") {
			t.Fatalf("multi-line composer should keep Ctrl+Y speak hint on trailing line, got %q", multiOut)
		}
		h.view.Composer.SetText(strings.Repeat("a", 70))
		longOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if strings.Contains(longOut, "speak") {
			t.Fatalf("expected right-aligned hint to yield when input nears right edge, got %q", longOut)
		}
		h.view.Composer.SetText("")

		_ = h.voiceTranscriberInstance()
		snap2 := h.settings.Snapshot()
		snap2.Models[setting.SlotFast] = setting.ModelConfig{Model: "anthropic:api_key/claude-haiku-4-5"}
		h.settings = setting.New(snap2)
		if h.voiceAvailable() {
			t.Fatal("capability gating latched true after switching away from Gemini")
		}
		h.syncVoiceCapability()
		degradedStatus := ansi.Strip(strings.Join(h.view.StatusBar.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
		if !strings.Contains(degradedStatus, "○ voice (needs audio Fast model)") {
			t.Fatalf("expected degraded voice badge in status bar, got %q", degradedStatus)
		}
	})

	t.Run("Tab while recording fills transcript into composer and /voice start triggers recording", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess}
		h.autoVoice.transcriber = &stubVoiceTranscriber{text: "fix router nil pointer"}
		h.view.Composer.SetText("please")

		if !isSideCommand("/voice") {
			t.Fatal("/voice should be registered as a side command")
		}
		h.handleVoiceCommand("start")
		if h.autoVoice.phase != voiceRecording {
			t.Fatalf("expected /voice start to start recording, state=%v", h.autoVoice.phase)
		}
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyTab}) {
			t.Fatal("Tab while recording should be handled")
		}
		if h.autoVoice.phase != voiceIdle {
			t.Fatalf("state after Tab fill = %v, want idle", h.autoVoice.phase)
		}
		if got := h.view.Composer.Text(); got != "please fix router nil pointer" {
			t.Fatalf("composer text after Tab fill = %q, want %q", got, "please fix router nil pointer")
		}
	})

	t.Run("recording blocks paste/mouse while transcribing restores composer and spins Wait above", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		h.view.Composer.SetText("important draft")
		h.autoVoice.phase = voiceRecording
		h.syncVoiceComposer()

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

		h.autoVoice.phase = voiceTranscribing
		h.syncVoiceComposer()
		h.startVoiceWait(false)
		compOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if strings.Contains(compOut, "Transcribing") || !strings.Contains(compOut, "important draft") {
			t.Fatalf("composer should return to normal draft during transcribing, got %q", compOut)
		}
		if !h.view.Wait.Active() || !h.view.Wait.HasExplicitLabel() || !strings.Contains(h.view.Wait.Label(), "Esc cancel") {
			t.Fatalf("expected view.Wait spinner active with Transcribing + Esc cancel label, got active=%v label=%q", h.view.Wait.Active(), h.view.Wait.Label())
		}
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyEscape}) {
			t.Fatal("Esc during voiceTranscribing should cancel")
		}
		if h.autoVoice.phase != voiceIdle || h.view.Wait.Active() {
			t.Fatalf("expected idle state and stopped Wait after Esc, state=%v waitActive=%v", h.autoVoice.phase, h.view.Wait.Active())
		}
	})

	t.Run("docked prompt opening mid-recording cancels hot mic", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess}
		h.autoVoice.transcriber = &stubVoiceTranscriber{text: "hi"}

		h.toggleVoice()
		if h.autoVoice.phase != voiceRecording {
			t.Fatalf("state = %v, want recording", h.autoVoice.phase)
		}
		h.view.Prompt.Set(chat.NewAnnotation(chat.AnnotationInfo, "approve?"))
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}) {
			t.Fatal("Ctrl+Y should cancel active recording even when docked prompt is active")
		}
		if !sess.cancelled || h.autoVoice.phase != voiceIdle {
			t.Fatalf("expected hot mic cancelled: cancelled=%v state=%v", sess.cancelled, h.autoVoice.phase)
		}
	})

	t.Run("Desk isolates voice.enabled and voice.speak from project settings", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		h.runOpts.DeskMode = setting.DeskModeHost
		if err := setting.UpdateVoiceEnabledAt(true, setting.ScopeUser); err != nil {
			t.Fatalf("UpdateVoiceEnabledAt: %v", err)
		}
		if err := setting.UpdateVoiceSpeakAt(true, setting.ScopeUser); err != nil {
			t.Fatalf("UpdateVoiceSpeakAt: %v", err)
		}
		projDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(projDir, ".san"), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(projDir, ".san", "settings.json"), []byte(`{"voice":{"enabled":false,"speak":false}}`), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		setting.TrustWorkspaceForSession(projDir)
		t.Chdir(projDir)
		reloaded, err := setting.LoadForCwd(projDir)
		if err != nil {
			t.Fatalf("LoadForCwd: %v", err)
		}
		if reloaded.Voice.IsEnabled() || reloaded.Voice.SpeakEnabled() {
			t.Fatalf("expected trusted project override to disable voice in merged settings: %+v", reloaded.Voice)
		}
		h.settings = setting.New(reloaded)
		if !h.voiceModeEnabled() {
			t.Fatalf("Desk leaked project voice.enabled override: enabled=%v", h.voiceModeEnabled())
		}
		if !h.voiceSpeakEnabled() {
			t.Fatalf("Desk leaked project voice.speak override: speak=%v", h.voiceSpeakEnabled())
		}
	})

	t.Run("voice wait does not clobber compaction and overlay deflects transcript to input", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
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

	t.Run("early recorder crash exits recording state and surfaces warning", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		sess := &stubVoiceSession{stopErr: errors.New("ffmpeg captured no audio: permission denied")}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess}
		h.autoVoice.transcriber = &stubVoiceTranscriber{text: "unused"}

		h.toggleVoice()
		if h.autoVoice.phase != voiceRecording {
			t.Fatalf("state = %v, want recording", h.autoVoice.phase)
		}
		h.handleVoiceRecorderExit()
		if h.autoVoice.phase != voiceIdle || !sess.stopped {
			t.Fatalf("after early exit: state=%v stopped=%v", h.autoVoice.phase, sess.stopped)
		}
		foundWarn := false
		for _, child := range h.view.Document.Children() {
			if ann, ok := child.(*chat.Annotation); ok {
				rendered := ansi.Strip(strings.Join(ann.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
				if strings.Contains(rendered, "permission denied") {
					foundWarn = true
					break
				}
			}
		}
		if !foundWarn {
			t.Fatal("expected warning annotation containing recorder stderr error")
		}
	})
}

type stubAudioDecider struct {
	idleFn func(context.Context, auto.IdleRequest, []byte, string) (auto.AudioDecision, error)
	busyFn func(context.Context, auto.BusyRequest, []byte, string) (auto.AudioDecision, error)
	calls  int
}

func (s *stubAudioDecider) DecideIdleAudio(ctx context.Context, req auto.IdleRequest, audio []byte, mime string) (auto.AudioDecision, error) {
	s.calls++
	if s.idleFn != nil {
		return s.idleFn(ctx, req, audio, mime)
	}
	return auto.AudioDecision{Parsed: false}, nil
}

func (s *stubAudioDecider) DecideBusyAudio(ctx context.Context, req auto.BusyRequest, audio []byte, mime string) (auto.AudioDecision, error) {
	s.calls++
	if s.busyFn != nil {
		return s.busyFn(ctx, req, audio, mime)
	}
	return auto.AudioDecision{Parsed: false}, nil
}

func TestHostVoiceModeToggleAndSpaceTap(t *testing.T) {
	backend := &stubFastBackend{
		idleFn: func(_ context.Context, _ auto.IdleRequest, cb auto.StreamCallbacks) (auto.Decision, error) {
			if cb.OnDirective != nil {
				cb.OnDirective(auto.ActionReply, 0, "")
			}
			return auto.Decision{Action: auto.ActionReply, Text: "Done."}, nil
		},
	}
	h := newFastTestHost(t, backend)
	h.commands = command.NewRegistry(command.Options{})
	h.engine = tui.New(tui.Options{})
	if err := setting.UpdateModelSlotAt(setting.SlotFast, setting.ModelConfig{Model: "fasttest:api_key/fast-1", Effort: "low"}, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt: %v", err)
	}
	sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
	rec := &stubVoiceRecorder{avail: true, session: sess}
	tr := &stubVoiceTranscriber{text: "hello space"}
	h.autoVoice.recorder = rec
	h.autoVoice.transcriber = tr

	spaceKey := term.KeyEvent{Code: term.KeyRune, Rune: ' '}
	ctrlY := term.KeyEvent{Code: term.KeyRune, Rune: 'y', Mod: term.ModCtrl}

	// Default OFF: Space and Ctrl+Y are not intercepted and composer shows no voice hint.
	if h.voiceModeEnabled() || h.voiceAvailable() {
		t.Fatalf("expected voice mode off by default, enabled=%v avail=%v", h.voiceModeEnabled(), h.voiceAvailable())
	}
	if h.handleGlobalKey(spaceKey) || h.handleGlobalKey(ctrlY) {
		t.Fatal("Space and Ctrl+Y should not be intercepted when voice mode is off")
	}

	// Dynamic slash suggestions show [off] before enabling.
	h.updateSlashSuggestions("/voice")
	if sel, ok := h.view.Suggestions.Selected(); !ok || !strings.Contains(sel.Description, "[off]") {
		t.Fatalf("expected /voice suggestion to show [off], got %+v (ok=%v)", sel, ok)
	}
	h.view.Suggestions.Clear()

	// /voice with no args opens the Voice configuration panel; m opens /models directly on Auto tab.
	h.handleVoiceCommand("")
	vp, ok := h.activeOverlayComp.(*overlay.VoicePanel)
	if !ok || vp == nil {
		t.Fatalf("expected /voice to open overlay.VoicePanel, got %T", h.activeOverlayComp)
	}
	vp.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'm'})
	mp, ok := h.activeOverlayComp.(*overlay.ModelPicker)
	if !ok || mp == nil {
		t.Fatalf("expected m in VoicePanel to open ModelPicker, got %T", h.activeOverlayComp)
	}
	mpOut := ansi.Strip(strings.Join(mp.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if !strings.Contains(mpOut, "Fast model (System 1)") {
		t.Fatalf("expected m in VoicePanel to open ModelPicker directly on Auto tab, got:\n%s", mpOut)
	}
	h.dismissOverlay()

	// Re-open /voice panel; Space toggles voice mode ON in place and Esc closes.
	h.handleVoiceCommand("")
	vp, ok = h.activeOverlayComp.(*overlay.VoicePanel)
	if !ok || vp == nil {
		t.Fatalf("expected /voice to open overlay.VoicePanel, got %T", h.activeOverlayComp)
	}
	vp.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	vp.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if h.activeOverlay != nil {
		t.Fatal("expected Esc to close VoicePanel")
	}
	if !h.voiceModeEnabled() || !h.voiceAvailable() {
		t.Fatalf("expected VoicePanel toggle to enable voice mode, enabled=%v avail=%v", h.voiceModeEnabled(), h.voiceAvailable())
	}
	emptyOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if !strings.Contains(emptyOut, "Tap Space to speak, or type a message…") {
		t.Fatalf("expected inline voice placeholder when empty, got %q", emptyOut)
	}
	statusOut := ansi.Strip(strings.Join(h.view.StatusBar.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if !strings.Contains(statusOut, "◉ voice") {
		t.Fatalf("expected persistent ◉ voice badge in status bar, got %q", statusOut)
	}
	h.updateSlashSuggestions("/voice")
	if sel, ok := h.view.Suggestions.Selected(); !ok || !strings.Contains(sel.Description, "[on · speak off]") {
		t.Fatalf("expected /voice suggestion to reflect [on · speak off], got %+v (ok=%v)", sel, ok)
	}
	h.view.Suggestions.Clear()

	// Empty composer + Space starts recording; immediate key-repeat Space is debounced,
	// and Space after debounce stops & sends.
	if !h.handleGlobalKey(spaceKey) {
		t.Fatal("Space on empty composer should start recording")
	}
	if h.autoVoice.phase != voiceRecording || rec.starts != 1 {
		t.Fatalf("after first Space: phase=%v starts=%d", h.autoVoice.phase, rec.starts)
	}
	recOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 140), "\n"))
	if !strings.Contains(recOut, "Space send · Tab edit · Esc cancel") {
		t.Fatalf("expected recording hint with Tab edit, got %q", recOut)
	}
	if idx := strings.Index(recOut, "Space send"); idx > 40 {
		t.Fatalf("expected recording controls clustered near left status on wide terminal, got index %d in %q", idx, recOut)
	}
	if !h.handleGlobalKey(spaceKey) {
		t.Fatal("debounced Space during recording should still be consumed")
	}
	if h.autoVoice.phase != voiceRecording || sess.stopped {
		t.Fatalf("immediate repeat Space should not prematurely stop recording: phase=%v stopped=%v", h.autoVoice.phase, sess.stopped)
	}
	h.autoVoice.recordedAt = time.Now().Add(-time.Second)
	if !h.handleGlobalKey(spaceKey) {
		t.Fatal("Space after debounce while recording should stop & send")
	}
	if !sess.stopped || tr.calls != 1 || h.autoVoice.phase != voiceIdle {
		t.Fatalf("after second Space: stopped=%v trCalls=%d phase=%v", sess.stopped, tr.calls, h.autoVoice.phase)
	}

	// Modified Space (Shift/Ctrl/Alt) must never start recording even when empty.
	for _, mod := range []term.Modifiers{term.ModShift, term.ModCtrl, term.ModAlt} {
		if h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: ' ', Mod: mod}) {
			t.Fatalf("Space with mod=%v should not start recording", mod)
		}
	}
	if h.autoVoice.phase != voiceIdle {
		t.Fatalf("modified Space unexpectedly changed phase=%v", h.autoVoice.phase)
	}

	// Docked prompt active must block Space from starting recording.
	h.view.Prompt.Set(chat.NewAnnotation(chat.AnnotationInfo, "approve?"))
	if h.handleGlobalKey(spaceKey) {
		t.Fatal("Space should not trigger recording while docked prompt is active")
	}
	h.view.Prompt.Clear()

	// Non-empty composer: Space types normally (not intercepted), Ctrl+Y still records & preserves draft.
	h.view.Composer.SetText("hello")
	draftOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if !strings.Contains(draftOut, "Ctrl+Y speak") {
		t.Fatalf("expected Ctrl+Y speak hint when draft present, got %q", draftOut)
	}
	if h.handleGlobalKey(spaceKey) {
		t.Fatal("Space with non-empty composer must fall through for normal typing")
	}
	sess2 := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
	rec.session = sess2
	if !h.handleGlobalKey(ctrlY) || h.autoVoice.phase != voiceRecording {
		t.Fatalf("Ctrl+Y with draft should start recording, phase=%v", h.autoVoice.phase)
	}

	// /voice off stops active recording, disables voice mode, and clears composer hint.
	h.handleVoiceCommand("off")
	if h.voiceModeEnabled() || h.voiceAvailable() || h.autoVoice.phase != voiceIdle || !sess2.cancelled {
		t.Fatalf("after /voice off: enabled=%v avail=%v phase=%v cancelled=%v", h.voiceModeEnabled(), h.voiceAvailable(), h.autoVoice.phase, sess2.cancelled)
	}
	if h.view.Composer.Text() != "hello" {
		t.Fatalf("draft should remain intact after /voice off, got %q", h.view.Composer.Text())
	}
	h.view.Composer.SetText("")
	offOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if strings.Contains(offOut, "speak") || strings.Contains(offOut, "voice") {
		t.Fatalf("expected no voice prompt when voice mode is off, got %q", offOut)
	}
	if h.handleGlobalKey(spaceKey) {
		t.Fatal("Space should not trigger recording after /voice off")
	}

	// /voice start is refused while voice mode is off.
	h.handleVoiceCommand("start")
	if h.autoVoice.phase != voiceIdle {
		t.Fatalf("/voice start should not record while voice mode is off, phase=%v", h.autoVoice.phase)
	}

	// /voice on fails cleanly if recorder is unavailable.
	rec.avail = false
	h.handleVoiceCommand("on")
	if h.voiceModeEnabled() {
		t.Fatal("/voice on should stay off when recorder is unavailable")
	}
	rec.avail = true

	// Re-enable with /voice on; visible suggestions popup prevents Space interception.
	h.handleVoiceCommand("on")
	h.view.Suggestions.SetItems([]chat.CommandSuggestion{{Name: "/help", Description: "Help"}})
	if h.handleGlobalKey(spaceKey) {
		t.Fatal("Space must not trigger recording while suggestions popup is visible")
	}
	h.view.Suggestions.Clear()

	// Trusted project settings override warning when enabling /voice on.
	projDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projDir, ".san"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, ".san", "settings.json"), []byte(`{"voice":{"enabled":false}}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	setting.TrustWorkspaceForSession(projDir)
	h.cwd = projDir
	h.handleVoiceCommand("on")
	if h.voiceModeEnabled() {
		t.Fatal("expected project settings override voice.enabled=false to keep mode off")
	}
}

func TestHostSingleHopVoiceReplyDelegateBusyAndFallback(t *testing.T) {
	t.Run("idle single-hop REPLY avoids second text fast-model call", func(t *testing.T) {
		textCalls := 0
		h := newFastTestHost(t, &stubFastBackend{
			idleFn: func(_ context.Context, _ auto.IdleRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
				textCalls++
				return auto.Decision{Action: auto.ActionDelegate}, nil
			},
		})
		enableVoiceMode(h)
		decider := &stubAudioDecider{
			idleFn: func(_ context.Context, _ auto.IdleRequest, _ []byte, _ string) (auto.AudioDecision, error) {
				return auto.AudioDecision{
					Transcript: "What Go version added sync.OnceFunc?",
					Decision:   auto.Decision{Action: auto.ActionReply, Text: "Go 1.21 introduced sync.OnceFunc."},
					Parsed:     true,
				}, nil
			},
		}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		h.autoVoice.audioDecider = decider

		h.toggleVoice()
		h.toggleVoice()
		if decider.calls != 1 || textCalls != 0 {
			t.Fatalf("decider.calls=%d textCalls=%d, want 1 and 0 (single hop)", decider.calls, textCalls)
		}
		if len(h.autoFast.exchanges) != 1 || h.autoFast.exchanges[0].Answer != "Go 1.21 introduced sync.OnceFunc." {
			t.Fatalf("exchanges = %+v, want recorded single-hop reply", h.autoFast.exchanges)
		}
	})

	t.Run("busy single-hop receives recent files and prioritized active todos in snapshot", func(t *testing.T) {
		var sawSnap auto.Snapshot
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		root := t.TempDir()
		h.cwd = root
		h.fileCache = filecache.New()
		h.fileCache.Touch(filepath.Join(root, "internal/auto/audio.go"))
		h.tracker = todo.NewStore()
		for i := range 7 {
			it := h.tracker.Create("Completed item", "", "", nil)
			_ = h.tracker.Update(it.ID, todo.WithStatus(todo.StatusCompleted))
			_ = i
		}
		active := h.tracker.Create("Active plan step", "", "", nil)
		_ = h.tracker.Update(active.ID, todo.WithStatus(todo.StatusInProgress))
		h.tracker.Create("Worker mirror", "", "", map[string]any{"background_task_id": "bg-1"})

		h.streaming = true
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		h.autoVoice.audioDecider = &stubAudioDecider{
			busyFn: func(_ context.Context, req auto.BusyRequest, _ []byte, _ string) (auto.AudioDecision, error) {
				sawSnap = req.Snapshot
				return auto.AudioDecision{
					Transcript: "which step are you on?",
					Decision:   auto.Decision{Action: auto.ActionReply, Text: "Working on Active plan step."},
					Parsed:     true,
				}, nil
			},
		}
		h.toggleVoice()
		h.toggleVoice()
		if !sawSnap.Busy || len(sawSnap.RecentFiles) != 1 || sawSnap.RecentFiles[0] != filepath.Join("internal", "auto", "audio.go") {
			t.Fatalf("busy single-hop RecentFiles = %v, want internal/auto/audio.go", sawSnap.RecentFiles)
		}
		if len(sawSnap.Todos) == 0 || sawSnap.Todos[0].Subject != "Active plan step" || sawSnap.Todos[0].Status != todo.StatusInProgress {
			t.Fatalf("busy single-hop Todos = %+v, want Active plan step prioritized first", sawSnap.Todos)
		}
		for _, td := range sawSnap.Todos {
			if td.Subject == "Worker mirror" {
				t.Fatalf("background worker mirror should be excluded from Todos: %+v", sawSnap.Todos)
			}
		}
	})

	t.Run("Tab fill uses pure transcriber and /clear stops transcribing wait cleanly", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		decider := &stubAudioDecider{}
		tr := &stubVoiceTranscriber{text: "draft via tab"}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		h.autoVoice.transcriber = tr
		h.autoVoice.audioDecider = decider

		h.toggleVoice()
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyTab}) {
			t.Fatal("Tab should fill composer")
		}
		if decider.calls != 0 || tr.calls != 1 || h.view.Composer.Text() != "draft via tab" {
			t.Fatalf("Tab fill should bypass single-hop decider: decider=%d tr=%d text=%q", decider.calls, tr.calls, h.view.Composer.Text())
		}

		// Session reset mid-transcription clears voice phase and Wait indicator.
		h.autoVoice.phase = voiceTranscribing
		h.startVoiceWait(false)
		h.resetSessionScopedState()
		if h.autoVoice.phase != voiceIdle || h.view.Wait.Active() {
			t.Fatalf("resetSessionScopedState stranded voice: phase=%v waitActive=%v", h.autoVoice.phase, h.view.Wait.Active())
		}
	})

	t.Run("ShouldBypassIdle overrides single-hop REPLY for explicit coding verbs", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{})
		enableVoiceMode(h)
		h.runtime = nil // ensures we observe delegation path without spawning runtime
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		h.autoVoice.audioDecider = &stubAudioDecider{
			idleFn: func(_ context.Context, _ auto.IdleRequest, _ []byte, _ string) (auto.AudioDecision, error) {
				return auto.AudioDecision{
					Transcript: "fix router nil pointer in router_auto.go",
					Decision:   auto.Decision{Action: auto.ActionReply, Text: "Should be bypassed."},
					Parsed:     true,
				}, nil
			},
		}
		h.toggleVoice()
		// Trigger stop directly; bypass should NOT accept the fast REPLY into exchanges.
		h.stopAndTranscribeVoice(false)
		if len(h.autoFast.exchanges) != 0 {
			t.Fatalf("explicit coding verb should bypass single-hop fast REPLY, got exchanges=%+v", h.autoFast.exchanges)
		}
	})

	t.Run("unparseable single-hop falls back cleanly to transcriber", func(t *testing.T) {
		h := newFastTestHost(t, &stubFastBackend{
			idleFn: func(_ context.Context, req auto.IdleRequest, _ auto.StreamCallbacks) (auto.Decision, error) {
				return auto.Decision{Action: auto.ActionReply, Text: "Fallback reply for: " + req.Input}, nil
			},
		})
		enableVoiceMode(h)
		tr := &stubVoiceTranscriber{text: "hello fallback"}
		h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
		h.autoVoice.transcriber = tr
		h.autoVoice.audioDecider = &stubAudioDecider{
			idleFn: func(_ context.Context, _ auto.IdleRequest, _ []byte, _ string) (auto.AudioDecision, error) {
				return auto.AudioDecision{Parsed: false}, nil
			},
		}
		h.toggleVoice()
		h.toggleVoice()
		if tr.calls != 1 {
			t.Fatalf("expected fallback to pure transcriber, tr.calls=%d", tr.calls)
		}
		if len(h.autoFast.exchanges) != 1 || h.autoFast.exchanges[0].Question != "hello fallback" {
			t.Fatalf("exchanges = %+v, want fallback transcript handled", h.autoFast.exchanges)
		}
	})
}

type stubLevelVoiceSession struct {
	stubVoiceSession
	sample voice.LevelSample
}

func (s *stubLevelVoiceSession) ReadLevel() voice.LevelSample { return s.sample }

func TestHostVoiceLiveLevelMeterAndSilenceHint(t *testing.T) {
	h := newFastTestHost(t, &stubFastBackend{})
	enableVoiceMode(h)
	sess := &stubLevelVoiceSession{
		stubVoiceSession: stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"},
	}
	h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess}
	h.autoVoice.transcriber = &stubVoiceTranscriber{text: "hello"}

	h.toggleVoice()
	if !h.autoVoice.hasLevel || h.autoVoice.meterLevel != 0 {
		t.Fatalf("expected initialized voice meter, hasLevel=%v level=%v", h.autoVoice.hasLevel, h.autoVoice.meterLevel)
	}

	renderBar := func() string {
		return ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	}

	initial := renderBar()
	if !strings.Contains(initial, "▁▁▁▁▁▁▁") || strings.Contains(initial, "Listening…") {
		t.Fatalf("expected clean 7-bar wave without redundant Listening…, got %q", initial)
	}

	// Silence exceeding voiceSilenceWarnAfter with no speech surfaces "No mic input".
	h.autoVoice.recordedAt = time.Now().Add(-(voiceSilenceWarnAfter + 500*time.Millisecond))
	h.applyVoiceLevel(voice.LevelSample{Level: 0.0, Sampled: true})
	h.syncVoiceComposer()
	silentBar := renderBar()
	if !strings.Contains(silentBar, "No mic input") {
		t.Fatalf("expected silence hint after >2.5s of silence, got %q", silentBar)
	}

	// Once speech arrives, symmetric center-peaked wave rises and warning clears.
	h.applyVoiceLevel(voice.LevelSample{Level: 0.85, Sampled: true})
	h.applyVoiceLevel(voice.LevelSample{Level: 1.0, Sampled: true})
	h.applyVoiceLevel(voice.LevelSample{Level: 1.0, Sampled: true})
	h.syncVoiceComposer()
	activeBar := renderBar()
	if strings.Contains(activeBar, "No mic input") || strings.Contains(activeBar, "Listening…") {
		t.Fatalf("expected clean wave without warning after speech detected, got %q", activeBar)
	}
	if strings.Contains(activeBar, "▁▁▁▁▁▁▁") {
		t.Fatalf("expected elevated wave glyphs in %q", activeBar)
	}

	// Unsampled ticks decay smoothly instead of freezing on a peak.
	beforeDecay := h.autoVoice.meterLevel
	h.applyVoiceLevel(voice.LevelSample{Sampled: false})
	h.syncVoiceComposer()
	if decayed := h.autoVoice.meterLevel; decayed >= beforeDecay || decayed <= 0 {
		t.Fatalf("expected smooth decay on unsampled tick, got level=%v (before=%v)", decayed, beforeDecay)
	}

	// Subsequent quiet pause after speech was heard must NOT trigger a false silence warning.
	h.applyVoiceLevel(voice.LevelSample{Level: 0.0, Sampled: true})
	h.syncVoiceComposer()
	if strings.Contains(renderBar(), "No mic input") {
		t.Fatal("pausing mid-sentence after speech was heard should not show No mic input")
	}

	// Final 10 seconds surfaces countdown warning.
	h.autoVoice.recordedAt = time.Now().Add(-(voice.MaxVoiceRecordDuration - 7500*time.Millisecond))
	h.syncVoiceComposer()
	if countdownBar := renderBar(); !strings.Contains(countdownBar, "8s left") && !strings.Contains(countdownBar, "7s left") {
		t.Fatalf("expected final-10s countdown warning, got %q", countdownBar)
	}

	// Narrow widths truncate cleanly without panicking or losing timer badge.
	for _, w := range []int{40, 60, 80} {
		out := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, w), "\n"))
		if !strings.Contains(out, "00:") {
			t.Fatalf("width=%d missing timer badge: %q", w, out)
		}
	}

	// NaN / negative / >1 level inputs clamp safely without panicking.
	if got := renderVoiceWave(math.NaN(), 0); got != "▁▁▁▁▁▁▁" {
		t.Fatalf("renderVoiceWave(NaN) = %q, want flat wave", got)
	}
	if got := renderVoiceWave(-1, 0); got != "▁▁▁▁▁▁▁" {
		t.Fatalf("renderVoiceWave(-1) = %q, want flat wave", got)
	}
	if got := []rune(renderVoiceWave(2, 3)); len(got) != 7 || got[3] < got[0] || got[3] < got[6] {
		t.Fatalf("renderVoiceWave(2) = %q, want 7-bar center-peaked wave", string(got))
	}

	// Cancelling, stopping, recorder crash, and session reset all clear meter state.
	h.cancelVoice("")
	if h.autoVoice.hasLevel || h.autoVoice.heardSpeech || h.autoVoice.meterLevel != 0 {
		t.Fatalf("expected meter reset on cancel: hasLevel=%v heard=%v level=%v", h.autoVoice.hasLevel, h.autoVoice.heardSpeech, h.autoVoice.meterLevel)
	}

	h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubLevelVoiceSession{
		stubVoiceSession: stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"},
	}}
	h.toggleVoice()
	h.stopAndTranscribeVoice(false)
	if h.autoVoice.hasLevel || h.autoVoice.meterLevel != 0 {
		t.Fatal("expected meter reset on stopAndTranscribeVoice")
	}

	h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubLevelVoiceSession{
		stubVoiceSession: stubVoiceSession{stopErr: errors.New("mic crash")},
	}}
	h.toggleVoice()
	h.handleVoiceRecorderExit()
	if h.autoVoice.hasLevel || h.autoVoice.meterLevel != 0 {
		t.Fatal("expected meter reset on handleVoiceRecorderExit")
	}

	h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubLevelVoiceSession{
		stubVoiceSession: stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"},
	}}
	h.toggleVoice()
	h.resetSessionScopedState()
	if h.autoVoice.hasLevel || h.autoVoice.meterLevel != 0 {
		t.Fatal("expected meter reset on resetSessionScopedState")
	}

	// Non-LevelReader session must never show false "No mic input…" past 2.5s.
	h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}}
	h.toggleVoice()
	h.autoVoice.recordedAt = time.Now().Add(-(voiceSilenceWarnAfter + time.Second))
	h.syncVoiceComposer()
	if strings.Contains(renderBar(), "No mic input") {
		t.Fatal("session without LevelReader should stay Listening…")
	}
}

type stubDeviceVoiceRecorder struct {
	stubVoiceRecorder
	devices []voice.InputDevice
	listErr error
	lists   int
}

func (r *stubDeviceVoiceRecorder) ListInputDevices(context.Context) ([]voice.InputDevice, error) {
	r.lists++
	return r.devices, r.listErr
}

func TestHostVoiceDeviceSelectionAndDeskIsolation(t *testing.T) {
	h := newFastTestHost(t, &stubFastBackend{})
	h.engine = tui.New(tui.Options{})
	rec := &stubDeviceVoiceRecorder{
		stubVoiceRecorder: stubVoiceRecorder{avail: true, session: &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}},
		devices: []voice.InputDevice{
			{ID: ":0", Label: "Built-in Mic"},
			{ID: ":1", Label: "AirPods Pro"},
		},
	}
	h.autoVoice.recorder = rec

	// Startup / building panel state must not probe devices.
	_ = h.buildVoicePanelState("", false)
	if rec.lists != 0 {
		t.Fatalf("buildVoicePanelState probed devices eagerly: lists=%d", rec.lists)
	}

	// /voice device :1 persists to user settings and updates suggestion description.
	h.handleVoiceCommand("device :1")
	if got := h.voiceInputDevice(); got != ":1" {
		t.Fatalf("voiceInputDevice() = %q, want :1", got)
	}
	if desc := h.voiceSuggestionDescription("/voice device", ""); !strings.Contains(desc, ":1") {
		t.Fatalf("/voice device suggestion desc = %q, want :1", desc)
	}

	// /voice device opens unified Voice card, loads devices, and preserves panel status across async refresh.
	h.handleVoiceCommand("device")
	if rec.lists != 1 || h.activeOverlay == nil {
		t.Fatalf("expected /voice device to probe once and open overlay, lists=%d overlay=%v", rec.lists, h.activeOverlay != nil)
	}
	if vp, ok := h.activeOverlayComp.(*overlay.VoicePanel); ok {
		st := vp.State()
		st.Status = "Microphone set to AirPods Pro"
		vp.SetState(st)
		h.applyLoadedVoiceDevices(h.autoVoice.deviceLoadSeq, rec.devices, nil, vp)
		if vp.State().Status != "Microphone set to AirPods Pro" {
			t.Fatalf("applyLoadedVoiceDevices wiped in-flight panel status: %q", vp.State().Status)
		}
	}
	if got := h.voiceInputDeviceLabel(":1"); got != "AirPods Pro" {
		t.Fatalf("label after load = %q, want AirPods Pro", got)
	}

	// /voice device reset clears back to system default.
	h.handleVoiceCommand("device reset")
	if got := h.voiceInputDevice(); got != "" {
		t.Fatalf("after reset voiceInputDevice() = %q, want empty", got)
	}

	// Desk isolates voice.inputDevice from trusted project settings.
	h.runOpts.DeskMode = setting.DeskModeHost
	if err := setting.UpdateVoiceInputDeviceAt(":0", setting.ScopeUser); err != nil {
		t.Fatalf("UpdateVoiceInputDeviceAt: %v", err)
	}
	projDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projDir, ".san"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, ".san", "settings.json"), []byte(`{"voice":{"inputDevice":":9"}}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	setting.TrustWorkspaceForSession(projDir)
	reloaded, err := setting.LoadForCwd(projDir)
	if err != nil {
		t.Fatalf("LoadForCwd: %v", err)
	}
	if reloaded.Voice.InputDeviceID() != ":9" {
		t.Fatalf("expected trusted project override :9 in merged settings, got %q", reloaded.Voice.InputDeviceID())
	}
	h.settings = setting.New(reloaded)
	if got := h.voiceInputDevice(); got != ":0" {
		t.Fatalf("Desk leaked project voice.inputDevice override: got %q, want :0", got)
	}

	// Non-Desk project override warning when resetting device back to default.
	h.runOpts.DeskMode = ""
	h.cwd = projDir
	msgProj, isErrProj := h.applyVoiceInputDevice("", false)
	if !isErrProj || !strings.Contains(msgProj, "project settings") {
		t.Fatalf("expected project override warning on reset, got (%q, %v)", msgProj, isErrProj)
	}

	// SAN_VOICE_INPUT override warning when saving a device in user settings.
	h.cwd = t.TempDir()
	t.Setenv("SAN_VOICE_INPUT", ":3")
	msgEnv, isErrEnv := h.applyVoiceInputDevice(":1", false)
	if !isErrEnv || !strings.Contains(msgEnv, "SAN_VOICE_INPUT=:3") {
		t.Fatalf("expected SAN_VOICE_INPUT override warning, got (%q, %v)", msgEnv, isErrEnv)
	}
}

type stubBriefer struct {
	fn    func(context.Context, auto.BriefRequest) (string, error)
	calls int
}

func (b *stubBriefer) Brief(ctx context.Context, req auto.BriefRequest) (string, error) {
	b.calls++
	if b.fn != nil {
		return b.fn(ctx, req)
	}
	return "", nil
}

func enableVoiceSpeak(h *Host, on bool) {
	snap := h.settings.Snapshot()
	snap.Voice.Speak = &on
	h.settings = setting.New(snap)
}

func TestHostProactiveVoiceBriefsAndBargeIn(t *testing.T) {
	h := newFastTestHost(t, &stubFastBackend{})
	sp := &stubVoiceSpeaker{avail: true}
	h.autoVoice.speaker = sp

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	h.autoFast.nowFn = func() time.Time { return now }

	var lastReq auto.BriefRequest
	briefer := &stubBriefer{
		fn: func(_ context.Context, req auto.BriefRequest) (string, error) {
			lastReq = req
			switch req.Kind {
			case auto.BriefTurnDone:
				return "Tests passed across 3 files.", nil
			case auto.BriefTurnError:
				return "Build failed on record.go.", nil
			case auto.BriefPrompt:
				return "Waiting for approval to run git push.", nil
			default:
				return "", nil
			}
		},
	}
	h.autoVoice.brieferFactory = func(llm.ResolvedModel) auto.Briefer { return briefer }

	// Disabled by default (/voice speak off): zero briefer calls and zero speech.
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(25 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if briefer.calls != 0 || len(sp.spoken) != 0 {
		t.Fatalf("speak off must not fire proactive briefs: calls=%d spoken=%v", briefer.calls, sp.spoken)
	}

	enableVoiceSpeak(h, true)

	// Short clean turn (<15s) does not fire a completion brief.
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(5 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if briefer.calls != 0 || len(sp.spoken) != 0 {
		t.Fatalf("short clean turn must not fire brief: calls=%d spoken=%v", briefer.calls, sp.spoken)
	}

	// Long clean turn (>=15s) fires BriefTurnDone via System 1 and speaks it.
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(20 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if briefer.calls != 1 || lastReq.Kind != auto.BriefTurnDone || len(sp.spoken) != 1 || sp.spoken[0] != "Tests passed across 3 files." {
		t.Fatalf("unexpected long-turn brief: calls=%d kind=%q spoken=%v", briefer.calls, lastReq.Kind, sp.spoken)
	}

	// Short failing turn still fires BriefTurnError immediately.
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(2 * time.Second)
	h.finishStreaming(errors.New("upstream 502"), core.Result{StopReason: core.StopError})
	if briefer.calls != 2 || lastReq.Kind != auto.BriefTurnError || len(sp.spoken) != 2 || sp.spoken[1] != "Build failed on record.go." {
		t.Fatalf("unexpected error brief: calls=%d kind=%q spoken=%v", briefer.calls, lastReq.Kind, sp.spoken)
	}

	// Canceled turn never fires a proactive brief.
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(30 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopCanceled})
	if briefer.calls != 2 || len(sp.spoken) != 2 {
		t.Fatalf("canceled turn must not fire brief: calls=%d spoken=%v", briefer.calls, sp.spoken)
	}

	// Docked approval prompt fires BriefPrompt with PromptSummary.
	approval := overlay.NewApproval(&perm.PermissionRequest{
		ToolName: "Bash",
		BashMeta: &perm.BashMetadata{Command: "git push"},
	}, func(overlay.ApprovalChoice) {})
	h.showDockedPrompt(approval)
	if briefer.calls != 3 || lastReq.Kind != auto.BriefPrompt || !strings.Contains(lastReq.PromptSummary, "git push") || len(sp.spoken) != 3 || sp.spoken[2] != "Waiting for approval to run git push." {
		t.Fatalf("unexpected approval brief: calls=%d kind=%q summary=%q spoken=%v", briefer.calls, lastReq.Kind, lastReq.PromptSummary, sp.spoken)
	}

	// Any keypress triggers instant barge-in (stops playback and bumps briefSeq).
	stopsBefore := sp.stops
	seqBefore := h.autoVoice.briefSeq
	h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'a'})
	if sp.stops <= stopsBefore || h.autoVoice.briefSeq == seqBefore {
		t.Fatalf("keypress did not barge in: stops %d->%d, seq %d->%d", stopsBefore, sp.stops, seqBefore, h.autoVoice.briefSeq)
	}

	// Clearing the prompt dismisses it and falls back cleanly when briefer errors on a question prompt.
	h.clearDockedPrompt()
	briefer.fn = func(context.Context, auto.BriefRequest) (string, error) {
		return "", errors.New("fast model unavailable")
	}
	question := overlay.NewQuestion(&tool.QuestionRequest{
		Questions: []tool.Question{{Question: "Keep existing schema?"}},
	}, func(*tool.QuestionResponse) {})
	h.showDockedPrompt(question)
	if len(sp.spoken) != 4 || sp.spoken[3] != "Waiting for user answer: Keep existing schema?" {
		t.Fatalf("expected deterministic fallback brief on error, got spoken=%v", sp.spoken)
	}
	h.clearDockedPrompt()

	// Voice recording active suppresses proactive briefs.
	h.autoVoice.phase = voiceRecording
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(25 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if len(sp.spoken) != 4 {
		t.Fatalf("recording active must suppress proactive briefs: spoken=%v", sp.spoken)
	}
	h.autoVoice.phase = voiceIdle

	// Fixed-model (non-Auto) /voice speak on still speaks deterministic fallback with zero LLM calls.
	h.autoVoice.brieferFactory = nil
	h.activeRoute = ""
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(20 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	if len(sp.spoken) != 5 || sp.spoken[4] != "Finished after 20 seconds." {
		t.Fatalf("expected non-Auto deterministic fallback brief, got spoken=%v", sp.spoken)
	}

	// Empty StopReason (e.g. outbox close) never triggers BriefTurnDone.
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(25 * time.Second)
	h.finishStreaming(nil, core.Result{})
	if len(sp.spoken) != 5 {
		t.Fatalf("empty StopReason must not trigger BriefTurnDone: spoken=%v", sp.spoken)
	}

	// StopError with nil stopErr still triggers BriefTurnError.
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(2 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopError, StopDetail: "rate limited"})
	if len(sp.spoken) != 6 || sp.spoken[5] != "Turn failed: rate limited." {
		t.Fatalf("expected StopError brief, got spoken=%v", sp.spoken)
	}

	// SecretPrompt fires safe BriefPrompt without exposing secret input, and programmatic
	// clearDockedPrompt stops already-playing prompt TTS.
	secret := overlay.NewSecretPrompt("Enter API token", func(string, bool) {})
	h.showDockedPrompt(secret)
	if len(sp.spoken) != 7 || !strings.Contains(sp.spoken[6], "secret input") {
		t.Fatalf("expected safe secret prompt brief, got spoken=%v", sp.spoken)
	}
	stopsBeforeClear := sp.stops
	h.clearDockedPrompt()
	if sp.stops <= stopsBeforeClear || h.autoVoice.speechActive {
		t.Fatalf("clearDockedPrompt must stop active prompt TTS: stops %d->%d active=%v", stopsBeforeClear, sp.stops, h.autoVoice.speechActive)
	}

	// Remote/worker approval includes CallerAgent in PromptSummary.
	remoteApproval := overlay.NewApproval(&perm.PermissionRequest{
		ToolName:    "Bash",
		CallerAgent: "api-worker",
		BashMeta:    &perm.BashMetadata{Command: "deploy.sh"},
	}, func(overlay.ApprovalChoice) {})
	h.showDockedPrompt(remoteApproval)
	if len(sp.spoken) != 8 || !strings.Contains(sp.spoken[7], "api-worker") {
		t.Fatalf("expected remote approval brief with caller agent, got spoken=%v", sp.spoken)
	}
	h.clearDockedPrompt()

	// Queued follow-up suppresses BriefTurnDone.
	h.pendingQueue.push("next step", nil)
	h.maybeSpeakProactiveBrief(auto.BriefRequest{Kind: auto.BriefTurnDone, Elapsed: 20 * time.Second})
	if len(sp.spoken) != 8 {
		t.Fatalf("queued follow-up must suppress BriefTurnDone: spoken=%v", sp.spoken)
	}
	h.pendingQueue = promptQueue{}

	// Async engine path: keypress barge-in cancels in-flight Brief context before delivery,
	// and direct speakVoiceReply preempts any in-flight proactive brief.
	h.engine = tui.New(tui.Options{})
	h.running.Store(true)
	defer h.running.Store(false)
	startedCh := make(chan struct{}, 2)
	canceledCh := make(chan struct{}, 2)
	h.autoVoice.brieferFactory = func(llm.ResolvedModel) auto.Briefer {
		return &stubBriefer{
			fn: func(ctx context.Context, _ auto.BriefRequest) (string, error) {
				startedCh <- struct{}{}
				<-ctx.Done()
				canceledCh <- struct{}{}
				return "", ctx.Err()
			},
		}
	}
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(20 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async Brief to start")
	}
	h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'x'})
	select {
	case <-canceledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("keypress barge-in did not cancel in-flight async Brief context")
	}

	// Direct speakVoiceReply preempts an in-flight proactive brief.
	h.streaming = true
	h.autoFast.startMainTurn()
	now = now.Add(20 * time.Second)
	h.finishStreaming(nil, core.Result{StopReason: core.StopEndTurn})
	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second async Brief to start")
	}
	h.speakVoiceReply("Direct fast answer.")
	select {
	case <-canceledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("speakVoiceReply did not preempt in-flight async Brief")
	}
	if len(sp.spoken) != 9 || sp.spoken[8] != "Direct fast answer." {
		t.Fatalf("expected direct voice reply spoken, got spoken=%v", sp.spoken)
	}
}

func TestHostDeskSystem1SnapshotAlertsAndMemberVoiceFastPath(t *testing.T) {
	t.Setenv("SAN_HOME", t.TempDir())
	h := newFastTestHost(t, &stubFastBackend{})
	h.runOpts.DeskMode = setting.DeskModeHost
	sp := &stubVoiceSpeaker{avail: true}
	h.autoVoice.speaker = sp

	h.deskMode = &deskHostState{
		activePage:   "api",
		spokenAlerts: map[string]bool{},
		members: map[string]desk.Member{
			"api": {
				Name:          "api",
				State:         desk.Working,
				Branch:        "feat/api",
				StatusText:    "go test ./...",
				Transport:     desk.TransportTerminal,
				Terminal:      &desk.TerminalRef{Backend: "rex", PaneID: "p1"},
				TerminalAlive: true,
			},
		},
		recentReports: []desk.Message{
			{From: "web", Subject: "old", Content: "first report"},
			{From: "api", Subject: "tests", Content: "all unit tests passed"},
			{From: "docs", Subject: "readme", Content: "updated guides"},
			{From: "ops", Subject: "deploy", Content: "staging healthy"},
		},
	}

	// Speak off by default: enqueueAttention produces zero spoken alerts.
	h.enqueueAttention(&attentionItem{
		Key:    "conflict:shared.go",
		Kind:   attnConflict,
		Member: "api",
		Title:  "shared.go edited by api and web",
	})
	if len(sp.spoken) != 0 {
		t.Fatalf("speak off must not speak desk alerts: %v", sp.spoken)
	}

	// Snapshot includes DeskActive, DeskPage, DeskAttention, DeskReports (newest first, capped at 3), and Peers.
	snap := h.buildFastSnapshot(false)
	if !snap.DeskActive || snap.DeskPage != "api" {
		t.Fatalf("expected DeskActive=true DeskPage=api, got %+v", snap)
	}
	if len(snap.DeskAttention) != 1 || snap.DeskAttention[0].Kind != "conflict" {
		t.Fatalf("unexpected DeskAttention: %+v", snap.DeskAttention)
	}
	if len(snap.DeskReports) != 3 || snap.DeskReports[0].From != "ops" || snap.DeskReports[2].From != "api" {
		t.Fatalf("expected 3 newest reports newest-first, got %+v", snap.DeskReports)
	}
	if len(snap.Peers) != 1 || snap.Peers[0].Name != "api" {
		t.Fatalf("unexpected Desk peers: %+v", snap.Peers)
	}

	// Enable user-scoped voice.speak (Desk reads UserVoiceSettings).
	if err := setting.UpdateVoiceSpeakAt(true, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateVoiceSpeakAt: %v", err)
	}

	// Repeat enqueue with the same key does not re-speak.
	h.enqueueAttention(&attentionItem{
		Key:    "conflict:shared.go",
		Kind:   attnConflict,
		Member: "api",
		Title:  "shared.go edited by api and web",
	})
	if len(sp.spoken) != 0 {
		t.Fatalf("duplicate attention key must not re-speak: %v", sp.spoken)
	}

	// New worker error speaks once via deterministic fallback (no fast briefer configured).
	h.enqueueAttention(&attentionItem{
		Key:    "err:web:1",
		Kind:   attnError,
		Member: "web",
		Title:  "build failed",
		Detail: "exit status 1",
	})
	if len(sp.spoken) != 1 || sp.spoken[0] != "Error on web: exit status 1." {
		t.Fatalf("expected worker error desk alert spoken, got %v", sp.spoken)
	}

	// Approval and report attention items do not double-speak via BriefDeskAlert.
	h.enqueueAttention(&attentionItem{Key: "approval:a1", Kind: attnApproval, Member: "api", Title: "git push"})
	h.enqueueAttention(&attentionItem{Key: "report:r1", Kind: attnReport, Member: "api", Title: "done"})
	if len(sp.spoken) != 1 {
		t.Fatalf("approval/report attention items must not fire BriefDeskAlert: %v", sp.spoken)
	}

	// Clearing attention allows re-announcing if the alert re-occurs later.
	h.resolveAttentionForMember("web", attnError)
	h.enqueueAttention(&attentionItem{
		Key:    "err:web:1",
		Kind:   attnError,
		Member: "web",
		Detail: "lint failed",
	})
	if len(sp.spoken) != 2 || sp.spoken[1] != "Error on web: lint failed." {
		t.Fatalf("expected re-raised worker error spoken after resolve, got %v", sp.spoken)
	}

	// Hydration suppresses stale startup overlaps without blocking or speaking.
	h.deskMode.hydrating = true
	h.syncAttentionFromPoll([]desk.FileOverlap{{Path: "boot.go", Members: []string{"api", "web"}}}, time.Now())
	h.deskMode.hydrating = false
	if len(sp.spoken) != 2 {
		t.Fatalf("hydration must not speak stale startup overlaps: %v", sp.spoken)
	}

	// syncAttentionFromPoll prunes spokenAlerts when an overlap clears so a later recurrence speaks again.
	h.syncAttentionFromPoll(nil, time.Now())
	h.syncAttentionFromPoll([]desk.FileOverlap{{Path: "boot.go", Members: []string{"api", "web"}}}, time.Now())
	if len(sp.spoken) != 3 || !strings.Contains(sp.spoken[2], "File overlap on boot.go") || !strings.Contains(sp.spoken[2], "api, web") {
		t.Fatalf("expected re-occurring file overlap to speak with members, got %v", sp.spoken)
	}

	// Multiple alerts in one poll batch coalesce into one brief instead of clobbering each other,
	// and still deliver while an assist/auto wakeup turn is streaming.
	h.streaming = true
	h.deskMode.batchingAlerts = true
	h.enqueueAttention(&attentionItem{Key: "err:ops:1", Kind: attnError, Member: "ops", Detail: "crash"})
	h.enqueueAttention(&attentionItem{Key: "fuse:desk", Kind: attnFuse, Title: "Desk AI auto-wakeup paused: rapid event loop"})
	h.deskMode.batchingAlerts = false
	h.flushPendingDeskAlerts()
	if len(sp.spoken) != 4 || !strings.Contains(sp.spoken[3], "Desk AI auto-wakeup paused") || !strings.Contains(sp.spoken[3], "+1 more") {
		t.Fatalf("expected coalesced batch alert while streaming, got %v", sp.spoken)
	}
	h.streaming = false

	// clearDeskFuseAttention clears spokenAlerts so a later fuse alert can speak again.
	h.clearDeskFuseAttention()
	h.enqueueAttention(&attentionItem{Key: "fuse:desk", Kind: attnFuse, Title: "Desk AI auto-wakeup paused: error streak"})
	if len(sp.spoken) != 5 || !strings.Contains(sp.spoken[4], "error streak") {
		t.Fatalf("expected fuse alert to re-announce after clearDeskFuseAttention, got %v", sp.spoken)
	}

	// Viewing a member page bypasses single-hop audio triage and transcribes directly.
	if err := setting.UpdateVoiceEnabledAt(true, setting.ScopeUser); err != nil {
		t.Fatalf("UpdateVoiceEnabledAt: %v", err)
	}
	sess := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
	h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess}
	tr := &stubVoiceTranscriber{text: "run go test"}
	h.autoVoice.transcriber = tr
	deciderCalls := 0
	h.autoVoice.audioDecider = &stubAudioDecider{
		idleFn: func(context.Context, auto.IdleRequest, []byte, string) (auto.AudioDecision, error) {
			deciderCalls++
			return auto.AudioDecision{}, nil
		},
	}
	h.autoVoice.phase = voiceRecording
	h.autoVoice.recording = sess
	h.stopAndTranscribeVoice(false)
	if deciderCalls != 0 || tr.calls != 1 {
		t.Fatalf("member-page voice should bypass single-hop triage: deciderCalls=%d tr.calls=%d", deciderCalls, tr.calls)
	}

	// Switching Desk pages mid-transcription safely puts transcript into composer instead of mis-routing.
	sess2 := &stubVoiceSession{audio: []byte("wav"), mime: "audio/wav"}
	h.autoVoice.recorder = &stubVoiceRecorder{avail: true, session: sess2}
	h.autoVoice.transcriber = &stubVoiceTranscriberFunc{
		fn: func(context.Context, []byte, string) (string, string, error) {
			// Simulate user switching from @api to @web while transcribing.
			h.deskMode.activePage = "web"
			return "check api logs", "fast-1", nil
		},
	}
	h.deskMode.activePage = "api"
	h.view.Composer.SetText("")
	h.autoVoice.phase = voiceRecording
	h.autoVoice.recording = sess2
	h.stopAndTranscribeVoice(false)
	if got := h.view.Composer.Text(); got != "check api logs" {
		t.Fatalf("page drift mid-transcription must fill composer instead of mis-routing, got %q", got)
	}
}

type stubVoiceTranscriberFunc struct {
	fn func(context.Context, []byte, string) (string, string, error)
}

func (f *stubVoiceTranscriberFunc) Transcribe(ctx context.Context, audio []byte, mime string) (string, string, error) {
	return f.fn(ctx, audio, mime)
}

type stubDuplexAudio struct {
	in  voice.InputStream
	out voice.OutputStream
}

func (d *stubDuplexAudio) OpenInput(context.Context) (voice.InputStream, error) {
	return d.in, nil
}
func (d *stubDuplexAudio) OpenOutput(context.Context, int) (voice.OutputStream, error) {
	return d.out, nil
}
func (d *stubDuplexAudio) Available() bool     { return true }
func (d *stubDuplexAudio) BackendName() string { return "stub-duplex" }

type stubHostRealtimeInput struct {
	ch chan []byte
}

func (i *stubHostRealtimeInput) ReadFrame(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case b, ok := <-i.ch:
		if !ok {
			return nil, context.Canceled
		}
		return b, nil
	}
}
func (i *stubHostRealtimeInput) ReadLevel() voice.LevelSample {
	return voice.LevelSample{Level: 0.25, Sampled: true}
}
func (i *stubHostRealtimeInput) Close() error { return nil }

type stubHostRealtimeOutput struct {
	mu      sync.Mutex
	active  bool
	flushed int
	writeCh chan struct{}
}

func (o *stubHostRealtimeOutput) WritePCM([]byte) error {
	o.mu.Lock()
	o.active = true
	o.mu.Unlock()
	if o.writeCh != nil {
		select {
		case o.writeCh <- struct{}{}:
		default:
		}
	}
	return nil
}
func (o *stubHostRealtimeOutput) Flush() error {
	o.mu.Lock()
	o.flushed++
	o.active = false
	o.mu.Unlock()
	return nil
}
func (o *stubHostRealtimeOutput) Active() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.active
}
func (o *stubHostRealtimeOutput) Close() error { return nil }

type stubHostRealtimeSession struct {
	mu         sync.Mutex
	events     chan auto.RealtimeEvent
	texts      []string
	interrupts int
	toolCh     chan string
	closed     bool
}

func (s *stubHostRealtimeSession) SendAudio(context.Context, []byte) error { return nil }
func (s *stubHostRealtimeSession) SendText(_ context.Context, text string) error {
	s.mu.Lock()
	s.texts = append(s.texts, text)
	s.mu.Unlock()
	return nil
}
func (s *stubHostRealtimeSession) SendToolResult(_ context.Context, callID, _ string, _ map[string]any) error {
	s.toolCh <- callID
	return nil
}
func (s *stubHostRealtimeSession) Interrupt(context.Context) error {
	s.mu.Lock()
	s.interrupts++
	s.mu.Unlock()
	return nil
}
func (s *stubHostRealtimeSession) Events() <-chan auto.RealtimeEvent { return s.events }
func (s *stubHostRealtimeSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.events)
	}
	return nil
}

func TestHostRealtimeVoiceLifecycleAndBargeIn(t *testing.T) {
	h := newFastTestHost(t, &stubFastBackend{})
	out := &stubHostRealtimeOutput{writeCh: make(chan struct{}, 2)}
	h.autoVoice.duplex = &stubDuplexAudio{
		in:  &stubHostRealtimeInput{ch: make(chan []byte, 2)},
		out: out,
	}

	// Default opener fails cleanly when no Google/Vertex credentials are configured.
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GCE_METADATA_HOST", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", t.TempDir()+"/missing.json")
	h.handleVoiceCommand("live on")
	if h.realtimeVoiceActive() {
		t.Fatal("expected realtime inactive when credentials are missing")
	}

	// Stopping while connecting clears realtimeOpening and refreshes status cleanly.
	h.autoVoice.realtimeOpening = true
	h.stopRealtimeVoice()
	if h.autoVoice.realtimeOpening {
		t.Fatal("expected realtimeOpening cleared on stopRealtimeVoice")
	}

	sess := &stubHostRealtimeSession{
		events: make(chan auto.RealtimeEvent, 8),
		toolCh: make(chan string, 4),
	}
	var gotTools int
	h.autoVoice.realtimeOpener = func(_ context.Context, _ string, tools []ai.Schema) (auto.RealtimeSession, error) {
		gotTools = len(tools)
		return sess, nil
	}

	h.handleVoiceCommand("live on")
	if !h.realtimeVoiceActive() || gotTools != 4 {
		t.Fatalf("expected realtime active with 4 tools: active=%v tools=%d", h.realtimeVoiceActive(), gotTools)
	}

	// Updating echo guard mid-session updates the active EchoGuardedInput live.
	h.handleVoiceCommand("live headphones")
	if h.autoVoice.echoMode != voice.EchoGuardHeadphones {
		t.Fatalf("expected EchoGuardHeadphones, got %v", h.autoVoice.echoMode)
	}

	// Proactive brief injects into live session even when OS speak is off.
	h.maybeSpeakProactiveBrief(auto.BriefRequest{
		Kind:        auto.BriefTurnError,
		ErrorDetail: "build failed",
	})
	sess.mu.Lock()
	gotTexts := append([]string(nil), sess.texts...)
	sess.mu.Unlock()
	if len(gotTexts) != 1 || !strings.Contains(gotTexts[0], "[system update]") {
		t.Fatalf("expected proactive brief injected into realtime session, got %v", gotTexts)
	}

	// Keypress when assistant is silent does NOT send spurious WebSocket interrupts.
	h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'a'})
	sess.mu.Lock()
	silentInterrupts := sess.interrupts
	sess.mu.Unlock()
	if silentInterrupts != 0 {
		t.Fatalf("expected 0 interrupts when silent, got %d", silentInterrupts)
	}

	// Once assistant audio is playing, keypress triggers barge-in interrupt & flush.
	sess.events <- auto.RealtimeEvent{Type: auto.RealtimeEventAssistantAudio, Audio: []byte{1, 2, 3, 4}}
	select {
	case <-out.writeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for assistant audio")
	}
	h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'b'})
	sess.mu.Lock()
	gotInterrupts := sess.interrupts
	sess.mu.Unlock()
	out.mu.Lock()
	gotFlushes := out.flushed
	out.mu.Unlock()
	if gotInterrupts != 1 || gotFlushes == 0 {
		t.Fatalf("expected barge-in interrupt & flush while speaking: interrupts=%d flushes=%d", gotInterrupts, gotFlushes)
	}

	// /voice stop stops the active live session cleanly.
	h.handleVoiceCommand("stop")
	if h.realtimeVoiceActive() {
		t.Fatal("expected realtime stopped after /voice stop")
	}
}

type fakeSDKRealtimeSession struct {
	events       chan realtime.Event
	sentText     string
	sentEndTurn  bool
	toolID       string
	toolName     string
	toolResponse map[string]any
	closed       bool
}

func (f *fakeSDKRealtimeSession) SendAudio(context.Context, []byte) error { return nil }
func (f *fakeSDKRealtimeSession) SendText(_ context.Context, text string, endOfTurn bool) error {
	f.sentText = text
	f.sentEndTurn = endOfTurn
	return nil
}
func (f *fakeSDKRealtimeSession) SendToolResult(_ context.Context, callID, name string, result map[string]any) error {
	f.toolID = callID
	f.toolName = name
	f.toolResponse = result
	return nil
}
func (f *fakeSDKRealtimeSession) Interrupt(context.Context) error { return nil }
func (f *fakeSDKRealtimeSession) Events() <-chan realtime.Event   { return f.events }
func (f *fakeSDKRealtimeSession) Close() error {
	if !f.closed {
		f.closed = true
		close(f.events)
	}
	return nil
}

func TestSDKRealtimeAdapterTranslatesEventsAndToolResults(t *testing.T) {
	sdkSess := &fakeSDKRealtimeSession{events: make(chan realtime.Event, 8)}
	adapter := newSDKRealtimeAdapter(sdkSess)

	sdkSess.events <- realtime.Event{Type: realtime.EventUserTranscript, Text: "hello"}
	sdkSess.events <- realtime.Event{Type: realtime.EventAssistantAudio, Audio: []byte{7, 8}}
	sdkSess.events <- realtime.Event{Type: realtime.EventToolCall, ToolCall: &realtime.ToolCall{
		ID:   "c1",
		Name: auto.RealtimeToolDelegate,
		Args: map[string]any{"instruction": "run tests"},
	}}
	sdkSess.events <- realtime.Event{Type: realtime.EventSessionResumption, ResumptionHandle: "h1", Resumable: true}
	sdkSess.events <- realtime.Event{Type: realtime.EventInterrupted}

	if err := adapter.SendText(context.Background(), "update"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	if err := adapter.SendToolResult(context.Background(), "c1", auto.RealtimeToolDelegate, map[string]any{"status": "ok"}); err != nil {
		t.Fatalf("SendToolResult: %v", err)
	}
	if sdkSess.sentText != "update" || !sdkSess.sentEndTurn {
		t.Fatalf("unexpected SendText forwarding: text=%q end=%v", sdkSess.sentText, sdkSess.sentEndTurn)
	}
	if sdkSess.toolID != "c1" || sdkSess.toolName != auto.RealtimeToolDelegate {
		t.Fatalf("unexpected SendToolResult forwarding: id=%q name=%q", sdkSess.toolID, sdkSess.toolName)
	}

	var got []auto.RealtimeEventType
	for range 4 {
		ev := <-adapter.Events()
		got = append(got, ev.Type)
	}
	want := []auto.RealtimeEventType{
		auto.RealtimeEventUserTranscript,
		auto.RealtimeEventAssistantAudio,
		auto.RealtimeEventToolCall,
		auto.RealtimeEventInterrupted,
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("double Close: %v", err)
	}
}
