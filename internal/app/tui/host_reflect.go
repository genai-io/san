package tui

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/reflect/memory"
	reflectskill "github.com/genai-io/san/internal/reflect/skill"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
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
	disableImages := !h.imagesAllowed()
	var detachedClient *llm.Client
	if !sameAsMain || disableImages {
		detachedClient = target.Client(h.store, 0)
		if detachedClient != nil {
			detachedClient.SetDisableImages(disableImages)
		}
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
			if (!sameAsMain || disableImages) && detachedClient != nil {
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
		h.appendDocumentNode(chat.NewMemoryUpdateAnnotation(notice))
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
