package tui

import (
	"context"
	"errors"
	"fmt"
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
	return h.settings == nil || h.settings.BlinkSpeak()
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
	return llm.SupportsBlinkVoice(h.blinkVoiceSettings())
}

func (h *Host) voiceTranscriberInstance() blink.Transcriber {
	if h.voiceTranscriber == nil {
		h.voiceTranscriber = &blink.GeminiTranscriber{
			Settings: h.blinkVoiceSettings,
		}
	}
	return h.voiceTranscriber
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
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to save Blink speak setting: %v", err))
		return
	}
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	if enable {
		h.addAnnotation(chat.AnnotationSuccess, "Blink voice replies on")
	} else {
		h.addAnnotation(chat.AnnotationInfo, "Blink voice replies off")
	}
	h.refreshStatus()
	h.redraw()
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
			h.stopAndTranscribeVoice()
			return true
		case e.Code == term.KeyEscape || key == "ctrl+c":
			h.cancelBlinkVoice("Recording cancelled")
			return true
		default:
			// Prevent stray typing from modifying the preserved draft while recording.
			return true
		}
	case voiceTranscribing:
		if e.Code == term.KeyEscape || key == "ctrl+c" {
			h.cancelBlinkVoice("Voice transcription cancelled")
			return true
		}
	}
	return false
}

func (h *Host) toggleBlinkVoice() {
	switch h.voiceState {
	case voiceIdle:
		h.startVoiceRecording()
	case voiceRecording:
		h.stopAndTranscribeVoice()
	case voiceTranscribing:
		h.cancelBlinkVoice("Voice transcription cancelled")
	}
}

func (h *Host) startVoiceRecording() {
	if !h.blinkEnabled() {
		h.addAnnotation(chat.AnnotationInfo, "Enable Blink first (/blink on) to use voice.")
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
		h.addAnnotation(chat.AnnotationWarning, "Voice recording requires ffmpeg (`brew install ffmpeg`) or sox (`brew install sox`).")
		h.redraw()
		return
	}
	sess, err := rec.Start(h.sessionBackgroundContext())
	if err != nil {
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Failed to start voice recording: %v", err))
		h.redraw()
		return
	}

	h.voiceSeq++
	seq := h.voiceSeq
	h.voiceState = voiceRecording
	h.voiceRec = sess
	h.voiceRecStart = time.Now()
	h.voicePulse = false
	h.syncVoiceComposer()
	h.setVoiceStatus("")

	if h.engine != nil {
		stopTick := make(chan struct{})
		h.voiceTickStop = stopTick
		owner := h.session
		go func() {
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopTick:
					return
				case <-ticker.C:
					h.engine.Update(func() {
						if h.session != owner || h.voiceSeq != seq || h.voiceState != voiceRecording {
							return
						}
						if time.Since(h.voiceRecStart) >= blink.MaxVoiceRecordDuration {
							h.stopAndTranscribeVoice()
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
			Active:    true,
			Recording: true,
			Badge:     fmt.Sprintf("%s REC %02d:%02d", dot, secs/60, secs%60),
			Label:     "Listening…",
			Hint:      "Ctrl+Y / Enter send · Esc cancel",
		})
	case voiceTranscribing:
		h.view.Composer.SetVoiceIndicator(chat.VoiceIndicator{
			Active: true,
			Badge:  "◐ Voice",
			Label:  "Transcribing…",
			Hint:   "Esc cancel",
		})
	default:
		h.view.Composer.SetVoiceIndicator(chat.VoiceIndicator{})
		if h.blinkVoiceAvailable() {
			h.view.Composer.SetVoiceReadyHint("Ctrl+Y voice")
		} else {
			h.view.Composer.SetVoiceReadyHint("")
		}
	}
}

func (h *Host) setVoiceStatus(msg string) {
	h.statusMsg = msg
	h.refreshStatus()
	h.redraw()
}

func (h *Host) stopAndTranscribeVoice() {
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
	h.voiceCancel = cancel
	h.syncVoiceComposer()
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
			h.voiceState = voiceIdle
			h.voiceCancel = nil
			h.syncVoiceComposer()
			h.setVoiceStatus("")

			if err != nil {
				if !errors.Is(err, context.Canceled) {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Voice: %v", err))
					h.redraw()
				}
				return
			}
			text = strings.TrimSpace(text)
			if text == "" {
				h.setVoiceStatus("No speech detected")
				return
			}
			h.submitVoiceTranscript(text)
		}
		if h.engine != nil {
			h.engine.Update(finish)
		} else {
			finish()
		}
	}

	if h.engine == nil {
		run()
		return
	}
	go run()
}

func (h *Host) submitVoiceTranscript(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	h.stopBlinkSpeech()
	h.voiceOriginNext = true
	defer func() { h.voiceOriginNext = false }()

	if h.handleDeskDirectSubmission(text) {
		h.recordInputHistory(text, true)
		return
	}
	if h.foregroundBusy() {
		if !strings.HasPrefix(text, "/") && h.handleBusyBlink(text) {
			return
		}
		h.pendingQueue.push(text, nil)
		h.refreshQueuePreview()
		h.redraw()
		return
	}
	h.executeSubmission(text, true)
}

func (h *Host) cancelBlinkVoice(statusMsg string) {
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
	h.syncVoiceComposer()
	h.setVoiceStatus(statusMsg)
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
	h.syncVoiceComposer()
}
