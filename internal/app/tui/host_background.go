package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/ext"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/autopilot"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/git"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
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
	return snap.AssistantMessageCount()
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
	if c := resolved.Client(h.store, 0); c != nil {
		c.SetDisableImages(!h.imagesAllowed())
		msgs = c.RequestMessages(msgs)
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
	if !h.imagesAllowed() != h.agentDisableImages {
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
	return !h.effectiveDisabledTools()[tool.ToolSubagent] && h.modelRouter().SubagentAutoModelSelectionEnabled()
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

func normalizeWorkspaceCWD(base, raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	path := raw
	if !filepath.IsAbs(path) {
		if base != "" {
			path = filepath.Join(base, path)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", false
		}
		path = abs
	} else {
		path = filepath.Clean(path)
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return path, true
}

func (h *Host) persistExecutionCWD(cwd string) {
	if h.session == nil || cwd == "" {
		return
	}
	if !filepath.IsAbs(cwd) {
		if h.cwd != "" {
			cwd = filepath.Join(h.cwd, cwd)
		}
		abs, err := filepath.Abs(cwd)
		if err != nil {
			return
		}
		cwd = abs
	} else {
		cwd = filepath.Clean(cwd)
	}
	snap := h.session.Snapshot()
	if saved := snap.ExecutionCWD(); saved != "" && session.ValidateResumeDirectory(saved, cwd) == nil {
		return
	}
	if err := session.NewRecorder(h.session, "").RecordState(context.Background(), session.SessionUpdatePayload{
		State: &session.StatePatch{
			ExecutionCWD: session.SetField(cwd),
		},
	}); err != nil && !errors.Is(err, session.ErrClosed) {
		log.Logger().Warn("persist execution cwd", zap.String("cwd", cwd), zap.Error(err))
	}
}

func (h *Host) syncCWDWithSessionBranch() string {
	if h.session == nil || !h.activeProfile().ValidateResumeCWD {
		return ""
	}
	snap := h.session.Snapshot()
	targetCWD := snap.ExecutionCWD()
	if targetCWD == "" || session.ValidateResumeDirectory(targetCWD, h.cwd) == nil {
		return ""
	}
	if h.applyWorkspaceCwdChange(targetCWD) {
		return h.cwd
	}
	h.persistExecutionCWD(h.cwd)
	return ""
}

func (h *Host) reloadWorkspaceOnCwdChange(newCWD string) {
	if h.applyWorkspaceCwdChange(newCWD) {
		h.noteUntrustedWorkspace(h.cwd)
	}
}

func (h *Host) applyWorkspaceCwdChange(newCWD string) bool {
	oldCWD := h.cwd
	normalized, ok := normalizeWorkspaceCWD(oldCWD, newCWD)
	if !ok {
		return false
	}
	if oldCWD != "" && session.ValidateResumeDirectory(oldCWD, normalized) == nil {
		return false
	}
	h.cwd = normalized
	h.persistExecutionCWD(normalized)
	h.loadInputHistory(normalized)
	h.isGit = setting.IsGitRepo(normalized)
	h.refreshAutopilotSnapshot()
	if h.sessionPerms != nil {
		h.sessionPerms.AddWorkingDirectory(normalized)
	}
	if h.settings != nil {
		_ = h.settings.Reload(normalized)
	}
	h.syncVoiceCapability()
	if h.plugins != nil {
		_ = h.plugins.Load(context.Background(), normalized)
	}
	if h.personas != nil {
		h.personas.Reload()
	}
	h.applyPersonaSkills()
	h.applyPersonaAgents()
	h.syncSettingsToHookEngine()
	if h.hooks != nil {
		h.hooks.SetCwd(normalized)
		h.hooks.ExecuteAsync(hook.CwdChanged, hook.HookInput{OldCwd: oldCWD, NewCwd: normalized})
	}
	if h.view.Welcome != nil {
		h.view.Welcome.SetCWD(normalized)
	}
	h.refreshMemoryContext(normalized, "cwd_changed")
	if h.reminders != nil {
		h.reminders.RequeueProvider(reminder.ProviderEnvironment)
		h.reminders.RequeueProvider(reminder.ProviderMemoryProject)
	}
	h.agentReloadPending = true
	h.reconfigureAgentTool()
	h.gitStatus = git.GitStatus{}
	if h.shouldPollGit() {
		h.pollGitBarAsync()
	}
	return true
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
	skillsChanged := ext.SyncMCPSkills(h.mcp, h.skills)
	if skillsChanged && h.reminders != nil {
		h.reminders.RequeueProvider(reminder.ProviderSkillsDirectory)
	}
	if h.runtime != nil {
		if tools := h.runtime.Tools(); tools != nil {
			disabled := h.effectiveDisabledTools()
			if disabled[tool.ToolToolCall] {
				liveMCP := make(map[string]bool)
				for _, sc := range h.mcp.ToolSchemas() {
					liveMCP[sc.Name] = true
				}
				mcp.ReconcileTools(tools, h.mcpDirectTools(), disabled, func(name string) bool {
					return liveMCP[name]
				})
			} else {
				mcp.ReconcileTools(tools, h.mcpDirectTools(), disabled)
			}
			// If MCP skills made Skill invocable after a runtime started with 0
			// skills (and Skill isn't explicitly disabled), rebuild on next turn.
			if skillsChanged && h.skills != nil && h.skills.HasModelInvocable() && !h.disabledTools[tool.ToolSkill] {
				hasSkillTool := false
				for _, sc := range tools.Schemas() {
					if sc.Name == tool.ToolSkill {
						hasSkillTool = true
						break
					}
				}
				if !hasSkillTool {
					h.agentReloadPending = true
				}
			}
		}
	}
	if h.reminders != nil {
		h.reminders.RequeueProvider(reminder.ProviderDeferredTools)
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
