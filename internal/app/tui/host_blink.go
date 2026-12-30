package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/blink"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const maxBlinkExchanges = 2

func (h *Host) blinkEnabled() bool {
	if h.isDeskHost() {
		bs := setting.UserBlinkSettings()
		if bs.Enabled != nil {
			return *bs.Enabled
		}
		return setting.IsAutoModel(h.activeRoute)
	}
	if h.settings == nil {
		return false
	}
	snap := h.settings.Snapshot()
	if snap.Blink.Enabled != nil {
		return *snap.Blink.Enabled
	}
	return setting.IsAutoModel(h.activeRoute)
}

func (h *Host) resolveBlinkTarget() (llm.ResolvedModel, bool) {
	if h.settings == nil {
		return llm.ResolvedModel{}, false
	}
	var cfg setting.ModelConfig
	if h.isDeskHost() {
		cfg = setting.UserModelSlot(setting.SlotBlink)
	} else {
		cfg = h.settings.Snapshot().ResolveModelConfig(setting.SlotBlink)
	}
	if cfg.IsZero() || cfg.IsInherit() || setting.IsAutoModel(cfg.Model) {
		return llm.ResolvedModel{}, false
	}
	cfg.Strict = true
	resolved, err := h.modelRouter().Route(context.Background(), llm.RouteRequest{
		Slot:                setting.SlotBlink,
		Override:            cfg,
		Fallback:            h.mainTarget(),
		DefaultLowestEffort: true,
	})
	if err != nil || resolved.FellBack || resolved.Provider == nil || resolved.ModelID == "" {
		return llm.ResolvedModel{}, false
	}
	return resolved, true
}

func (h *Host) blinkBackend(target llm.ResolvedModel) blink.Backend {
	if h.blinkBackendFactory != nil {
		return h.blinkBackendFactory(target)
	}
	return &blink.TextBackend{
		Client:  target.Client(h.store, 512),
		Session: h.session,
	}
}

func (h *Host) removeActiveSideNote(note *chat.SideNote) {
	if note == nil {
		return
	}
	if idx := slices.Index(h.activeSideNotes, note); idx >= 0 {
		h.activeSideNotes = slices.Delete(h.activeSideNotes, idx, idx+1)
	}
}

func (h *Host) hasPendingImages(text string) bool {
	if len(h.pendingImages) == 0 {
		return false
	}
	for _, m := range core.InlineImageTokenRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 2 {
			continue
		}
		if id, err := strconv.Atoi(m[1]); err == nil {
			if _, ok := h.pendingImages[id]; ok {
				return true
			}
		}
	}
	return false
}

func (h *Host) finishBlinkRecording(rec *session.Completion, annotationText string) {
	if rec != nil {
		_ = aside.FinishChange(context.Background(), rec, annotationText, nil)
		return
	}
	h.persistAnnotation(annotationText)
}

func (h *Host) handleBlinkCommand(rawArgs string) {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(rawArgs)))
	if len(fields) == 0 {
		h.setBlinkEnabled(!h.blinkEnabled())
		return
	}
	switch fields[0] {
	case "toggle":
		h.setBlinkEnabled(!h.blinkEnabled())
	case "on", "enable":
		h.setBlinkEnabled(true)
	case "off", "disable":
		h.setBlinkEnabled(false)
	case "voice", "mic", "ptt":
		h.toggleBlinkVoice()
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
			h.addAnnotation(chat.AnnotationInfo, "Usage: /blink speak [on|off]")
		}
	case "model", "models":
		h.openModelPicker()
		if h.engine != nil {
			h.showStatus("Configure Fast model (System 1) in /models → Auto")
		}
	default:
		h.addAnnotation(chat.AnnotationInfo, "Usage: /blink [on|off|voice|speak|model]")
	}
}

func (h *Host) setBlinkEnabled(enable bool) {
	if enable {
		if _, ok := h.resolveBlinkTarget(); !ok {
			h.addAnnotation(chat.AnnotationWarning, "Blink needs a fast model. Configure Fast model (System 1) in /models → Auto (or set models.blink).")
			h.openModelPicker()
			return
		}
	}
	if err := setting.UpdateBlinkEnabledAt(enable, setting.ScopeUser); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to save Blink setting: %v", err))
		return
	}
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	if enable {
		target, ok := h.resolveBlinkTarget()
		label := ""
		if ok {
			label = target.ModelID
			if target.ThinkingEffort != "" && target.ThinkingEffort != "off" && target.ThinkingEffort != "none" {
				label += " (" + target.ThinkingEffort + ")"
			}
		}
		suffix := ""
		if h.blinkVoiceAvailable() {
			suffix = " · Ctrl+Y voice"
		}
		if label != "" {
			h.addAnnotation(chat.AnnotationSuccess, "Blink on · "+label+suffix)
		} else {
			h.addAnnotation(chat.AnnotationSuccess, "Blink on"+suffix)
		}
	} else {
		h.stopAllBlinkVoice()
		h.addAnnotation(chat.AnnotationInfo, "Blink off")
	}
	h.syncVoiceComposer()
	h.refreshStatus()
	h.redraw()
}

func (h *Host) buildBlinkSnapshot(busy bool) blink.Snapshot {
	snap := blink.Snapshot{
		Busy:             busy,
		WarmCache:        h.isMainCacheWarm(),
		WarmPrefixTokens: h.contextTokens,
		RecentError:      h.routeState.RecentError,
	}
	if h.currentModel != nil {
		snap.ActiveModel = h.currentModel.ModelID
	}
	if busy {
		if len(h.activeTools) > 0 {
			snap.ActivePhase = "tool"
			for _, tc := range h.activeTools {
				snap.ActiveTool = tc.Name()
				break
			}
		} else if h.streaming {
			snap.ActivePhase = "streaming"
		} else if h.compacting {
			snap.ActivePhase = "compacting"
		}
	}
	if h.tasks != nil {
		for _, t := range h.tasks.ListRunning() {
			info := t.GetStatus()
			snap.ActiveTasks = append(snap.ActiveTasks, blink.TaskSummary{
				ID:          info.ID,
				Kind:        string(info.Type),
				Description: info.Description,
				Status:      string(info.Status),
			})
		}
	}
	snap.RecentTurns = extractRecentTurnDigests(h.activeMessages(), 3)
	return snap
}

func (h *Host) isMainCacheWarm() bool {
	if h.contextTokens < setting.DefaultAutoCacheMinTokens {
		return false
	}
	if !h.routeState.LastInferenceAt.IsZero() && !h.routeState.Compacted {
		elapsed := time.Since(h.routeState.LastInferenceAt)
		return elapsed >= 0 && elapsed < setting.DefaultAutoCacheTTL
	}
	return false
}

func extractRecentTurnDigests(msgs []core.Message, limit int) []blink.TurnDigest {
	if len(msgs) == 0 || limit <= 0 {
		return nil
	}
	var turns []blink.TurnDigest
	for _, m := range msgs {
		txt := strings.TrimSpace(m.Content.Text())
		if txt == "" {
			continue
		}
		switch m.Role {
		case ai.RoleUser:
			turns = append(turns, blink.TurnDigest{User: txt})
		case ai.RoleAssistant:
			if len(turns) == 0 {
				turns = append(turns, blink.TurnDigest{Assistant: txt})
			} else if turns[len(turns)-1].Assistant == "" {
				turns[len(turns)-1].Assistant = txt
			} else {
				turns[len(turns)-1].Assistant += " " + txt
			}
		}
	}
	if len(turns) > limit {
		turns = turns[len(turns)-limit:]
	}
	return turns
}

func (h *Host) recordBlinkExchange(ex blink.Exchange) {
	if strings.TrimSpace(ex.Question) == "" || strings.TrimSpace(ex.Answer) == "" {
		return
	}
	h.blinkExchanges = append(h.blinkExchanges, ex)
	if len(h.blinkExchanges) > maxBlinkExchanges {
		h.blinkExchanges = h.blinkExchanges[len(h.blinkExchanges)-maxBlinkExchanges:]
	}
}

func (h *Host) attachBlinkReminder() {
	if len(h.blinkExchanges) == 0 || h.reminders == nil {
		return
	}
	body := blink.FormatReminder(h.blinkExchanges)
	h.blinkExchanges = nil
	if body != "" {
		h.reminders.Enqueue(reminder.Wrap(body))
	}
}

func (h *Host) handleBusyBlink(text string, voiceOrigin ...bool) bool {
	if !h.blinkEnabled() || h.routing || h.hasPendingImages(text) {
		return false
	}
	target, ok := h.resolveBlinkTarget()
	if !ok {
		return false
	}
	backend := h.blinkBackend(target)
	req := blink.BusyRequest{
		Input:    text,
		Snapshot: h.buildBlinkSnapshot(true),
	}
	owner := h.session
	startTurnCount := h.routeState.TurnCount
	speakReply := len(voiceOrigin) > 0 && voiceOrigin[0]
	h.blinkBusySeq++
	seq := h.blinkBusySeq
	h.recordInputHistory(text, speakReply)
	if h.engine != nil {
		h.showStatus("Blink…")
	}

	var card *chat.SideNote
	ensureCard := func() *chat.SideNote {
		if card == nil {
			card = chat.NewBlinkNote(text, "")
			h.activeSideNotes = append(h.activeSideNotes, card)
			h.appendDocumentNode(card)
			h.redraw()
		}
		return card
	}
	discardCard := func() {
		if card != nil {
			h.removeActiveSideNote(card)
			h.removeDocumentNode(card)
			card = nil
		}
	}

	parentCtx := h.sessionBackgroundContext()
	run := func() {
		dec, err := backend.DecideBusy(parentCtx, req, blink.StreamCallbacks{
			OnDirective: func(action blink.Action, _ int, _ string) {
				if action != blink.ActionReply {
					return
				}
				apply := func() {
					if h.session != owner || h.blinkBusySeq != seq {
						return
					}
					ensureCard()
				}
				if h.engine != nil {
					h.engine.Update(apply)
				} else {
					apply()
				}
			},
			OnDelta: func(delta string) {
				apply := func() {
					if h.session != owner || h.blinkBusySeq != seq {
						return
					}
					c := ensureCard()
					c.AppendDelta(delta)
					if h.view != nil && h.view.Transcript != nil && h.view.Transcript.PinnedBottom() {
						h.view.Transcript.ScrollToBottom()
					}
					h.redraw()
				}
				if h.engine != nil {
					h.engine.Update(apply)
				} else {
					apply()
				}
			},
		})
		finish := func() {
			if h.session != owner || h.blinkBusySeq != seq {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardCard()
				return
			}
			if err != nil || dec.Fallback {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardCard()
				h.pendingQueue.push(text, nil)
				h.refreshQueuePreview()
				h.redraw()
				return
			}
			switch dec.Action {
			case blink.ActionReply:
				c := ensureCard()
				c.SetAnswer(dec.Text, false)
				h.removeActiveSideNote(c)
				h.finishBlinkRecording(dec.Recording, chat.BlinkAnnotation(text, dec.Text, ""))
				h.recordBlinkExchange(blink.Exchange{Question: text, Answer: dec.Text, Action: blink.ActionReply})
				if speakReply {
					h.speakBlinkReply(dec.Text)
				}
				h.redraw()
			case blink.ActionInterrupt:
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardCard()
				h.appendDocumentNode(chat.NewBlinkActionAnnotation("interrupted current turn"))
				if h.foregroundBusy() && h.routeState.TurnCount == startTurnCount {
					h.pendingQueue.pushFront(text, nil, true)
					h.refreshQueuePreview()
					h.Interrupt()
				} else if h.foregroundBusy() {
					h.pendingQueue.push(text, nil)
					h.refreshQueuePreview()
				} else {
					h.executeSubmission(text, true, true)
				}
				h.redraw()
			default: // ActionSteer
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardCard()
				h.pendingQueue.push(text, nil)
				h.refreshQueuePreview()
				h.appendDocumentNode(chat.NewBlinkActionAnnotation("queued for next step"))
				h.redraw()
			}
		}
		if h.engine != nil {
			h.engine.Update(finish)
		} else {
			finish()
		}
	}

	if h.engine == nil {
		run()
		return true
	}
	go run()
	return true
}

func (h *Host) tryIdleBlink(content, display string, attachments []core.Attachment, onDelegate func(preRouted *llm.ResolvedModel), voiceOrigin ...bool) bool {
	if !h.blinkEnabled() {
		return false
	}
	if bypass, _ := blink.ShouldBypassIdle(content, len(attachments) > 0, h.isMainCacheWarm()); bypass {
		return false
	}
	target, ok := h.resolveBlinkTarget()
	if !ok {
		return false
	}

	var (
		autoPlan     *llm.AutoPoolPlan
		autoOuterCfg setting.ModelConfig
		autoReq      llm.RouteRequest
		prevMain     llm.ResolvedModel
	)
	if h.activeRoute != "" {
		prevMain = h.mainTarget()
		autoOuterCfg = setting.ModelConfig{Model: h.activeRoute, Strict: true}
		if h.isDeskHost() {
			if deskCfg := setting.UserModelSlot(setting.SlotDesk); setting.IsAutoModel(deskCfg.Model) {
				autoOuterCfg = deskCfg
			}
		} else if h.settings != nil {
			if mainCfg := h.settings.Snapshot().ResolveModelConfig(setting.SlotMain); setting.IsAutoModel(mainCfg.Model) {
				autoOuterCfg = mainCfg
			}
		}
		stateCopy := h.routeState
		autoReq = llm.RouteRequest{
			Slot:     h.activeMainSlot(),
			Override: autoOuterCfg,
			Fallback: prevMain,
			Hints: llm.RouteHints{
				Prompt:       content,
				HasImages:    len(attachments) > 0,
				PrefixTokens: h.contextTokens,
				Session:      &stateCopy,
			},
		}
		if plan, hasPlan := h.modelRouter().PrepareAutoPool(h.activeRoute, autoReq); hasPlan {
			autoPlan = &plan
		}
	}

	backend := h.blinkBackend(target)
	req := blink.IdleRequest{
		Input:     content,
		HasImages: len(attachments) > 0,
		Snapshot:  h.buildBlinkSnapshot(false),
		AutoPlan:  autoPlan,
	}

	var card *chat.SideNote
	discardCard := func() {
		if card != nil {
			h.removeActiveSideNote(card)
			h.removeDocumentNode(card)
			card = nil
		}
	}

	blinkCtx, blinkCancel := context.WithCancel(h.sessionBackgroundContext())
	h.routeSeq++
	seq := h.routeSeq
	speakReply := len(voiceOrigin) > 0 && voiceOrigin[0]
	h.routing = true
	h.routeCancel = blinkCancel
	h.routeCleanup = discardCard
	owner := h.session
	h.streaming = true
	h.view.Wait.Start("Blink…")
	h.redraw()

	ensureCard := func(action blink.Action) *chat.SideNote {
		badge := ""
		if action == blink.ActionClarify {
			badge = "clarify"
		}
		if card == nil {
			h.view.Wait.Stop()
			card = chat.NewBlinkNote(display, badge)
			h.activeSideNotes = append(h.activeSideNotes, card)
			h.appendDocumentNode(card)
			h.redraw()
		} else if badge != "" {
			card.SetSubBadge(badge)
		}
		return card
	}

	run := func() {
		defer blinkCancel()
		dec, err := backend.DecideIdle(blinkCtx, req, blink.StreamCallbacks{
			OnDirective: func(action blink.Action, _ int, _ string) {
				if action != blink.ActionReply && action != blink.ActionClarify {
					return
				}
				apply := func() {
					if h.session != owner || h.routeSeq != seq || !h.streaming {
						return
					}
					ensureCard(action)
				}
				if h.engine != nil {
					h.engine.Update(apply)
				} else {
					apply()
				}
			},
			OnDelta: func(delta string) {
				apply := func() {
					if h.session != owner || h.routeSeq != seq || !h.streaming {
						return
					}
					c := ensureCard(blink.ActionReply)
					c.AppendDelta(delta)
					if h.view != nil && h.view.Transcript != nil && h.view.Transcript.PinnedBottom() {
						h.view.Transcript.ScrollToBottom()
					}
					h.redraw()
				}
				if h.engine != nil {
					h.engine.Update(apply)
				} else {
					apply()
				}
			},
		})

		var preRouted *llm.ResolvedModel
		willDelegate := err != nil || dec.Fallback || dec.Action == blink.ActionDelegate
		if willDelegate && autoPlan != nil && !errors.Is(err, context.Canceled) {
			desiredIdx := 0
			classified := false
			reason := "fallback"
			if err == nil && !dec.Fallback && dec.Action == blink.ActionDelegate {
				reason = dec.Reason
				if dec.Choice >= 1 && dec.Choice <= len(autoPlan.Candidates) {
					desiredIdx = dec.Choice - 1
					classified = true
					if reason == "" {
						reason = "router"
					}
				} else if len(autoPlan.Candidates) == 1 {
					classified = true
					if reason == "" {
						reason = "default"
					}
				} else {
					reason = "fallback"
				}
			}
			resolveCtx := blinkCtx
			if resolveCtx.Err() != nil {
				resolveCtx = h.sessionBackgroundContext()
			}
			if resolved, rerr := h.modelRouter().ResolveAutoPoolChoice(resolveCtx, *autoPlan, autoOuterCfg, autoReq, prevMain, desiredIdx, reason, classified); rerr == nil {
				preRouted = &resolved
			}
		}

		finish := func() {
			if h.routeSeq != seq {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardCard()
				return
			}
			h.routeCancel = nil
			h.routeCleanup = nil
			h.routing = false
			if h.session != owner || !h.streaming {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardCard()
				return
			}
			if err == nil && !dec.Fallback && (dec.Action == blink.ActionReply || dec.Action == blink.ActionClarify) {
				badge := ""
				if dec.Action == blink.ActionClarify {
					badge = "clarify"
				}
				c := ensureCard(dec.Action)
				c.SetAnswer(dec.Text, false)
				h.removeActiveSideNote(c)
				h.streaming = false
				h.view.Wait.Stop()
				h.finishBlinkRecording(dec.Recording, chat.BlinkAnnotation(display, dec.Text, badge))
				h.recordBlinkExchange(blink.Exchange{Question: display, Answer: dec.Text, Action: dec.Action})
				if speakReply {
					h.speakBlinkReply(dec.Text)
				}
				h.syncDeskState()
				h.refreshStatus()
				h.drainIdleQueues()
				h.redraw()
				return
			}
			if dec.Recording != nil {
				_ = dec.Recording.Close()
			}
			discardCard()
			h.streaming = false
			h.view.Wait.Stop()
			onDelegate(preRouted)
		}
		if h.engine != nil {
			h.engine.Update(finish)
		} else {
			finish()
		}
	}

	if h.engine == nil {
		run()
		return true
	}
	go run()
	return true
}
