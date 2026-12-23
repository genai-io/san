package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/autopilot"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/reflect/memory"
	reflectskill "github.com/genai-io/san/internal/reflect/skill"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/setting/trust"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/upgrade"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go/term"
)

// ── Auto Memory Post-Turn Updater & Manual /reflect memory ──────────────────

type memoryUpdateReq struct {
	owner  *session.Session
	store  system.MemoryStore
	manual bool
	ctx    context.Context
	cancel context.CancelFunc
}

func (h *Host) autoMemoryUpdateEnabled() bool {
	return h.activeProfile().AutoMemory && h.settings != nil && h.settings.MemoryUpdate()
}

func (h *Host) triggerManualMemoryUpdate() {
	if h.memoryUpdate != nil {
		h.addAnnotation(chat.AnnotationInfo, "Memory update is already running.")
		return
	}
	if h.streaming {
		h.addAnnotation(chat.AnnotationInfo, "Wait for the current reply before updating memory.")
		return
	}
	if !h.startMemoryUpdate(true) {
		h.addAnnotation(chat.AnnotationInfo, "Memory update needs an enabled store and a completed reply on the current model.")
		return
	}
	h.showStatus("Updating memory…")
}

func (h *Host) updateMemoryAfterTurn(result core.Result) {
	if result.StopReason != core.StopEndTurn || result.Steps == 0 || !h.autoMemoryUpdateEnabled() {
		return
	}
	h.startMemoryUpdate(false)
}

func (h *Host) startMemoryUpdate(manual bool) bool {
	owner, provider := h.session, h.provider
	if h.memoryUpdate != nil || h.settings == nil || owner == nil || provider == nil || h.currentModel == nil {
		return false
	}
	store := h.autoMemoryStore()
	if store.Off() {
		return false
	}
	modelID := h.currentModel.ModelID
	snapshot := owner.Snapshot()
	prefix, ok := snapshot.LastCompletedTurn(provider.Name(), modelID)
	if !ok {
		return false
	}
	target, rerr := h.routeSlot(setting.SlotReflectMemory)
	if rerr != nil || target.Provider == nil || target.ModelID == "" {
		if manual && rerr != nil {
			h.addAnnotation(chat.AnnotationError, "Memory update model unavailable: "+rerr.Error())
		}
		return false
	}
	mainTarget := h.mainTarget()
	sameAsMain := target.SameTarget(mainTarget)
	var detachedClient *llm.Client
	if !sameAsMain {
		detachedClient = target.Client(h.store, 0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	r := &memoryUpdateReq{owner: owner, store: store, manual: manual, ctx: ctx, cancel: cancel}
	h.memoryUpdate = r
	updater := memory.Updater{
		Provider:    target.Provider,
		Model:       target.ModelID,
		Recording:   owner,
		IndexLimits: h.settings.MemoryPreview(),
	}
	go func() {
		req, err := prefix.Request(ctx, owner)
		if err == nil && req != nil {
			if !sameAsMain && detachedClient != nil {
				req.Messages = detachedClient.RequestMessages(req.Messages)
			}
			if !sameAsMain || target.ThinkingEffort != mainTarget.ThinkingEffort {
				req.Effort = ai.Effort(target.ThinkingEffort)
			}
		}
		var change *memory.Change
		if err == nil {
			change, err = updater.Propose(ctx, store, req)
			if ctx.Err() != nil && change != nil {
				err = change.Discard()
				change = nil
			}
		}
		if h.engine != nil {
			h.engine.Update(func() {
				h.applyMemoryUpdate(r, change, err)
			})
		} else if change != nil {
			_ = change.Discard()
		}
	}()
	return true
}

func (h *Host) applyMemoryUpdate(r *memoryUpdateReq, change *memory.Change, err error) {
	if r != h.memoryUpdate || r.owner != h.session || r.ctx.Err() != nil ||
		r.store != h.autoMemoryStore() || (!r.manual && !h.autoMemoryUpdateEnabled()) {
		if change != nil {
			if derr := change.Discard(); derr != nil {
				log.Logger().Warn("discard memory update proposal", zap.Error(derr))
			}
		}
		if r == h.memoryUpdate {
			h.cancelMemoryUpdate()
		}
		return
	}
	if err != nil || change == nil {
		h.finishMemoryUpdate(r, "", err)
		return
	}
	go func() {
		notice, applyErr := change.Apply(r.ctx)
		if h.engine != nil {
			h.engine.Update(func() {
				h.finishMemoryUpdate(r, notice, applyErr)
			})
		}
	}()
}

func (h *Host) finishMemoryUpdate(r *memoryUpdateReq, notice string, err error) {
	if r != h.memoryUpdate {
		return
	}
	h.cancelMemoryUpdate()
	if err != nil {
		log.Logger().Warn("memory update failed", zap.Error(err))
		if notice != "" {
			h.addAnnotation(chat.AnnotationInfo, notice)
		}
		if r.manual {
			h.addAnnotation(chat.AnnotationError, "Auto Memory could not finish: "+err.Error())
		}
	} else if notice != "" {
		h.view.Document.Append(chat.NewMemoryUpdateAnnotation(notice))
		if h.view.Transcript.PinnedBottom() {
			h.view.Transcript.ScrollToBottom()
		}
		if h.engine != nil {
			h.engine.RequestRender()
		}
	} else if r.manual {
		h.addAnnotation(chat.AnnotationInfo, "No memory changes.")
	}
}

func (h *Host) cancelMemoryUpdate() {
	if r := h.memoryUpdate; r != nil {
		h.memoryUpdate = nil
		r.cancel()
	}
}

// ── Auto Skill Post-Turn Reviewer ───────────────────────────────────────────

type autoSkillState struct {
	reviewer *reflectskill.Reviewer
	cancel   context.CancelFunc
	wired    bool
	enabled  bool
	config   setting.AutoSkillSettings
}

func (h *Host) wireAutoSkill(params runtime.BuildParams) {
	h.teardownAutoSkill()
	h.autoSkill.wired = true
	if h.settings == nil || setting.AutoSkillDisabledByEnv() || !h.settings.SkillUpdate() {
		h.autoSkill.enabled = false
		h.autoSkill.config = setting.AutoSkillSettings{}
		return
	}
	h.autoSkill.enabled = true
	h.autoSkill.config = h.settings.AutoSkill()
	cfg, err := reflectskill.ResolveSettings(h.autoSkill.config)
	if err != nil {
		log.Logger().Warn("Auto Skill config rejected", zap.Error(err))
		return
	}
	if !cfg.Enabled() || params.Provider == nil || params.ModelID == "" || h.session == nil {
		return
	}

	reviewCtx, cancelReview := context.WithCancel(context.Background())
	owner := h.session
	rt := h.runtime
	cwd := h.cwd
	provider, modelID, effort := params.Provider, params.ModelID, params.ThinkingEffort
	if resolvedSkill, rerr := h.routeSlot(setting.SlotReflectSkill); rerr == nil && resolvedSkill.Provider != nil && resolvedSkill.ModelID != "" {
		provider, modelID, effort = resolvedSkill.Provider, resolvedSkill.ModelID, resolvedSkill.ThinkingEffort
	} else if rerr != nil {
		cancelReview()
		log.Logger().Warn("Auto Skill model unavailable", zap.Error(rerr))
		return
	}
	settings, config := h.settings, h.autoSkill.config

	authorizeWrite := func() bool {
		return reviewCtx.Err() == nil && rt != nil && rt.Active() &&
			!setting.AutoSkillDisabledByEnv() && settings.SkillUpdate() && settings.AutoSkill() == config
	}
	review := func(permissions reflectskill.SkillPermissions, snapshot []core.Message) {
		if !authorizeWrite() {
			return
		}
		notice, rerr := (reflectskill.SideReview{
			Provider:       provider,
			Model:          modelID,
			Effort:         effort,
			Recording:      owner,
			Skills:         reflectskill.NewEditor(cwd, permissions),
			Strategy:       cfg.Strategy,
			AuthorizeWrite: authorizeWrite,
		}).Run(reviewCtx, snapshot)
		if reviewCtx.Err() != nil {
			return
		}
		if rerr != nil {
			log.Logger().Warn("Auto Skill review failed", zap.Error(rerr))
			return
		}
		if notice != "" && h.engine != nil {
			h.engine.Update(func() {
				if reviewCtx.Err() == nil && owner == h.session {
					h.addAnnotation(chat.AnnotationSuccess, notice)
				}
			})
		}
	}
	h.autoSkill.reviewer = reflectskill.NewSessionReviewer(reviewCtx, cfg, review)
	h.autoSkill.cancel = cancelReview
}

func (h *Host) syncAutoSkill() {
	if !h.activeProfile().AutoSkill {
		h.teardownAutoSkill()
		return
	}
	if h.settings == nil || h.session == nil {
		return
	}
	enabled := !setting.AutoSkillDisabledByEnv() && h.settings.SkillUpdate()
	config := h.settings.AutoSkill()
	if h.autoSkill.wired && h.autoSkill.enabled == enabled && h.autoSkill.config == config {
		return
	}
	if enabled && (h.provider == nil || h.currentModel == nil) {
		return
	}
	modelID := ""
	if h.currentModel != nil {
		modelID = h.currentModel.ModelID
	}
	h.wireAutoSkill(runtime.BuildParams{
		Provider:       h.provider,
		ModelID:        modelID,
		ThinkingEffort: h.effectiveThinkingEffort(),
	})
}

func (h *Host) teardownAutoSkill() {
	if h.autoSkill.cancel != nil {
		h.autoSkill.cancel()
		h.autoSkill.cancel = nil
	}
	h.autoSkill.reviewer = nil
	h.autoSkill.wired = false
}

func (h *Host) observeAutoSkillTurn(result core.Result) {
	used := h.skillUsedThisTurn
	h.skillUsedThisTurn = false
	if h.autoSkill.reviewer == nil || result.StopReason != core.StopEndTurn {
		return
	}
	h.autoSkill.reviewer.Observe(result, used)
}

// ── Background Auto-Update ──────────────────────────────────────────────────

func (h *Host) startAutoUpdate() {
	current := h.runOpts.Version
	enabled := h.settings != nil && h.settings.AutoUpdate()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Logger().Warn("background auto-update panicked", zap.Any("panic", r))
			}
		}()
		upgrade.Cleanup()
		if !enabled || setting.Getenv("DISABLE_AUTOUPDATE") != "" || !upgrade.Managed() || !upgrade.IsRelease(current) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()

		latest, err := upgrade.Latest(ctx)
		if err != nil {
			log.Logger().Debug("background auto-update check failed", zap.Error(err))
			return
		}
		if !upgrade.Newer(latest, current) {
			return
		}
		if err := upgrade.Install(ctx, latest, nil); err != nil {
			log.Logger().Warn("background auto-update failed", zap.String("release", latest), zap.Error(err))
			if h.engine != nil {
				h.engine.Update(func() {
					h.updateFailedVer = latest
					h.updateFailedErr = err
				})
			}
			return
		}
		log.Logger().Info("background auto-update installed", zap.String("from", current), zap.String("to", latest))
		if h.engine != nil {
			h.engine.Update(func() {
				h.updateInstalled = latest
				if h.view != nil && h.view.Wait != nil {
					h.view.Wait.SetUpdateNotice("v" + latest + " installed · Restart to update")
				}
				h.engine.RequestRender()
			})
		}
	}()
}

// ── Ghost Prompt Suggestions & Mission Offer ────────────────────────────────

func (h *Host) promptSuggestionEnabled() bool {
	return h.activeProfile().GhostSuggestions && h.autoPilot.Steers.SuggestOn() && !h.autopilotEngaged()
}

func (h *Host) clearPromptSuggestion() {
	if h.promptSuggestCancel != nil {
		h.promptSuggestCancel()
		h.promptSuggestCancel = nil
	}
	if h.view != nil && h.view.Composer != nil {
		h.view.Composer.SetGhostSuggestion("")
	}
}

func (h *Host) assistantReplyCount() int {
	if h.session == nil || h.sessions == nil {
		return len(h.allAssistants)
	}
	snap := h.session.Snapshot()
	n := 0
	for _, msg := range h.sessions.ChatRows(snap) {
		if msg.Role == core.ChatAssistant {
			n++
		}
	}
	return n
}

func (h *Host) startPromptSuggestion() {
	h.clearPromptSuggestion()
	if h.provider == nil || h.currentModel == nil || !h.promptSuggestionEnabled() || h.streaming {
		return
	}
	if h.assistantReplyCount() < 2 {
		return
	}
	owner := h.session
	if owner == nil {
		return
	}
	resolved, rerr := h.routeSlot(setting.SlotSuggest)
	if rerr != nil || resolved.Provider == nil || resolved.ModelID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	h.promptSuggestCancel = cancel
	provider, modelID, effort := resolved.Provider, resolved.ModelID, ""
	maxTokens := 120
	if h.settings != nil && h.settings.ModelConfigFor(setting.SlotSuggest).Effort != "" {
		effort = resolved.ThinkingEffort
		if effort != "" {
			maxTokens = 1024
		}
	}
	snap := owner.Snapshot()
	msgs := snap.AllMessages()
	if len(msgs) > 12 {
		msgs = msgs[len(msgs)-12:]
	}
	if !resolved.SameTarget(h.mainTarget()) {
		if c := resolved.Client(h.store, 0); c != nil {
			msgs = c.RequestMessages(msgs)
		}
	}
	reqMsgs := make([]core.Message, 0, len(msgs)+1)
	reqMsgs = append(reqMsgs, msgs...)
	reqMsgs = append(reqMsgs, core.UserMessage(autopilot.SuggestionPrompt(), nil))

	go func() {
		scope := owner.Completion(session.PurposeSuggest)
		resp, err := aside.Complete(ctx, provider, llm.CompletionOptions{
			Model:          modelID,
			Messages:       reqMsgs,
			MaxTokens:      maxTokens,
			ThinkingEffort: effort,
		}, scope)
		if scope != nil {
			if err == nil {
				_ = scope.Finish(context.WithoutCancel(ctx))
			} else {
				_ = scope.Close()
			}
		}
		if err != nil || ctx.Err() != nil {
			return
		}
		text := strings.TrimSpace(strings.Split(resp.Content.Text(), "\n")[0])
		if text == "" || h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if ctx.Err() != nil || owner != h.session || h.streaming || h.view.Composer.Text() != "" {
				return
			}
			h.view.Composer.SetGhostSuggestion(text)
			h.engine.RequestRender()
		})
	}()
}

func (h *Host) refreshMissionOffer() {
	if h.view == nil || h.view.Composer == nil {
		return
	}
	ar := h.autoPilot
	visible := h.activeProfile().AutopilotMission &&
		(ar.MissionState == "" || ar.MissionState == setting.MissionPaused) &&
		strings.TrimSpace(ar.Mission) != "" && h.autopilotEngaged() &&
		!h.autopilotOfferDismissed && !h.streaming && !h.autopilotDeciding
	if !visible {
		h.view.Composer.SetMissionOffer("")
		return
	}
	verb := "Start"
	if ar.MissionState == setting.MissionPaused {
		verb = "Resume"
	}
	h.view.Composer.SetMissionOffer(verb + " the mission? (enter to start · esc to skip)")
}

func (h *Host) acceptMissionOffer() bool {
	ar := h.autoPilot
	if (ar.MissionState != "" && ar.MissionState != setting.MissionPaused) || strings.TrimSpace(ar.Mission) == "" || !h.autopilotEngaged() {
		return false
	}
	used, resuming := h.continuationPolicy().StartBudget()
	h.autopilotContinuations = used
	h.autoPilot.MissionState = setting.MissionRunning
	h.refreshAutopilotSnapshot()
	h.refreshMissionOffer()
	ev := autopilot.MissionStart
	if resuming {
		ev = autopilot.MissionResume
	}
	if !h.autopilotKick(ev) {
		h.pauseMission()
		return false
	}
	if resuming {
		h.addAnnotation(chat.AnnotationInfo, "Autopilot mission resumed.")
	} else {
		h.addAnnotation(chat.AnnotationInfo, "Autopilot mission started.")
	}
	return true
}

// ── Lifecycle Hooks (SessionStart, UserPromptSubmit, Stop, StopFailure, End) ──

const defaultUIHookBudget = 5 * time.Second

func (h *Host) uiHookBudget() time.Duration {
	if h.settings != nil {
		if raw := h.settings.HookUITimeout(); raw != "" {
			if d, err := time.ParseDuration(raw); err == nil && d > 0 {
				return d
			}
		}
	}
	return defaultUIHookBudget
}

func (h *Host) syncSettingsToHookEngine() {
	if h.hooks == nil || h.settings == nil {
		return
	}
	snap := h.settings.Snapshot()
	plugin.MergePluginHooksIntoSettings(snap)
	h.hooks.SetSettings(snap)
}

func (h *Host) executeStartupHooks() {
	if h.hooks == nil {
		return
	}
	h.hooks.ExecuteAsync(hook.Setup, hook.HookInput{Trigger: "init"})
	source := "startup"
	if h.session != nil {
		snap := h.session.Snapshot()
		if snap.HasMessages() {
			source = "resume"
		}
	}
	modelID := ""
	if h.currentModel != nil {
		modelID = h.currentModel.ModelID
	}
	ctx, cancel := context.WithTimeout(context.Background(), h.uiHookBudget())
	defer cancel()
	outcome := h.hooks.Execute(ctx, hook.SessionStart, hook.HookInput{
		Source: source,
		Model:  modelID,
	})
	if outcome.AdditionalContext != "" && h.reminders != nil {
		h.reminders.EnqueueWithSource(outcome.AdditionalContext, reminder.SourceSessionStart)
	}
	if outcome.InitialUserMessage != "" {
		hasMsgs := false
		if h.session != nil {
			snap := h.session.Snapshot()
			hasMsgs = snap.HasMessages()
		}
		if !hasMsgs {
			h.asyncHooks.push(asyncHookRewake{ContinuationPrompt: outcome.InitialUserMessage})
		}
	}
	if len(outcome.WatchPaths) > 0 {
		h.addFileWatchPaths(outcome.WatchPaths)
	}
}

func (h *Host) runUserPromptSubmitHook(prompt string) bool {
	if h.hooks == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), h.uiHookBudget())
	defer cancel()
	blocked, reason := runtime.RunPromptSubmitHook(ctx, prompt, h.hooks, h.reminders)
	if blocked {
		msg := "Prompt blocked by UserPromptSubmit hook."
		if reason != "" {
			msg = "Prompt blocked by hook: " + reason
		}
		h.addAnnotation(chat.AnnotationWarning, msg)
		return false
	}
	return true
}

func (h *Host) lastAssistantText() string {
	if h.session == nil || h.sessions == nil {
		return ""
	}
	snap := h.session.Snapshot()
	return core.LastAssistantChatContent(h.sessions.ChatRows(snap))
}

func (h *Host) runTurnIdleHooks(result core.Result) {
	if h.hooks == nil {
		h.finishTurnIdle(result)
		return
	}
	owner := h.session
	outbox := h.currentOutbox()
	h.stopHookSeq++
	seq := h.stopHookSeq
	check := runtime.NewStopCheck(h.hooks, h.lastAssistantText())
	go func() {
		decision := check.Run(context.Background())
		if h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if h.stopHookSeq != seq || owner != h.session || outbox != h.currentOutbox() || h.streaming {
				return
			}
			if decision.Blocked {
				reason := strings.TrimSpace(decision.Reason)
				if reason == "" {
					reason = "Continue based on Stop hook feedback."
				}
				h.dispatchSyntheticTurn(reason, reason, nil)
				return
			}
			if _, err := decision.Finish(func() error {
				h.persistSessionState()
				return nil
			}); err != nil {
				log.Logger().Warn("finish stop hook", zap.Error(err))
			}
			h.finishTurnIdle(result)
		})
	}()
}

func (h *Host) finishTurnIdle(result core.Result) {
	h.persistSessionState()
	h.updateMemoryAfterTurn(result)
	h.observeAutoSkillTurn(result)
	h.refreshMissionOffer()
	h.startPromptSuggestion()
	h.prepareRecap()
}

func (h *Host) showStopAnnotation(result core.Result) {
	switch result.StopReason {
	case "", core.StopCanceled, core.StopError:
		return
	case core.StopEndTurn:
		if result.ToolUses > 0 && strings.TrimSpace(result.Content) == "" && !lastAssistantHasImages(result.Messages) {
			h.addAnnotation(chat.AnnotationInfo, "Completed tool calls with no text reply.")
		}
	default:
		h.addAnnotation(chat.AnnotationWarning, formatStopAnnotation(result.StopReason, result.StopDetail))
	}
}

func formatStopAnnotation(reason core.StopReason, detail string) string {
	var base string
	switch reason {
	case core.StopRefused:
		base = "Response declined by the model"
	case core.StopTruncated:
		base = "Response reached the output token limit"
	case core.StopMaxSteps:
		base = "Stopped after reaching the step limit"
	case core.StopSequence:
		base = "Stopped at a configured stop sequence"
	case core.StopHook:
		base = "Stopped by hook"
	default:
		base = fmt.Sprintf("Turn stopped (%s)", reason)
	}
	if d := strings.TrimSpace(detail); d != "" {
		return base + " · " + d
	}
	return base + "."
}

func lastAssistantHasImages(msgs []core.Message) bool {
	if len(msgs) == 0 {
		return false
	}
	last := msgs[len(msgs)-1]
	return last.Role == ai.RoleAssistant && last.Content.HasImages()
}

func (h *Host) fireStopFailureHook(err error) {
	if h.hooks == nil || err == nil {
		return
	}
	h.hooks.ExecuteAsync(hook.StopFailure, hook.HookInput{
		LastAssistantMessage: h.lastAssistantText(),
		Error:                err.Error(),
		StopHookActive:       h.hooks.StopHookActive(),
	})
}

func (h *Host) executeShutdownHooks() {
	hooks := h.currentHooks()
	if hooks == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), h.uiHookBudget())
	defer cancel()
	_ = hooks.Execute(ctx, hook.SessionEnd, hook.HookInput{Reason: "exit"})
	hooks.ClearSessionHooks()
	hooks.Shutdown()
}

// ── Session Metadata Persistence & Restoration ──────────────────────────────

func (h *Host) persistSessionState() {
	if h.session == nil {
		return
	}
	provider := ""
	if h.provider != nil {
		provider = h.provider.Name()
	}
	modelID := ""
	if h.currentModel != nil {
		modelID = h.currentModel.ModelID
	}
	maxTokens := h.sessionMaxOutput()
	generation := session.GenerationOptions{Version: 1}
	snap := h.session.Snapshot()
	if saved := snap.Config().GenerationOptions; saved != nil {
		generation = *saved
	}
	if generation.MaxTokens == nil {
		generation.MaxTokens = &maxTokens
	}
	generation.Effort = ai.Effort(h.effectiveThinkingEffort())
	policy := h.autoPilot.Clone()
	policy.MissionState = ""

	update := session.SessionUpdatePayload{
		Config: &session.ConfigPatch{
			Provider:          session.SetField(provider),
			Model:             session.SetField(modelID),
			GenerationOptions: session.SetField(generation),
			Mode:              session.SetField(h.mode.PersistenceName()),
			AutopilotPolicy:   session.SetField(session.AutopilotPolicy{Version: 1, Settings: policy}),
		},
		State: &session.StatePatch{
			ExecutionCWD: session.SetField(h.cwd),
			GroupHint:    session.ClearField[session.GroupHint](),
			AutopilotProgress: session.SetField(session.AutopilotProgress{
				CompletedTurns: h.autopilotContinuations,
				Status:         string(h.autoPilot.MissionState),
			}),
		},
	}
	if h.tracker != nil {
		update.State.Todos = session.SetField(h.tracker.Export())
	}
	if name, self := group.Current(); name != "" {
		update.State.GroupHint = session.SetField(session.GroupHint{GroupID: name, MemberID: self.Name})
	}
	if snap.State().Title == nil {
		if title := session.GenerateTitle(snap.AllMessages()); title != "" {
			update.State.Title = session.SetField(title)
		}
	}
	_ = session.NewRecorder(h.session, provider).RecordState(context.Background(), update)
}

func (h *Host) restoreSessionMetadata() {
	if h.session == nil {
		return
	}
	snap := h.session.Snapshot()
	cfg := snap.Config()
	state := snap.State()

	// Restore saved provider & model so resumed sessions continue on the
	// provider/model recorded in the session log (matching tuilegacy).
	providerMatched := true
	if cfg.Provider != nil && *cfg.Provider != "" {
		savedPID, savedAuth := parseModelCacheKey(h.store, *cfg.Provider)
		currentMatches := false
		if h.provider != nil {
			curPID, curAuth := parseModelCacheKey(h.store, h.provider.Name())
			currentMatches = curPID == savedPID && (savedAuth == "" || curAuth == "" || curAuth == savedAuth)
		}
		if !currentMatches && h.store != nil {
			savedModel := ""
			if cfg.Model != nil {
				savedModel = *cfg.Model
			}
			if resolved, err := h.modelRouter().ResolveProvider(context.Background(), savedPID, savedAuth, savedModel); err == nil && resolved != nil {
				h.provider = resolved
				if h.llmConn != nil {
					h.llmConn.SetProvider(resolved)
				}
				currentMatches = true
			}
		}
		providerMatched = currentMatches
	}
	if h.provider != nil {
		pid, auth := parseModelCacheKey(h.store, h.provider.Name())
		var prevPID llm.ProviderID
		if h.currentModel != nil {
			prevPID, _ = parseModelCacheKey(h.store, string(h.currentModel.Provider))
			if auth == "" && prevPID == pid {
				auth = h.currentModel.AuthMethod
			}
		}
		var nextModel *llm.CurrentModelInfo
		switch {
		case cfg.Model != nil && *cfg.Model != "" && providerMatched:
			nextModel = &llm.CurrentModelInfo{
				Provider:   pid,
				AuthMethod: auth,
				ModelID:    *cfg.Model,
			}
		case h.currentModel != nil && prevPID == pid:
			nextModel = &llm.CurrentModelInfo{
				Provider:   pid,
				AuthMethod: auth,
				ModelID:    h.currentModel.ModelID,
			}
		default:
			// Provider changed without a saved model ID: avoid pairing the new
			// vendor with an incompatible model ID from the previous session.
			modelID := setting.DefaultModel(string(pid), string(auth))
			if modelID == "" && h.store != nil {
				if cached, ok := h.store.CachedModels(pid, auth); ok && len(cached) > 0 {
					modelID = cached[0].ID
				}
			}
			if modelID != "" {
				nextModel = &llm.CurrentModelInfo{
					Provider:   pid,
					AuthMethod: auth,
					ModelID:    modelID,
				}
			}
		}
		h.currentModel = nextModel
		if h.llmConn != nil {
			h.llmConn.SetCurrentModel(h.currentModel)
		}
	} else if cfg.Model != nil && *cfg.Model != "" {
		var pid llm.ProviderID
		var auth llm.AuthMethod
		if cfg.Provider != nil && *cfg.Provider != "" {
			pid, auth = parseModelCacheKey(h.store, *cfg.Provider)
		}
		h.currentModel = &llm.CurrentModelInfo{
			Provider:   pid,
			AuthMethod: auth,
			ModelID:    *cfg.Model,
		}
		if h.llmConn != nil {
			h.llmConn.SetCurrentModel(h.currentModel)
		}
	}

	if h.reminders != nil {
		h.reminders.RestoreHistory(snap.Messages())
	}

	if cfg.Mode != nil {
		h.applyOperationMode(resumeOperationMode(*cfg.Mode, h.startupMode))
	} else {
		h.applyOperationMode(h.startupMode)
	}
	if cfg.GenerationOptions != nil && cfg.GenerationOptions.Effort != "" {
		h.thinkingEffort = string(cfg.GenerationOptions.Effort)
	} else if h.currentModel != nil {
		h.thinkingEffort = llm.ResolveThinkingEffortForModel(h.provider, h.store, h.currentModel, h.savedThinkingEffort(h.store, h.currentModel))
	}
	if cfg.AutopilotPolicy != nil {
		h.autoPilot = cfg.AutopilotPolicy.Settings.Clone()
	}
	if state.AutopilotProgress != nil {
		h.autopilotContinuations = state.AutopilotProgress.CompletedTurns
		if state.AutopilotProgress.Status != "" {
			h.autoPilot.MissionState = setting.MissionState(state.AutopilotProgress.Status)
		}
	}
	// Never silently auto-resume a running mission on startup/resume; clamp to paused.
	if h.autoPilot.MissionState == setting.MissionRunning {
		h.autoPilot.MissionState = setting.MissionPaused
	}
	if h.tracker != nil {
		h.tracker.Reset()
		if state.Todos != nil && len(*state.Todos) > 0 {
			h.tracker.Import(*state.Todos)
		}
		h.refreshTracker()
	}
	if state.GroupHint != nil && state.GroupHint.GroupID != "" {
		blob, _ := json.Marshal(groupMembershipRecord{
			Group: state.GroupHint.GroupID,
			Name:  state.GroupHint.MemberID,
		})
		h.rejoinGroup(string(blob))
	} else {
		h.releaseGroupOnSwitch()
	}
	h.reclaimDeskOnResume()
	h.reconfigureAgentTool()
	h.rebuildAutopilotJudge()
	h.refreshMissionOffer()
	h.syncSubscriptionUsage(false)

	// Report any unfinished model/tool work recorded before an interrupted exit.
	unfinished := snap.UnfinishedOnResume()
	if len(unfinished.Inferences) > 0 {
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Resumed with %d unfinished model call(s); no response was committed and no call was retried.", len(unfinished.Inferences)))
	}
	for _, call := range unfinished.NeverRan {
		h.addAnnotation(chat.AnnotationWarning, "Tool call "+call+" did not pass its permission gate; it was not run.")
	}
	for _, call := range unfinished.Unknown {
		h.addAnnotation(chat.AnnotationWarning, "Tool call "+call+" was allowed but has no committed completion; its outcome is unknown and it was not retried.")
	}
	h.refreshStatus()
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

// ── Runtime Config Drift Detection ──────────────────────────────────────────

func (h *Host) disabledToolsSignature() string {
	disabled := h.effectiveDisabledTools()
	if len(disabled) == 0 {
		return ""
	}
	names := make([]string, 0, len(disabled))
	for k, v := range disabled {
		if v {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

func (h *Host) runtimeNeedsReload() bool {
	if h.agentReloadPending {
		return true
	}
	if h.disabledToolsSignature() != h.agentDisabledToolsSig {
		return true
	}
	if h.currentAutoMemoryConfig() != h.agentAutoMemory {
		return true
	}
	if h.subagentAutoSelectActive() != h.agentSubagentAutoSelect {
		return true
	}
	return false
}

func (h *Host) subagentAutoSelectActive() bool {
	return !h.effectiveDisabledTools()[tool.ToolAgent] && h.modelRouter().SubagentAutoModelSelectionEnabled()
}

func (h *Host) currentAutoMemoryConfig() runtime.AutoMemoryConfig {
	if h.settings == nil {
		return runtime.AutoMemoryConfig{}
	}
	return runtime.AutoMemoryConfig{
		Store:       h.autoMemoryStore(),
		Recall:      h.settings.MemoryRecall(),
		IndexLimits: h.settings.MemoryPreview(),
	}
}

// ── Terminal Focus Reports ──────────────────────────────────────────────────

type focusInterceptTerminal struct {
	term.Terminal
	onFocus  func(focused bool)
	onResize func(sz term.Size)
}

func newFocusInterceptTerminal(base term.Terminal, onFocus func(bool), onResize func(term.Size)) term.Terminal {
	if base == nil {
		base = term.NewTTY()
	}
	return &focusInterceptTerminal{Terminal: base, onFocus: onFocus, onResize: onResize}
}

func (f *focusInterceptTerminal) Start(onInput func([]byte), onResize func(term.Size)) error {
	return f.Terminal.Start(func(p []byte) {
		if f.onFocus != nil {
			reportFocus(p, f.onFocus)
		}
		if onInput != nil {
			onInput(p)
		}
	}, func(sz term.Size) {
		if f.onResize != nil {
			f.onResize(sz)
		}
		if onResize != nil {
			onResize(sz)
		}
	})
}

// reportFocus forwards each focus report (CSI I / CSI O) in p in arrival
// order, so a quick blur and return in one read still ends focused.
func reportFocus(p []byte, onFocus func(bool)) {
	for {
		i := bytes.Index(p, []byte("\x1b["))
		if i < 0 || i+2 >= len(p) {
			return
		}
		switch p[i+2] {
		case 'I':
			onFocus(true)
		case 'O':
			onFocus(false)
		}
		p = p[i+3:]
	}
}

// ── Async Hook Rewake Queue & FileWatcher ───────────────────────────────────

type asyncHookRewake struct {
	Annotation         string
	Context            []string
	ContinuationPrompt string
}

type asyncHookQueue struct {
	mu    sync.Mutex
	items []asyncHookRewake
}

func (q *asyncHookQueue) push(item asyncHookRewake) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = append(q.items, item)
}

func (q *asyncHookQueue) pop() (asyncHookRewake, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return asyncHookRewake{}, false
	}
	item := q.items[0]
	q.items = q.items[1:]
	return item, true
}

func formatAsyncHookContinuationContext(result hook.AsyncHookResult, reason string) string {
	return fmt.Sprintf(
		"<background-hook-result>\nstatus: blocked\nevent: %s\nhook_type: %s\nhook_source: %s\nhook_name: %s\nreason: %s\ninstruction: Re-evaluate the plan before any further model or tool action.\n</background-hook-result>",
		result.Event,
		result.HookType,
		result.HookSource,
		result.HookName,
		reason,
	)
}

func (h *Host) configureAsyncHookCallback() {
	if h.hooks == nil {
		return
	}
	h.hooks.SetAsyncHookCallback(func(res hook.AsyncHookResult) {
		reason := strings.TrimSpace(res.BlockReason)
		if reason == "" {
			reason = "asynchronous hook requested a rewake"
		}
		h.asyncHooks.push(asyncHookRewake{
			Annotation:         fmt.Sprintf("Async hook blocked: %s", reason),
			Context:            []string{formatAsyncHookContinuationContext(res, reason)},
			ContinuationPrompt: "A background policy hook reported a blocking condition. Re-evaluate the plan and choose a safer next step.",
		})
	})
}

func (h *Host) drainAsyncHookQueue() bool {
	if h.streaming || h.compacting || h.branchSummarizing || h.provider == nil || h.currentModel == nil {
		return false
	}
	item, ok := h.asyncHooks.pop()
	if !ok {
		return false
	}
	if item.Annotation != "" {
		h.addAnnotation(chat.AnnotationInfo, item.Annotation)
	}
	if len(item.Context) > 0 && h.reminders != nil {
		for _, ctxText := range item.Context {
			if strings.TrimSpace(ctxText) != "" {
				h.reminders.Enqueue(ctxText)
			}
		}
	}
	if item.ContinuationPrompt != "" {
		h.dispatchSyntheticTurn(item.ContinuationPrompt, item.ContinuationPrompt, nil)
	}
	return true
}

func (h *Host) addFileWatchPaths(paths []string) {
	if len(paths) == 0 {
		return
	}
	h.watchMu.Lock()
	if h.watchPaths == nil {
		h.watchPaths = make(map[string]time.Time)
	}
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil {
			h.watchPaths[p] = st.ModTime()
		} else {
			h.watchPaths[p] = time.Time{}
		}
	}
	h.watchMu.Unlock()
	h.startFileWatcher()
}

func (h *Host) startFileWatcher() {
	if h.fileWatchCancel != nil || h.currentHooks() == nil {
		return
	}
	watchCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	h.fileWatchCancel = cancel
	h.fileWatchDone = done
	go func() {
		defer close(done)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				var changed []struct{ path, event string }
				h.watchMu.Lock()
				for p, prev := range h.watchPaths {
					st, err := os.Stat(p)
					switch {
					case err != nil && !prev.IsZero():
						h.watchPaths[p] = time.Time{}
						changed = append(changed, struct{ path, event string }{p, "deleted"})
					case err == nil && prev.IsZero():
						h.watchPaths[p] = st.ModTime()
						changed = append(changed, struct{ path, event string }{p, "created"})
					case err == nil && !st.ModTime().Equal(prev):
						h.watchPaths[p] = st.ModTime()
						changed = append(changed, struct{ path, event string }{p, "modified"})
					}
				}
				h.watchMu.Unlock()
				for _, ev := range changed {
					if watchCtx.Err() != nil {
						return
					}
					hooks := h.currentHooks()
					if hooks == nil {
						continue
					}
					outcome := hooks.Execute(watchCtx, hook.FileChanged, hook.HookInput{
						FilePath: ev.path,
						Event:    ev.event,
					})
					if watchCtx.Err() != nil {
						return
					}
					if outcome.AdditionalContext != "" && h.engine != nil {
						ctxText := outcome.AdditionalContext
						h.engine.Update(func() {
							if h.reminders != nil {
								h.reminders.Enqueue(ctxText)
							}
						})
					}
					if len(outcome.WatchPaths) > 0 {
						h.addFileWatchPaths(outcome.WatchPaths)
					}
				}
			}
		}
	}()
}

func (h *Host) stopFileWatcher() {
	if h.fileWatchCancel != nil {
		h.fileWatchCancel()
		h.fileWatchCancel = nil
	}
	if h.fileWatchDone != nil {
		<-h.fileWatchDone
		h.fileWatchDone = nil
	}
}

// ── Workspace cd Full Project Reload ────────────────────────────────────────

func (h *Host) reloadWorkspaceOnCwdChange(newCWD string) {
	oldCWD := h.cwd
	h.cwd = newCWD
	h.loadInputHistory(newCWD)
	h.isGit = setting.IsGitRepo(newCWD)
	h.refreshAutopilotSnapshot()
	if h.sessionPerms != nil {
		h.sessionPerms.AddWorkingDirectory(newCWD)
	}
	if h.settings != nil {
		_ = h.settings.Reload(newCWD)
	}
	if h.plugins != nil {
		_ = h.plugins.Load(context.Background(), newCWD)
	}
	if h.personas != nil {
		h.personas.Reload()
	}
	h.applyPersonaSkills()
	h.applyPersonaAgents()
	h.syncSettingsToHookEngine()
	if h.hooks != nil {
		h.hooks.SetCwd(newCWD)
		h.hooks.ExecuteAsync(hook.CwdChanged, hook.HookInput{OldCwd: oldCWD, NewCwd: newCWD})
	}
	if h.view.Welcome != nil {
		h.view.Welcome.SetCWD(newCWD)
	}
	h.refreshMemoryContext(newCWD, "cwd_changed")
	if h.reminders != nil {
		h.reminders.RequeueProvider(reminder.ProviderEnvironment)
		h.reminders.RequeueProvider(reminder.ProviderMemoryProject)
	}
	h.noteUntrustedWorkspace(newCWD)
	h.agentReloadPending = true
	h.reconfigureAgentTool()
	if h.showGitBar {
		h.pollGitBarAsync()
	}
}

func (h *Host) noteUntrustedWorkspace(cwd string) {
	findings := trust.ReviewAndTrustIfClean(cwd)
	if len(findings) == 0 {
		return
	}
	h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("%s is not trusted, so its configuration is off:\n- %s\nRun /trust to turn it on.",
		setting.TrustKey(cwd), strings.Join(findings, "\n- ")))
}

func (h *Host) syncMCPTools() {
	if h.mcp == nil {
		return
	}
	if h.runtime != nil {
		if tools := h.runtime.Tools(); tools != nil {
			mcp.ReconcileTools(tools, mcp.AsCoreTools(h.mcp.ToolSchemas(), h.mcp), h.effectiveDisabledTools())
		}
	}
	h.reconfigureAgentTool()
}

func (h *Host) wireMCPToolsChanged() {
	if h.mcp == nil {
		return
	}
	h.mcp.SetOnToolsChanged(func() {
		if h.engine == nil {
			return
		}
		h.engine.Update(func() {
			h.syncMCPTools()
		})
	})
}

func (h *Host) autoConnectMCP() {
	if h.mcp == nil {
		return
	}
	if h.mcpConnectCancel != nil {
		h.mcpConnectCancel()
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	h.mcpConnectCancel = cancel
	for _, srv := range h.mcp.List() {
		name := srv.Config.Name
		if h.mcp.IsDisabled(name) {
			continue
		}
		h.mcp.SetConnecting(name, true)
		serverSet := h.mcp
		go func(serverName string) {
			ctx, timeoutCancel := context.WithTimeout(baseCtx, 20*time.Second)
			defer timeoutCancel()
			if err := serverSet.Connect(ctx, serverName); err != nil {
				log.Logger().Debug("mcp auto-connect failed", zap.String("server", serverName), zap.Error(err))
				return
			}
			if h.engine != nil {
				h.engine.Update(func() {
					h.syncMCPTools()
				})
			}
		}(name)
	}
}
