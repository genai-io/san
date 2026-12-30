package tui

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/blink"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go/term"
)

type voiceState uint8

const (
	voiceIdle voiceState = iota
	voiceRecording
	voiceTranscribing
)

func (h *Host) blinkSpeakEnabled() bool {
	if h.isDeskHost() {
		return setting.UserBlinkSettings().SpeakEnabled()
	}
	return h.settings != nil && h.settings.BlinkSpeak()
}

func (h *Host) voiceRecorderInstance() blink.Recorder {
	if h.voiceRecorder == nil {
		h.voiceRecorder = blink.NewOSRecorder()
	}
	return h.voiceRecorder
}

func (h *Host) blinkVoiceSettings() *setting.Data {
	if h.isDeskHost() {
		d := setting.NewData()
		if cfg := setting.UserModelSlot(setting.SlotBlink); !cfg.IsZero() {
			d.Models = map[setting.ModelSlot]setting.ModelConfig{setting.SlotBlink: cfg}
		}
		return d
	}
	if h.settings == nil {
		return nil
	}
	return h.settings.Snapshot()
}

// blinkVoiceAvailable reports whether Blink is enabled AND the selected Fast
// model (System 1, models.blink) supports native audio input. Text-only fast
// models never expose voice mode.
func (h *Host) blinkVoiceAvailable() bool {
	if !h.blinkEnabled() {
		return false
	}
	if h.voiceTranscriber != nil {
		return true
	}
	if _, ok := h.resolveBlinkTarget(); !ok {
		return false
	}
	return llm.SupportsBlinkVoice(h.blinkVoiceSettings())
}

// voiceTranscriberInstance returns an injected test transcriber or constructs a
// fresh GeminiTranscriber on demand without latching h.voiceTranscriber non-nil.
func (h *Host) voiceTranscriberInstance() blink.Transcriber {
	if h.voiceTranscriber != nil {
		return h.voiceTranscriber
	}
	return &blink.GeminiTranscriber{
		Settings: h.blinkVoiceSettings,
	}
}

func (h *Host) voiceSpeakerInstance() blink.Speaker {
	if h.voiceSpeaker == nil {
		h.voiceSpeaker = blink.NewOSSpeaker()
	}
	return h.voiceSpeaker
}

func (h *Host) stopBlinkSpeech() {
	if h.voiceSpeaker != nil {
		h.voiceSpeaker.Stop()
	}
}

func (h *Host) speakBlinkReply(text string) {
	if !h.blinkSpeakEnabled() || strings.TrimSpace(text) == "" {
		return
	}
	sp := h.voiceSpeakerInstance()
	if !sp.Available() {
		return
	}
	_ = sp.Speak(h.sessionBackgroundContext(), text)
}

func (h *Host) setBlinkSpeak(enable bool) {
	if !enable {
		h.stopBlinkSpeech()
	}
	if err := setting.UpdateBlinkSpeakAt(enable, setting.ScopeUser); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to save voice reply setting: %v", err))
		return
	}
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	effective := h.blinkSpeakEnabled()
	if effective != enable {
		h.addAnnotation(chat.AnnotationWarning, "Saved voice reply setting to user settings, but project settings currently override it.")
	} else if enable {
		h.addAnnotation(chat.AnnotationSuccess, "Voice replies on")
	} else {
		h.addAnnotation(chat.AnnotationInfo, "Voice replies off")
	}
	h.refreshStatus()
	h.redraw()
}

func (h *Host) voiceCancelMessage() string {
	if h.voiceState == voiceTranscribing {
		return "Voice transcription cancelled"
	}
	return "Recording cancelled"
}

func (h *Host) handleVoiceCommand(rawArgs string) {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(rawArgs)))
	if len(fields) == 0 {
		h.toggleBlinkVoice()
		return
	}
	switch fields[0] {
	case "start", "toggle", "on", "mic", "ptt":
		h.toggleBlinkVoice()
	case "stop", "cancel", "off":
		if h.voiceState != voiceIdle {
			h.cancelBlinkVoice(h.voiceCancelMessage())
		} else {
			h.stopBlinkSpeech()
		}
	case "speak", "tts":
		if len(fields) == 1 {
			h.setBlinkSpeak(!h.blinkSpeakEnabled())
			return
		}
		switch fields[1] {
		case "on", "enable":
			h.setBlinkSpeak(true)
		case "off", "disable":
			h.setBlinkSpeak(false)
		default:
			h.addAnnotation(chat.AnnotationInfo, "Usage: /voice speak [on|off]")
		}
	default:
		h.addAnnotation(chat.AnnotationInfo, "Usage: /voice [speak on|off]")
	}
}

func (h *Host) handleVoiceKey(e term.KeyEvent) bool {
	key := strings.ToLower(e.String())
	if key == "ctrl+y" {
		if h.voiceState == voiceIdle && !h.blinkVoiceAvailable() {
			return false
		}
		h.toggleBlinkVoice()
		return true
	}
	switch h.voiceState {
	case voiceRecording:
		switch {
		case e.Code == term.KeyEnter && !e.Mod.Has(term.ModShift) && !e.Mod.Has(term.ModAlt):
			h.stopAndTranscribeVoice(false)
			return true
		case e.Code == term.KeyTab && !e.Mod.Has(term.ModShift):
			h.stopAndTranscribeVoice(true)
			return true
		case e.Code == term.KeyEscape || key == "ctrl+c":
			h.cancelBlinkVoice("Recording cancelled")
			return true
		default:
			// Prevent stray typing from modifying the preserved draft while recording.
			return true
		}
	case voiceTranscribing:
		if e.Code == term.KeyEscape {
			h.cancelBlinkVoice("Voice transcription cancelled")
			return true
		}
		return false
	}
	return false
}

func (h *Host) toggleBlinkVoice() {
	switch h.voiceState {
	case voiceIdle:
		h.startVoiceRecording()
	case voiceRecording:
		h.stopAndTranscribeVoice(false)
	case voiceTranscribing:
		h.cancelBlinkVoice("Voice transcription cancelled")
	}
}

func missingRecorderHint() string {
	switch runtime.GOOS {
	case "darwin":
		return "Voice recording requires ffmpeg (`brew install ffmpeg`) or sox (`brew install sox`)."
	case "windows":
		return "Voice recording requires ffmpeg (`winget install Gyan.FFmpeg`)."
	default:
		return "Voice recording requires sox, alsa-utils (arecord), or ffmpeg."
	}
}

func (h *Host) startVoiceRecording() {
	if !h.blinkEnabled() {
		h.addAnnotation(chat.AnnotationInfo, "Voice requires Auto mode (or /blink on) with an audio-capable Fast model.")
		h.redraw()
		return
	}
	if !h.blinkVoiceAvailable() {
		h.addAnnotation(chat.AnnotationInfo, "Current Fast model (System 1) is text-only. Pick an audio-capable Gemini model in /models → Auto to enable voice.")
		h.redraw()
		return
	}
	h.stopBlinkSpeech()
	rec := h.voiceRecorderInstance()
	if !rec.Available() {
		h.addAnnotation(chat.AnnotationWarning, missingRecorderHint())
		h.redraw()
		return
	}
	sess, err := rec.Start(h.sessionBackgroundContext())
	if err != nil {
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Failed to start voice recording: %v", err))
		h.redraw()
		return
	}

	if h.view != nil && h.view.Suggestions != nil {
		h.view.Suggestions.Clear()
	}
	h.stopVoiceTicker()
	h.voiceSeq++
	seq := h.voiceSeq
	h.voiceState = voiceRecording
	h.voiceRec = sess
	h.voiceRecStart = time.Now()
	h.voicePulse = false
	h.syncVoiceComposer()
	h.clearVoiceStatus()

	if h.isRunning() {
		stopTick := make(chan struct{})
		h.voiceTickStop = stopTick
		owner := h.session
		engineDone := h.engine.Done()
		go func() {
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopTick:
					return
				case <-engineDone:
					return
				case <-ticker.C:
					h.engine.Update(func() {
						if h.session != owner || h.voiceSeq != seq || h.voiceState != voiceRecording {
							return
						}
						if time.Since(h.voiceRecStart) >= blink.MaxVoiceRecordDuration {
							h.stopAndTranscribeVoice(false)
							return
						}
						h.voicePulse = !h.voicePulse
						h.syncVoiceComposer()
						h.redraw()
					})
				}
			}
		}()
	}
}

func (h *Host) stopVoiceTicker() {
	if h.voiceTickStop != nil {
		close(h.voiceTickStop)
		h.voiceTickStop = nil
	}
}

func (h *Host) syncVoiceComposer() {
	if h.view == nil || h.view.Composer == nil {
		return
	}
	switch h.voiceState {
	case voiceRecording:
		elapsed := time.Since(h.voiceRecStart)
		if elapsed < 0 {
			elapsed = 0
		}
		secs := int(elapsed.Seconds())
		dot := "●"
		if h.voicePulse {
			dot = "○"
		}
		h.view.Composer.SetVoiceIndicator(chat.VoiceIndicator{
			Active: true,
			Badge:  fmt.Sprintf("%s REC %02d:%02d", dot, secs/60, secs%60),
			Label:  "Listening…",
			Hint:   "Enter send · Tab fill · Esc cancel",
		})
	default:
		// Both idle and transcribing keep the normal composer unlocked; during
		// transcription, progress spins above the separator in view.Wait.
		h.view.Composer.SetVoiceIndicator(chat.VoiceIndicator{})
		if h.blinkVoiceAvailable() {
			h.view.Composer.SetVoiceReadyHint("◎ Ctrl+Y voice")
		} else {
			h.view.Composer.SetVoiceReadyHint("")
		}
	}
}

func (h *Host) startVoiceWait(fillDraft bool) {
	if h.view == nil || h.view.Wait == nil {
		return
	}
	if h.compacting || h.branchSummarizing || h.routing {
		return
	}
	if h.view.Wait.Active() && h.view.Wait.HasExplicitLabel() && h.view.Wait.Label() != h.voiceWaitLabel {
		return
	}
	label := "Transcribing…"
	if fillDraft {
		label = "Transcribing to input…"
	}
	h.voiceWaitLabel = label
	h.view.Wait.Start(label)
}

func (h *Host) clearVoiceWait() {
	expected := h.voiceWaitLabel
	if expected == "" {
		return
	}
	h.voiceWaitLabel = ""
	if h.view == nil || h.view.Wait == nil {
		return
	}
	if !h.view.Wait.Active() || h.view.Wait.Label() != expected {
		return
	}
	if h.streaming && !h.routing && len(h.activeTools) == 0 && h.activeAssistant == nil {
		h.view.Wait.Start("")
	} else {
		h.view.Wait.Stop()
	}
}

// syncVoiceCapability reconciles active voice state and composer hints after
// model/provider/settings/workspace changes.
func (h *Host) syncVoiceCapability() {
	if !h.blinkVoiceAvailable() {
		h.stopAllBlinkVoice()
		return
	}
	h.syncVoiceComposer()
}

func (h *Host) clearVoiceStatus() {
	h.statusSeq++
	h.statusMsg = ""
	h.refreshStatus()
	h.redraw()
}

func (h *Host) showVoiceStatus(msg string) {
	if msg == "" {
		h.clearVoiceStatus()
		return
	}
	if h.isRunning() {
		h.showStatus(msg)
		return
	}
	h.statusSeq++
	h.statusMsg = msg
	h.refreshStatus()
	h.redraw()
}

func (h *Host) stopAndTranscribeVoice(fillDraft bool) {
	if h.voiceState != voiceRecording || h.voiceRec == nil {
		return
	}
	h.stopVoiceTicker()
	rec := h.voiceRec
	h.voiceRec = nil
	h.voiceSeq++
	seq := h.voiceSeq
	owner := h.session

	transCtx, cancel := context.WithCancel(h.sessionBackgroundContext())
	h.voiceState = voiceTranscribing
	h.voiceFillDraft = fillDraft
	h.voiceCancel = cancel
	h.syncVoiceComposer()
	h.startVoiceWait(fillDraft)
	h.redraw()

	transcriber := h.voiceTranscriberInstance()
	run := func() {
		defer cancel()
		audio, mimeType, stopErr := rec.Stop()
		var (
			text string
			err  error
		)
		if stopErr != nil {
			err = stopErr
		} else {
			text, _, err = transcriber.Transcribe(transCtx, audio, mimeType)
		}

		finish := func() {
			if h.session != owner || h.voiceSeq != seq {
				return
			}
			fill := h.voiceFillDraft
			h.voiceState = voiceIdle
			h.voiceFillDraft = false
			h.voiceCancel = nil
			h.clearVoiceWait()
			h.syncVoiceComposer()
			h.clearVoiceStatus()

			if err != nil {
				if !errors.Is(err, context.Canceled) {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Voice: %v", err))
					h.redraw()
				}
				return
			}
			text = strings.TrimSpace(text)
			if text == "" {
				h.showVoiceStatus("No speech detected")
				return
			}
			if fill {
				h.fillComposerWithVoiceTranscript(text)
				return
			}
			h.submitVoiceTranscript(text)
		}
		if h.isRunning() {
			h.engine.Update(finish)
		} else {
			finish()
		}
	}

	if !h.isRunning() {
		run()
		return
	}
	go run()
}

func (h *Host) fillComposerWithVoiceTranscript(text string) {
	if h.view == nil || h.view.Composer == nil {
		return
	}
	h.clearPromptSuggestion()
	h.view.Composer.ClearSelection()
	existing := h.view.Composer.Text()
	if strings.TrimSpace(existing) == "" {
		h.view.Composer.SetText(text)
	} else {
		sep := " "
		if strings.HasSuffix(existing, " ") || strings.HasSuffix(existing, "\n") {
			sep = ""
		}
		h.view.Composer.SetText(existing + sep + text)
	}
	h.updateSlashSuggestions(h.view.Composer.Text())
	h.redraw()
}

func (h *Host) submitVoiceTranscript(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	h.stopBlinkSpeech()
	h.clearPromptSuggestion()

	if h.activeOverlay != nil || h.promptActive() {
		h.fillComposerWithVoiceTranscript(text)
		h.showVoiceStatus("Voice transcript added to input")
		return
	}

	if h.handleDeskDirectSubmission(text) {
		h.recordInputHistory(text, true)
		return
	}
	if h.foregroundBusy() {
		if !strings.HasPrefix(text, "/") && h.handleBusyBlink(text, true) {
			return
		}
		h.pendingQueue.push(text, nil)
		h.refreshQueuePreview()
		h.redraw()
		return
	}
	h.executeSubmissionWithVoice(text, true, false, true)
}

func (h *Host) cancelBlinkVoice(statusMsg string) {
	if h.voiceState == voiceIdle && h.voiceRec == nil && h.voiceCancel == nil {
		return
	}
	h.stopVoiceTicker()
	h.voiceSeq++
	if h.voiceRec != nil {
		rec := h.voiceRec
		h.voiceRec = nil
		_ = rec.Cancel()
	}
	if h.voiceCancel != nil {
		h.voiceCancel()
		h.voiceCancel = nil
	}
	h.voiceState = voiceIdle
	h.voiceFillDraft = false
	h.clearVoiceWait()
	h.syncVoiceComposer()
	if statusMsg != "" {
		h.showVoiceStatus(statusMsg)
	} else {
		h.redraw()
	}
}

func (h *Host) stopAllBlinkVoice() {
	h.stopBlinkSpeech()
	h.stopVoiceTicker()
	h.voiceSeq++
	if h.voiceRec != nil {
		rec := h.voiceRec
		h.voiceRec = nil
		_ = rec.Cancel()
	}
	if h.voiceCancel != nil {
		h.voiceCancel()
		h.voiceCancel = nil
	}
	h.voiceState = voiceIdle
	h.voiceFillDraft = false
	h.clearVoiceWait()
	h.syncVoiceComposer()
}
