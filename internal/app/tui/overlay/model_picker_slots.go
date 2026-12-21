package overlay

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

type slotMeta struct {
	slot       setting.ModelSlot
	label      string
	pickerName string
	desc       string
	section    string
	indent     bool
	onlyIfSet  bool
}

var configurableModelSlots = []slotMeta{
	{slot: setting.SlotSubagent, label: "Subagents", desc: "Spawned subagents and workers — independent of Main.", section: "General"},
	{slot: setting.SlotCompaction, label: "Compaction", desc: "Conversation history summarization when context fills up.", section: "General"},
	{slot: setting.SlotBranchSummary, label: "Branch summary", desc: "Summaries generated for forked session branches.", section: "General"},
	{slot: setting.SlotBtw, label: "Btw", desc: "Quick /btw side questions.", section: "General"},
	{slot: setting.SlotSuggest, label: "Suggest", desc: "Next-prompt suggestions.", section: "General"},

	{slot: setting.SlotReflect, label: "Default", pickerName: "Reflect", desc: "Default model for Recall, Memory, Skill, and Recap.", section: "Reflect"},
	{slot: setting.SlotReflectRecall, label: "Recall", desc: "Memory recall lookup before turns.", section: "Reflect", indent: true},
	{slot: setting.SlotReflectMemory, label: "Memory", desc: "Auto-memory extraction after turns.", section: "Reflect", indent: true},
	{slot: setting.SlotReflectSkill, label: "Skill", desc: "Auto-skill extraction from repeated workflows.", section: "Reflect", indent: true},
	{slot: setting.SlotReflectRecap, label: "Recap", desc: "Session recap summary.", section: "Reflect", indent: true},

	{slot: setting.SlotAutopilot, label: "Default", pickerName: "Autopilot", desc: "Default model for Judge and Steer.", section: "Autopilot"},
	{slot: setting.SlotAutopilotJudge, label: "Judge", desc: "Gray-zone tool permission evaluation.", section: "Autopilot", indent: true},
	{slot: setting.SlotAutopilotSteer, label: "Steer", desc: "Autopilot turn continuation steering.", section: "Autopilot", indent: true},

	{slot: setting.SlotHook, label: "Hook", desc: "LLM-based prompt and agent hook evaluations.", section: "Extensions", onlyIfSet: true},
}

func (m slotMeta) displayName() string {
	if m.pickerName != "" {
		return m.pickerName
	}
	return m.label
}

type slotRowKind int

const (
	slotRowSection slotRowKind = iota
	slotRowSlot
)

type slotListRow struct {
	kind     slotRowKind
	title    string
	subtitle string
	meta     slotMeta
	cfg      setting.ModelConfig
}

func (r slotListRow) focusable() bool {
	return r.kind == slotRowSlot
}

type slotPickKind int

const (
	slotPickInheritParent slotPickKind = iota
	slotPickFollowMain
	slotPickAuto
	slotPickHeader
	slotPickModel
)

type slotPickRow struct {
	kind     slotPickKind
	title    string
	subtitle string
	choice   ModelChoice
	ref      string
	active   bool
}

func (r slotPickRow) focusable() bool {
	return r.kind != slotPickHeader
}

type slotPickerState struct {
	active   bool
	meta     slotMeta
	query    []rune
	rows     []slotPickRow
	selected int
	scroll   int
}

func slotDisplayLabel(slot setting.ModelSlot) string {
	for _, s := range configurableModelSlots {
		if s.slot == slot {
			return s.displayName()
		}
	}
	if slot == setting.SlotMain {
		return "Main"
	}
	return string(slot)
}

func (m *ModelPicker) switchToSlotsTab() {
	m.activeTab = modelTabSlots
	m.autoChipIdx = -1
	m.slotPicker = slotPickerState{}
	m.rebuildSlotRows()
	m.Changed()
}

func (m *ModelPicker) cycleTab(step int) {
	n := len(modelPickerTabs)
	next := (m.activeTab + step + n) % n
	m.switchToTab(next)
}

func (m *ModelPicker) switchToTab(idx int) {
	if idx == m.activeTab {
		if m.slotPicker.active {
			m.slotPicker = slotPickerState{}
			m.Changed()
		}
		return
	}
	m.slotPicker = slotPickerState{}
	switch idx {
	case modelTabAuto:
		m.switchToAutoTab("")
	case modelTabSlots:
		m.switchToSlotsTab()
	default:
		m.activeTab = modelTabModels
		m.autoChipIdx = -1
		m.Changed()
	}
}

func (m *ModelPicker) slotConfig(slot setting.ModelSlot) setting.ModelConfig {
	if m.autoCfg.Slots == nil {
		return setting.ModelConfig{}
	}
	return m.autoCfg.Slots[slot]
}

func (m *ModelPicker) setLocalSlotConfig(slot setting.ModelSlot, cfg setting.ModelConfig) {
	if m.autoCfg.Slots == nil {
		m.autoCfg.Slots = make(map[setting.ModelSlot]setting.ModelConfig)
	}
	if cfg.IsZero() {
		delete(m.autoCfg.Slots, slot)
	} else {
		m.autoCfg.Slots[slot] = cfg
	}
	if slot == setting.SlotSubagent {
		m.autoCfg.SubagentAuto = setting.IsAutoModel(cfg.Model)
	}
	if slot == setting.SlotMain {
		m.autoCfg.MainSlotAuto = setting.IsAutoModel(cfg.Model)
	}
}

func (m *ModelPicker) rebuildSlotRows() {
	var prevSlot setting.ModelSlot
	if m.slotSelected >= 0 && m.slotSelected < len(m.slotRows) && m.slotRows[m.slotSelected].kind == slotRowSlot {
		prevSlot = m.slotRows[m.slotSelected].meta.slot
	}

	m.slotRows = m.slotRows[:0]
	mainLabel := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.autoCfg.MainLabel), "◈"))
	if mainLabel == "" {
		if m.autoCfg.MainActive {
			mainLabel = "auto"
		} else {
			mainLabel = "session default"
		}
	}

	lastSection := ""
	for _, meta := range configurableModelSlots {
		cfg := m.slotConfig(meta.slot)
		if meta.onlyIfSet {
			if !cfg.IsZero() {
				if m.shownOptionalSlots == nil {
					m.shownOptionalSlots = make(map[setting.ModelSlot]bool)
				}
				m.shownOptionalSlots[meta.slot] = true
			} else if !m.shownOptionalSlots[meta.slot] {
				continue
			}
		}
		if meta.section != lastSection {
			sub := ""
			if lastSection == "" {
				sub = "Main: " + mainLabel
			}
			m.slotRows = append(m.slotRows, slotListRow{
				kind:     slotRowSection,
				title:    meta.section,
				subtitle: sub,
			})
			lastSection = meta.section
		}
		m.slotRows = append(m.slotRows, slotListRow{
			kind: slotRowSlot,
			meta: meta,
			cfg:  cfg,
		})
	}

	target := -1
	if prevSlot != "" {
		for i, r := range m.slotRows {
			if r.kind == slotRowSlot && r.meta.slot == prevSlot {
				target = i
				break
			}
		}
	}
	if target < 0 {
		for i, r := range m.slotRows {
			if r.focusable() {
				target = i
				break
			}
		}
	}
	if target < 0 {
		target = 0
	}
	m.slotSelected = target
}

func choiceAuthRank(auth string) int {
	switch llm.AuthMethod(strings.ToLower(strings.TrimSpace(auth))) {
	case llm.AuthSubscription, llm.AuthCoding:
		return 0
	case llm.AuthVertex:
		return 1
	case llm.AuthAPIKey:
		return 3
	default:
		return 2
	}
}

func (m *ModelPicker) findChoiceForModelRef(ref string) (ModelChoice, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ModelChoice{}, false
	}
	entry := setting.AutoModelEntry{Model: ref}
	var matched []ModelChoice
	for _, c := range m.choices {
		if strings.EqualFold(canonicalChoiceRef(c), ref) {
			return c, true
		}
		if autoEntryMatchesChoice(entry, c) {
			matched = append(matched, c)
		}
	}
	if len(matched) == 0 {
		return ModelChoice{}, false
	}
	best := matched[0]
	bestRank := choiceAuthRank(best.AuthMethod)
	for _, c := range matched[1:] {
		if rank := choiceAuthRank(c.AuthMethod); rank < bestRank {
			best = c
			bestRank = rank
		}
	}
	return best, true
}

func (m *ModelPicker) formatSlotConfigShort(cfg setting.ModelConfig) string {
	if strings.TrimSpace(cfg.Model) == "" {
		var parts []string
		parts = append(parts, "Main")
		if eff := strings.TrimSpace(cfg.Effort); eff != "" {
			parts = append(parts, eff)
		}
		if cfg.Strict {
			parts = append(parts, "strict")
		}
		return strings.Join(parts, " · ")
	}
	short, _ := m.formatModelRefShort(cfg.Model)
	if eff := strings.TrimSpace(cfg.Effort); eff != "" {
		short += " (" + eff + ")"
	}
	return short
}

func (m *ModelPicker) formatModelRefShort(ref string) (string, bool) {
	if setting.IsAutoModel(ref) {
		return "auto", true
	}
	if c, ok := m.findChoiceForModelRef(ref); ok {
		if c.Display != "" {
			return c.Display, true
		}
		return c.ModelID, true
	}
	return ref, false
}

func (m *ModelPicker) openSlotPicker(meta slotMeta) {
	m.slotPicker = slotPickerState{
		active: true,
		meta:   meta,
	}
	m.rebuildSlotPickerRows(true)
	m.Changed()
}

func (m *ModelPicker) rebuildSlotPickerRows(selectCurrent bool) {
	if !m.slotPicker.active {
		return
	}
	var prevKind slotPickKind
	var prevRef string
	hasPrev := false
	if !selectCurrent && m.slotPicker.selected >= 0 && m.slotPicker.selected < len(m.slotPicker.rows) {
		prev := m.slotPicker.rows[m.slotPicker.selected]
		prevKind = prev.kind
		prevRef = prev.ref
		hasPrev = true
	}
	curCfg := m.slotConfig(m.slotPicker.meta.slot)
	parentSlot := setting.ParentModelSlot(m.slotPicker.meta.slot)
	var parentCfg setting.ModelConfig
	if parentSlot != "" {
		parentCfg = m.slotConfig(parentSlot)
	}
	parentHasExplicit := parentSlot != "" && !parentCfg.IsZero() && !parentCfg.IsInherit()

	q := strings.ToLower(strings.TrimSpace(string(m.slotPicker.query)))
	matches := func(parts ...string) bool {
		if q == "" {
			return true
		}
		for _, p := range parts {
			if strings.Contains(strings.ToLower(p), q) {
				return true
			}
		}
		return false
	}

	rows := make([]slotPickRow, 0, len(m.choices)+4)
	if parentHasExplicit {
		parentVal := m.formatSlotConfigShort(parentCfg)
		inheritTitle := fmt.Sprintf("Inherit from %s", slotDisplayLabel(parentSlot))
		if matches(inheritTitle, parentVal, "inherit", "default", "reset") {
			rows = append(rows, slotPickRow{
				kind:     slotPickInheritParent,
				title:    inheritTitle,
				subtitle: "→ " + parentVal,
				active:   curCfg.IsZero(),
			})
		}
		if matches("Follow Main session", "main", "inherit") {
			rows = append(rows, slotPickRow{
				kind:     slotPickFollowMain,
				title:    "Follow Main session",
				subtitle: "override " + slotDisplayLabel(parentSlot) + " · inherit Main",
				active:   curCfg.IsInherit(),
			})
		}
	} else {
		if matches("Inherit from Main", "inherit", "default", "main", "reset") {
			rows = append(rows, slotPickRow{
				kind:     slotPickInheritParent,
				title:    "Inherit from Main",
				subtitle: "follow active session model",
				active:   curCfg.IsZero() || curCfg.IsInherit(),
			})
		}
	}

	autoSub := "empty pool — configure in Auto tab"
	if len(m.autoCfg.Entries) > 0 {
		autoSub = "shared Auto pool · " + formatModelCount(len(m.autoCfg.Entries))
	}
	if matches("Auto", "virtual provider", autoSub) {
		rows = append(rows, slotPickRow{
			kind:     slotPickAuto,
			title:    "Auto",
			subtitle: autoSub,
			ref:      setting.AutoRouteName,
			active:   setting.IsAutoModel(curCfg.Model),
		})
	}

	type pickGroup struct {
		key    string
		header string
		models []ModelChoice
	}
	groupMap := make(map[string]*pickGroup)
	var groupOrder []string
	for _, c := range m.choices {
		prov, am, ok := m.findAuthMeta(c.ProviderID, llm.AuthMethod(c.AuthMethod))
		normAuth := llm.AuthMethod(c.AuthMethod)
		if normAuth == "" && ok {
			normAuth = am.AuthMethod
		}
		hdr := c.ProviderName
		if ok {
			hdr = prov.Name
			if len(prov.AuthMethods) > 1 || am.AuthMethod != llm.AuthAPIKey {
				hdr += " · " + am.DisplayName
			}
		}
		if hdr == "" {
			hdr = llm.ProviderDisplayName(llm.ProviderID(c.ProviderID))
		}
		ref := canonicalChoiceRef(c)
		if !matches(c.Display, c.ModelID, c.ProviderID, hdr, ref) {
			continue
		}
		key := c.ProviderID
		if normAuth != "" {
			key += ":" + string(normAuth)
		}
		g, exists := groupMap[key]
		if !exists {
			g = &pickGroup{key: key, header: hdr}
			groupMap[key] = g
			groupOrder = append(groupOrder, key)
		}
		g.models = append(g.models, c)
	}
	sort.Strings(groupOrder)

	var activeChoice ModelChoice
	hasActiveChoice := false
	if !curCfg.IsZero() && !curCfg.IsInherit() && !setting.IsAutoModel(curCfg.Model) && strings.TrimSpace(curCfg.Model) != "" {
		activeChoice, hasActiveChoice = m.findChoiceForModelRef(curCfg.Model)
	}
	for _, key := range groupOrder {
		g := groupMap[key]
		rows = append(rows, slotPickRow{kind: slotPickHeader, title: g.header})
		for _, c := range g.models {
			ref := canonicalChoiceRef(c)
			isActive := hasActiveChoice &&
				c.ProviderID == activeChoice.ProviderID &&
				c.AuthMethod == activeChoice.AuthMethod &&
				c.ModelID == activeChoice.ModelID
			rows = append(rows, slotPickRow{
				kind:   slotPickModel,
				choice: c,
				ref:    ref,
				active: isActive,
			})
		}
	}

	m.slotPicker.rows = rows
	target := -1
	if selectCurrent {
		for i, r := range rows {
			if r.focusable() && r.active {
				target = i
				break
			}
		}
	} else if hasPrev {
		for i, r := range rows {
			if r.focusable() && r.kind == prevKind && r.ref == prevRef {
				target = i
				break
			}
		}
	}
	if target < 0 {
		for i, r := range rows {
			if r.focusable() {
				target = i
				break
			}
		}
	}
	if target < 0 {
		target = 0
	}
	m.slotPicker.selected = target
	if selectCurrent || !hasPrev {
		m.slotPicker.scroll = 0
	}
}

func (m *ModelPicker) handleSlotsTabKey(k term.KeyEvent) bool {
	if m.slotPicker.active {
		return m.handleSlotPickerKey(k)
	}

	switch k.Code {
	case term.KeyEscape:
		if m.callbacks.OnCancel != nil {
			m.callbacks.OnCancel()
		}
		return true

	case term.KeyTab:
		if k.Mod.Has(term.ModShift) {
			m.cycleTab(-1)
		} else {
			m.cycleTab(1)
		}
		return true

	case term.KeyUp:
		m.moveSlotSelection(-1)
		return true

	case term.KeyDown:
		m.moveSlotSelection(1)
		return true

	case term.KeyEnter:
		if r, ok := m.focusedSlotRow(); ok {
			m.openSlotPicker(r.meta)
		}
		return true

	case term.KeyLeft:
		m.stepSlotEffort(-1)
		return true

	case term.KeyRight:
		m.stepSlotEffort(1)
		return true

	case term.KeyBackspace, term.KeyDelete:
		if r, ok := m.focusedSlotRow(); ok && !r.cfg.IsZero() {
			m.applySlotConfig(r.meta.slot, setting.ModelConfig{})
		}
		return true

	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return true
		}
		switch k.Rune {
		case 'a', 'A':
			if r, ok := m.focusedSlotRow(); ok {
				if setting.IsAutoModel(r.cfg.Model) {
					m.applySlotConfig(r.meta.slot, setting.ModelConfig{})
				} else {
					m.applySlotConfig(r.meta.slot, setting.ModelConfig{Model: setting.AutoRouteName})
				}
			}
			return true
		case 's', 'S':
			if r, ok := m.focusedSlotRow(); ok && !r.cfg.IsZero() && !r.cfg.IsInherit() {
				next := r.cfg
				next.Strict = !next.Strict
				m.applySlotConfig(r.meta.slot, next)
			}
			return true
		case ' ':
			if r, ok := m.focusedSlotRow(); ok {
				m.openSlotPicker(r.meta)
			}
			return true
		}
	}
	return true
}

func (m *ModelPicker) handleSlotPickerKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyEscape:
		m.slotPicker = slotPickerState{}
		m.Changed()
		return true

	case term.KeyUp:
		m.moveSlotPickerSelection(-1)
		return true

	case term.KeyDown:
		m.moveSlotPickerSelection(1)
		return true

	case term.KeyBackspace:
		if len(m.slotPicker.query) > 0 {
			m.slotPicker.query = m.slotPicker.query[:len(m.slotPicker.query)-1]
			m.rebuildSlotPickerRows(false)
			m.Changed()
		}
		return true

	case term.KeyEnter:
		if m.slotPicker.selected >= 0 && m.slotPicker.selected < len(m.slotPicker.rows) {
			row := m.slotPicker.rows[m.slotPicker.selected]
			if !row.focusable() {
				return true
			}
			slot := m.slotPicker.meta.slot
			if row.active {
				m.slotPicker = slotPickerState{}
				m.Changed()
				return true
			}
			var next setting.ModelConfig
			switch row.kind {
			case slotPickInheritParent:
				next = setting.ModelConfig{}
			case slotPickFollowMain:
				next = setting.ModelConfig{Model: "inherit"}
			case slotPickAuto:
				next = setting.ModelConfig{Model: setting.AutoRouteName}
			case slotPickModel:
				next = setting.ModelConfig{Model: row.ref}
			}
			m.slotPicker = slotPickerState{}
			m.applySlotConfig(slot, next)
		}
		return true

	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			m.slotPicker.query = append(m.slotPicker.query, k.Rune)
			m.rebuildSlotPickerRows(false)
			m.Changed()
		}
		return true
	}
	return true
}

func (m *ModelPicker) focusedSlotRow() (slotListRow, bool) {
	if m.slotSelected < 0 || m.slotSelected >= len(m.slotRows) {
		return slotListRow{}, false
	}
	r := m.slotRows[m.slotSelected]
	return r, r.kind == slotRowSlot
}

func (m *ModelPicker) moveSlotSelection(step int) {
	n := len(m.slotRows)
	if n == 0 {
		return
	}
	cur := m.slotSelected
	for range n {
		cur = (cur + step + n) % n
		if m.slotRows[cur].focusable() {
			m.slotSelected = cur
			m.Changed()
			return
		}
	}
}

func (m *ModelPicker) moveSlotPickerSelection(step int) {
	n := len(m.slotPicker.rows)
	if n == 0 {
		return
	}
	cur := m.slotPicker.selected
	for range n {
		cur = (cur + step + n) % n
		if m.slotPicker.rows[cur].focusable() {
			m.slotPicker.selected = cur
			m.Changed()
			return
		}
	}
}

func (m *ModelPicker) stepSlotEffort(dir int) {
	r, ok := m.focusedSlotRow()
	if !ok || r.cfg.IsZero() || r.cfg.IsInherit() || setting.IsAutoModel(r.cfg.Model) {
		return
	}
	c, found := m.findChoiceForModelRef(r.cfg.Model)
	if !found || len(c.Efforts) == 0 {
		return
	}
	// Options are: "" (model default), followed by c.Efforts...
	options := make([]string, 0, len(c.Efforts)+1)
	options = append(options, "")
	options = append(options, c.Efforts...)
	idx := slices.Index(options, strings.ToLower(strings.TrimSpace(r.cfg.Effort)))
	if idx < 0 {
		idx = 0
	}
	nextIdx := idx + dir
	if nextIdx < 0 || nextIdx >= len(options) {
		return
	}
	next := r.cfg
	next.Effort = options[nextIdx]
	m.applySlotConfig(r.meta.slot, next)
}

func (m *ModelPicker) applySlotConfig(slot setting.ModelSlot, cfg setting.ModelConfig) {
	m.setLocalSlotConfig(slot, cfg)
	m.rebuildSlotRows()
	m.rebuildAutoRows("")
	if m.callbacks.OnUpdateModelSlot != nil {
		m.callbacks.OnUpdateModelSlot(slot, cfg)
	}
	m.Changed()
}

func (m *ModelPicker) autoUsedBySummary() string {
	var used []string
	if m.autoCfg.MainActive || m.autoCfg.MainSlotAuto {
		used = append(used, "Main")
	}
	for _, meta := range configurableModelSlots {
		if setting.IsAutoModel(m.slotConfig(meta.slot).Model) {
			used = append(used, meta.displayName())
		}
	}
	if len(used) == 0 {
		return "not assigned yet"
	}
	return "used by " + strings.Join(used, ", ")
}

func (m *ModelPicker) slotsFooterHints() string {
	if m.slotPicker.active {
		return "↑/↓ move · type filter · Enter select · Esc back"
	}
	if r, ok := m.focusedSlotRow(); ok {
		parts := []string{"Enter pick", "a auto"}
		if !r.cfg.IsZero() && !r.cfg.IsInherit() {
			if !setting.IsAutoModel(r.cfg.Model) {
				if c, found := m.findChoiceForModelRef(r.cfg.Model); found && len(c.Efforts) > 0 {
					parts = append(parts, "←/→ effort")
				}
			}
			parts = append(parts, "s strict")
		}
		if !r.cfg.IsZero() {
			parts = append(parts, "Bksp inherit")
		}
		parts = append(parts, "Tab", "Esc")
		return strings.Join(parts, " · ")
	}
	return "Enter pick · Tab · Esc"
}

const rolesSplitMinW = 88

func (m *ModelPicker) renderSlotsSelectionDesc(th *theme.Theme, w int) []string {
	if !m.slotPicker.active && w >= rolesSplitMinW {
		return nil
	}
	var text string
	if m.slotPicker.active {
		text = fmt.Sprintf("Assign %s (%s). Choosing Auto or a specific model does not change Main.", m.slotPicker.meta.displayName(), strings.TrimSuffix(m.slotPicker.meta.desc, "."))
	} else if r, ok := m.focusedSlotRow(); ok {
		text = r.meta.desc
		if r.cfg.Strict {
			text += " Strict mode: fails closed if unavailable instead of falling back."
		}
	}
	if text == "" {
		return nil
	}
	wrapped := ansi.Wrap(th.Fg(th.Muted, text), max(1, w-2))
	if len(wrapped) > 2 {
		wrapped = wrapped[:2]
		wrapped[1] = ansi.Truncate(wrapped[1], max(1, w-3), "…")
	}
	out := make([]string, 0, len(wrapped))
	for _, dl := range wrapped {
		out = append(out, "  "+dl)
	}
	return out
}

func (m *ModelPicker) renderSlotsBody(th *theme.Theme, w, bodyBudget int) []string {
	if m.slotPicker.active {
		return m.renderSlotPickerBody(th, w, bodyBudget)
	}
	if len(m.slotRows) == 0 {
		return []string{"  " + th.Fg(th.Muted, "No configurable roles")}
	}
	if w < rolesSplitMinW {
		return m.renderSlotsListPane(th, w, bodyBudget)
	}

	leftW := min(64, max(50, (w*56)/100))
	rightW := w - leftW - 5
	left := m.renderSlotsListPane(th, leftW, bodyBudget)
	right := m.renderSlotDetailPane(th, rightW, bodyBudget)

	rows := bodyBudget
	out := make([]string, rows)
	sep := "  " + th.Fg(th.Border, "│") + "  "
	for i := range rows {
		var l, r string
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		out[i] = ansi.PadRight(ansi.Truncate(l, leftW, "…"), leftW) + sep + ansi.Truncate(r, rightW, "…")
	}
	return out
}

func (m *ModelPicker) renderSlotDetailPane(th *theme.Theme, w, bodyBudget int) []string {
	if bodyBudget <= 0 {
		return nil
	}
	r, ok := m.focusedSlotRow()
	if !ok {
		return nil
	}
	title := r.meta.displayName()
	if r.meta.indent {
		title = r.meta.section + " · " + r.meta.label
	} else if r.meta.pickerName != "" {
		title = r.meta.pickerName + " (Default)"
	}
	lines := []string{ansi.Truncate(th.Style().Fg(th.TextBright).Bold().Render(title), w, "…")}
	appendLine := func(s string) {
		if len(lines) < bodyBudget {
			lines = append(lines, ansi.Truncate(s, w, "…"))
		}
	}
	appendWrapped := func(indent, styled string) {
		for _, wl := range ansi.Wrap(styled, max(1, w-len(indent))) {
			appendLine(indent + wl)
		}
	}
	appendWrapped("", th.Fg(th.Muted, r.meta.desc))
	appendLine("")

	// Compute effective resolution (role -> parent role -> Main), matching setting.ResolveModelConfig.
	cfg := r.cfg
	source := ""
	effCfg := cfg
	if parentSlot := setting.ParentModelSlot(r.meta.slot); parentSlot != "" {
		if pcfg := m.slotConfig(parentSlot); !pcfg.IsZero() && !pcfg.IsInherit() {
			switch {
			case effCfg.IsZero():
				effCfg = pcfg
				source = "inherited from " + slotDisplayLabel(parentSlot)
			case !effCfg.IsInherit():
				effCfg.Strict = effCfg.Strict || pcfg.Strict
				if strings.TrimSpace(effCfg.Model) == "" {
					effCfg.Model = pcfg.Model
					if effCfg.Effort == "" {
						effCfg.Effort = pcfg.Effort
					}
					source = "model from " + slotDisplayLabel(parentSlot)
				}
			}
		}
	}

	appendLine(th.Style().Fg(th.Muted).Bold().Render("Effective"))
	mainLabel := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.autoCfg.MainLabel), "◈"))
	if mainLabel == "" {
		if m.autoCfg.MainActive {
			mainLabel = "auto"
		} else {
			mainLabel = "session default"
		}
	}

	var fallbackLines []string
	if !effCfg.IsZero() && !effCfg.IsInherit() {
		var styled string
		if effCfg.Strict {
			styled = th.Fg(th.Warning, "Strict: fails closed if unavailable")
		} else {
			styled = th.Fg(th.Dim, "Fallback: Main if unavailable")
		}
		for _, wl := range ansi.Wrap(styled, max(1, w-2)) {
			fallbackLines = append(fallbackLines, "  "+wl)
		}
	}

	actionLines := []string{
		"  " + th.Fg(th.Dim, "Enter  pick model or inherit"),
		"  " + th.Fg(th.Dim, "a      toggle Auto pool"),
	}
	if !r.cfg.IsZero() && !r.cfg.IsInherit() && !setting.IsAutoModel(r.cfg.Model) {
		if c, ok := m.findChoiceForModelRef(r.cfg.Model); ok && len(c.Efforts) > 0 {
			actionLines = append(actionLines, "  "+th.Fg(th.Dim, "← / →  adjust thinking effort"))
		}
	}
	if !r.cfg.IsZero() && !r.cfg.IsInherit() {
		actionLines = append(actionLines, "  "+th.Fg(th.Dim, "s      toggle strict fallback"))
	}
	if !r.cfg.IsZero() {
		actionLines = append(actionLines, "  "+th.Fg(th.Dim, "Bksp   reset to inherit"))
	}
	actionsBlockHeight := 2 + len(actionLines)

	switch {
	case effCfg.IsZero() || effCfg.IsInherit() || strings.TrimSpace(effCfg.Model) == "":
		label := "Main · " + mainLabel
		if eff := strings.TrimSpace(effCfg.Effort); eff != "" && !strings.HasSuffix(mainLabel, "("+eff+")") {
			if strings.Contains(mainLabel, "(") {
				label += " · effort " + eff
			} else {
				label += " (" + eff + ")"
			}
		}
		appendLine(th.Fg(th.Dim, "  ") + th.Fg(th.Text, label))
		if cfg.IsInherit() && m.childOverridesParent(r.meta.slot) {
			appendLine(th.Fg(th.Dim, "  overrides "+slotDisplayLabel(setting.ParentModelSlot(r.meta.slot))))
		}

	case setting.IsAutoModel(effCfg.Model):
		summary := "Auto pool · " + formatModelCount(len(m.autoCfg.Entries))
		if source != "" {
			summary += " (" + source + ")"
		}
		appendLine("  " + th.Style().Fg(th.Focus).Bold().Render(summary))
		if len(m.autoCfg.Entries) == 0 {
			appendWrapped("  ", th.Fg(th.Warning, "Pool is empty — add models in Auto tab"))
		} else {
			avail := bodyBudget - len(lines) - len(fallbackLines)
			if avail >= 3+actionsBlockHeight {
				avail -= actionsBlockHeight
			}
			switch {
			case avail <= 0:
			case len(m.autoCfg.Entries) > avail && avail == 1:
				appendLine("  " + th.Fg(th.Dim, fmt.Sprintf("↓ %d models in pool", len(m.autoCfg.Entries))))
			default:
				showCount := len(m.autoCfg.Entries)
				moreCount := 0
				if showCount > avail {
					showCount = avail - 1
					moreCount = len(m.autoCfg.Entries) - showCount
				}
				for _, entry := range m.autoCfg.Entries[:showCount] {
					choice, provLbl, found := m.resolveAutoEntryChoice(entry)
					name := entry.Model
					if found {
						if choice.Display != "" {
							name = choice.Display
						} else if choice.ModelID != "" {
							name = choice.ModelID
						}
					}
					var extra []string
					if len(entry.Efforts) > 0 {
						extra = append(extra, strings.Join(entry.Efforts, "/"))
					}
					if !found {
						extra = append(extra, "disconnected")
					} else if provLbl != "" {
						extra = append(extra, provLbl)
					}
					line := "  " + th.Fg(th.Focus, "●") + " " + th.Fg(th.Text, name)
					if !found {
						line = "  " + th.Fg(th.Warning, "●") + " " + th.Fg(th.Warning, name)
					}
					if len(extra) > 0 {
						line += "  " + th.Fg(th.Dim, strings.Join(extra, " · "))
					}
					appendLine(line)
				}
				if moreCount > 0 {
					appendLine("  " + th.Fg(th.Dim, fmt.Sprintf("↓ %d more in pool", moreCount)))
				}
			}
		}

	default:
		disp, connected := m.formatModelRefShort(effCfg.Model)
		target := disp
		if eff := strings.TrimSpace(effCfg.Effort); eff != "" {
			target += " (" + eff + ")"
		}
		if connected {
			appendLine("  " + th.Fg(th.Text, target))
			if c, ok := m.findChoiceForModelRef(effCfg.Model); ok && c.ProviderName != "" {
				provLine := c.ProviderName
				if source != "" {
					provLine += " · " + source
				}
				appendLine("  " + th.Fg(th.Dim, provLine))
			} else if source != "" {
				appendLine("  " + th.Fg(th.Dim, source))
			}
		} else {
			appendLine("  " + th.Fg(th.Warning, target) + "  " + th.Fg(th.Dim, "disconnected"))
			if source != "" {
				appendLine("  " + th.Fg(th.Dim, source))
			}
		}
	}

	for _, fl := range fallbackLines {
		appendLine(fl)
	}

	if len(lines)+actionsBlockHeight <= bodyBudget {
		appendLine("")
		appendLine(th.Style().Fg(th.Muted).Bold().Render("Actions"))
		for _, al := range actionLines {
			appendLine(al)
		}
	}
	return lines
}

func (m *ModelPicker) renderSlotsListPane(th *theme.Theme, w, bodyBudget int) []string {

	if m.slotScroll < 0 {
		m.slotScroll = 0
	}
	if m.slotScroll >= len(m.slotRows) {
		m.slotScroll = max(0, len(m.slotRows)-1)
	}
	if m.slotSelected < m.slotScroll {
		m.slotScroll = m.slotSelected
	}
	top := m.slotSelected
	for top > 0 && !m.slotRows[top-1].focusable() {
		top--
	}
	if top < m.slotScroll {
		m.slotScroll = top
	}
	for m.slotScroll > 0 {
		need := len(m.slotRows) - (m.slotScroll - 1)
		if m.slotScroll-1 > 0 && bodyBudget > 1 {
			need++
		}
		if need <= bodyBudget {
			m.slotScroll--
		} else {
			break
		}
	}
	for m.slotScroll < m.slotSelected {
		used := 0
		if m.slotScroll > 0 && bodyBudget > 1 {
			used++
		}
		used += m.slotSelected - m.slotScroll + 1
		if m.slotSelected < len(m.slotRows)-1 && bodyBudget > 1 {
			used++
		}
		if used <= bodyBudget {
			break
		}
		m.slotScroll++
	}

	var body []string
	if m.slotScroll > 0 && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}

	const labelColW = 16
	renderedEnd := m.slotScroll
	for i := m.slotScroll; i < len(m.slotRows); i++ {
		reserveBelow := 0
		if i < len(m.slotRows)-1 && bodyBudget > 1 {
			reserveBelow = 1
		}
		if len(body)+1+reserveBelow > bodyBudget && i > m.slotScroll {
			break
		}
		r := m.slotRows[i]
		isSel := i == m.slotSelected

		switch r.kind {
		case slotRowSection:
			hdr := "  " + th.Style().Fg(th.Muted).Bold().Render(r.title)
			if r.subtitle != "" {
				hdr += "  " + th.Fg(th.Dim, r.subtitle)
			}
			body = append(body, ansi.Truncate(hdr, w, "…"))

		case slotRowSlot:
			label := r.meta.label
			if r.meta.indent {
				label = "  " + label
			}
			paddedLabel := ansi.PadRight(ansi.Truncate(label, labelColW, "…"), labelColW)
			dot := th.Fg(th.Dim, "○")
			if !r.cfg.IsZero() && !r.cfg.IsInherit() {
				dot = th.Fg(th.Focus, "●")
			}
			valCell := m.renderSlotValueCell(r, isSel, th)

			var line string
			if isSel {
				line = "  " + th.Style().Fg(th.Focus).Bold().Render("▸ ") + dot + "  " +
					th.Style().Fg(th.TextBright).Bold().Render(paddedLabel) + "  " + valCell
			} else {
				overriding := !r.cfg.IsZero() && (!r.cfg.IsInherit() || m.childOverridesParent(r.meta.slot))
				lblStyle := th.Fg(th.Muted, paddedLabel)
				if overriding {
					lblStyle = th.Fg(th.Text, paddedLabel)
				}
				line = "    " + dot + "  " + lblStyle + "  " + valCell
			}
			body = append(body, ansi.Truncate(line, w, "…"))
		}
		renderedEnd = i + 1
	}
	if renderedEnd < len(m.slotRows) && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}
	return body
}

func (m *ModelPicker) renderSlotValueCell(r slotListRow, isSel bool, th *theme.Theme) string {
	cfg := r.cfg
	if cfg.IsZero() {
		parentSlot := setting.ParentModelSlot(r.meta.slot)
		if parentSlot != "" {
			if pcfg := m.slotConfig(parentSlot); !pcfg.IsZero() && !pcfg.IsInherit() {
				short := m.formatSlotConfigShort(pcfg)
				return th.Fg(th.Dim, fmt.Sprintf("inherit · %s (%s)", slotDisplayLabel(parentSlot), short))
			}
		}
		return th.Fg(th.Dim, "inherit · Main")
	}
	if cfg.IsInherit() {
		parentSlot := setting.ParentModelSlot(r.meta.slot)
		if parentSlot != "" {
			if pcfg := m.slotConfig(parentSlot); !pcfg.IsZero() && !pcfg.IsInherit() {
				return th.Fg(th.Muted, "inherit · Main (override)")
			}
		}
		return th.Fg(th.Dim, "inherit · Main")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		base := "inherit · Main"
		if parentSlot := setting.ParentModelSlot(r.meta.slot); parentSlot != "" {
			if pcfg := m.slotConfig(parentSlot); !pcfg.IsZero() && !pcfg.IsInherit() {
				base = fmt.Sprintf("inherit · %s (%s)", slotDisplayLabel(parentSlot), m.formatSlotConfigShort(pcfg))
			}
		}
		parts := []string{th.Fg(th.Muted, base)}
		if eff := strings.TrimSpace(cfg.Effort); eff != "" {
			parts = append(parts, th.Fg(th.Focus, "("+eff+")"))
		}
		if cfg.Strict {
			parts = append(parts, th.Fg(th.Warning, "strict"))
		}
		return strings.Join(parts, "  ")
	}
	if setting.IsAutoModel(cfg.Model) {
		parts := []string{th.Style().Fg(th.Focus).Bold().Render("auto")}
		if len(m.autoCfg.Entries) == 0 {
			parts = append(parts, th.Fg(th.Warning, "pool empty"))
		} else {
			parts = append(parts, th.Fg(th.Dim, formatModelCount(len(m.autoCfg.Entries))))
		}
		if cfg.Strict {
			parts = append(parts, th.Fg(th.Warning, "strict"))
		}
		return strings.Join(parts, "  ")
	}

	disp, connected := m.formatModelRefShort(cfg.Model)
	var parts []string
	if connected {
		if isSel {
			parts = append(parts, th.Style().Fg(th.TextBright).Bold().Render(disp))
		} else {
			parts = append(parts, th.Fg(th.Text, disp))
		}
		if c, ok := m.findChoiceForModelRef(cfg.Model); ok && len(c.Efforts) > 0 {
			parts = append(parts, renderSlotEffortCell(cfg.Effort, c.Efforts, isSel, th))
		}
	} else {
		parts = append(parts, th.Fg(th.Warning, disp))
		parts = append(parts, th.Fg(th.Dim, "disconnected"))
		if cfg.Effort != "" {
			parts = append(parts, th.Fg(th.Dim, "("+cfg.Effort+")"))
		}
	}
	if cfg.Strict {
		parts = append(parts, th.Fg(th.Warning, "strict"))
	}
	return strings.Join(parts, "  ")
}

func formatModelCount(n int) string {
	if n == 1 {
		return "1 model"
	}
	return fmt.Sprintf("%d models", n)
}

func (m *ModelPicker) childOverridesParent(slot setting.ModelSlot) bool {
	parentSlot := setting.ParentModelSlot(slot)
	if parentSlot == "" {
		return false
	}
	pcfg := m.slotConfig(parentSlot)
	return !pcfg.IsZero() && !pcfg.IsInherit()
}

func renderSlotEffortCell(current string, supported []string, focused bool, th *theme.Theme) string {
	options := make([]string, 0, len(supported)+1)
	options = append(options, "")
	options = append(options, supported...)
	trimmed := strings.ToLower(strings.TrimSpace(current))
	idx := slices.Index(options, trimmed)
	unknown := idx < 0 && trimmed != ""
	var label string
	switch {
	case unknown:
		label = trimmed
	case idx <= 0:
		idx = 0
		label = "default"
	default:
		label = options[idx]
	}
	if !focused {
		if !unknown && idx == 0 {
			return th.Fg(th.Dim, label)
		}
		return th.Fg(th.Muted, label)
	}
	var out string
	if !unknown && idx > 0 {
		out += th.Fg(th.Focus, "‹") + " "
	}
	out += th.Fg(th.TextBright, label)
	if unknown || idx < len(options)-1 {
		out += " " + th.Fg(th.Focus, "›")
	}
	return out
}

func (m *ModelPicker) renderSlotPickerBody(th *theme.Theme, w, bodyBudget int) []string {
	header := "  " + th.Style().Fg(th.Muted).Bold().Render("Assign "+m.slotPicker.meta.displayName()) +
		"  " + th.Fg(th.Dim, "Esc back")
	if len(m.slotPicker.rows) == 0 {
		return []string{header, "    " + th.Fg(th.Muted, "No matching models")}
	}
	listBudget := max(1, bodyBudget-1)
	if m.slotPicker.scroll < 0 {
		m.slotPicker.scroll = 0
	}
	if m.slotPicker.scroll >= len(m.slotPicker.rows) {
		m.slotPicker.scroll = max(0, len(m.slotPicker.rows)-1)
	}
	if m.slotPicker.selected < m.slotPicker.scroll {
		m.slotPicker.scroll = m.slotPicker.selected
	}
	top := m.slotPicker.selected
	for top > 0 && !m.slotPicker.rows[top-1].focusable() {
		top--
	}
	if top < m.slotPicker.scroll {
		m.slotPicker.scroll = top
	}
	for m.slotPicker.scroll > 0 {
		need := len(m.slotPicker.rows) - (m.slotPicker.scroll - 1)
		if m.slotPicker.scroll-1 > 0 && listBudget > 1 {
			need++
		}
		if need <= listBudget {
			m.slotPicker.scroll--
		} else {
			break
		}
	}
	for m.slotPicker.scroll < m.slotPicker.selected {
		used := 0
		if m.slotPicker.scroll > 0 && listBudget > 1 {
			used++
		}
		used += m.slotPicker.selected - m.slotPicker.scroll + 1
		if m.slotPicker.selected < len(m.slotPicker.rows)-1 && listBudget > 1 {
			used++
		}
		if used <= listBudget {
			break
		}
		m.slotPicker.scroll++
	}

	body := []string{ansi.Truncate(header, w, "…")}
	if m.slotPicker.scroll > 0 && listBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}

	nameColW := 18
	for _, r := range m.slotPicker.rows {
		if r.kind != slotPickModel {
			continue
		}
		name := r.choice.Display
		if name == "" {
			name = r.choice.ModelID
		}
		if nw := ansi.Width(name); nw > nameColW {
			nameColW = nw
		}
	}
	nameColW = min(nameColW, max(16, w-16))

	renderedEnd := m.slotPicker.scroll
	for i := m.slotPicker.scroll; i < len(m.slotPicker.rows); i++ {
		reserveBelow := 0
		if i < len(m.slotPicker.rows)-1 && listBudget > 1 {
			reserveBelow = 1
		}
		if len(body)-1+1+reserveBelow > listBudget && i > m.slotPicker.scroll {
			break
		}
		r := m.slotPicker.rows[i]
		isSel := i == m.slotPicker.selected

		switch r.kind {
		case slotPickHeader:
			body = append(body, ansi.Truncate("  "+th.Style().Fg(th.Muted).Bold().Render(r.title), w, "…"))

		case slotPickInheritParent, slotPickFollowMain, slotPickAuto:
			bullet := th.Fg(th.Dim, "○")
			if r.active {
				bullet = th.Fg(th.Focus, "●")
			}
			var line string
			if isSel {
				line = "  " + th.Style().Fg(th.Focus).Bold().Render("▸ ") + bullet + "  " +
					th.Style().Fg(th.TextBright).Bold().Render(r.title) + "  " + th.Fg(th.Muted, r.subtitle)
			} else {
				titleStyle := th.Fg(th.Text, r.title)
				if r.kind == slotPickAuto {
					titleStyle = th.Style().Fg(th.Focus).Bold().Render(r.title)
				}
				line = "    " + bullet + "  " + titleStyle + "  " + th.Fg(th.Dim, r.subtitle)
			}
			body = append(body, ansi.Truncate(line, w, "…"))

		case slotPickModel:
			bullet := th.Fg(th.Dim, "○")
			if r.active {
				bullet = th.Fg(th.Focus, "●")
			}
			name := r.choice.Display
			if name == "" {
				name = r.choice.ModelID
			}
			padded := ansi.PadRight(ansi.Truncate(name, nameColW, "…"), nameColW)
			winCell := th.Fg(th.Dim, fmt.Sprintf("%5s", formatWindowColumn(r.choice.ContextWindow)))
			var line string
			if isSel {
				line = "  " + th.Style().Fg(th.Focus).Bold().Render("▸ ") + bullet + "  " +
					th.Style().Fg(th.TextBright).Bold().Render(padded) + "  " + winCell
			} else {
				line = "    " + bullet + "  " + th.Fg(th.Text, padded) + "  " + winCell
			}
			body = append(body, ansi.Truncate(line, w, "…"))
		}
		renderedEnd = i + 1
	}
	if renderedEnd < len(m.slotPicker.rows) && listBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}
	return body
}

func cloneSlotMap(src map[setting.ModelSlot]setting.ModelConfig) map[setting.ModelSlot]setting.ModelConfig {
	if len(src) == 0 {
		return nil
	}
	return maps.Clone(src)
}
