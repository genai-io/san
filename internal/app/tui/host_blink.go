package tui

import (
	"context"
	"errors"
	"fmt"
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

func (h *Host) fastModelDisplayName(target llm.ResolvedModel) string {
	if target.ModelID == "" {
		return "Fast model"
	}
	if h.store != nil {
		if disp := h.store.CachedModelDisplayName(target.ModelID); disp != "" {
			return disp
		}
	}
	return target.ModelID
}

func displayModelKey(modelID, effort string) string {
	return modelID + "\x00" + effort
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
	arg := strings.ToLower(strings.TrimSpace(rawArgs))
	switch arg {
	case "", "toggle":
		h.setBlinkEnabled(!h.blinkEnabled())
	case "on", "enable":
		h.setBlinkEnabled(true)
	case "off", "disable":
		h.setBlinkEnabled(false)
	case "model", "models":
		h.openModelPicker()
		if h.engine != nil {
			h.showStatus("Configure Fast model (System 1) in /models → Auto")
		}
	default:
		h.addAnnotation(chat.AnnotationInfo, "Usage: /blink [on|off|model]")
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
		if label != "" {
			h.addAnnotation(chat.AnnotationSuccess, "Blink on · "+label)
		} else {
			h.addAnnotation(chat.AnnotationSuccess, "Blink on")
		}
	} else {
		h.addAnnotation(chat.AnnotationInfo, "Blink off")
	}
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

func (h *Host) handleBusyBlink(text string) bool {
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
	h.blinkBusySeq++
	seq := h.blinkBusySeq
	h.recordInputHistory(text, false)
	if h.engine != nil {
		h.showStatus("Blink…")
	}

	var (
		um *chat.UserMessage
		am *chat.AssistantMessage
	)
	fastModelName := h.fastModelDisplayName(target)
	fastKey := displayModelKey(target.ModelID, target.ThinkingEffort)
	ensureTurn := func() *chat.AssistantMessage {
		if um == nil {
			um = chat.NewUserMessage(text)
			if h.lastDisplayedModel != fastKey {
				um.SetAutoRoute(chat.AutoRouteTransition{
					Show:   true,
					Model:  fastModelName,
					Effort: target.ThinkingEffort,
					Reason: "fast",
				})
			}
			h.lastDisplayedModel = fastKey
			am = chat.NewAssistantMessage(chat.ThinkingHidden)
			h.appendDocumentNode(um)
			h.appendDocumentNode(am)
			h.redraw()
		}
		return am
	}
	discardTurn := func() {
		if am != nil {
			h.removeDocumentNode(am)
			am = nil
		}
		if um != nil {
			h.removeDocumentNode(um)
			um = nil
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
					ensureTurn()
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
					msg := ensureTurn()
					msg.AppendText(delta)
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
				discardTurn()
				return
			}
			if err != nil || dec.Fallback {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				h.pendingQueue.push(text, nil)
				h.refreshQueuePreview()
				h.redraw()
				return
			}
			switch dec.Action {
			case blink.ActionReply:
				msg := ensureTurn()
				if dec.Text != "" {
					msg.SetText(dec.Text)
				}
				msg.Finish(false)
				h.allAssistants = append(h.allAssistants, msg)
				h.finishBlinkRecording(dec.Recording, chat.BlinkAnnotation(text, dec.Text, ""))
				h.recordBlinkExchange(blink.Exchange{Question: text, Answer: dec.Text, Action: blink.ActionReply})
				h.redraw()
			case blink.ActionInterrupt:
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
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
				discardTurn()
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

func (h *Host) tryIdleBlink(content, display string, attachments []core.Attachment, onDelegate func(preRouted *llm.ResolvedModel)) bool {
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

	customSwitchInst := ""
	if h.settings != nil {
		if inst, _ := setting.ResolveAutoInstruction(h.cwd, h.settings.Snapshot().AutoInstruction); inst != "" {
			customSwitchInst = inst
		}
	}
	backend := h.blinkBackend(target)
	req := blink.IdleRequest{
		Input:             content,
		HasImages:         len(attachments) > 0,
		Snapshot:          h.buildBlinkSnapshot(false),
		AutoPlan:          autoPlan,
		SwitchInstruction: customSwitchInst,
	}

	var (
		um        *chat.UserMessage
		am        *chat.AssistantMessage
		showRoute bool
	)
	fastModelName := h.fastModelDisplayName(target)
	fastKey := displayModelKey(target.ModelID, target.ThinkingEffort)
	discardTurn := func() {
		if am != nil {
			h.removeDocumentNode(am)
			am = nil
		}
		if um != nil {
			h.removeDocumentNode(um)
			um = nil
		}
	}

	blinkCtx, blinkCancel := context.WithCancel(h.sessionBackgroundContext())
	h.routeSeq++
	seq := h.routeSeq
	h.routing = true
	h.routeCancel = blinkCancel
	h.routeCleanup = discardTurn
	owner := h.session
	h.streaming = true
	if setting.IsAutoModel(h.activeRoute) {
		h.view.Wait.SetModel(fastModelName)
	}
	h.view.Wait.Start("")
	h.redraw()

	ensureTurn := func(action blink.Action) *chat.AssistantMessage {
		reason := "fast"
		if action == blink.ActionClarify {
			reason = "clarify"
		}
		if um == nil {
			showRoute = h.lastDisplayedModel != fastKey
			um = chat.NewUserMessage(display)
			if showRoute {
				um.SetAutoRoute(chat.AutoRouteTransition{
					Show:   true,
					Model:  fastModelName,
					Effort: target.ThinkingEffort,
					Reason: reason,
				})
			}
			h.lastDisplayedModel = fastKey
			am = chat.NewAssistantMessage(chat.ThinkingHidden)
			h.appendDocumentNode(um)
			h.appendDocumentNode(am)
			h.redraw()
		} else if action == blink.ActionClarify && showRoute {
			um.SetAutoRoute(chat.AutoRouteTransition{
				Show:   true,
				Model:  fastModelName,
				Effort: target.ThinkingEffort,
				Reason: "clarify",
			})
		}
		return am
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
					ensureTurn(action)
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
					h.view.Wait.Stop()
					msg := ensureTurn(blink.ActionReply)
					msg.AppendText(delta)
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
				discardTurn()
				return
			}
			h.routeCancel = nil
			h.routeCleanup = nil
			h.routing = false
			if h.session != owner || !h.streaming {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				return
			}
			if err == nil && !dec.Fallback && (dec.Action == blink.ActionReply || dec.Action == blink.ActionClarify) {
				badge := ""
				if dec.Action == blink.ActionClarify {
					badge = "clarify"
				}
				msg := ensureTurn(dec.Action)
				if dec.Text != "" {
					msg.SetText(dec.Text)
				}
				msg.Finish(false)
				h.allAssistants = append(h.allAssistants, msg)
				h.streaming = false
				h.view.Wait.Stop()
				h.finishBlinkRecording(dec.Recording, chat.BlinkAnnotation(display, dec.Text, badge))
				h.recordBlinkExchange(blink.Exchange{Question: display, Answer: dec.Text, Action: dec.Action})
				h.syncDeskState()
				h.refreshStatus()
				h.drainIdleQueues()
				h.redraw()
				return
			}
			if dec.Recording != nil {
				_ = dec.Recording.Close()
			}
			discardTurn()
			h.streaming = false
			h.view.Wait.Stop()
			h.refreshStatus()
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
