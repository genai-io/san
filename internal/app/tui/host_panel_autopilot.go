package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
)

const autopilotMissionRefinePrompt = `You are helping the user craft the mission for an autonomous coding session — the single directive the autopilot copilot will steer toward.

The draft arrives as a JSON payload with a "draft" field; rewrite only that value into a clearer, more complete, self-contained directive: keep their intent and every specific they included, tighten and structure it, and add nothing they did not ask for. If it is already clear, return it largely unchanged.

Return ONLY the mission text — no preamble, no JSON, no quotes, no commentary. Write it as a direct instruction to the agent: concrete, actionable, a few sentences at most.`

func (h *Host) openAutopilotPanel() {
	var panel *overlay.Autopilot
	panel = overlay.NewAutopilot(h.autoPilot, overlay.AutopilotCallbacks{
		Driving:       h.mode == setting.ModeAutoPilot,
		ModelSource:   h.autopilotModelRefs,
		EffortSource:  h.autopilotModelEfforts,
		RefineMission: h.refineAutopilotMission,
		OnSave: func(cfg setting.AutoPilotSettings) {
			h.applyAutopilotConfig(cfg)
		},
		OnClose: func() {
			if h.activeAutopilot == panel {
				h.activeAutopilot = nil
			}
			h.dismissOverlay()
		},
	})
	h.showWideCard(panel)
	h.activeAutopilot = panel
}

func (h *Host) applyAutopilotConfig(cfg setting.AutoPilotSettings) {
	live := h.autoPilot
	next := cfg.Clone()
	next.MissionState = live.MissionState
	if strings.TrimSpace(next.Mission) != strings.TrimSpace(live.Mission) {
		next.MissionState = ""
		h.autopilotContinuations = 0
		h.beforeGoal = nil
	}
	h.autoPilot = next
	h.rebuildAutopilotJudge()
	_ = setting.UpdateAutoPilotAt(autopilotWithoutSessionFields(next), setting.ScopeUser)
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	h.refreshStatus()
}

func autopilotWithoutSessionFields(cfg setting.AutoPilotSettings) setting.AutoPilotSettings {
	shared := cfg.Clone()
	shared.Mission = ""
	shared.MissionState = ""
	shared.SystemPrompt = ""
	return shared
}

func (h *Host) autopilotModelRefs() []string {
	if h.store == nil {
		return nil
	}
	cached := h.store.CachedModelsByProvider()
	var refs []string
	for vendor, conn := range h.store.Connections() {
		for _, mdl := range cached[vendor+":"+string(conn.AuthMethod)] {
			refs = append(refs, vendor+"/"+mdl.ID)
		}
	}
	slices.Sort(refs)
	return refs
}

func (h *Host) autopilotModelEfforts(ref string) []string {
	vendor, modelID, ok := llm.ParseVendorModel(ref)
	if !ok || h.store == nil {
		return nil
	}
	auth := h.store.ConnectionAuthMethod(vendor)
	info := &llm.CurrentModelInfo{Provider: vendor, AuthMethod: auth, ModelID: modelID}
	prov := h.provider
	if p, err := llm.GetProvider(context.Background(), vendor, auth); err == nil && p != nil {
		prov = p
	}
	return llm.ThinkingEffortsForModel(prov, h.store, info)
}

func (h *Host) refineAutopilotMission(ctx context.Context, modelRef, draft string, deliver func(refined string, err error)) {
	provider := h.provider
	modelID := ""
	if h.currentModel != nil {
		modelID = h.currentModel.ModelID
	}
	if vendor, id, ok := llm.ParseVendorModel(modelRef); ok && h.store != nil {
		auth := h.store.ConnectionAuthMethod(vendor)
		if p, err := llm.GetProvider(context.Background(), vendor, auth); err == nil && p != nil {
			provider = p
			modelID = id
		}
	}
	owner := h.session
	payload, _ := json.Marshal(struct {
		Draft string `json:"draft"`
	}{Draft: draft})

	sessionCtx := h.sessionBackgroundContext()
	go func() {
		reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		stopSessionCancel := context.AfterFunc(sessionCtx, cancel)
		defer stopSessionCancel()
		if provider == nil || modelID == "" {
			h.engine.Update(func() {
				deliver("", fmt.Errorf("no model connected"))
				h.engine.RequestRender()
			})
			return
		}
		var rec *session.Completion
		if owner != nil {
			rec = owner.Completion(session.PurposeAutopilot)
		}
		resp, err := aside.Complete(reqCtx, provider, llm.CompletionOptions{
			Model:        modelID,
			SystemPrompt: autopilotMissionRefinePrompt,
			Messages:     []core.Message{core.UserMessage("Mission draft payload (JSON; rewrite only the draft value):\n"+string(payload), nil)},
			MaxTokens:    600,
		}, rec)
		if err != nil {
			if rec != nil {
				_ = rec.Close()
			}
			h.engine.Update(func() {
				deliver("", err)
				h.engine.RequestRender()
			})
			return
		}
		if rec != nil {
			_ = rec.Finish(context.Background())
		}
		refined := strings.TrimSpace(resp.Content.Text())
		h.engine.Update(func() {
			deliver(refined, nil)
			h.engine.RequestRender()
		})
	}()
}
