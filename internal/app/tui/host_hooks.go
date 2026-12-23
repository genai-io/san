package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/sdk-go/pkg/ai"
)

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
