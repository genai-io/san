package tui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/voice"
	"github.com/genai-io/tui-go/term"
)

type voicePhase uint8

const (
	voiceIdle voicePhase = iota
	voiceRecording
	voiceTranscribing
)

// spaceStopDebounce ignores initial OS key-repeat events if a user holds Space
// slightly too long when starting Tap-to-Talk; Enter/Ctrl+Y/Esc still act immediately.
const (
	spaceStopDebounce            = 350 * time.Millisecond
	voiceTickInterval            = 80 * time.Millisecond
	voiceSpeechThreshold         = 0.12
	voiceSilenceWarnAfter        = 2500 * time.Millisecond
	voiceCountdownWindow         = 10 * time.Second
	voiceMeterAttack             = 0.55
	voiceMeterRelease            = 0.35
	voiceMeterDecay              = 0.78
	voiceMeterFloor              = 0.02
	defaultProactiveBriefMinTurn = 15 * time.Second
)

var (
	voiceMeterGlyphs = []rune("▁▂▃▄▅▆▇█")
	voiceWaveWeights = [7]float64{0.30, 0.62, 0.88, 1.0, 0.88, 0.62, 0.30}
)

type autoVoiceState struct {
	phase        voicePhase
	seq          uint64
	recording    voice.RecordingSession
	recordedAt   time.Time
	meterLevel   float64
	meterTick    uint64
	heardSpeech  bool
	hasLevel     bool
	micReady     bool
	fillComposer bool
	waitLabel    string
	tickerStop   chan struct{}
	cancel       context.CancelFunc

	recorder           voice.Recorder
	transcriber        voice.Transcriber
	audioDecider       auto.AudioDecider
	speaker            voice.Speaker
	duplex             voice.DuplexAudio
	realtimeOpener     realtimeSessionOpener
	realtimeBridge     *auto.RealtimeBridge
	realtimeEcho       *voice.EchoGuardedInput
	realtimeGen        uint64
	realtimeOpening    bool
	realtimeOpenCancel context.CancelFunc
	echoMode           voice.EchoGuardMode
	speechActive       bool
	brieferFactory     func(llm.ResolvedModel) auto.Briefer
	briefMinTurn       time.Duration
	briefSeq           uint64
	briefCancel        context.CancelFunc

	cachedDevices  []voice.InputDevice
	devicesLoaded  bool
	devicesLoading bool
	deviceLoadSeq  uint64
	deviceListErr  string
}

func (h *Host) voiceModeEnabled() bool {
	if h.isDeskHost() {
		return setting.UserVoiceSettings().IsEnabled()
	}
	return h.settings != nil && h.settings.VoiceEnabled()
}

func (h *Host) voiceSpeakEnabled() bool {
	if h.isDeskHost() {
		return setting.UserVoiceSettings().SpeakEnabled()
	}
	return h.settings != nil && h.settings.VoiceSpeak()
}

func (h *Host) voiceInputDevice() string {
	if h.isDeskHost() {
		return setting.UserVoiceSettings().InputDeviceID()
	}
	if h.settings == nil {
		return ""
	}
	return h.settings.VoiceInputDevice()
}

func (h *Host) voiceInputDeviceEnv() string {
	return strings.TrimSpace(os.Getenv("SAN_VOICE_INPUT"))
}

func (h *Host) voiceInputDeviceLabel(id string) string {
	if id == "" {
		return "System default"
	}
	for _, d := range h.autoVoice.cachedDevices {
		if d.ID == id && d.Label != "" {
			return d.Label
		}
	}
	return id
}

func (h *Host) voiceRecorderInstance() voice.Recorder {
	if h.autoVoice.recorder == nil {
		rec := voice.NewOSRecorder()
		rec.ConfiguredInput = h.voiceInputDevice
		h.autoVoice.recorder = rec
	}
	return h.autoVoice.recorder
}

func (h *Host) voiceSettings() *setting.Data {
	if h.isDeskHost() {
		d := setting.NewData()
		if cfg := setting.UserModelSlot(setting.SlotFast); !cfg.IsZero() {
			d.Models = map[setting.ModelSlot]setting.ModelConfig{setting.SlotFast: cfg}
		}
		return d
	}
	if h.settings == nil {
		return nil
	}
	return h.settings.Snapshot()
}

func (h *Host) voiceCapable() bool {
	if !h.autoFastEnabled() {
		return false
	}
	if h.autoVoice.transcriber != nil || h.autoVoice.audioDecider != nil {
		return true
	}
	target, ok := h.resolveFastTarget()
	if !ok {
		return false
	}
	return llm.SupportsAudio(target)
}

func (h *Host) voiceAvailable() bool {
	return h.voiceModeEnabled() && h.voiceCapable()
}

// voiceTranscriberInstance returns an injected test transcriber or constructs a
// fresh GeminiTranscriber on demand without latching h.autoVoice.transcriber non-nil.
func (h *Host) voiceTranscriberInstance() voice.Transcriber {
	if h.autoVoice.transcriber != nil {
		return h.autoVoice.transcriber
	}
	return &voice.GeminiTranscriber{
		Target:   h.resolveFastTarget,
		Settings: h.voiceSettings,
	}
}

func (h *Host) voiceAudioDeciderInstance() auto.AudioDecider {
	if h.autoVoice.audioDecider != nil {
		return h.autoVoice.audioDecider
	}
	return &auto.GeminiAudioBackend{
		Target:   h.resolveFastTarget,
		Settings: h.voiceSettings,
		Session:  h.session,
	}
}

func (h *Host) voiceSpeakerInstance() voice.Speaker {
	if h.autoVoice.speaker == nil {
		h.autoVoice.speaker = voice.NewOSSpeaker()
	}
	return h.autoVoice.speaker
}

func (h *Host) cancelProactiveBrief() {
	h.autoVoice.briefSeq++
	if h.autoVoice.briefCancel != nil {
		h.autoVoice.briefCancel()
		h.autoVoice.briefCancel = nil
	}
}

func (h *Host) stopVoiceSpeech() {
	h.cancelProactiveBrief()
	h.autoVoice.speechActive = false
	if h.autoVoice.speaker != nil {
		h.autoVoice.speaker.Stop()
	}
}

func (h *Host) bargeInVoiceSpeech() {
	if h.realtimeVoiceActive() {
		h.bargeInRealtimeVoice()
	}
	if h.autoVoice.speechActive {
		h.stopVoiceSpeech()
		return
	}
	if h.autoVoice.briefCancel != nil {
		h.cancelProactiveBrief()
	}
}

func (h *Host) proactiveBriefMinTurn() time.Duration {
	if h.autoVoice.briefMinTurn > 0 {
		return h.autoVoice.briefMinTurn
	}
	return defaultProactiveBriefMinTurn
}

func (h *Host) resolveVoiceBriefer() auto.Briefer {
	if h.autoVoice.brieferFactory != nil {
		target, _ := h.resolveFastTarget()
		return h.autoVoice.brieferFactory(target)
	}
	if !h.autoFastEnabled() {
		return nil
	}
	target, ok := h.resolveFastTarget()
	if !ok {
		return nil
	}
	if br, ok := h.fastBackend(target).(auto.Briefer); ok {
		return br
	}
	return nil
}

func (h *Host) proactiveBriefEligible(req auto.BriefRequest) bool {
	switch req.Kind {
	case auto.BriefTurnDone:
		return req.Elapsed >= h.proactiveBriefMinTurn() && h.pendingQueue.len() == 0 && !h.promptActive()
	case auto.BriefPrompt:
		return strings.TrimSpace(req.PromptSummary) != ""
	case auto.BriefDeskAlert:
		return strings.TrimSpace(req.AlertSummary) != "" && !h.promptActive()
	case auto.BriefTurnError:
		return true
	default:
		return false
	}
}

func (h *Host) maybeSpeakProactiveBrief(req auto.BriefRequest) {
	if !h.proactiveBriefEligible(req) {
		return
	}
	if h.autoVoice.realtimeBridge != nil {
		h.injectRealtimeBrief(req)
		return
	}
	if !h.voiceSpeakEnabled() || h.autoVoice.phase != voiceIdle {
		return
	}
	sp := h.voiceSpeakerInstance()
	if sp == nil || !sp.Available() {
		return
	}

	h.cancelProactiveBrief()
	seq := h.autoVoice.briefSeq

	briefer := h.resolveVoiceBriefer()
	if briefer == nil {
		req.Snapshot.LastError = h.autoFast.lastError
		h.speakVoiceReply(auto.FallbackBrief(req))
		return
	}

	req.Snapshot = h.buildFastSnapshot(h.foregroundBusy())
	if req.Kind == auto.BriefPrompt && req.Snapshot.BlockedPrompt == "" {
		req.Snapshot.BlockedPrompt = req.PromptSummary
	}

	briefCtx, cancel := context.WithCancel(h.sessionBackgroundContext())
	h.autoVoice.briefCancel = cancel
	async := h.isRunning() && h.engine != nil
	engine := h.engine
	owner := h.session

	deliver := func(text string) {
		if seq != h.autoVoice.briefSeq || h.session != owner {
			return
		}
		h.autoVoice.briefCancel = nil
		if !h.voiceSpeakEnabled() || h.autoVoice.phase != voiceIdle {
			return
		}
		switch req.Kind {
		case auto.BriefPrompt:
			if !h.promptActive() {
				return
			}
		case auto.BriefDeskAlert:
			if h.promptActive() {
				return
			}
		case auto.BriefTurnDone, auto.BriefTurnError:
			if h.streaming || h.promptActive() {
				return
			}
		}
		h.speakVoiceReply(text)
	}

	run := func() {
		defer cancel()
		text, err := briefer.Brief(briefCtx, req)
		if briefCtx.Err() != nil {
			return
		}
		if err != nil || strings.TrimSpace(text) == "" {
			text = auto.FallbackBrief(req)
		}
		if async {
			if !h.isRunning() {
				return
			}
			engine.Update(func() { deliver(text) })
			return
		}
		deliver(text)
	}

	if !async {
		run()
		return
	}
	go run()
}

func (h *Host) speakVoiceReply(text string) {
	if !h.voiceSpeakEnabled() || strings.TrimSpace(text) == "" {
		return
	}
	h.cancelProactiveBrief()
	sp := h.voiceSpeakerInstance()
	if !sp.Available() {
		return
	}
	if err := sp.Speak(h.sessionBackgroundContext(), text); err == nil {
		h.autoVoice.speechActive = true
	}
}

func (h *Host) voiceUnavailableReason() string {
	if !h.autoFastEnabled() {
		return "needs Auto"
	}
	if h.voiceCapable() {
		return ""
	}
	if _, ok := h.resolveFastTarget(); !ok {
		return "needs audio Fast model"
	}
	return "Fast model text-only"
}

func (h *Host) voiceCapabilityHint() string {
	if !h.autoFastEnabled() {
		return "Voice requires Auto mode with an audio-capable Fast model (/models → Auto)."
	}
	if h.voiceCapable() {
		return ""
	}
	if _, ok := h.resolveFastTarget(); !ok {
		return "Voice requires an audio-capable Fast model (System 1). Configure one in /models → Auto."
	}
	return "Current Fast model (System 1) is text-only. Pick an audio-capable model (e.g. Gemini or Qwen-Omni) in /models → Auto to enable voice."
}

func (h *Host) loadVoiceDevicesAsync(panel *overlay.VoicePanel) {
	rec := h.voiceRecorderInstance()
	lister, ok := rec.(voice.DeviceLister)
	if !ok {
		h.autoVoice.cachedDevices = nil
		h.autoVoice.deviceListErr = ""
		h.autoVoice.devicesLoaded = true
		h.autoVoice.devicesLoading = false
		return
	}
	h.autoVoice.deviceLoadSeq++
	seq := h.autoVoice.deviceLoadSeq
	ctx := h.sessionBackgroundContext()
	if !h.isRunning() {
		devices, err := lister.ListInputDevices(ctx)
		h.applyLoadedVoiceDevices(seq, devices, err, panel)
		return
	}
	h.autoVoice.devicesLoading = true
	if panel != nil && h.activeOverlayComp == panel {
		prev := panel.State()
		panel.SetState(h.buildVoicePanelState(prev.Status, prev.StatusErr))
		h.redraw()
	}
	owner := h.session
	go func() {
		devices, err := lister.ListInputDevices(ctx)
		if !h.isRunning() || h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if h.session != owner {
				return
			}
			h.applyLoadedVoiceDevices(seq, devices, err, panel)
		})
	}()
}

func (h *Host) applyLoadedVoiceDevices(seq uint64, devices []voice.InputDevice, err error, panel *overlay.VoicePanel) {
	if seq != h.autoVoice.deviceLoadSeq {
		return
	}
	h.autoVoice.cachedDevices = devices
	h.autoVoice.devicesLoaded = true
	h.autoVoice.devicesLoading = false
	if err != nil {
		h.autoVoice.deviceListErr = err.Error()
	} else {
		h.autoVoice.deviceListErr = ""
	}
	if panel != nil && h.activeOverlayComp == panel {
		prev := panel.State()
		panel.SetState(h.buildVoicePanelState(prev.Status, prev.StatusErr))
		h.redraw()
	}
}

func (h *Host) buildVoicePanelState(status string, statusErr bool) overlay.VoiceState {
	rec := h.voiceRecorderInstance()
	recAvail := rec.Available()
	capHint := h.voiceCapabilityHint()
	fastLabel := ""
	if target, ok := h.resolveFastTarget(); ok {
		fastLabel = target.ModelID
	}
	issue := capHint
	needsModels := capHint != ""
	if issue == "" && !recAvail {
		issue = missingRecorderHint()
	}
	spAvail := false
	spBackend := ""
	if sp := h.voiceSpeakerInstance(); sp != nil {
		spAvail = sp.Available()
		if named, ok := sp.(interface{ BackendName() string }); ok {
			spBackend = named.BackendName()
		}
	}
	devID := h.voiceInputDevice()
	var opts []overlay.VoiceDeviceOption
	for _, d := range h.autoVoice.cachedDevices {
		opts = append(opts, overlay.VoiceDeviceOption{ID: d.ID, Label: d.Label})
	}
	return overlay.VoiceState{
		Enabled:          h.voiceModeEnabled(),
		Speak:            h.voiceSpeakEnabled(),
		Ready:            capHint == "" && recAvail,
		NeedsModels:      needsModels,
		FastModelLabel:   fastLabel,
		RecorderBackend:  rec.BackendName(),
		RecorderAvail:    recAvail,
		SpeakerAvail:     spAvail,
		SpeakerBackend:   spBackend,
		InputDevice:      devID,
		InputDeviceLabel: h.voiceInputDeviceLabel(devID),
		InputDeviceEnv:   h.voiceInputDeviceEnv(),
		Devices:          opts,
		DeviceListErr:    h.autoVoice.deviceListErr,
		DevicesLoaded:    h.autoVoice.devicesLoaded,
		DevicesLoading:   h.autoVoice.devicesLoading,
		Issue:            issue,
		Status:           status,
		StatusErr:        statusErr,
	}
}

func (h *Host) voicePanelCallbacks(panelRef **overlay.VoicePanel) overlay.VoicePanelCallbacks {
	var statusTimer *time.Timer
	stopTimer := func() {
		if statusTimer != nil {
			statusTimer.Stop()
			statusTimer = nil
		}
	}
	flash := func(msg string, isErr bool) {
		if panelRef != nil && *panelRef != nil {
			h.flashPanelStatus(*panelRef, &statusTimer, msg, isErr)
		}
	}
	return overlay.VoicePanelCallbacks{
		OnToggleVoice: func(enable bool) overlay.VoiceState {
			msg, isErr := h.applyVoiceEnabled(enable, false)
			flash(msg, isErr)
			return h.buildVoicePanelState(msg, isErr)
		},
		OnToggleSpeak: func(enable bool) overlay.VoiceState {
			msg, isErr := h.applyVoiceSpeak(enable, false)
			flash(msg, isErr)
			return h.buildVoicePanelState(msg, isErr)
		},
		OnLoadDevices: func() overlay.VoiceState {
			var p *overlay.VoicePanel
			if panelRef != nil {
				p = *panelRef
			}
			h.loadVoiceDevicesAsync(p)
			if p != nil {
				prev := p.State()
				return h.buildVoicePanelState(prev.Status, prev.StatusErr)
			}
			return h.buildVoicePanelState("", false)
		},
		OnSelectDevice: func(deviceID string) overlay.VoiceState {
			msg, isErr := h.applyVoiceInputDevice(deviceID, false)
			flash(msg, isErr)
			return h.buildVoicePanelState(msg, isErr)
		},
		OnOpenModels: func() {
			stopTimer()
			h.dismissOverlay()
			h.openModelPickerAuto()
		},
		OnClose: func() {
			stopTimer()
			h.dismissOverlay()
		},
	}
}

func (h *Host) openVoicePanel() {
	var panel *overlay.VoicePanel
	panel = overlay.NewVoicePanel(h.buildVoicePanelState("", false), h.voicePanelCallbacks(&panel))
	h.showCardOverlay(panel, 80, 84)
	h.loadVoiceDevicesAsync(panel)
}

func (h *Host) openVoiceDevicePicker() {
	var panel *overlay.VoicePanel
	panel = overlay.NewVoiceDevicePanel(h.buildVoicePanelState("", false), h.voicePanelCallbacks(&panel))
	h.showCardOverlay(panel, 80, 84)
	h.loadVoiceDevicesAsync(panel)
}

func (h *Host) setVoiceInputDevice(deviceID string) {
	_, _ = h.applyVoiceInputDevice(deviceID, true)
}

func (h *Host) applyVoiceInputDevice(deviceID string, emitAnnotation bool) (string, bool) {
	deviceID = strings.TrimSpace(deviceID)
	if err := setting.UpdateVoiceInputDeviceAt(deviceID, setting.ScopeUser); err != nil {
		msg := fmt.Sprintf("Failed to save microphone setting: %v", err)
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationError, msg)
			h.redraw()
		}
		return msg, true
	}
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	effective := h.voiceInputDevice()
	envOverride := h.voiceInputDeviceEnv()
	var statusMsg string
	isErr := false
	if effective != deviceID {
		statusMsg = "Saved microphone to user settings, but project settings currently override it."
		isErr = true
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationWarning, statusMsg)
		}
	} else if envOverride != "" {
		statusMsg = "Saved microphone to user settings, but SAN_VOICE_INPUT=" + envOverride + " currently overrides it."
		isErr = true
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationWarning, statusMsg)
		}
	} else if deviceID == "" {
		statusMsg = "Microphone set to system default"
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationInfo, statusMsg)
		}
	} else {
		statusMsg = "Microphone set to " + h.voiceInputDeviceLabel(deviceID)
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationSuccess, statusMsg)
		}
	}
	h.refreshStatus()
	h.redraw()
	return statusMsg, isErr
}

func (h *Host) voiceSuggestionDescription(name, fallback string) string {
	enabled := h.voiceModeEnabled()
	speak := h.voiceSpeakEnabled()
	switch name {
	case "/voice":
		if !enabled {
			return "Voice mode [off] · configure or /voice on"
		}
		if !h.voiceAvailable() {
			return "Voice mode [on · " + h.voiceUnavailableReason() + "] · configure"
		}
		if speak {
			return "Voice mode [on · speak on] · configure or /voice off"
		}
		return "Voice mode [on · speak off] · configure or /voice off"
	case "/voice on":
		if enabled {
			return "Enable voice mode (active)"
		}
		return "Enable voice mode (Tap Space when empty, Ctrl+Y anytime)"
	case "/voice off":
		if !enabled {
			return "Disable voice mode (off)"
		}
		return "Disable voice mode"
	case "/voice device":
		if env := h.voiceInputDeviceEnv(); env != "" {
			return "Select microphone input (env: " + env + ")"
		}
		return "Select microphone input (" + h.voiceInputDeviceLabel(h.voiceInputDevice()) + ")"
	case "/voice speak":
		if speak {
			return "Toggle spoken voice replies (currently on)"
		}
		return "Toggle spoken voice replies (currently off)"
	case "/voice speak on":
		if speak {
			return "Speak voice replies aloud (active)"
		}
		return "Speak voice replies aloud"
	case "/voice speak off":
		if !speak {
			return "Keep voice replies quiet text (active)"
		}
		return "Keep voice replies quiet text"
	default:
		return fallback
	}
}

func (h *Host) setVoiceEnabled(enable bool) {
	_, _ = h.applyVoiceEnabled(enable, true)
}

func (h *Host) applyVoiceEnabled(enable, emitAnnotation bool) (string, bool) {
	if enable {
		if msg := h.voiceCapabilityHint(); msg != "" {
			if emitAnnotation {
				h.addAnnotation(chat.AnnotationInfo, msg)
				h.redraw()
			}
			return msg, true
		}
		if !h.voiceRecorderInstance().Available() {
			msg := missingRecorderHint()
			if emitAnnotation {
				h.addAnnotation(chat.AnnotationWarning, msg)
				h.redraw()
			}
			return msg, true
		}
	} else {
		h.stopAllVoice()
	}
	if err := setting.UpdateVoiceEnabledAt(enable, setting.ScopeUser); err != nil {
		msg := fmt.Sprintf("Failed to save voice mode setting: %v", err)
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationError, msg)
			h.redraw()
		}
		return msg, true
	}
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	effective := h.voiceModeEnabled()
	var statusMsg string
	isErr := false
	if effective != enable {
		statusMsg = "Saved voice mode to user settings, but project settings currently override it."
		isErr = true
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationWarning, statusMsg)
		}
	} else if enable {
		statusMsg = "Voice mode on · Tap Space (empty input) or Ctrl+Y to speak"
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationSuccess, statusMsg)
		}
	} else {
		statusMsg = "Voice mode off"
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationInfo, statusMsg)
		}
	}
	h.syncVoiceCapability()
	h.refreshStatus()
	h.redraw()
	return statusMsg, isErr
}

func (h *Host) setVoiceSpeak(enable bool) {
	_, _ = h.applyVoiceSpeak(enable, true)
}

func (h *Host) applyVoiceSpeak(enable, emitAnnotation bool) (string, bool) {
	if !enable {
		h.stopVoiceSpeech()
	}
	if err := setting.UpdateVoiceSpeakAt(enable, setting.ScopeUser); err != nil {
		msg := fmt.Sprintf("Failed to save voice reply setting: %v", err)
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationError, msg)
			h.redraw()
		}
		return msg, true
	}
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	effective := h.voiceSpeakEnabled()
	var statusMsg string
	isErr := false
	if effective != enable {
		statusMsg = "Saved voice reply setting to user settings, but project settings currently override it."
		isErr = true
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationWarning, statusMsg)
		}
	} else if enable {
		statusMsg = "Voice replies on"
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationSuccess, statusMsg)
		}
	} else {
		statusMsg = "Voice replies off"
		if emitAnnotation {
			h.addAnnotation(chat.AnnotationInfo, statusMsg)
		}
	}
	h.refreshStatus()
	h.redraw()
	return statusMsg, isErr
}

func (h *Host) voiceCancelMessage() string {
	if h.autoVoice.phase == voiceTranscribing {
		return "Voice transcription cancelled"
	}
	return "Recording cancelled"
}

func (h *Host) handleVoiceCommand(rawArgs string) {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(rawArgs)))
	if len(fields) == 0 {
		h.openVoicePanel()
		return
	}
	switch fields[0] {
	case "toggle":
		h.setVoiceEnabled(!h.voiceModeEnabled())
	case "on", "enable":
		h.setVoiceEnabled(true)
	case "off", "disable":
		h.setVoiceEnabled(false)
	case "start", "mic", "ptt":
		h.toggleVoice()
	case "stop", "cancel":
		if h.realtimeVoiceActive() {
			h.stopRealtimeVoice()
			h.addAnnotation(chat.AnnotationInfo, "Live voice stopped")
			h.redraw()
		} else if h.autoVoice.phase != voiceIdle {
			h.cancelVoice(h.voiceCancelMessage())
		} else {
			h.stopVoiceSpeech()
		}
	case "device", "mic-device", "input":
		rest := strings.TrimSpace(rawArgs)
		if idx := strings.IndexAny(rest, " \t"); idx >= 0 {
			arg := strings.TrimSpace(rest[idx+1:])
			switch strings.ToLower(arg) {
			case "default", "reset", "clear":
				h.setVoiceInputDevice("")
			default:
				h.setVoiceInputDevice(arg)
			}
			return
		}
		h.openVoiceDevicePicker()
	case "speak", "tts":
		if len(fields) == 1 {
			h.setVoiceSpeak(!h.voiceSpeakEnabled())
			return
		}
		switch fields[1] {
		case "on", "enable":
			h.setVoiceSpeak(true)
		case "off", "disable":
			h.setVoiceSpeak(false)
		default:
			h.addAnnotation(chat.AnnotationInfo, "Usage: /voice speak [on|off]")
		}
	case "live", "realtime":
		h.handleVoiceLiveCommand(fields[1:])
	default:
		h.addAnnotation(chat.AnnotationInfo, "Usage: /voice [on|off|device|speak on|off|live on|off]")
	}
}

func isPlainSpaceKey(e term.KeyEvent) bool {
	return e.Code == term.KeyRune && e.Rune == ' ' && e.Mod == 0
}

func (h *Host) handleVoiceKey(e term.KeyEvent) bool {
	key := strings.ToLower(e.String())
	if key == "ctrl+y" {
		if h.autoVoice.phase == voiceIdle && !h.voiceAvailable() {
			return false
		}
		h.toggleVoice()
		return true
	}
	switch h.autoVoice.phase {
	case voiceIdle:
		if isPlainSpaceKey(e) &&
			h.view != nil && h.view.Composer != nil && h.view.Composer.Text() == "" &&
			(h.view.Suggestions == nil || !h.view.Suggestions.Visible()) &&
			h.voiceAvailable() {
			h.startVoiceRecording()
			return true
		}
	case voiceRecording:
		switch {
		case isPlainSpaceKey(e):
			if !h.autoVoice.recordedAt.IsZero() && time.Since(h.autoVoice.recordedAt) < spaceStopDebounce {
				return true
			}
			h.stopAndTranscribeVoice(false)
			return true
		case e.Code == term.KeyEnter && !e.Mod.Has(term.ModShift) && !e.Mod.Has(term.ModAlt):
			h.stopAndTranscribeVoice(false)
			return true
		case e.Code == term.KeyTab && !e.Mod.Has(term.ModShift):
			h.stopAndTranscribeVoice(true)
			return true
		case e.Code == term.KeyEscape || key == "ctrl+c":
			h.cancelVoice("Recording cancelled")
			return true
		default:
			// Prevent stray typing from modifying the preserved draft while recording.
			return true
		}
	case voiceTranscribing:
		if e.Code == term.KeyEscape {
			h.cancelVoice("Voice transcription cancelled")
			return true
		}
		return false
	}
	return false
}

func (h *Host) toggleVoice() {
	switch h.autoVoice.phase {
	case voiceIdle:
		h.startVoiceRecording()
	case voiceRecording:
		h.stopAndTranscribeVoice(false)
	case voiceTranscribing:
		h.cancelVoice("Voice transcription cancelled")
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
	if msg := h.voiceCapabilityHint(); msg != "" {
		h.addAnnotation(chat.AnnotationInfo, msg)
		h.redraw()
		return
	}
	if !h.voiceModeEnabled() {
		h.addAnnotation(chat.AnnotationInfo, "Voice mode is off. Run /voice on to enable.")
		h.redraw()
		return
	}
	h.stopVoiceSpeech()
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
	h.autoVoice.seq++
	seq := h.autoVoice.seq
	h.autoVoice.phase = voiceRecording
	h.autoVoice.recording = sess
	h.autoVoice.recordedAt = time.Now()
	h.resetVoiceMeter()
	levelReader, hasLevelReader := sess.(voice.LevelReader)
	if hasLevelReader {
		h.autoVoice.hasLevel = true
	}
	h.syncVoiceComposer()
	h.clearVoiceStatus()

	if h.isRunning() {
		stopTick := make(chan struct{})
		h.autoVoice.tickerStop = stopTick
		owner := h.session
		engineDone := h.engine.Done()
		var recExited <-chan struct{}
		if watcher, ok := sess.(interface{ Exited() <-chan struct{} }); ok {
			recExited = watcher.Exited()
		}
		go func() {
			ticker := time.NewTicker(voiceTickInterval)
			defer ticker.Stop()
			for {
				select {
				case <-stopTick:
					return
				case <-engineDone:
					return
				case <-recExited:
					h.engine.Update(func() {
						if h.session != owner || h.autoVoice.seq != seq || h.autoVoice.phase != voiceRecording {
							return
						}
						h.handleVoiceRecorderExit()
					})
					return
				case <-ticker.C:
					var sample voice.LevelSample
					if hasLevelReader {
						sample = levelReader.ReadLevel()
					}
					h.engine.Update(func() {
						if h.session != owner || h.autoVoice.seq != seq || h.autoVoice.phase != voiceRecording {
							return
						}
						if time.Since(h.autoVoice.recordedAt) >= voice.MaxVoiceRecordDuration {
							h.stopAndTranscribeVoice(false)
							return
						}
						if hasLevelReader {
							h.applyVoiceLevel(sample)
						}
						if h.syncVoiceComposer() {
							h.redraw()
						}
					})
				}
			}
		}()
	}
}

func (h *Host) resetVoiceMeter() {
	h.autoVoice.meterLevel = 0
	h.autoVoice.meterTick = 0
	h.autoVoice.heardSpeech = false
	h.autoVoice.hasLevel = false
	h.autoVoice.micReady = false
}

func (h *Host) applyVoiceLevel(sample voice.LevelSample) {
	h.autoVoice.hasLevel = true
	if !sample.Sampled {
		if h.autoVoice.meterLevel <= voiceMeterFloor {
			h.autoVoice.meterLevel = 0
			return
		}
		h.autoVoice.meterLevel *= voiceMeterDecay
		if h.autoVoice.meterLevel < voiceMeterFloor {
			h.autoVoice.meterLevel = 0
		} else {
			h.autoVoice.meterTick++
		}
		return
	}
	h.autoVoice.micReady = true
	target := sample.Level
	if math.IsNaN(target) || target < 0 {
		target = 0
	} else if target > 1 {
		target = 1
	}
	alpha := voiceMeterRelease
	if target > h.autoVoice.meterLevel {
		alpha = voiceMeterAttack
	}
	next := h.autoVoice.meterLevel + alpha*(target-h.autoVoice.meterLevel)
	if next < voiceMeterFloor && target < voiceMeterFloor {
		next = 0
	}
	h.autoVoice.meterLevel = next
	if next > voiceMeterFloor {
		h.autoVoice.meterTick++
	}
	if target >= voiceSpeechThreshold {
		h.autoVoice.heardSpeech = true
	}
}

func renderVoiceWave(level float64, tick uint64) string {
	if math.IsNaN(level) || level <= voiceMeterFloor {
		return "▁▁▁▁▁▁▁"
	}
	if level > 1 {
		level = 1
	}
	var sb strings.Builder
	sb.Grow(len(voiceWaveWeights) * 3)
	maxIdx := len(voiceMeterGlyphs) - 1
	phase := float64(tick) * 0.55
	for i, w := range voiceWaveWeights {
		ripple := 0.88 + 0.12*math.Sin(phase+float64(i)*0.95)
		v := level * w * ripple
		if v < 0 {
			v = 0
		} else if v > 1 {
			v = 1
		}
		idx := int(math.Round(v * float64(maxIdx)))
		sb.WriteRune(voiceMeterGlyphs[idx])
	}
	return sb.String()
}

func (h *Host) handleVoiceRecorderExit() {
	if h.autoVoice.phase != voiceRecording || h.autoVoice.recording == nil {
		return
	}
	h.stopVoiceTicker()
	rec := h.autoVoice.recording
	h.autoVoice.recording = nil
	h.autoVoice.seq++
	h.autoVoice.phase = voiceIdle
	h.autoVoice.fillComposer = false
	h.resetVoiceMeter()
	h.syncVoiceComposer()
	h.clearVoiceStatus()

	_, _, err := rec.Stop()
	if err != nil {
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Voice recording failed: %v", err))
	} else {
		h.addAnnotation(chat.AnnotationWarning, "Voice recording stopped unexpectedly.")
	}
	h.redraw()
}

func (h *Host) stopVoiceTicker() {
	if h.autoVoice.tickerStop != nil {
		close(h.autoVoice.tickerStop)
		h.autoVoice.tickerStop = nil
	}
}

func (h *Host) syncVoiceComposer() bool {
	if h.view == nil || h.view.Composer == nil {
		return false
	}
	switch h.autoVoice.phase {
	case voiceRecording:
		elapsed := time.Since(h.autoVoice.recordedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		secs := int(elapsed.Seconds())
		dot := "●"
		if !h.autoVoice.hasLevel && (elapsed/(500*time.Millisecond))%2 == 1 {
			dot = "○"
		}
		meter := ""
		label := "Listening…"
		warn := false
		if h.autoVoice.hasLevel {
			meter = renderVoiceWave(h.autoVoice.meterLevel, h.autoVoice.meterTick)
			label = ""
			if !h.autoVoice.heardSpeech && elapsed >= voiceSilenceWarnAfter {
				label = "No mic input"
				warn = true
			} else if !h.autoVoice.micReady {
				label = "Opening mic…"
			}
		}
		if rem := voice.MaxVoiceRecordDuration - elapsed; rem > 0 && rem <= voiceCountdownWindow {
			countdown := fmt.Sprintf("%ds left", max(1, int(math.Ceil(rem.Seconds()))))
			if label != "" && label != "Listening…" {
				label += " · " + countdown
			} else {
				label = countdown
			}
			warn = true
		}
		return h.view.Composer.SetVoiceIndicator(chat.VoiceIndicator{
			Active:  true,
			Badge:   fmt.Sprintf("%s %02d:%02d", dot, secs/60, secs%60),
			Meter:   meter,
			Label:   label,
			Warning: warn,
			Hint:    "Space send · Tab edit · Esc cancel",
		})
	default:
		changed := h.view.Composer.SetVoiceIndicator(chat.VoiceIndicator{})
		if h.autoVoice.phase == voiceIdle && h.voiceAvailable() {
			h.view.Composer.SetVoiceReadyPrompts(
				"Tap Space to speak, or type a message…",
				"Space speak",
				"Ctrl+Y speak",
			)
		} else {
			h.view.Composer.SetVoiceReadyPrompts("", "", "")
		}
		return changed
	}
}

func (h *Host) startVoiceWait(fillDraft bool) {
	if h.view == nil || h.view.Wait == nil {
		return
	}
	if h.compacting || h.branchSummarizing || h.routing {
		return
	}
	if h.view.Wait.Active() && h.view.Wait.HasExplicitLabel() && h.view.Wait.Label() != h.autoVoice.waitLabel {
		return
	}
	label := "Transcribing… · Esc cancel"
	if fillDraft {
		label = "Transcribing to input… · Esc cancel"
	}
	h.autoVoice.waitLabel = label
	h.view.Wait.Start(label)
}

func (h *Host) voiceWaitActive() bool {
	return h.autoVoice.waitLabel != "" && h.view != nil && h.view.Wait != nil && h.view.Wait.Active() && h.view.Wait.Label() == h.autoVoice.waitLabel
}

func (h *Host) clearVoiceWait() {
	expected := h.autoVoice.waitLabel
	if expected == "" {
		return
	}
	h.autoVoice.waitLabel = ""
	if h.view == nil || h.view.Wait == nil {
		return
	}
	if !h.view.Wait.Active() || h.view.Wait.Label() != expected {
		return
	}
	if h.streaming && !h.routing && len(h.activeTools) == 0 && (h.activeAssistant == nil || !h.activeAssistant.HasBodyText()) {
		h.view.Wait.Start("")
	} else {
		h.view.Wait.Stop()
	}
}

func (h *Host) syncVoiceCapability() {
	if !h.voiceAvailable() {
		h.stopAllVoice()
		h.refreshStatus()
		return
	}
	h.syncVoiceComposer()
	h.refreshStatus()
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
	if h.autoVoice.phase != voiceRecording || h.autoVoice.recording == nil {
		return
	}
	h.stopVoiceTicker()
	rec := h.autoVoice.recording
	h.autoVoice.recording = nil
	h.autoVoice.seq++
	seq := h.autoVoice.seq
	owner := h.session

	transCtx, cancel := context.WithCancel(h.sessionBackgroundContext())
	h.autoVoice.phase = voiceTranscribing
	h.autoVoice.fillComposer = fillDraft
	h.autoVoice.cancel = cancel
	h.resetVoiceMeter()
	h.syncVoiceComposer()
	h.startVoiceWait(fillDraft)
	h.redraw()

	transcriber := h.voiceTranscriberInstance()
	fastTarget, hasFastTarget := h.resolveFastTarget()
	useSingleHop := !fillDraft && !h.routing && !h.deskViewingMemberPage() && hasFastTarget && (h.autoVoice.audioDecider != nil || h.autoVoice.transcriber == nil)

	busyAtStop := h.foregroundBusy()
	startTurnCount := h.routeState.TurnCount
	pageAtStop := h.currentDeskPage()
	var (
		audioDecider auto.AudioDecider
		snap         auto.Snapshot
		switchInst   string
		router       *llm.Router
		autoPlan     *llm.AutoPoolPlan
		autoOuterCfg setting.ModelConfig
		autoReq      llm.RouteRequest
		prevMain     llm.ResolvedModel
	)
	if useSingleHop {
		audioDecider = h.voiceAudioDeciderInstance()
		snap = h.buildFastSnapshot(busyAtStop)
		router = h.modelRouter()
		if !busyAtStop {
			switchInst = h.customSwitchInstruction()
			autoPlan, autoOuterCfg, autoReq, prevMain = h.prepareAutoPoolForFast("", false)
		}
	}

	async := h.isRunning()
	run := func() {
		defer cancel()
		audio, mimeType, stopErr := rec.Stop()
		var (
			text      string
			err       error
			singleHop auto.AudioDecision
			preRouted *llm.ResolvedModel
		)
		if stopErr != nil {
			err = stopErr
		} else if useSingleHop {
			if busyAtStop {
				singleHop, err = audioDecider.DecideBusyAudio(transCtx, auto.BusyRequest{
					Snapshot: snap,
				}, audio, mimeType)
			} else {
				singleHop, err = audioDecider.DecideIdleAudio(transCtx, auto.IdleRequest{
					Snapshot:          snap,
					AutoPlan:          autoPlan,
					SwitchInstruction: switchInst,
				}, audio, mimeType)
			}
			if err == nil {
				text = singleHop.Transcript
				if !singleHop.Parsed && text == "" {
					// Malformed output without TRANSCRIPT header: fall back to pure STT.
					text, _, err = transcriber.Transcribe(transCtx, audio, mimeType)
				} else if singleHop.Parsed && text != "" && !busyAtStop && singleHop.Decision.Action == auto.ActionDelegate && autoPlan != nil {
					autoReq.Hints.Prompt = text
					preRouted = resolveFastDelegateChoice(transCtx, router, autoPlan, autoOuterCfg, autoReq, prevMain, singleHop.Decision, nil)
				}
			}
		} else {
			text, _, err = transcriber.Transcribe(transCtx, audio, mimeType)
		}

		finish := func() {
			closeRec := func() {
				if singleHop.Decision.Recording != nil {
					_ = singleHop.Decision.Recording.Close()
					singleHop.Decision.Recording = nil
				}
			}
			if h.session != owner || h.autoVoice.seq != seq {
				closeRec()
				return
			}
			fill := h.autoVoice.fillComposer
			h.autoVoice.phase = voiceIdle
			h.autoVoice.fillComposer = false
			h.autoVoice.cancel = nil
			h.clearVoiceWait()
			h.syncVoiceComposer()
			h.clearVoiceStatus()

			if err != nil {
				closeRec()
				if !errors.Is(err, context.Canceled) {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Voice: %v", err))
					h.redraw()
				}
				return
			}
			text = strings.TrimSpace(text)
			if text == "" {
				closeRec()
				h.showVoiceStatus("No speech detected — wait for mic wave before speaking")
				return
			}
			if fill {
				closeRec()
				h.fillComposerWithVoiceTranscript(text)
				return
			}
			if h.currentDeskPage() != pageAtStop {
				closeRec()
				h.fillComposerWithVoiceTranscript(text)
				h.showVoiceStatus("Page switched — voice transcript added to input")
				return
			}
			if useSingleHop && singleHop.Parsed {
				h.applySingleHopVoiceDecision(text, fastTarget, busyAtStop, startTurnCount, singleHop.Decision, preRouted)
				return
			}
			closeRec()
			h.submitVoiceTranscript(text)
		}
		if async {
			if !h.isRunning() || h.engine == nil {
				if singleHop.Decision.Recording != nil {
					_ = singleHop.Decision.Recording.Close()
				}
				return
			}
			h.engine.Update(finish)
		} else {
			finish()
		}
	}

	if !async {
		run()
		return
	}
	go run()
}

func (h *Host) applySingleHopVoiceDecision(text string, fastTarget llm.ResolvedModel, busyAtStop bool, startTurnCount int, dec auto.Decision, preRouted *llm.ResolvedModel) {
	closeRec := func() {
		if dec.Recording != nil {
			_ = dec.Recording.Close()
			dec.Recording = nil
		}
	}
	h.stopVoiceSpeech()
	h.clearPromptSuggestion()

	if h.activeOverlay != nil || h.promptActive() {
		closeRec()
		h.fillComposerWithVoiceTranscript(text)
		h.showVoiceStatus("Voice transcript added to input")
		return
	}
	if strings.HasPrefix(text, "/") || h.foregroundBusy() != busyAtStop || h.routeState.TurnCount != startTurnCount {
		closeRec()
		h.submitVoiceTranscript(text)
		return
	}
	if h.handleDeskDirectSubmission(text) {
		closeRec()
		h.recordInputHistory(text, true)
		return
	}
	if !busyAtStop {
		if dec.Action == auto.ActionReply || dec.Action == auto.ActionClarify {
			if bypass, _ := auto.ShouldBypassIdle(text, false, h.isMainCacheWarm()); !bypass {
				if !h.runUserPromptSubmitHook(text) {
					closeRec()
					return
				}
				h.recordInputHistory(text, true)
				h.applyFastIdleReply(text, fastTarget, dec, true)
				return
			}
		}
		closeRec()
		h.executeSubmissionWithVoice(text, true, true, true, preRouted)
		return
	}
	h.applyFastBusyDecision(text, fastTarget, startTurnCount, dec, true)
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
	h.stopVoiceSpeech()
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
		if !strings.HasPrefix(text, "/") && h.handleBusyFast(text, true) {
			return
		}
		h.pendingQueue.push(text, nil)
		h.refreshQueuePreview()
		h.redraw()
		return
	}
	h.executeSubmissionWithVoice(text, true, false, true)
}

func (h *Host) cancelVoice(statusMsg string) {
	if h.autoVoice.phase == voiceIdle && h.autoVoice.recording == nil && h.autoVoice.cancel == nil {
		return
	}
	h.stopVoiceTicker()
	h.autoVoice.seq++
	if h.autoVoice.recording != nil {
		rec := h.autoVoice.recording
		h.autoVoice.recording = nil
		_ = rec.Cancel()
	}
	if h.autoVoice.cancel != nil {
		h.autoVoice.cancel()
		h.autoVoice.cancel = nil
	}
	h.autoVoice.phase = voiceIdle
	h.autoVoice.fillComposer = false
	h.resetVoiceMeter()
	h.clearVoiceWait()
	h.syncVoiceComposer()
	if statusMsg != "" {
		h.showVoiceStatus(statusMsg)
	} else {
		h.redraw()
	}
}

func (h *Host) stopAllVoice() {
	h.stopRealtimeVoice()
	h.stopVoiceSpeech()
	h.stopVoiceTicker()
	h.autoVoice.seq++
	if h.autoVoice.recording != nil {
		rec := h.autoVoice.recording
		h.autoVoice.recording = nil
		_ = rec.Cancel()
	}
	if h.autoVoice.cancel != nil {
		h.autoVoice.cancel()
		h.autoVoice.cancel = nil
	}
	h.autoVoice.phase = voiceIdle
	h.autoVoice.fillComposer = false
	h.resetVoiceMeter()
	h.clearVoiceWait()
	h.syncVoiceComposer()
}
