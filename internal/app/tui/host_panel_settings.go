package tui

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
)

type settingItemSpec struct {
	id, label, desc string
	value           func() string
	step            func(dir int)
}

type settingTabSpec struct {
	title string
	items []settingItemSpec
}

func valSetting(id, label, desc string, value func() string, step func(int)) settingItemSpec {
	return settingItemSpec{id: id, label: label, desc: desc, value: value, step: step}
}

func boolSetting(id, label, desc string, get func() bool, toggle func()) settingItemSpec {
	var step func(int)
	if toggle != nil {
		step = func(int) { toggle() }
	}
	return settingItemSpec{id: id, label: label, desc: desc, value: func() string { return onOffLabel(get()) }, step: step}
}

func (h *Host) openSpecSettingsPanel(glyph, title, tagline string, tabs []settingTabSpec, after func(), widthPct, maxW int) {
	byID := make(map[string]func(int))
	for _, t := range tabs {
		for _, it := range t.items {
			if it.step != nil {
				byID[it.id] = it.step
			}
		}
	}
	renderTabs := func() []overlay.SettingsTab {
		out := make([]overlay.SettingsTab, len(tabs))
		for i, t := range tabs {
			items := make([]overlay.SettingItem, len(t.items))
			for j, it := range t.items {
				items[j] = overlay.SettingItem{ID: it.id, Label: it.label, Value: it.value(), Description: it.desc}
			}
			out[i] = overlay.SettingsTab{Title: t.title, Items: items}
		}
		return out
	}

	var panel *overlay.Settings
	panel = overlay.NewSettings(glyph, title, tagline, renderTabs(), func(id string, dir int) {
		if fn := byID[id]; fn != nil {
			fn(dir)
		}
		if after != nil {
			after()
		}
		panel.UpdateTabs(renderTabs())
		h.engine.RequestRender()
	}, h.dismissOverlay)

	h.showCardOverlay(panel, widthPct, maxW)
}

func onOffLabel(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func stepChoice[T comparable](cur T, choices []T, step int) T {
	if len(choices) == 0 {
		return cur
	}
	idx := max(0, slices.Index(choices, cur))
	if step < 0 {
		return choices[(idx-1+len(choices))%len(choices)]
	}
	return choices[(idx+1)%len(choices)]
}

func stepIntChoice(cur int, choices []int, step int) int {
	if len(choices) == 0 {
		return cur
	}
	idx := 0
	for i, v := range choices {
		if v == cur {
			idx = i
			break
		}
		if v < cur {
			idx = i
		}
	}
	if step < 0 {
		return choices[(idx-1+len(choices))%len(choices)]
	}
	return choices[(idx+1)%len(choices)]
}

// ── /settings ───────────────────────────────────────────────────────────────

func (h *Host) openSettingsPanel() {
	updateCompaction := func(mutate func(*core.CompactionPolicy)) {
		if h.settings == nil {
			return
		}
		policy := h.settings.Compaction().Clone()
		mutate(&policy)
		_ = setting.SaveCompaction(policy)
		_ = h.settings.Reload(h.cwd)
	}
	compaction := func() core.CompactionPolicy {
		if h.settings == nil {
			return core.CompactionPolicy{}
		}
		return h.settings.Compaction()
	}

	tabs := []settingTabSpec{
		{
			title: "Appearance",
			items: []settingItemSpec{
				valSetting("theme", "Theme", "Color palette (persisted to user settings).",
					func() string { return h.engine.Theme().Name },
					func(int) { h.toggleTheme() }),
				valSetting("thinking", "Thinking display", "Show full reasoning body, collapsed timer, or hide reasoning.",
					func() string {
						switch h.thinking {
						case chat.ThinkingCollapsed:
							return "collapsed"
						case chat.ThinkingHidden:
							return "hidden"
						default:
							return "full"
						}
					},
					func(int) {
						h.CycleThinkingDisplay()
						switch h.thinking {
						case chat.ThinkingExpanded:
							_ = setting.SaveThinkingDisplay(setting.ThinkingDisplayFull)
						case chat.ThinkingHidden:
							_ = setting.SaveThinkingDisplay(setting.ThinkingDisplayHidden)
						default:
							_ = setting.SaveThinkingDisplay(setting.ThinkingDisplayCollapsed)
						}
					}),
				boolSetting("context_bar", "Context usage bar", "Show the [██████░░░░] % visual bar in the status line.",
					func() bool { return h.showBar },
					func() {
						h.showBar = !h.showBar
						_ = setting.SaveContextBar(h.showBar)
						h.refreshStatus()
					}),
				boolSetting("git_bar", "Git status bar", "Show repository branch and dirty counts below the status line.",
					func() bool { return h.showGitBar },
					func() {
						h.showGitBar = !h.showGitBar
						h.layout.showGitBar = h.showGitBar
						_ = setting.SaveGitBar(h.showGitBar)
						if h.showGitBar {
							h.pollGitBarAsync()
						}
					}),
				valSetting("bash_preview", "Bash preview lines", "Number of tail output lines shown for collapsed Bash calls.",
					func() string { return strconv.Itoa(h.bashPreviewLines) },
					func(dir int) {
						h.bashPreviewLines = stepIntChoice(h.bashPreviewLines, []int{2, 4, 8, 12}, dir)
						_ = setting.SaveBashPreviewLines(h.bashPreviewLines)
					}),
				valSetting("agent_preview", "Agent preview lines", "Number of preview lines shown for subagent activity.",
					func() string { return strconv.Itoa(h.agentPreviewLines) },
					func(dir int) {
						h.agentPreviewLines = stepIntChoice(h.agentPreviewLines, []int{2, 4, 8, 12}, dir)
						_ = setting.SaveAgentPreviewLines(h.agentPreviewLines)
					}),
				valSetting("tui_mode", "Screen mode", "Switch live between Fullscreen (alternate screen) and Inline.",
					func() string {
						if h.engine.Mode() == tui.ModeInline {
							return "inline"
						}
						return "fullscreen"
					},
					func(int) { h.ToggleTUIMode() }),
			},
		},
		{
			title: "Permissions",
			items: []settingItemSpec{
				valSetting("op_mode", "Operation mode", "Cycle default, auto-accept, autopilot, or bypass (YOLO).",
					func() string { return h.mode.PersistenceName() },
					func(int) { h.CycleOperationMode() }),
				boolSetting("allow_bypass", "Allow YOLO mode", "Permit cycling into unrestricted bypass-permissions mode.",
					func() bool { return h.settings != nil && h.settings.AllowBypass() },
					func() {
						if h.settings != nil {
							_ = setting.SaveAllowBypass(!h.settings.AllowBypass())
							_ = h.settings.Reload(h.cwd)
						}
					}),
			},
		},
		{
			title: "General",
			items: []settingItemSpec{
				boolSetting("auto_update", "Auto update", "Install new San releases in the background for next launch.",
					func() bool { return h.settings == nil || h.settings.AutoUpdate() },
					func() {
						if h.settings != nil {
							_ = setting.SaveAutoUpdate(!h.settings.AutoUpdate())
							_ = h.settings.Reload(h.cwd)
						}
					}),
			},
		},
		{
			title: "Compaction",
			items: []settingItemSpec{
				boolSetting("compact_auto", "Auto compaction", "Automatically summarize older turns before hitting the context limit.",
					func() bool { return !compaction().DisableAuto },
					func() { updateCompaction(func(p *core.CompactionPolicy) { p.DisableAuto = !p.DisableAuto }) }),
				valSetting("compact_pct", "Window usage", "Compact when context reaches this percentage of the model window.",
					func() string {
						if pct := compaction().WithDefaults().Percent; pct > 0 {
							return fmt.Sprintf("%d%%", pct)
						}
						return "off"
					},
					func(dir int) {
						updateCompaction(func(p *core.CompactionPolicy) {
							p.Percent = stepIntChoice(p.WithDefaults().Percent, []int{60, 70, 80, 90, 95}, dir)
						})
					}),
				valSetting("compact_tokens", "Token limit", "Optional hard token ceiling (in thousands) that also triggers compaction.",
					func() string {
						if tok := compaction().WithDefaults().TokensK; tok > 0 {
							return fmt.Sprintf("%dk", tok)
						}
						return "off"
					},
					func(dir int) {
						updateCompaction(func(p *core.CompactionPolicy) {
							p.TokensK = stepIntChoice(p.TokensK, []int{0, 64, 100, 150, 200, 300}, dir)
						})
					}),
				valSetting("compact_prompt", "Prompt", "Summary prompt used for auto and manual /compact.",
					func() string {
						if p := compaction().Prompt; p != "" {
							return p
						}
						return "Default"
					},
					func(dir int) {
						updateCompaction(func(p *core.CompactionPolicy) {
							names := []string{""}
							for name := range p.Prompts {
								names = append(names, name)
							}
							sort.Strings(names[1:])
							if len(names) > 1 {
								p.Prompt = stepChoice(p.Prompt, names, dir)
							}
						})
					}),
			},
		},
	}

	h.openSpecSettingsPanel("⚙", "Settings", "configure San", tabs, nil, 78, 80)
}

// ── /reflect ────────────────────────────────────────────────────────────────

func (h *Host) openReflectPanel() {
	if h.settings == nil {
		h.addNotice(chat.NoticeWarning, "Settings unavailable.")
		return
	}
	toggleSkill := func(mutate func(*setting.AutoSkillSettings)) {
		cfg := h.settings.AutoSkill()
		mutate(&cfg)
		_ = setting.UpdateAutoSkillAt(cfg, setting.ScopeUser)
	}
	updateRecap := func(mutate func(*setting.RecapSettings)) {
		cfg := h.settings.Recap()
		mutate(&cfg)
		_ = setting.SaveRecapSettings(h.cwd, setting.ScopeUser, cfg)
	}

	tabs := []settingTabSpec{
		{
			title: "Auto Memory",
			items: []settingItemSpec{
				boolSetting("auto_memory", "Auto Memory", "Enable repository memory recall and note updates.",
					h.settings.AutoMemory,
					func() { _ = setting.SaveAutoMemory(h.cwd, !h.settings.AutoMemory(), setting.ScopeUser) }),
				boolSetting("mem_update", "Auto-update notes", "Extract durable facts into memory notes after turns.",
					h.settings.MemoryUpdate,
					func() { _ = setting.SaveMemoryUpdate(h.cwd, setting.ScopeUser, !h.settings.MemoryUpdate()) }),
				valSetting("mem_recall", "Recall mode", "fast (non-blocking), wait (block up to timeout), or off.",
					func() string { return string(h.settings.MemoryRecall().Mode) },
					func(dir int) {
						next := stepChoice(h.settings.MemoryRecall().Mode, []setting.MemoryRecallMode{
							setting.MemoryRecallFast, setting.MemoryRecallWait, setting.MemoryRecallOff,
						}, dir)
						_ = setting.SaveMemoryRecallMode(h.cwd, setting.ScopeUser, next)
					}),
			},
		},
		{
			title: "Auto Skill",
			items: []settingItemSpec{
				boolSetting("skill_create", "Allow create", "Let Auto Skill create new reusable skills from tool work.",
					func() bool { return h.settings.AutoSkill().Skills.AllowCreate() },
					func() { toggleSkill(func(c *setting.AutoSkillSettings) { c.Skills.DenyCreate = !c.Skills.DenyCreate }) }),
				boolSetting("skill_update", "Allow update", "Let Auto Skill refine existing agent-created skills.",
					func() bool { return h.settings.AutoSkill().Skills.AllowUpdate() },
					func() { toggleSkill(func(c *setting.AutoSkillSettings) { c.Skills.DenyUpdate = !c.Skills.DenyUpdate }) }),
				boolSetting("skill_delete", "Allow delete", "Let Auto Skill remove obsolete agent-created skills.",
					func() bool { return h.settings.AutoSkill().Skills.AllowDelete() },
					func() { toggleSkill(func(c *setting.AutoSkillSettings) { c.Skills.DenyDelete = !c.Skills.DenyDelete }) }),
			},
		},
		{
			title: "Recap",
			items: []settingItemSpec{
				valSetting("recap_away", "Auto recap after away", "Write a return recap after being away (off / 5m / 15m / 30m).",
					func() string {
						cfg := h.settings.Recap()
						if cfg.AfterMinutes < 0 {
							return "off"
						}
						return fmt.Sprintf("%dm", int(cfg.AwayTime().Minutes()))
					},
					func(dir int) {
						updateRecap(func(c *setting.RecapSettings) {
							c.AfterMinutes = stepIntChoice(c.AfterMinutes, []int{-1, 5, 15, 30}, dir)
						})
					}),
				valSetting("recap_turns", "Recap turn depth", "Minimum turns before an automatic recap is offered.",
					func() string {
						if t := h.settings.Recap().Turns; t > 0 {
							return strconv.Itoa(t)
						}
						return "default"
					},
					func(dir int) {
						updateRecap(func(c *setting.RecapSettings) {
							c.Turns = stepIntChoice(c.Turns, []int{0, 3, 5, 10}, dir)
						})
					}),
			},
		},
	}

	h.openSpecSettingsPanel("✦", "Reflection", "memory, skills & recap", tabs, func() {
		_ = h.settings.Reload(h.cwd)
	}, 78, 80)
}

// ── /autopilot ──────────────────────────────────────────────────────────────

func (h *Host) openAutopilotPanel() {
	tabs := []settingTabSpec{
		{
			title: "Steers",
			items: []settingItemSpec{
				boolSetting("steer_perm", "Approve permissions", "Auto-approve gray-zone tool calls while in Autopilot mode.",
					func() bool { return h.autoPilot.Steers.PermissionOn() },
					func() { v := !h.autoPilot.Steers.PermissionOn(); h.autoPilot.Steers.Permission = &v }),
				boolSetting("steer_question", "Answer questions", "Let the copilot answer AskUserQuestion prompts on your behalf.",
					func() bool { return h.autoPilot.Steers.Question },
					func() { h.autoPilot.Steers.Question = !h.autoPilot.Steers.Question }),
				boolSetting("steer_bash", "Answer Bash prompts", "Respond to interactive terminal prompts in running commands.",
					func() bool { return h.autoPilot.Steers.BashPrompt },
					func() { h.autoPilot.Steers.BashPrompt = !h.autoPilot.Steers.BashPrompt }),
				boolSetting("steer_turnend", "Auto-continue turns", "Continue driving after a turn finishes until the mission is met.",
					func() bool { return h.autoPilot.Steers.TurnEnd },
					func() { h.autoPilot.Steers.TurnEnd = !h.autoPilot.Steers.TurnEnd }),
				boolSetting("steer_suggest", "Input suggestions", "Propose the next prompt in the input line.",
					func() bool { return h.autoPilot.Steers.SuggestOn() },
					func() { v := !h.autoPilot.Steers.SuggestOn(); h.autoPilot.Steers.Suggest = &v }),
			},
		},
		{
			title: "Session",
			items: []settingItemSpec{
				valSetting("max_cont", "Max continuations", "Cap on automatic TurnEnd continuations before yielding to you.",
					func() string {
						if h.autoPilot.ContinuationsUnlimited() {
							return "unlimited"
						}
						return strconv.Itoa(h.autoPilot.ResolvedMaxContinuations())
					},
					func(dir int) {
						cur := h.autoPilot.ResolvedMaxContinuations()
						if h.autoPilot.ContinuationsUnlimited() {
							cur = -1
						}
						h.autoPilot.MaxContinuations = stepIntChoice(cur, []int{-1, 3, 10, 25}, dir)
					}),
				boolSetting("ap_engage", "Autopilot mode", "Toggle Autopilot operation mode immediately.",
					func() bool { return h.mode == setting.ModeAutoPilot },
					func() {
						if h.mode == setting.ModeAutoPilot {
							h.mode = setting.ModeNormal
						} else {
							h.mode = setting.ModeAutoPilot
						}
						if h.sessionPerms != nil {
							h.sessionPerms.SetMode(h.mode)
						}
						h.refreshStatus()
					}),
				valSetting("ap_mission", "Current mission", "Press Enter to clear the active mission (use /goal <text> to set).",
					func() string {
						if m := strings.TrimSpace(h.autoPilot.Mission); m != "" {
							return m
						}
						return "(none — use /goal <text>)"
					},
					func(int) {
						h.autoPilot.Mission = ""
						h.autoPilot.MissionState = ""
					}),
				valSetting("ap_model", "Judge model", "Model used for copilot steer decisions (configured in settings.json).",
					func() string {
						if h.autoPilot.Model != "" {
							return h.autoPilot.Model
						}
						return "session model"
					}, nil),
			},
		},
	}

	h.openSpecSettingsPanel("✦", "Autopilot", "configure copilot steers & mission", tabs, func() {
		_ = setting.UpdateAutoPilotAt(h.autoPilot, setting.ScopeUser)
		if h.settings != nil {
			_ = h.settings.Reload(h.cwd)
		}
	}, 80, 82)
}
