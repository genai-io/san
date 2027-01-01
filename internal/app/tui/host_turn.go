package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	apphook "github.com/genai-io/san/internal/app/hook"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/agent/toolscript"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func (h *Host) loadInputHistory(cwd string) {
	if h.view == nil || h.view.Composer == nil {
		return
	}
	h.view.Composer.SetHistory(loadInputHistory(cwd))
}

func (h *Host) recordInputHistory(text string, background bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if h.view != nil && h.view.Composer != nil {
		if background {
			h.view.Composer.AppendHistory(text)
		} else {
			h.view.Composer.RecordHistory(text)
		}
	}
	if !h.runOpts.NoSession {
		appendInputHistory(h.cwd, text)
	}
}

// Submit handles direct user prompt submission or slash command execution on
// the UI goroutine.
func (h *Host) Submit(raw string) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return
	}
	h.stopVoiceSpeech()
	h.lastCtrlC = h.lastCtrlC.Truncate(0)
	h.clearPromptSuggestion()
	h.view.Suggestions.Clear()
	h.view.Composer.SetText("")

	if isExitRequest(text) {
		h.engine.Stop()
		return
	}

	if h.handleDeskDirectSubmission(text) {
		h.recordInputHistory(text, false)
		return
	}

	// While a turn is streaming, compacting, or summarizing a branch, side
	// commands (/btw, /recap) execute immediately; natural language routes
	// through Auto's fast model when enabled; everything else queues until the boundary.
	if h.foregroundBusy() {
		if isSideCommand(text) {
			h.recordInputHistory(text, false)
			h.handleSlashCommand(text)
			return
		}
		if !strings.HasPrefix(text, "/") && h.handleBusyFast(text) {
			return
		}
		h.enqueuePrompt(text)
		return
	}

	h.executeSubmission(text, false)
}

// submitQueued executes a previously queued prompt when released in the
// background, preserving any draft or history recall active in the composer.
func (h *Host) submitQueued(raw string, skipIdleFast bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return
	}
	if isExitRequest(text) {
		h.engine.Stop()
		return
	}
	h.executeSubmission(text, true, skipIdleFast)
}

func (h *Host) executeSubmission(text string, background bool, skipIdleFast ...bool) {
	skipFast := len(skipIdleFast) > 0 && skipIdleFast[0]
	h.executeSubmissionWithVoice(text, background, skipFast, false)
}

func (h *Host) executeSubmissionWithVoice(text string, background, skipFast, voiceOrigin bool, preRouted ...*llm.ResolvedModel) {
	if strings.HasPrefix(text, "/") && leadingImagePath(h.cwd, text) == "" {
		if h.handleSlashCommand(text) {
			h.recordInputHistory(text, background)
			return
		}
	}
	if h.handleDeskDirectSubmission(text) {
		h.recordInputHistory(text, background)
		return
	}

	if (h.provider == nil || h.currentModel == nil) && h.activeRoute == "" {
		if h.runUserPromptSubmitHook(text) {
			h.recordInputHistory(text, background)
			h.addAnnotation(chat.AnnotationWarning, "No model configured. Run /model to select a provider and model.")
			h.openModelPicker()
		}
		return
	}

	var pre *llm.ResolvedModel
	if len(preRouted) > 0 {
		pre = preRouted[0]
	}
	if h.dispatchTurnWithVoice(text, text, skipFast, voiceOrigin, pre) {
		h.recordInputHistory(text, background)
	}
}

type queuedPrompt struct {
	text         string
	images       map[int]core.Attachment
	skipIdleFast bool
}

type promptQueue struct {
	items    []queuedPrompt
	nonEmpty atomic.Bool
}

func (q *promptQueue) empty() bool { return !q.nonEmpty.Load() }

func (q *promptQueue) len() int { return len(q.items) }

func (q *promptQueue) peek() (string, bool) {
	if len(q.items) == 0 {
		return "", false
	}
	return q.items[0].text, true
}

func (q *promptQueue) push(text string, images map[int]core.Attachment) {
	q.items = append(q.items, queuedPrompt{text: text, images: images})
	q.nonEmpty.Store(true)
}

func (q *promptQueue) pushFront(text string, images map[int]core.Attachment, skipIdleFast bool) {
	q.items = append([]queuedPrompt{{text: text, images: images, skipIdleFast: skipIdleFast}}, q.items...)
	q.nonEmpty.Store(true)
}

func (q *promptQueue) shift() (queuedPrompt, bool) {
	if len(q.items) == 0 {
		return queuedPrompt{}, false
	}
	item := q.items[0]
	q.items = q.items[1:]
	q.nonEmpty.Store(len(q.items) > 0)
	return item, true
}

func (q *promptQueue) pop() (queuedPrompt, bool) {
	if len(q.items) == 0 {
		return queuedPrompt{}, false
	}
	idx := len(q.items) - 1
	item := q.items[idx]
	q.items = q.items[:idx]
	q.nonEmpty.Store(len(q.items) > 0)
	return item, true
}

func (q *promptQueue) clear() int {
	n := len(q.items)
	q.items = nil
	q.nonEmpty.Store(false)
	return n
}

func (q *promptQueue) texts() []string {
	if len(q.items) == 0 {
		return nil
	}
	out := make([]string, len(q.items))
	for i, it := range q.items {
		out[i] = it.text
	}
	return out
}

func (h *Host) refreshQueuePreview() {
	if h.view != nil && h.view.Queue != nil {
		h.view.Queue.SetItems(h.pendingQueue.texts())
	}
}

func (h *Host) enqueuePrompt(text string) {
	h.pendingQueue.push(text, h.capturePendingImages(text))
	h.refreshQueuePreview()
	h.engine.RequestRender()
}

func (h *Host) drainMidTurnQueue(ctx context.Context) {
	if h.pendingQueue.empty() || h.engine == nil || ctx.Err() != nil {
		return
	}
	done := make(chan struct{})
	h.engine.Update(func() {
		defer close(done)
		if ctx.Err() != nil {
			return
		}
		for h.injectMidTurnQueuedPrompt() {
		}
	})
	select {
	case <-done:
	case <-ctx.Done():
	case <-h.engine.Done():
	}
}

func (h *Host) foregroundBusy() bool {
	return h.streaming || h.routing || h.compacting || h.branchSummarizing
}

func (h *Host) canSteerMidTurn() bool {
	return h.streaming && !h.routing && !h.compacting && !h.branchSummarizing
}

func (h *Host) injectMidTurnQueuedPrompt() bool {
	if !h.canSteerMidTurn() {
		return false
	}
	raw, ok := h.pendingQueue.peek()
	if !ok {
		return false
	}
	if h.runtime == nil || !h.runtime.Active() || h.provider == nil || h.currentModel == nil {
		return false
	}
	text := strings.TrimSpace(raw)
	if text == "" || isExitRequest(text) || (strings.HasPrefix(text, "/") && leadingImagePath(h.cwd, text) == "") {
		return false
	}
	item, _ := h.pendingQueue.shift()
	h.restoreQueuedImages(item.images)
	h.refreshQueuePreview()

	content, display, attachments, ok := h.resolveUserImages(text)
	if !ok {
		for id := range item.images {
			delete(h.pendingImages, id)
		}
		return true
	}
	if !h.runUserPromptSubmitHook(content) {
		return true
	}
	h.detectThinkingKeywords(content)
	h.cancelAutopilot()
	h.pauseMission()
	h.autopilotOfferDismissed = false
	h.setAutopilotUserRequest(display)
	h.resetDeskAutoTurnOnHumanInput()

	um := chat.NewUserMessage(display)
	if imgs := attachmentsToAIImages(attachments); len(imgs) > 0 {
		um.SetImages(imgs)
	}
	h.appendDocumentNode(um)
	h.view.Wait.Start("")
	h.recordInputHistory(text, true)
	h.engine.RequestRender()

	if h.reminders != nil {
		h.reminders.RequeueProvider(reminder.ProviderEnvironment)
		h.reminders.RequeueProvider(reminder.ProviderSubagentModels)
		h.reminders.RequeueProvider(reminder.ProviderDeferredTools)
		h.reminders.RequeueProvider(reminder.ProviderDesk)
	}
	msg := h.reminders.PrepareInput(core.UserMessage(content, attachments))
	msg = h.attachWaitingDeskMessages(msg)
	h.dsk.peerUnattended = 0
	h.runtime.SetRoute(h.currentRouteMeta())
	if err := h.runtime.SendInput(runtime.PendingInput{
		Message:     msg,
		FromUser:    true,
		UserRequest: display,
		RecallQuery: display,
	}); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to send message: %v", err))
		return false
	}
	return true
}

func (h *Host) dispatchTurnWithDisplay(text, display string, skipIdleFast ...bool) bool {
	skipFast := len(skipIdleFast) > 0 && skipIdleFast[0]
	return h.dispatchTurnWithVoice(text, display, skipFast, false)
}

func (h *Host) dispatchTurnWithVoice(text, display string, skipFast, voiceOrigin bool, preRouted ...*llm.ResolvedModel) bool {
	if strings.TrimSpace(display) == "" {
		display = text
	}
	content, resolvedDisplay, attachments, ok := h.resolveUserImages(text)
	if !ok {
		return false
	}
	if display == text {
		display = resolvedDisplay
	}
	if !h.runUserPromptSubmitHook(content) {
		return false
	}
	launchMain := func(preRouted *llm.ResolvedModel) {
		if h.activeRoute == "" {
			h.detectThinkingKeywords(content)
		}
		h.cancelAutopilot()
		h.pauseMission()
		h.autopilotOfferDismissed = false
		h.setAutopilotUserRequest(display)
		h.resetDeskAutoTurnOnHumanInput()

		// Render the user turn immediately.
		um := chat.NewUserMessage(display)
		if imgs := attachmentsToAIImages(attachments); len(imgs) > 0 {
			um.SetImages(imgs)
		}
		h.appendDocumentNode(um)
		h.streaming = true
		h.autoFast.startMainTurn()
		h.syncDeskBar()
		h.lastFailedAssistant = nil
		if !h.voiceWaitActive() {
			if h.activeRoute != "" && preRouted == nil {
				h.view.Wait.Start("Routing…")
			} else {
				h.view.Wait.Start("")
			}
		}
		h.refreshTracker()
		h.refreshMissionOffer()
		h.syncDeskState()
		if h.engine != nil {
			h.engine.RequestRender()
		}

		startInput := func() {
			h.lockMCPExposure()
			if err := h.ensureRuntime(); err != nil {
				h.streaming = false
				h.restoreThinkingKeywordOverride()
				if !h.voiceWaitActive() {
					h.view.Wait.Stop()
				}
				h.syncDeskState()
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to start agent: %v", err))
				if h.engine != nil {
					h.engine.RequestRender()
				}
				return
			}

			if h.reminders != nil {
				h.reminders.RequeueProvider(reminder.ProviderEnvironment)
				h.reminders.RequeueProvider(reminder.ProviderSubagentModels)
				h.reminders.RequeueProvider(reminder.ProviderDeferredTools)
				h.reminders.RequeueProvider(reminder.ProviderDesk)
				h.attachFastReminder()
			}
			msg := h.reminders.PrepareInput(core.UserMessage(content, attachments))
			msg = h.attachWaitingDeskMessages(msg)
			h.dsk.peerUnattended = 0
			h.runtime.SetRoute(h.currentRouteMeta())
			if err := h.runtime.SendInput(runtime.PendingInput{
				Message:     msg,
				FromUser:    true,
				UserRequest: display,
				RecallQuery: display,
			}); err != nil {
				h.streaming = false
				h.restoreThinkingKeywordOverride()
				if !h.voiceWaitActive() {
					h.view.Wait.Stop()
				}
				h.syncDeskState()
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to send message: %v", err))
				if h.engine != nil {
					h.engine.RequestRender()
				}
			}
		}

		if preRouted != nil {
			prevMain := h.mainTarget()
			prevTier := h.routeState.ActiveTier
			if routeTransition := h.applyTurnRoute(prevMain, prevTier, *preRouted); routeTransition.Show {
				um.SetAutoRoute(routeTransition)
				if h.view.Transcript.PinnedBottom() {
					h.view.Transcript.ScrollToBottom()
				}
			}
			startInput()
			return
		}

		if h.activeRoute == "" {
			if h.currentModel != nil {
				h.lastDisplayedModel = displayModelKey(h.currentModel.ModelID, h.effectiveThinkingEffort())
			}
			startInput()
			return
		}

		h.startTurnRoute(content, len(attachments) > 0, nil, func(routeTransition chat.AutoRouteTransition, err error) {
			if err != nil {
				h.streaming = false
				h.clearDeskAutoTurnAdvisor()
				if !h.voiceWaitActive() {
					h.view.Wait.Stop()
				}
				h.refreshTracker()
				h.refreshMissionOffer()
				h.syncDeskState()
				if !errors.Is(err, context.Canceled) {
					h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Auto routing unavailable: %v", err))
				}
				h.drainIdleQueues()
				if h.engine != nil {
					h.engine.RequestRender()
				}
				return
			}
			if routeTransition.Show {
				um.SetAutoRoute(routeTransition)
				if h.view.Transcript.PinnedBottom() {
					h.view.Transcript.ScrollToBottom()
				}
			}
			if !h.voiceWaitActive() {
				h.view.Wait.Start("")
			}
			if h.engine != nil {
				h.engine.RequestRender()
			}
			startInput()
		})
	}

	var pre *llm.ResolvedModel
	if len(preRouted) > 0 {
		pre = preRouted[0]
	}
	if pre == nil && !skipFast && h.tryIdleFast(content, display, attachments, launchMain, voiceOrigin) {
		return true
	}
	launchMain(pre)
	return true
}

func (h *Host) dispatchSyntheticTurn(prompt, display string, completion *session.Completion) {
	if strings.TrimSpace(display) == "" {
		display = prompt
	}
	h.clearPromptSuggestion()
	um := chat.NewUserMessage(display)
	h.appendDocumentNode(um)
	h.streaming = true
	h.autoFast.startMainTurn()
	h.syncDeskBar()
	h.lastFailedAssistant = nil
	if h.activeRoute != "" {
		h.view.Wait.Start("Routing…")
	} else {
		h.view.Wait.Start("")
	}
	h.refreshTracker()
	h.refreshMissionOffer()
	h.syncDeskState()
	if h.engine != nil {
		h.engine.RequestRender()
	}

	startInput := func() {
		h.lockMCPExposure()
		if err := h.ensureRuntime(); err != nil {
			if completion != nil {
				_ = completion.Close()
			}
			h.streaming = false
			h.clearDeskAutoTurnAdvisor()
			h.view.Wait.Stop()
			h.syncDeskState()
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to start agent: %v", err))
			if h.engine != nil {
				h.engine.RequestRender()
			}
			return
		}
		if h.reminders != nil {
			h.reminders.RequeueProvider(reminder.ProviderEnvironment)
			h.reminders.RequeueProvider(reminder.ProviderSubagentModels)
			h.reminders.RequeueProvider(reminder.ProviderDeferredTools)
			h.reminders.RequeueProvider(reminder.ProviderDesk)
		}
		msg := h.reminders.PrepareInput(core.UserMessage(prompt, nil))
		h.runtime.SetRoute(h.currentRouteMeta())
		if err := h.runtime.SendInput(runtime.PendingInput{
			Message:     msg,
			FromUser:    true,
			Synthetic:   true,
			Completion:  completion,
			RecallQuery: display,
		}); err != nil {
			if completion != nil {
				_ = completion.Close()
			}
			h.streaming = false
			h.clearDeskAutoTurnAdvisor()
			h.view.Wait.Stop()
			h.syncDeskState()
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to send message: %v", err))
			if h.engine != nil {
				h.engine.RequestRender()
			}
		}
	}

	if h.activeRoute == "" {
		startInput()
		return
	}

	var onCancel func()
	if completion != nil {
		onCancel = func() { _ = completion.Close() }
	}
	h.startTurnRoute(prompt, false, onCancel, func(routeTransition chat.AutoRouteTransition, err error) {
		if err != nil {
			if completion != nil {
				_ = completion.Close()
			}
			h.streaming = false
			h.clearDeskAutoTurnAdvisor()
			h.view.Wait.Stop()
			h.refreshTracker()
			h.refreshMissionOffer()
			h.syncDeskState()
			if !errors.Is(err, context.Canceled) {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Auto routing unavailable: %v", err))
			}
			h.drainIdleQueues()
			if h.engine != nil {
				h.engine.RequestRender()
			}
			return
		}
		if routeTransition.Show {
			um.SetAutoRoute(routeTransition)
			if h.view.Transcript.PinnedBottom() {
				h.view.Transcript.ScrollToBottom()
			}
		}
		h.view.Wait.Start("")
		if h.engine != nil {
			h.engine.RequestRender()
		}
		startInput()
	})
}

// Interrupt cancels the active turn, autopilot decision, branch summary, or manual compaction.
func (h *Host) Interrupt() {
	h.autoFast.cancelBusy()
	h.stopVoiceSpeech()
	if h.compacting {
		h.cancelCompaction()
		h.drainPendingQueue()
		if h.engine != nil {
			h.engine.RequestRender()
		}
		return
	}
	if h.branchSummarizing {
		h.cancelBranchSummary()
		h.drainPendingQueue()
		if h.engine != nil {
			h.engine.RequestRender()
		}
		return
	}
	if h.routing {
		h.cancelAutopilot()
		h.pauseMission()
		h.cancelPendingRoute()
		h.streaming = false
		h.clearDeskAutoTurnAdvisor()
		if !h.voiceWaitActive() {
			h.view.Wait.Stop()
		}
		h.refreshTracker()
		h.refreshMissionOffer()
		h.syncDeskState()
		h.refreshStatus()
		h.drainPendingQueue()
		if h.engine != nil {
			h.engine.RequestRender()
		}
		return
	}
	if h.autopilotDeciding {
		h.cancelAutopilot()
		h.pauseMission()
		h.redraw()
		return
	}
	if !h.streaming {
		if h.view != nil && h.view.Composer != nil && h.view.Composer.Text() == "" &&
			strings.TrimSpace(h.autoPilot.Mission) != "" && !h.autopilotOfferDismissed {
			h.autopilotOfferDismissed = true
			h.refreshMissionOffer()
			h.engine.RequestRender()
		}
		return
	}
	if h.runtime == nil {
		return
	}
	h.cancelAutopilot()
	h.pauseMission()
	receipt := h.runtime.Cancel()
	if h.activeAssistant != nil {
		h.activeAssistant.Finish(true)
		h.activeAssistant = nil
	}
	for id, tc := range h.activeTools {
		tc.SetAwaitingApproval(false)
		tc.SetResult("interrupted", true, nil)
		delete(h.activeTools, id)
	}
	h.streaming = false
	h.autoFast.clearLiveTool("")
	h.autoFast.clearTurnState()
	h.restoreThinkingKeywordOverride()
	if !h.voiceWaitActive() {
		h.view.Wait.Stop()
	}
	h.refreshTracker()
	h.refreshMissionOffer()
	h.clearDeskAutoTurnAdvisor()
	h.clearDeskLive()
	h.syncDeskState()
	h.syncDeskBar()
	if receipt == nil {
		h.drainPendingQueue()
	}
	h.redraw()
}

func (h *Host) ensureRuntime() error {
	if h.runtime.Active() {
		if !h.runtimeNeedsReload() {
			h.syncAutoSkill()
			return nil
		}
		h.stopPumps()
		_ = h.runtime.Stop(context.Background())
	}
	h.reconfigureAgentTool()
	h.rebuildAutopilotJudge()
	params := h.buildRuntimeParams()
	h.agentDisabledToolsSig = h.disabledToolsSignature()
	h.agentDisableImages = !h.imagesAllowed()
	h.agentAutoMemory = h.currentAutoMemoryConfig()
	h.agentSubagentAutoSelect = h.subagentAutoSelectActive()
	h.agentReloadPending = false
	if h.session != nil {
		proj := h.session.Snapshot()
		if proj.HasMessages() {
			if _, err := h.runtime.Resume(params); err != nil {
				return err
			}
			h.wireAutoSkill(params)
			goto startPumps
		}
	}
	if err := h.runtime.Start(params, nil); err != nil {
		return err
	}
	h.wireAutoSkill(params)
startPumps:
	h.startOutboxPump(h.runtime.Outbox())
	h.startPermissionPump(h.runtime.PermissionGate())
	return nil
}

func (h *Host) buildRuntimeParams() runtime.BuildParams {
	params := h.promptParams()
	params.MaxTokens = h.sessionMaxOutput()

	sessionID := ""
	if h.session != nil {
		sessionID = h.session.ID()
	}
	if h.settings != nil {
		params.CompactionPolicy = h.settings.Compaction
		params.StreamFirstChunkTimeout = firstValidDuration(
			setting.Getenv("STREAM_FIRST_CHUNK_TIMEOUT"),
			h.settings.StreamFirstChunkTimeout(),
		)
		params.StreamIdleTimeout = firstValidDuration(
			setting.Getenv("STREAM_IDLE_TIMEOUT"),
			h.settings.StreamIdleTimeout(),
		)
	}
	policy := runtime.PermissionPolicy{
		Settings: h.settings,
		Session:  h.sessionPerms,
	}

	params.SessionID = sessionID
	params.Provider = h.provider
	if h.currentModel != nil {
		params.ModelID = h.currentModel.ModelID
	}
	params.ThinkingEffort = h.effectiveThinkingEffort()
	params.Route = h.currentRouteMeta()
	mainTarget := h.mainTarget()
	if resolvedCompact, err := h.routeSlot(setting.SlotCompaction); err != nil {
		params.CompactClient = llm.NewFailingClient(err)
	} else if !resolvedCompact.SameTarget(mainTarget) || resolvedCompact.ThinkingEffort != mainTarget.ThinkingEffort {
		params.CompactClient = resolvedCompact.Client(h.store, 0)
	}
	if resolvedRecall, err := h.routeSlot(setting.SlotReflectRecall); err != nil {
		failed := llm.FailingResolvedModel(err)
		params.RecallTarget = &failed
	} else {
		params.RecallTarget = &resolvedRecall
	}
	params.CWDFunc = func() string {
		if rt := h.autopilotSnap.Load(); rt != nil && rt.cwd != "" {
			return rt.cwd
		}
		return h.cwd
	}
	params.AllowCrossDirResume = !h.activeProfile().ValidateResumeCWD
	params.Tasks = h.tasks
	params.Plugins = h.plugins
	if h.runtime != nil {
		params.PluginRoot = h.runtime.PluginRoot
	}
	params.Recording = h.session
	params.FileCache = h.fileCache
	params.FileViews = h.fileViews
	params.PermissionRules = func(toolName string, args map[string]any) runtime.PermDecisionResult {
		if h.deskAdvisorReadOnlyActive() && !isDeskAdvisorReadOnlyTool(toolName, args) {
			return runtime.PermDecisionResult{
				Decision: perm.Reject,
				By:       perm.ByPolicy,
				Reason:   "read-only Desk assist wakeup; summarize your recommendation for the user instead",
			}
		}
		return policy.Decide(toolName, args)
	}
	params.CanApproveByHook = policy.CanApproveByHook
	rec := h.session
	params.PermissionJudge = func(ctx context.Context, name string, args map[string]any, reason string) runtime.PermJudgeResult {
		rt := h.autopilotSnap.Load()
		if rt == nil || rt.sessionID != params.SessionID || rt.judge == nil {
			return runtime.PermJudgeResult{}
		}
		current := func() bool { return h.autopilotSnap.Load() == rt && h.autopilotEngaged() }
		return policy.Judge(ctx, name, args, reason, runtime.JudgeSnapshot{
			Engaged:        h.autopilotEngaged(),
			Enabled:        rt.cfg.Steers.PermissionOn(),
			CWD:            rt.cwd,
			UnderGit:       rt.underGit,
			Intent:         rt.intent(),
			Current:        current,
			MissionCurrent: func() bool { return rt.cfg.MissionState == setting.MissionRunning && current() },
			Judge:          rt.judge.ReviewToolCall,
			Observe:        h.recordJudgeDecision,
			Recording:      rec,
		})
	}
	params.BashPromptResponder = func(ctx context.Context) tool.BashPromptResponder {
		if !h.autopilotEngaged() || !h.liveAutopilotConfig().Steers.BashPrompt {
			return nil
		}
		return hostBashPromptResponder{host: h, recording: rec, sessionID: params.SessionID}
	}
	params.AskUser = h.askUserQuestion
	params.OnStep = h.drainMidTurnQueue
	params.ToolActivity = func(toolCallID, msg string) {
		if h.engine == nil || toolCallID == "" {
			return
		}
		h.engine.Update(func() {
			if tc, ok := h.activeTools[toolCallID]; ok {
				tc.AppendActivity(msg)
				h.engine.RequestRender()
			}
		})
	}
	if h.hooks != nil {
		if h.session != nil {
			h.hooks.SetSession(h.session.ID(), h.session.Path())
		}
		apphook.Bind(h.hooks, params.Provider, h.session, params.ModelID, h.modelRouter())
		params.HookEngine = h.hooks
	}
	if h.skills != nil && h.session != nil {
		providerName := ""
		if params.Provider != nil {
			providerName = params.Provider.Name()
		}
		recorder := session.NewRecorder(h.session, providerName)
		h.skills.SetStateChangeObserver(recorder.RecordSkillStateChange)
	}
	if h.sessions != nil && sessionID != "" {
		params.ResultFilter = runtime.ToolOutputPolicy{Store: h.sessions, SessionID: sessionID}.Filter
	}
	return params
}

func (h *Host) startOutboxPump(outbox <-chan core.Event) {
	if h.outboxCancel != nil {
		h.outboxCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.outboxCancel = cancel
	h.activeOutbox = outbox

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-outbox:
				if !ok {
					h.engine.Update(func() {
						h.applyOutboxBatch(outbox, nil, true)
					})
					return
				}
				// Greedily coalesce buffered non-terminal events into a single UI update.
				batch := []core.Event{ev}
				if !isTerminalOutboxEvent(ev) {
					for len(batch) < 64 {
						select {
						case next, ok := <-outbox:
							if !ok {
								events := batch
								h.engine.Update(func() {
									h.applyOutboxBatch(outbox, events, true)
								})
								return
							}
							batch = append(batch, next)
							if isTerminalOutboxEvent(next) {
								goto flush
							}
						default:
							goto flush
						}
					}
				}
			flush:
				events := batch
				h.engine.Update(func() {
					h.applyOutboxBatch(outbox, events, false)
				})
			}
		}
	}()
}

func (h *Host) applyOutboxBatch(outbox <-chan core.Event, events []core.Event, closed bool) {
	if outbox != nil && (outbox != h.activeOutbox || (h.currentOutbox() != nil && outbox != h.currentOutbox())) {
		for _, item := range events {
			if end, ok := item.(core.TurnEnded); ok && end.Result.Finalization != nil {
				end.Result.Finalization.Acknowledge(errors.New("agent outbox replaced before terminal handling"))
			}
		}
		return
	}
	dirty := false
	for _, item := range events {
		if h.applyOutboxEvent(item) {
			dirty = true
		}
	}
	if closed {
		h.finishStreaming(nil, core.Result{})
		dirty = true
	}
	if dirty {
		h.engine.RequestRender()
	}
}

func isTerminalOutboxEvent(ev core.Event) bool {
	switch ev.(type) {
	case core.TurnEnded, core.AgentStopped, core.Compacted:
		return true
	}
	return false
}

func (h *Host) applyOutboxEvent(ev core.Event) bool {
	switch e := ev.(type) {
	case sdkagent.InferenceStart:
		h.streaming = true
		if e.Attempt > 1 && h.lastFailedAssistant != nil {
			h.removeDocumentNode(h.lastFailedAssistant)
			h.lastFailedAssistant = nil
		}
		label := ""
		if e.Attempt > 1 {
			label = fmt.Sprintf("Retrying · attempt %d", e.Attempt)
		}
		if !h.voiceWaitActive() {
			h.view.Wait.Start(label)
		}
		h.markDeskTurnStarted()
		am := chat.NewAssistantMessage(h.thinking)
		h.activeAssistant = am
		h.allAssistants = append(h.allAssistants, am)
		h.appendDocumentNode(am)
		return true

	case sdkagent.InferenceUpdate:
		return h.applyStreamChunk(e.Delta)

	case sdkagent.InferenceEnd:
		if h.activeAssistant != nil {
			h.activeAssistant.Finish(false)
			if h.activeAssistant.Empty() {
				h.removeDocumentNode(h.activeAssistant)
			} else if e.Err != nil && !errors.Is(e.Err, context.Canceled) {
				// Remember failed attempt output so a retry replaces it cleanly.
				h.lastFailedAssistant = h.activeAssistant
			} else {
				h.lastFailedAssistant = nil
			}
			h.activeAssistant = nil
		}
		if e.Err == nil && h.streaming && e.Response != nil {
			h.recordInferenceUsage(e.Response)
			colors := h.agentColors()
			for _, tc := range e.Response.ToolCalls() {
				effName, effInput := tool.ResolveToolCall(tc.Name, string(tc.Input))
				h.reserveAgentCallIdentity(tc.ID, effName, effInput)
				bashPreview, agentPreview := h.bashPreviewLines, h.agentPreviewLines
				if h.isDeskHost() {
					bashPreview, agentPreview = 0, 0
				}
				node := chat.NewToolCall(tc.ID, effName, effInput, bashPreview, agentPreview)
				h.bindImageCardActions(node)
				if h.isDeskHost() {
					node.SetOnDeskOpen(h.selectDeskPage)
				}
				node.SetExpanded(h.expanded)
				node.SetAutoMemoryStore(h.autoMemoryStore())
				node.SetMemberColors(h.dsk.peerColors)
				if h.promptActive() {
					node.SetDockedModalActive(true)
				}
				if tool.IsAgentToolName(effName) {
					node.SetAgentContext(h.agentIdentities, colors)
				}
				h.activeTools[tc.ID] = node
				h.allTools = append(h.allTools, node)
				h.appendToolCallNode(node)
			}
			if len(h.activeTools) > 0 && !h.voiceWaitActive() {
				h.view.Wait.Stop()
			}
		}
		h.refreshStatus()

	case sdkagent.ToolStart:
		effName, effArgs := tool.ResolveToolCall(e.Name, e.Args)
		if tc, ok := h.activeTools[e.ID]; ok && e.Args != "" {
			tc.SetInput(effArgs)
		}
		detail := compactDeskToolDetail(effArgs)
		h.autoFast.setLiveTool(e.ID, effName, detail)
		h.updateDeskLiveTool(e.Name, e.Args, compactDeskToolDetail(e.Args), "", true)
		h.syncDeskState()

	case sdkagent.ToolUpdate:
		if tc, ok := h.activeTools[e.ID]; ok {
			switch details := e.Partial.Details.(type) {
			case toolresult.BashDetails:
				tc.SetProgress(chat.ToolProgress{
					ShellLabel:    details.ShellLabel,
					Counter:       e.Partial.Content.Text(),
					Tail:          details.Tail,
					LineCount:     details.LineCount,
					TailTruncated: details.TailTruncated,
				})
				h.autoFast.updateLiveToolOutput(e.ID, details.Tail)
				h.updateDeskLiveTool(tc.Name(), "", "", details.Tail, false)
			case toolresult.AgentDetails:
				h.bindAgentResultIdentity(e.ID, details)
				tc.SetAgentContext(h.agentIdentities, h.agentColors())
				if len(details.Activity) > 0 {
					h.autoFast.updateLiveToolOutput(e.ID, strings.Join(details.Activity, "\n"))
				}
			case *toolscript.Progress:
				tail := formatToolScriptProgressTail(details)
				tc.SetProgress(chat.ToolProgress{
					Counter: e.Partial.Content.Text(),
					Tail:    tail,
				})
				h.autoFast.updateLiveToolOutput(e.ID, tail)
				h.updateDeskLiveTool(tc.Name(), "", e.Partial.Content.Text(), "", false)
			}
		}

	case sdkagent.ToolEnd:
		decision := h.takeJudgeDecision(e.ID)
		effName := tool.ResolveToolCallName(e.Name, e.Args)
		if effName == tool.ToolSkill {
			h.skillUsedThisTurn = true
		}
		resContent := sdkagent.ResultContent(e.Result, e.Err)
		content := resContent.Text()
		h.autoFast.clearLiveTool(e.ID)
		if h.streaming && e.Err != nil && !errors.Is(e.Err, context.Canceled) {
			h.routeState.RecentError = true
			h.autoFast.recordToolError(effName, content, e.Err)
		}
		h.bindAgentResultIdentity(e.ID, e.Result.Details)
		if tc, ok := h.activeTools[e.ID]; ok {
			if decision != nil {
				tc.SetDecision(decision)
			}
			if tool.IsAgentToolName(effName) {
				tc.SetAgentContext(h.agentIdentities, h.agentColors())
			}
			tc.SetResult(capLiveToolDisplay(effName, content), e.Err != nil, e.Result.Details)
			if imgs := chat.ExtractContentImages(resContent); len(imgs) > 0 {
				tc.SetImages(imgs)
			}
			delete(h.activeTools, e.ID)
		}
		h.updateDeskLiveTool("", "", "", "", true)
		h.syncDeskState()
		tr := core.ToolResult{
			ToolCallID: e.ID,
			ToolName:   effName,
			Content:    resContent,
			IsError:    e.Err != nil,
		}
		sideEffect := tool.PopSideEffect(e.ID)
		runtime.PostTool(tr, sideEffect, h.hooks, runtime.WorkspaceCallbacks{
			ChangeCwd: h.reloadWorkspaceOnCwdChange,
			ReloadPersonas: func(filePath string) {
				if h.personas != nil && persona.IsPersonaFile(h.cwd, filePath) {
					h.personas.Reload()
					h.applyPersonaSkills()
					h.applyPersonaAgents()
					h.reconfigureAgentTool()
				}
			},
			TouchFile: func(path string) {
				if h.fileCache != nil {
					h.fileCache.Touch(path)
				}
			},
			WriteFile: func(path string) {
				h.recordDeskTouchedFile(path)
			},
		})

	case sdkagent.CompactionStart:
		h.view.Wait.Start("Compacting context…")

	case sdkagent.CompactionEnd:
		h.view.Wait.Stop()

	case core.Compacted:
		h.compacting = false
		h.compactCancel = nil
		h.view.Wait.Stop()
		runtime.PostCompact(e, h.hooks, h.reminders, h.fileCache, func() {
			h.refreshMemoryContext(h.cwd, "post_compact")
		})
		prevTokens := h.contextTokens
		h.contextTokens = 0
		h.compressions++
		h.routeState.Compacted = true
		h.invalidateToolExposureOnCacheBoundary()
		h.refreshStatus()
		h.compactTranscript(chat.CompactBoundaryInfo{
			OriginalCount: e.OriginalCount,
			TokensBefore:  prevTokens,
			Trigger:       e.Trigger,
			Summary:       e.Summary,
		})
		h.drainIdleQueues()

	case runtime.MemoryRecalled:
		if titles := chat.RecallTitlesFromIDs(e.NoteIDs); len(titles) > 0 {
			h.appendDocumentNode(chat.NewMemoryRecallAnnotation(titles, true))
		}

	case core.TurnEnded:
		if h.runtime != nil {
			h.runtime.SetPluginRoot("")
		}
		if e.Result.Finalization != nil {
			e.Result.Finalization.Acknowledge(core.ErrTurnCompleted)
		}
		if e.Result.StopReason == core.StopError && e.Result.StopDetail != "" {
			h.addAnnotation(chat.AnnotationError, e.Result.StopDetail)
		}
		var stopErr error
		if e.Result.StopReason == core.StopCanceled {
			stopErr = context.Canceled
		}
		h.autopilotRecoveries = 0
		h.autopilotOfferDismissed = false
		h.finishStreaming(stopErr, e.Result)

	case core.AgentStopped:
		if h.runtime != nil {
			h.runtime.SetPluginRoot("")
		}
		if h.compacting && h.compactCancel == nil {
			h.compacting = false
			h.view.Wait.Stop()
		}
		if e.Err != nil && !errors.Is(e.Err, context.Canceled) {
			h.fireStopFailureHook(e.Err)
		}
		h.finishStreaming(e.Err, core.Result{})
		if e.Err != nil && !errors.Is(e.Err, context.Canceled) {
			h.autopilotRecover(e.Err)
		}
	}
	return true
}

func (h *Host) applyStreamChunk(ev ai.Event) bool {
	if !h.streaming || h.activeAssistant == nil {
		return false
	}
	switch ev.Type {
	case ai.EventProgress:
		if ev.Progress != nil && ev.Progress.ToolName != "" {
			return h.view.Wait.StartProgress(chat.FormatToolProgressLabel(ev.Progress.ToolName), ev.Progress.InputBytes)
		}
	case ai.EventBlockDelta:
		if ev.Block.Text == "" {
			return false
		}
		changed := false
		voiceWaitActive := h.voiceWaitActive()
		switch ev.Block.Type {
		case ai.BlockThinking:
			if !voiceWaitActive && h.view.Wait.HasExplicitLabel() {
				h.view.Wait.Start("")
				changed = true
			}
			if h.activeAssistant.AppendThinking(ev.Block.Text) {
				changed = true
			}
			h.appendDeskLiveChunk("thinking", ev.Block.Text)
		default:
			if !voiceWaitActive {
				h.view.Wait.Stop()
			}
			h.activeAssistant.AppendText(ev.Block.Text)
			h.appendDeskLiveChunk("text", ev.Block.Text)
			changed = true
		}
		if changed && h.view.Transcript != nil && !h.view.Transcript.PinnedBottom() {
			h.refreshStatus()
		}
		return changed
	}
	return false
}

func (h *Host) recordInferenceUsage(resp *ai.Response) {
	if resp == nil {
		return
	}
	h.contextTokens = resp.Usage.Total()
	h.routeState.LastInferenceAt = time.Now()
	h.routeState.PrefixTokens = h.contextTokens
	if h.currentModel != nil {
		if c, ok := llm.EstimateCost(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID, resp.Usage); ok {
			h.cost = h.cost.Add(c)
		}
	}
}

func (h *Host) startTurnRoute(prompt string, hasImages bool, onCancel func(), done func(chat.AutoRouteTransition, error)) {
	if h.activeRoute == "" {
		done(chat.AutoRouteTransition{}, nil)
		return
	}
	prevMain := h.mainTarget()
	prevTier := h.routeState.ActiveTier
	override := setting.ModelConfig{Model: h.activeRoute, Strict: true}
	if h.settings != nil {
		if mainCfg := h.settings.Snapshot().ResolveModelConfig(h.activeMainSlot()); setting.IsAutoModel(mainCfg.Model) {
			override = mainCfg
		}
	}
	stateCopy := h.routeState
	req := llm.RouteRequest{
		Slot:     h.activeMainSlot(),
		Override: override,
		Fallback: prevMain,
		Hints: llm.RouteHints{
			Prompt:       prompt,
			HasImages:    hasImages,
			PrefixTokens: h.contextTokens,
			Session:      &stateCopy,
		},
	}
	router := h.modelRouter()
	finish := func(resolved llm.ResolvedModel, err error) {
		if err != nil {
			done(chat.AutoRouteTransition{}, err)
			return
		}
		done(h.applyTurnRoute(prevMain, prevTier, resolved), nil)
	}
	if h.engine == nil {
		resolved, err := router.Route(context.Background(), req)
		finish(resolved, err)
		return
	}

	routeCtx, routeCancel := context.WithCancel(context.Background())
	h.routeSeq++
	seq := h.routeSeq
	h.routing = true
	h.routeCancel = routeCancel
	h.routeCleanup = onCancel
	owner := h.session
	go func() {
		defer routeCancel()
		resolved, err := router.Route(routeCtx, req)
		h.engine.Update(func() {
			if h.routeSeq != seq {
				return
			}
			cleanup := h.routeCleanup
			h.routeCancel = nil
			h.routeCleanup = nil
			h.routing = false
			if h.session != owner || !h.streaming {
				if cleanup != nil {
					cleanup()
				}
				return
			}
			finish(resolved, err)
		})
	}()
}

func (h *Host) applyTurnRoute(prevMain llm.ResolvedModel, prevTier int, resolved llm.ResolvedModel) chat.AutoRouteTransition {
	targetChanged := !resolved.SameTarget(prevMain)
	prevEff := h.routeState.Active.ThinkingEffort
	if prevEff == "" {
		prevEff = prevMain.ThinkingEffort
	}
	effortChanged := resolved.ThinkingEffort != "" && resolved.ThinkingEffort != prevEff
	if targetChanged || effortChanged {
		h.routeState.LastInferenceAt = time.Time{}
	}
	h.provider = resolved.Provider
	h.currentModel = resolved.CurrentModelInfo()
	h.thinkingEffort = resolved.ThinkingEffort
	h.activeRouteReason = resolved.RouteReason
	h.routeState.RouteName = h.activeRoute
	h.routeState.Active = resolved
	h.routeState.ActiveTier = resolved.RouteTier
	h.routeState.ActiveCandidate = resolved.RouteCandidate
	h.routeState.Compacted = false
	h.routeState.RecentError = false
	h.autoFast.stats.delegates++
	if strings.HasPrefix(resolved.RouteReason, "sticky") {
		h.autoFast.stats.stickyHits++
	} else if strings.HasPrefix(resolved.RouteReason, "escalate:") {
		h.autoFast.stats.escalations++
	}
	if h.llmConn != nil {
		h.llmConn.SetProvider(h.provider)
		h.llmConn.SetCurrentModel(h.currentModel)
	}
	if targetChanged {
		h.unlockToolExposure()
		h.agentReloadPending = true
		if h.hooks != nil && h.currentModel != nil {
			apphook.Bind(h.hooks, h.provider, h.session, h.currentModel.ModelID, h.modelRouter())
		}
		h.syncSubscriptionUsage(false)
	} else if h.runtime != nil && h.runtime.Active() {
		h.runtime.SetThinkingEffort(h.effectiveThinkingEffort())
		h.runtime.SetRoute(h.currentRouteMeta())
	}

	var transition chat.AutoRouteTransition
	nextKey := displayModelKey(resolved.ModelID, h.effectiveThinkingEffort())
	displayChanged := h.lastDisplayedModel != "" && h.lastDisplayedModel != nextKey
	if !h.autoAnnounced || targetChanged || effortChanged || displayChanged {
		escalated := h.autoAnnounced && prevTier > 0 && resolved.RouteTier > prevTier
		transition = chat.AutoRouteTransition{
			Show:      true,
			Model:     h.physicalModelDisplayName(),
			Effort:    h.effectiveThinkingEffort(),
			Reason:    resolved.RouteReason,
			Escalated: escalated,
		}
		h.autoAnnounced = true
	}
	h.lastDisplayedModel = nextKey
	h.refreshStatus()
	return transition
}

func (h *Host) currentRouteMeta() *session.RouteMeta {
	if h.activeRoute == "" {
		return nil
	}
	return &session.RouteMeta{
		Name:   h.activeRoute,
		Reason: h.activeRouteReason,
		Tier:   h.routeState.ActiveTier,
	}
}

func (h *Host) backgroundTurnRouteMeta() *session.RouteMeta {
	if h.activeRoute == "" {
		return nil
	}
	return &session.RouteMeta{
		Name:   h.activeRoute,
		Reason: "background",
		Tier:   h.routeState.ActiveTier,
	}
}

func (h *Host) finishStreaming(stopErr error, result core.Result) {
	if h.activeAssistant != nil {
		h.activeAssistant.Finish(false)
		h.activeAssistant = nil
	}
	if len(h.activeTools) > 0 {
		reason := "interrupted"
		if stopErr != nil && !errors.Is(stopErr, context.Canceled) {
			reason = stopErr.Error()
		}
		for id, tc := range h.activeTools {
			tc.SetAwaitingApproval(false)
			tc.SetResult(reason, true, nil)
			delete(h.activeTools, id)
		}
	}
	wasStreaming := h.streaming
	turnElapsed := h.autoFast.turnElapsed()
	h.autoFast.turnStartedAt = time.Time{}
	h.streaming = false
	if wasStreaming {
		h.routeState.TurnCount++
	}
	hadToolErr := h.autoFast.hadToolErrorThisTurn
	steered := h.autoFast.steeredThisTurn
	if wasStreaming {
		h.autoFast.hadToolErrorThisTurn = false
		h.autoFast.steeredThisTurn = false
	}
	h.autoFast.clearLiveTool("")
	turnFailed := (stopErr != nil && !errors.Is(stopErr, context.Canceled)) || result.StopReason == core.StopError
	if turnFailed {
		h.routeState.RecentError = true
		if wasStreaming {
			h.routeState.ConsecutiveErrors++
		}
		if !hadToolErr {
			if stopErr != nil && !errors.Is(stopErr, context.Canceled) {
				h.autoFast.recordTurnError("", stopErr)
			} else if result.StopDetail != "" {
				h.autoFast.recordTurnError(result.StopDetail, nil)
			}
		}
	} else if wasStreaming && hadToolErr {
		h.routeState.ConsecutiveErrors++
	} else if wasStreaming && !hadToolErr && stopErr == nil && result.StopReason != core.StopCanceled {
		h.autoFast.clearLastError()
		h.routeState.RecentError = false
		h.routeState.ConsecutiveErrors = 0
		if !steered {
			h.routeState.RecentSteer = false
		}
	}
	h.restoreThinkingKeywordOverride()
	if !h.voiceWaitActive() {
		h.view.Wait.Stop()
	}
	if stopErr != nil && !errors.Is(stopErr, context.Canceled) {
		h.addAnnotation(chat.AnnotationError, stopErr.Error())
	}
	if stopErr == nil && h.tracker != nil && h.tracker.AllMarkedCompleted() &&
		!slices.ContainsFunc(h.tracker.List(), func(item *todo.Item) bool {
			return !h.taskCompletionShown(todo.BackgroundTaskID(item))
		}) {
		h.tracker.Reset()
	}
	h.refreshTracker()
	h.recordDeskTurnOutcome(stopErr, result.StopReason)
	h.clearDeskAutoTurnAdvisor()
	h.syncDeskBar()
	h.syncDeskState()
	h.refreshStatus()
	h.refreshSubscriptionUsageAfterTurn()
	if h.shouldPollGit() {
		h.pollGitBarAsync()
	}
	if stopErr == nil {
		h.showStopAnnotation(result)
	}
	// Drain next queued follow-up prompt or scheduled cron job when turn completed cleanly.
	if stopErr == nil && h.drainIdleQueues() {
		return
	}
	if result.StopReason == core.StopCanceled && h.drainPendingQueue() {
		return
	}
	if wasStreaming && turnFailed {
		errDetail := result.StopDetail
		if stopErr != nil && !errors.Is(stopErr, context.Canceled) {
			errDetail = stopErr.Error()
		}
		if errDetail == "" {
			errDetail = h.autoFast.lastError
		}
		h.maybeSpeakProactiveBrief(auto.BriefRequest{
			Kind:        auto.BriefTurnError,
			Elapsed:     turnElapsed,
			ErrorDetail: errDetail,
		})
	}
	if stopErr == nil && result.StopReason != "" {
		if h.autopilotContinue(result) {
			return
		}
	}
	if wasStreaming && !turnFailed && stopErr == nil && result.StopReason != "" && result.StopReason != core.StopCanceled {
		h.maybeSpeakProactiveBrief(auto.BriefRequest{
			Kind:    auto.BriefTurnDone,
			Elapsed: turnElapsed,
		})
	}
	if stopErr == nil && result.StopReason != "" {
		h.runTurnIdleHooks(result)
		return
	}
	h.refreshMissionOffer()
}

func (h *Host) drainPendingQueue() bool {
	if h.foregroundBusy() {
		return false
	}
	item, ok := h.pendingQueue.shift()
	if !ok {
		return false
	}
	h.restoreQueuedImages(item.images)
	h.refreshQueuePreview()
	h.submitQueued(item.text, item.skipIdleFast)
	return true
}

func (h *Host) drainIdleQueues() bool {
	if h.foregroundBusy() {
		return false
	}
	if h.drainPendingQueue() {
		return true
	}
	if h.drainCronQueue() {
		return true
	}
	if h.drainDeskWakeQueue() {
		return true
	}
	return h.drainAsyncHookQueue()
}

func (h *Host) detectThinkingKeywords(input string) {
	if h.provider == nil || h.currentModel == nil {
		return
	}
	efforts := llm.ThinkingEffortsForModel(h.provider, h.store, h.currentModel)
	if len(efforts) == 0 {
		return
	}
	lower := strings.ToLower(input)
	targetIdx := -1
	switch {
	case strings.Contains(lower, "ultrathink"),
		strings.Contains(lower, "think really hard"),
		strings.Contains(lower, "think super hard"),
		strings.Contains(lower, "maximum thinking"):
		targetIdx = len(efforts) - 1
	case strings.Contains(lower, "think harder"),
		strings.Contains(lower, "think hard"),
		strings.Contains(lower, "think deeply"),
		strings.Contains(lower, "think carefully"):
		if len(efforts) >= 2 {
			targetIdx = len(efforts) - 2
		}
	}
	if targetIdx < 0 {
		return
	}
	// Never downgrade an already-higher thinking effort; keyword bumps only
	// raise effort for the current turn and restore afterward.
	curEffort := h.effectiveThinkingEffort()
	curIdx := slices.IndexFunc(efforts, func(e string) bool { return strings.EqualFold(e, curEffort) })
	if curIdx >= targetIdx {
		return
	}
	if !h.thinkingKeywordActive {
		h.thinkingKeywordPrev = curEffort
		h.thinkingKeywordActive = true
	}
	h.applyThinkingEffort(efforts[targetIdx], false)
}

func formatToolScriptProgressTail(p *toolscript.Progress) string {
	if p == nil {
		return ""
	}
	var lines []string
	start := 0
	if len(p.Calls) > 3 {
		start = len(p.Calls) - 3
	}
	for _, c := range p.Calls[start:] {
		glyph := "✓"
		if c.Error != "" {
			glyph = "✗"
		}
		lines = append(lines, fmt.Sprintf("%s %s", glyph, chat.ToolDisplayName(c.Name)))
	}
	for _, name := range p.Running {
		lines = append(lines, fmt.Sprintf("◐ %s", chat.ToolDisplayName(name)))
	}
	return strings.Join(lines, "\n")
}
