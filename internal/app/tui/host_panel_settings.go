package tui

import (
	"fmt"
	"slices"
	"sort"
	"strconv"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	reflectskill "github.com/genai-io/san/internal/reflect/skill"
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

func (h *Host) openSpecSettingsPanel(glyph, title, tagline string, tabs []settingTabSpec, after func()) {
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

	h.showStandardCard(panel)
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
				valSetting("theme", "Theme", "Dark or light color palette.",
					func() string { return h.engine.Theme().Name },
					func(int) { h.toggleTheme() }),
				valSetting("thinking", "Thinking", "Full, collapsed timer, or hidden.",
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
						if h.settings != nil {
							_ = h.settings.Reload(h.cwd)
						}
					}),
				boolSetting("context_bar", "Context bar", "Show a context meter in the status line.",
					func() bool { return h.showBar },
					func() {
						h.showBar = !h.showBar
						_ = setting.SaveContextBar(h.showBar)
						if h.settings != nil {
							_ = h.settings.Reload(h.cwd)
						}
						h.refreshStatus()
					}),
				boolSetting("git_bar", "Git bar", "Show branch and git status below the status line.",
					func() bool { return h.showGitBar },
					func() {
						h.showGitBar = !h.showGitBar
						h.layout.showGitBar = h.showGitBar
						_ = setting.SaveGitBar(h.showGitBar)
						if h.settings != nil {
							_ = h.settings.Reload(h.cwd)
						}
						if h.showGitBar {
							h.pollGitBarAsync()
						}
					}),
				valSetting("bash_preview", "Shell preview", "Output lines shown on collapsed shell commands.",
					func() string {
						if h.bashPreviewLines == 0 {
							return "off"
						}
						return fmt.Sprintf("%d lines", h.bashPreviewLines)
					},
					func(dir int) {
						h.bashPreviewLines = stepIntChoice(h.bashPreviewLines, []int{0, 2, 4, 8, 12}, dir)
						_ = setting.SaveBashPreviewLines(h.bashPreviewLines)
						if h.settings != nil {
							_ = h.settings.Reload(h.cwd)
						}
						for _, tc := range h.allTools {
							tc.SetPreviewLines(h.bashPreviewLines, h.agentPreviewLines)
						}
					}),
				valSetting("agent_preview", "Agent preview", "Activity lines shown on collapsed subagents.",
					func() string {
						if h.agentPreviewLines == 0 {
							return "off"
						}
						return fmt.Sprintf("%d lines", h.agentPreviewLines)
					},
					func(dir int) {
						h.agentPreviewLines = stepIntChoice(h.agentPreviewLines, []int{0, 2, 4, 8, 12}, dir)
						_ = setting.SaveAgentPreviewLines(h.agentPreviewLines)
						if h.settings != nil {
							_ = h.settings.Reload(h.cwd)
						}
						for _, tc := range h.allTools {
							tc.SetPreviewLines(h.bashPreviewLines, h.agentPreviewLines)
						}
					}),
			},
		},
		{
			title: "General",
			items: []settingItemSpec{
				boolSetting("allow_bypass", "Allow YOLO", "Allow bypassing permissions via Shift+Tab.",
					func() bool { return h.settings == nil || h.settings.AllowBypass() },
					func() {
						if h.settings != nil {
							next := !h.settings.AllowBypass()
							_ = setting.SaveAllowBypass(next)
							_ = h.settings.Reload(h.cwd)
							if !next && h.mode == setting.ModeBypassPermissions {
								h.mode = setting.ModeNormal
								if h.sessionPerms != nil {
									h.sessionPerms.SetMode(h.mode)
									h.sessionPerms.ResetPosture()
								}
								_ = setting.UpdateLastOperationMode(h.mode)
								h.refreshStatus()
							}
						}
					}),
				valSetting("tui_mode", "Screen mode", "Switch between fullscreen and inline layout.",
					func() string {
						if h.engine.Mode() == tui.ModeInline {
							return "inline"
						}
						return "fullscreen"
					},
					func(int) { h.ToggleTUIMode() }),
				boolSetting("auto_update", "Auto update", "Download updates in the background for next launch.",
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
				boolSetting("compact_auto", "Auto compact", "Summarize older turns before reaching the context limit.",
					func() bool { return !compaction().DisableAuto },
					func() { updateCompaction(func(p *core.CompactionPolicy) { p.DisableAuto = !p.DisableAuto }) }),
				valSetting("compact_pct", "Threshold", "Trigger compaction at this share of the context window.",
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
				valSetting("compact_tokens", "Token limit", "Hard token ceiling that also triggers compaction.",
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
				valSetting("compact_prompt", "Prompt", "Summary prompt for auto and manual /compact.",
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

	h.openSpecSettingsPanel("⚙", "Settings", "configure San", tabs, nil)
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
	// saveRecap writes only the changed field, so the other keeps inheriting.
	saveRecap := func(patch setting.RecapSettings) {
		if setting.SaveRecapSettings(h.cwd, setting.ScopeUser, patch) == nil {
			_ = h.settings.Reload(h.cwd)
		}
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
				valSetting("mem_preview_lines", "Preview lines", "Initial MEMORY.md preview line cap (0 inherits default 200).",
					func() string {
						ov := setting.MemoryPreviewAt(h.cwd, setting.ScopeUser)
						if ov.Lines == 0 {
							return fmt.Sprintf("default (%d)", h.settings.MemoryPreview().Lines)
						}
						return strconv.Itoa(ov.Lines)
					},
					func(dir int) {
						cur := setting.MemoryPreviewAt(h.cwd, setting.ScopeUser).Lines
						next := stepIntChoice(cur, []int{0, 100, 200, 500, 1000}, dir)
						_ = setting.SaveMemoryPreviewLines(h.cwd, setting.ScopeUser, next)
					}),
				valSetting("mem_preview_kb", "Preview KB", "Initial MEMORY.md preview byte cap in KB (0 inherits default 25).",
					func() string {
						ov := setting.MemoryPreviewAt(h.cwd, setting.ScopeUser)
						if ov.KB == 0 {
							return fmt.Sprintf("default (%d KB)", h.settings.MemoryPreview().KB)
						}
						return fmt.Sprintf("%d KB", ov.KB)
					},
					func(dir int) {
						cur := setting.MemoryPreviewAt(h.cwd, setting.ScopeUser).KB
						next := stepIntChoice(cur, []int{0, 10, 25, 64, 128}, dir)
						_ = setting.SaveMemoryPreviewKB(h.cwd, setting.ScopeUser, next)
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
				valSetting("skill_strategy", "Review strategy", "Toggle between built-in default and editable strategy override in settings.json.",
					func() string {
						if h.settings.AutoSkill().Strategy != "" {
							return "custom"
						}
						return "built-in"
					},
					func(int) {
						toggleSkill(func(c *setting.AutoSkillSettings) {
							if c.Strategy != "" {
								c.Strategy = ""
							} else {
								c.Strategy = reflectskill.DefaultStrategy()
							}
						})
					}),
			},
		},
		{
			title: "Recap",
			items: []settingItemSpec{
				valSetting("recap_away", "Time away", "Recap on return after this long unfocused (off / 5m / 15m / 30m). /recap always works.",
					func() string {
						cfg := h.settings.Recap()
						if cfg.AfterMinutes < 0 {
							return "off"
						}
						return fmt.Sprintf("%dm", cfg.AfterMinutes)
					},
					func(dir int) {
						next := stepIntChoice(h.settings.Recap().AfterMinutes, []int{-1, 5, 15, 30}, dir)
						saveRecap(setting.RecapSettings{AfterMinutes: next})
					}),
				valSetting("recap_turns", "Turns between recaps", "Completed turns since the last recap, or since the session started.",
					func() string { return strconv.Itoa(h.settings.Recap().Turns) },
					func(dir int) {
						next := stepIntChoice(h.settings.Recap().Turns, []int{1, 3, 5, 10}, dir)
						saveRecap(setting.RecapSettings{Turns: next})
					}),
			},
		},
	}

	h.openSpecSettingsPanel("✦", "Reflection", "memory, skills & recap", tabs, func() {
		_ = h.settings.Reload(h.cwd)
	})
}
