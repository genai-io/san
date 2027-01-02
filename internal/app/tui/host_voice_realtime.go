package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/voice"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/realtime"
)

const (
	realtimeDialTimeout  = 15 * time.Second
	realtimeWriteTimeout = 5 * time.Second
)

type realtimeSessionOpener func(ctx context.Context, systemPrompt string, tools []ai.Schema) (auto.RealtimeSession, error)

type sdkRealtimeAdapter struct {
	sess      realtime.Session
	events    chan auto.RealtimeEvent
	stopCh    chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func newSDKRealtimeAdapter(sess realtime.Session) *sdkRealtimeAdapter {
	a := &sdkRealtimeAdapter{
		sess:   sess,
		events: make(chan auto.RealtimeEvent, 64),
		stopCh: make(chan struct{}),
		done:   make(chan struct{}),
	}
	go a.pump()
	return a
}

func (a *sdkRealtimeAdapter) pump() {
	// Close events before done so Close() waiting on <-a.done observes a closed Events().
	defer close(a.done)
	defer close(a.events)
	src := a.sess.Events()
	if src == nil {
		return
	}
	for {
		select {
		case <-a.stopCh:
			return
		case ev, ok := <-src:
			if !ok {
				return
			}
			mapped, emit := translateRealtimeEvent(ev)
			if !emit {
				continue
			}
			select {
			case a.events <- mapped:
			case <-a.stopCh:
				return
			}
		}
	}
}

func translateRealtimeEvent(ev realtime.Event) (auto.RealtimeEvent, bool) {
	switch ev.Type {
	case realtime.EventUserTranscript:
		return auto.RealtimeEvent{Type: auto.RealtimeEventUserTranscript, Text: ev.Text}, true
	case realtime.EventAssistantAudio:
		return auto.RealtimeEvent{Type: auto.RealtimeEventAssistantAudio, Audio: ev.Audio}, true
	case realtime.EventAssistantText:
		return auto.RealtimeEvent{Type: auto.RealtimeEventAssistantText, Text: ev.Text}, true
	case realtime.EventToolCall:
		if ev.ToolCall == nil {
			return auto.RealtimeEvent{}, false
		}
		return auto.RealtimeEvent{
			Type: auto.RealtimeEventToolCall,
			ToolCall: &auto.RealtimeToolCall{
				ID:   ev.ToolCall.ID,
				Name: ev.ToolCall.Name,
				Args: ev.ToolCall.Args,
			},
		}, true
	case realtime.EventInterrupted:
		return auto.RealtimeEvent{Type: auto.RealtimeEventInterrupted}, true
	case realtime.EventTurnComplete:
		return auto.RealtimeEvent{Type: auto.RealtimeEventTurnComplete}, true
	case realtime.EventError:
		return auto.RealtimeEvent{Type: auto.RealtimeEventError, Err: ev.Err}, true
	default:
		return auto.RealtimeEvent{}, false
	}
}

func (a *sdkRealtimeAdapter) SendAudio(ctx context.Context, pcm []byte) error {
	return a.sess.SendAudio(ctx, pcm)
}

func (a *sdkRealtimeAdapter) SendText(ctx context.Context, text string) error {
	return a.sess.SendText(ctx, text, true)
}

func (a *sdkRealtimeAdapter) SendToolResult(ctx context.Context, callID, name string, result map[string]any) error {
	return a.sess.SendToolResult(ctx, callID, name, result)
}

func (a *sdkRealtimeAdapter) Interrupt(ctx context.Context) error {
	return a.sess.Interrupt(ctx)
}

func (a *sdkRealtimeAdapter) Events() <-chan auto.RealtimeEvent {
	return a.events
}

func (a *sdkRealtimeAdapter) Close() error {
	var err error
	a.closeOnce.Do(func() {
		close(a.stopCh)
		err = a.sess.Close()
		<-a.done
	})
	return err
}

func (h *Host) voiceDuplexInstance() voice.DuplexAudio {
	if h.autoVoice.duplex != nil {
		return h.autoVoice.duplex
	}
	rec, _ := h.voiceRecorderInstance().(*voice.OSRecorder)
	h.autoVoice.duplex = voice.NewOSDuplexAudio(rec)
	return h.autoVoice.duplex
}

func (h *Host) realtimeVoiceActive() bool {
	return h.autoVoice.realtimeBridge != nil || h.autoVoice.realtimeOpening
}

func (h *Host) realtimeVoiceModeLabel() string {
	if h.autoVoice.echoMode == voice.EchoGuardHeadphones {
		return "headphones"
	}
	return "ducking"
}

func (h *Host) runOnUI(fn func()) {
	if h.isRunning() && h.engine != nil {
		h.engine.Update(fn)
		return
	}
	fn()
}

func (h *Host) startRealtimeVoice() {
	if h.realtimeVoiceActive() {
		return
	}
	duplex := h.voiceDuplexInstance()
	if !duplex.Available() {
		h.addAnnotation(chat.AnnotationWarning, "Live voice requires a continuous audio backend (install sox or ffmpeg/ffplay).")
		h.redraw()
		return
	}
	opener := h.autoVoice.realtimeOpener
	if opener == nil {
		settings := h.voiceSettings()
		opener = func(ctx context.Context, systemPrompt string, tools []ai.Schema) (auto.RealtimeSession, error) {
			sess, _, err := llm.OpenRealtimeSession(ctx, settings, systemPrompt, tools)
			if err != nil {
				return nil, err
			}
			return newSDKRealtimeAdapter(sess), nil
		}
	}
	h.stopAllVoice()

	h.autoVoice.realtimeGen++
	gen := h.autoVoice.realtimeGen
	owner := h.session
	echoMode := h.autoVoice.echoMode
	openCtx, openCancel := context.WithCancel(h.sessionBackgroundContext())
	h.autoVoice.realtimeOpenCancel = openCancel
	h.autoVoice.realtimeOpening = true
	h.refreshStatus()
	h.redraw()

	snap := h.buildFastSnapshot(h.foregroundBusy())
	sysPrompt := auto.BuildRealtimeSystemPrompt(snap, h.customSwitchInstruction())
	tools := auto.RealtimeToolDeclarations()
	backendName := duplex.BackendName()
	async := h.isRunning() && h.engine != nil
	engine := h.engine

	runOpen := func() {
		// Dial the remote realtime session with a bounded timeout before opening
		// OS mic/speaker pipelines so credential or network failures never spin
		// up audio hardware or hang indefinitely.
		dialCtx, dialCancel := context.WithTimeout(openCtx, realtimeDialTimeout)
		sess, err := opener(dialCtx, sysPrompt, tools)
		dialCancel()
		if err != nil {
			openCancel()
			h.finishRealtimeOpenError(async, engine, owner, gen, fmt.Sprintf("Live voice connection failed: %v", err))
			return
		}
		in, err := duplex.OpenInput(openCtx)
		if err != nil {
			_ = sess.Close()
			openCancel()
			h.finishRealtimeOpenError(async, engine, owner, gen, fmt.Sprintf("Live voice mic failed: %v", err))
			return
		}
		out, err := duplex.OpenOutput(openCtx, voice.PCMOutputSampleRate)
		if err != nil {
			_ = in.Close()
			_ = sess.Close()
			openCancel()
			h.finishRealtimeOpenError(async, engine, owner, gen, fmt.Sprintf("Live voice speaker failed: %v", err))
			return
		}
		guarded := &voice.EchoGuardedInput{
			Input:  in,
			Output: out,
			Mode:   echoMode,
		}

		closeHandles := func() {
			openCancel()
			doClose := func() {
				_ = guarded.Close()
				_ = out.Close()
				_ = sess.Close()
			}
			if async {
				go doClose()
				return
			}
			doClose()
		}

		attach := func() {
			if h.session != owner || h.autoVoice.realtimeGen != gen {
				closeHandles()
				return
			}
			h.autoVoice.realtimeOpening = false
			h.autoVoice.realtimeOpenCancel = nil

			bridge, err := auto.StartRealtimeBridge(openCtx, auto.RealtimeBridgeConfig{
				Session: sess,
				Input:   guarded,
				Output:  out,
				Callbacks: auto.RealtimeCallbacks{
					Snapshot: func(cbCtx context.Context) (auto.Snapshot, bool) {
						if !h.isRunning() || engine == nil {
							return h.buildFastSnapshot(h.foregroundBusy()), true
						}
						ch := make(chan auto.Snapshot, 1)
						engine.Update(func() {
							if h.session != owner || h.autoVoice.realtimeGen != gen {
								return
							}
							ch <- h.buildFastSnapshot(h.foregroundBusy())
						})
						select {
						case s := <-ch:
							return s, true
						case <-cbCtx.Done():
							return auto.Snapshot{}, false
						}
					},
					OnDelegate: func(instruction string) string {
						h.runOnUI(func() {
							if h.session != owner || h.autoVoice.realtimeGen != gen {
								return
							}
							h.submitRealtimeInstruction(instruction, false)
						})
						return "delegated to System 2"
					},
					OnSteer: func(instruction string) string {
						h.runOnUI(func() {
							if h.session != owner || h.autoVoice.realtimeGen != gen {
								return
							}
							if !h.foregroundBusy() && !h.promptActive() && h.activeOverlay == nil {
								h.submitRealtimeInstruction(instruction, false)
								return
							}
							h.autoFast.markSteered()
							h.routeState.RecentSteer = true
							h.pendingQueue.push(instruction, nil)
							h.refreshQueuePreview()
							h.appendDocumentNode(chat.NewFastActionAnnotation("queued for next step"))
							h.redraw()
						})
						return "queued for next step"
					},
					OnInterrupt: func(instruction string) string {
						h.runOnUI(func() {
							if h.session != owner || h.autoVoice.realtimeGen != gen {
								return
							}
							h.autoFast.markSteered()
							h.routeState.RecentSteer = true
							h.appendDocumentNode(chat.NewFastActionAnnotation("interrupted current turn"))
							if h.foregroundBusy() {
								h.pendingQueue.pushFront(instruction, nil, true)
								h.refreshQueuePreview()
								h.Interrupt()
							} else {
								h.submitRealtimeInstruction(instruction, true)
							}
							h.redraw()
						})
						return "interrupted and restarted"
					},
					OnError: func(err error) {
						h.runOnUI(func() {
							if h.session != owner || h.autoVoice.realtimeGen != gen {
								return
							}
							h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Live voice: %v", err))
							h.redraw()
						})
					},
					OnIdleTimeout: func() {
						h.runOnUI(func() {
							if h.session != owner || h.autoVoice.realtimeGen != gen {
								return
							}
							h.addAnnotation(chat.AnnotationInfo, "Live voice paused after idle timeout")
							h.redraw()
						})
					},
					OnClose: func() {
						// Always release openCtx even when stopRealtimeVoice already
						// bumped realtimeGen or the TUI event loop has stopped.
						openCancel()
						h.runOnUI(func() {
							if h.session != owner || h.autoVoice.realtimeGen != gen {
								return
							}
							h.autoVoice.realtimeBridge = nil
							h.autoVoice.realtimeEcho = nil
							h.refreshStatus()
							h.redraw()
						})
					},
				},
			})
			if err != nil {
				closeHandles()
				h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Live voice failed to start: %v", err))
				h.refreshStatus()
				h.redraw()
				return
			}

			guarded.SetMode(h.autoVoice.echoMode)
			h.autoVoice.realtimeBridge = bridge
			h.autoVoice.realtimeEcho = guarded
			h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Live voice connected (%s · %s)", backendName, h.realtimeVoiceModeLabel()))
			h.refreshStatus()
			h.redraw()
		}
		if async {
			if !h.isRunning() {
				closeHandles()
				return
			}
			engine.Update(attach)
			return
		}
		attach()
	}

	if async {
		go runOpen()
		return
	}
	runOpen()
}

func (h *Host) finishRealtimeOpenError(async bool, engine interface{ Update(func()) }, owner any, gen uint64, msg string) {
	deliver := func() {
		if h.session != owner || h.autoVoice.realtimeGen != gen {
			return
		}
		h.autoVoice.realtimeOpening = false
		h.autoVoice.realtimeOpenCancel = nil
		h.addAnnotation(chat.AnnotationWarning, msg)
		h.refreshStatus()
		h.redraw()
	}
	if async {
		if !h.isRunning() || engine == nil {
			return
		}
		engine.Update(deliver)
		return
	}
	deliver()
}

// submitRealtimeInstruction dispatches a model-generated System 1 tool
// instruction safely to System 2 without ever executing slash commands.
func (h *Host) submitRealtimeInstruction(instruction string, forceFront bool) {
	text := strings.TrimSpace(instruction)
	if text == "" {
		return
	}
	if h.promptActive() || h.activeOverlay != nil || h.foregroundBusy() {
		if forceFront {
			h.pendingQueue.pushFront(text, nil, true)
		} else {
			h.pendingQueue.push(text, nil)
		}
		h.refreshQueuePreview()
		h.redraw()
		return
	}
	if h.handleDeskDirectSubmission(text) {
		h.recordInputHistory(text, true)
		return
	}
	// Bypass slash-command parsing on model-generated tool arguments so
	// untrusted context cannot trigger local slash commands.
	if h.dispatchTurnWithVoice(text, text, true, true, nil) {
		h.recordInputHistory(text, true)
	}
}

func (h *Host) stopRealtimeVoice() {
	wasActive := h.realtimeVoiceActive()
	h.autoVoice.realtimeGen++
	h.autoVoice.realtimeOpening = false
	if h.autoVoice.realtimeOpenCancel != nil {
		h.autoVoice.realtimeOpenCancel()
		h.autoVoice.realtimeOpenCancel = nil
	}
	bridge := h.autoVoice.realtimeBridge
	h.autoVoice.realtimeBridge = nil
	h.autoVoice.realtimeEcho = nil
	if bridge != nil {
		// Cancel synchronously so any blocked UI Snapshot callback unblocks
		// immediately, and close asynchronously when the TUI event loop is active.
		bridge.Cancel()
		if h.isRunning() {
			go func() { _ = bridge.Close() }()
		} else {
			_ = bridge.Close()
		}
	}
	if wasActive {
		h.refreshStatus()
	}
}

func (h *Host) bargeInRealtimeVoice() {
	bridge := h.autoVoice.realtimeBridge
	if bridge == nil || !bridge.Speaking() {
		return
	}
	parent := h.sessionBackgroundContext()
	run := func() {
		ctx, cancel := context.WithTimeout(parent, realtimeWriteTimeout)
		defer cancel()
		_ = bridge.BargeIn(ctx)
	}
	if h.isRunning() {
		go run()
		return
	}
	run()
}

func (h *Host) injectRealtimeBrief(req auto.BriefRequest) bool {
	bridge := h.autoVoice.realtimeBridge
	if bridge == nil {
		return false
	}
	req.Snapshot.LastError = h.autoFast.lastError
	summary := strings.TrimSpace(auto.FallbackBrief(req))
	if summary == "" {
		return true
	}
	parent := h.sessionBackgroundContext()
	run := func() {
		ctx, cancel := context.WithTimeout(parent, realtimeWriteTimeout)
		defer cancel()
		_ = bridge.InjectSystemUpdate(ctx, summary)
	}
	if h.isRunning() {
		go run()
		return true
	}
	run()
	return true
}

func (h *Host) handleVoiceLiveCommand(args []string) {
	if len(args) == 0 {
		if h.realtimeVoiceActive() {
			h.stopRealtimeVoice()
			h.addAnnotation(chat.AnnotationInfo, "Live voice stopped")
			h.redraw()
			return
		}
		h.startRealtimeVoice()
		return
	}
	switch args[0] {
	case "on", "start":
		h.startRealtimeVoice()
	case "off", "stop":
		if h.realtimeVoiceActive() {
			h.stopRealtimeVoice()
			h.addAnnotation(chat.AnnotationInfo, "Live voice stopped")
			h.redraw()
		}
	case "ducking", "headphones", "full", "duplex":
		mode := voice.ParseEchoGuardMode(args[0])
		h.autoVoice.echoMode = mode
		if h.autoVoice.realtimeEcho != nil {
			h.autoVoice.realtimeEcho.SetMode(mode)
		}
		h.addAnnotation(chat.AnnotationInfo, "Live voice echo guard set to "+h.realtimeVoiceModeLabel())
		h.refreshStatus()
		h.redraw()
	default:
		h.addAnnotation(chat.AnnotationInfo, "Usage: /voice live [on|off|ducking|headphones]")
		h.redraw()
	}
}
