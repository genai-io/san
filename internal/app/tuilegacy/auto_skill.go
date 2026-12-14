// Wires Auto Skill to the current conversation session.
package tuilegacy

import (
	"context"
	"strings"

	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/log"
	reflectskill "github.com/genai-io/san/internal/reflect/skill"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
)

// learnedStoreContext supplies the live workspace to Reflection. It is
// accessed only on the Update loop, including on workspace reload.
type learnedStoreContext struct {
	cwd      string
	settings *setting.Settings
}

func newLearnedStoreContext(cwd string, settings *setting.Settings) *learnedStoreContext {
	return &learnedStoreContext{cwd: cwd, settings: settings}
}

func (c *learnedStoreContext) Snapshot() (string, *setting.Settings) {
	return c.cwd, c.settings
}

func (c *learnedStoreContext) Update(cwd string, settings *setting.Settings) {
	c.cwd = cwd
	c.settings = settings
}

// resolveAutoSkillConfig gates the Auto Skill reviewer.
func (m *model) resolveAutoSkillConfig() (reflectskill.Config, error) {
	if m.features.Setting == nil || setting.AutoSkillDisabledByEnv() || !m.features.Setting.SkillUpdate() {
		return reflectskill.Config{}, nil
	}
	return reflectskill.ResolveSettings(m.features.Setting.AutoSkill())
}

// wireAutoSkill binds the reviewer to the current session, model and strategy.
func (m *model) wireAutoSkill(params runtime.BuildParams) {
	m.teardownAutoSkill()
	m.recordAutoSkillWiring()
	cfg, err := m.resolveAutoSkillConfig()
	if err != nil {
		log.Logger().Warn("Auto Skill config rejected", zap.Error(err))
		return
	}
	if !cfg.Enabled() {
		return
	}

	reviewCtx, cancelReview := context.WithCancel(context.Background())
	owner, notices := m.features.Session, m.mainNotices
	runtime, cwd := m.features.Agent, m.env.CWD
	provider, modelID, effort := params.Provider, params.ModelID, params.ThinkingEffort
	settings, config := m.features.Setting, m.features.Setting.AutoSkill()
	authorizeWrite := func() bool {
		return reviewCtx.Err() == nil && runtime.Active() && !setting.AutoSkillDisabledByEnv() &&
			settings.SkillUpdate() && settings.AutoSkill() == config
	}
	review := func(permissions reflectskill.SkillPermissions, snapshot []core.Message) {
		if !authorizeWrite() {
			return
		}
		// Restrict the reviewer to the actions allowed for this turn.
		notice, err := (reflectskill.SideReview{
			Provider: provider, Model: modelID, Effort: effort,
			Recording: owner, Skills: reflectskill.NewEditor(cwd, permissions), Strategy: cfg.Strategy, AuthorizeWrite: authorizeWrite,
		}).Run(reviewCtx, snapshot)
		if reviewCtx.Err() != nil {
			return
		}
		if err != nil {
			log.Logger().Warn("Auto Skill review failed", zap.Error(err))
			return
		}
		queueAutoSkillNotice(reviewCtx, notices, owner, notice)
	}

	m.features.AutoSkill.session = &autoSkillSession{
		reviewer: reflectskill.NewSessionReviewer(reviewCtx, cfg, review),
		cancel:   cancelReview,
	}
}

// queueAutoSkillNotice stages a display-only notice without accessing the live
// model. The Update loop rechecks cancellation in case teardown happens after
// enqueue, and normal notice delivery checks the original session owner.
func queueAutoSkillNotice(ctx context.Context, notices chan<- mainNotice, owner *session.Session, notice string) {
	if notice == "" || owner == nil || ctx.Err() != nil {
		return
	}
	select {
	case notices <- mainNotice{Destination: owner, Display: notice, recorded: true, cancelled: ctx.Done()}:
	case <-ctx.Done():
	}
}

// notifyAutoSkillOverride reports actions whose effective permissions differ
// from the settings just saved in the Auto Skill tab.
func (m *model) notifyAutoSkillOverride(msg input.ConfigSavedMsg) {
	live := m.features.Setting.AutoSkill().Skills
	var actions []string
	if msg.Scope == setting.ScopeUser && msg.SavedAutoSkill.Skills.Active() != m.features.Setting.SkillUpdate() {
		actions = append(actions, "Auto Skill")
	}
	if msg.SavedAutoSkill.Skills.AllowCreate() != live.AllowCreate() {
		actions = append(actions, "Skill create")
	}
	if msg.SavedAutoSkill.Skills.AllowUpdate() != live.AllowUpdate() {
		actions = append(actions, "Skill update")
	}
	if msg.SavedAutoSkill.Skills.AllowDelete() != live.AllowDelete() {
		actions = append(actions, "Skill delete")
	}
	if len(actions) == 0 {
		return
	}
	other := "project"
	if msg.Scope == setting.ScopeProject {
		other = "user"
	}
	m.conv.AddNotice("Note: " + strings.Join(actions, " and ") +
		" setting is overridden by " + other + "-level settings")
}

// newLearnedSkillStore reads fresh inventory from the live workspace. These
// user-initiated operations aren't subject to the reviewer's permissions, but
// only agent-created skills are shown or editable.
func newLearnedSkillStore(source func() (string, *setting.Settings)) input.LearnedSkillStore {
	editor := func() *reflectskill.Editor {
		cwd, _ := source()
		return reflectskill.NewEditor(cwd, reflectskill.AllowAllSkillActions())
	}
	return input.LearnedSkillStore{
		List: func() []reflectskill.SkillInfo {
			var out []reflectskill.SkillInfo
			for _, s := range editor().Inventory() {
				if s.Editable() {
					out = append(out, s)
				}
			}
			return out
		},
		Read: func(name string) (string, error) {
			return editor().Read(name)
		},
		Delete: func(name string) error {
			_, err := editor().Delete(name)
			return err
		},
	}
}

func (m *model) recordAutoSkillWiring() {
	m.features.AutoSkill.wired = true
	if m.features.Setting == nil {
		m.features.AutoSkill.enabled = false
		m.features.AutoSkill.config = setting.AutoSkillSettings{}
		return
	}
	m.features.AutoSkill.enabled = !setting.AutoSkillDisabledByEnv() && m.features.Setting.SkillUpdate()
	m.features.AutoSkill.config = m.features.Setting.AutoSkill()
}

// syncAutoSkill rebinds the background reviewer when settings drifted externally
// (e.g. an edited settings.json or persona reload) without restarting the agent.
func (m *model) syncAutoSkill() {
	if m.features.Setting == nil || m.features.Session == nil {
		return
	}
	enabled := !setting.AutoSkillDisabledByEnv() && m.features.Setting.SkillUpdate()
	config := m.features.Setting.AutoSkill()
	state := m.features.AutoSkill
	if state.wired && state.enabled == enabled && state.config == config {
		return
	}
	if enabled && m.env.LLMProvider == nil {
		return
	}
	m.wireAutoSkill(runtime.BuildParams{
		Provider:       m.env.LLMProvider,
		ModelID:        m.env.GetModelID(),
		ThinkingEffort: m.env.EffectiveThinkingEffort(),
	})
}

func (m *model) teardownAutoSkill() {
	if active := m.features.AutoSkill.session; active != nil {
		active.cancel()
		m.features.AutoSkill.session = nil
	}
	m.features.AutoSkill.wired = false
}
