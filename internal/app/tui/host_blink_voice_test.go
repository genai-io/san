package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/blink"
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

	// First Ctrl+G starts recording and interrupts any active speech.
	if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'g', Mod: term.ModCtrl}) {
		t.Fatal("Ctrl+G should be handled")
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

	// Second Ctrl+G stops recording, transcribes, runs Blink REPLY, and speaks reply aloud.
	if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'g', Mod: term.ModCtrl}) {
		t.Fatal("second Ctrl+G should stop & send")
	}
	if !sess.stopped || tr.calls != 1 || h.voiceState != voiceIdle {
		t.Fatalf("after stop: stopped=%v trCalls=%d state=%v", sess.stopped, tr.calls, h.voiceState)
	}
	if len(sp.spoken) != 1 || sp.spoken[0] != "Go 1.21 added sync.OnceFunc." {
		t.Fatalf("spoken = %v, want Blink reply spoken once", sp.spoken)
	}
	if got := h.view.Composer.Text(); got != "draft text" {
		t.Fatalf("composer draft = %q, want preserved", got)
	}
	idleOut := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if strings.Contains(idleOut, "REC") || !strings.Contains(idleOut, "draft text") {
		t.Fatalf("expected composer to restore draft after voice ends, got %q", idleOut)
	}

	// Typed Blink reply must stay silent (no TTS).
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

	t.Run("busy voice reply speaks unless /blink speak off", func(t *testing.T) {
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

		h.handleBlinkCommand("speak off")
		if h.blinkSpeakEnabled() {
			t.Fatal("expected blink speak off")
		}

		// Enter stops recording & sends while recording.
		h.toggleBlinkVoice()
		if !h.handleGlobalKey(term.KeyEvent{Code: term.KeyEnter}) {
			t.Fatal("Enter while recording should stop & send")
		}
		if len(sp.spoken) != 0 {
			t.Fatalf("muted speaker should not speak, got %v", sp.spoken)
		}

		// Turn speak back on and verify busy reply is spoken.
		h.handleBlinkCommand("speak on")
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
		if strings.Contains(out, "Ctrl+G voice") {
			t.Fatalf("text-only fast model should not show voice hint, got %q", out)
		}
		if h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'g', Mod: term.ModCtrl}) {
			t.Fatal("Ctrl+G should not trigger recording for a text-only fast model")
		}

		// Switch Fast model (System 1) to Gemini: voice becomes available and idle composer shows hint.
		snap := h.settings.Snapshot()
		snap.Models[setting.SlotBlink] = setting.ModelConfig{Model: "google:api_key/gemini-2.5-flash"}
		h.settings = setting.New(snap)
		if !h.blinkVoiceAvailable() {
			t.Fatal("expected Gemini fast model to enable voice")
		}
		h.syncVoiceComposer()
		outVoice := ansi.Strip(strings.Join(h.view.Composer.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
		if !strings.Contains(outVoice, "Ctrl+G voice") {
			t.Fatalf("Gemini fast model should show idle voice hint in composer, got %q", outVoice)
		}
	})
}
