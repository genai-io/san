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
	{slot: setting.SlotSubagent, label: "Subagents", desc: "Default model for spawned subagents without their own model.", section: "General"},
	{slot: setting.SlotCompaction, label: "Compaction", desc: "Conversation compaction and forked-branch summaries.", section: "General"},
	{slot: setting.SlotReflect, label: "Reflect", pickerName: "Reflect", desc: "Auto-memory recall/update, Auto Skill, and session Recap.", section: "Reflect"},
	{slot: setting.SlotReflectRecall, label: "Recall", desc: "Memory recall lookup before turns.", section: "Reflect", indent: true, onlyIfSet: true},
	{slot: setting.SlotReflectMemory, label: "Memory", desc: "Auto-memory extraction after turns.", section: "Reflect", indent: true, onlyIfSet: true},
	{slot: setting.SlotReflectSkill, label: "Skill", desc: "Auto-skill extraction from repeated workflows.", section: "Reflect", indent: true, onlyIfSet: true},
	{slot: setting.SlotReflectRecap, label: "Recap", desc: "Session recap summary.", section: "Reflect", indent: true, onlyIfSet: true},
	{slot: setting.SlotAutopilot, label: "Autopilot", pickerName: "Autopilot", desc: "Permission judge and turn-continuation steering.", section: "Autopilot"},
	{slot: setting.SlotAutopilotJudge, label: "Judge", desc: "Gray-zone tool permission evaluation.", section: "Autopilot", indent: true, onlyIfSet: true},
	{slot: setting.SlotAutopilotSteer, label: "Steer", desc: "Autopilot turn continuation steering.", section: "Autopilot", indent: true, onlyIfSet: true},
	{slot: setting.SlotImage, label: "Image", desc: "Image generation & editing model (GenerateImage tool).", section: "General"},
	{slot: setting.SlotDesk, label: "Desk", desc: "Independent model for san desk (Auto or specific model; never overwrites project Main).", section: "General"},
	{slot: setting.SlotBtw, label: "Btw", desc: "Quick /btw side questions (inherits Main by default for prompt-cache reuse).", section: "General", onlyIfSet: true},
	{slot: setting.SlotSuggest, label: "Suggest", desc: "Next-prompt suggestions (inherits Main by default for prompt-cache reuse).", section: "General", onlyIfSet: true},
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
	slotRowCurrent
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
		if slot == setting.SlotBlink {
			delete(m.autoCfg.Slots, setting.SlotRouter)
		} else if slot == setting.SlotRouter {
			delete(m.autoCfg.Slots, setting.SlotBlink)
		}
	} else {
		m.autoCfg.Slots[slot] = cfg
		if slot == setting.SlotBlink {
			m.autoCfg.Slots[setting.SlotRouter] = cfg
		} else if slot == setting.SlotRouter {
			m.autoCfg.Slots[setting.SlotBlink] = cfg
		}
	}
	if slot == setting.SlotSubagent {
		m.autoCfg.SubagentAuto = setting.IsAutoModel(cfg.Model)
	}
	if slot == setting.SlotMain {
		m.autoCfg.MainSlotAuto = setting.IsAutoModel(cfg.Model)
	}
}

func isDeskRelevantSlot(slot setting.ModelSlot) bool {
	switch slot {
	case setting.SlotDesk, setting.SlotCompaction, setting.SlotBtw, setting.SlotHook:
		return true
	default:
		return false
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

	currentHeading := "Current (Main)"
	if m.autoCfg.DeskMode {
		currentHeading = "Current (Desk)"
	}
	m.slotRows = append(m.slotRows, slotListRow{
		kind:     slotRowCurrent,
		title:    currentHeading,
		subtitle: mainLabel,
	})

	slots := configurableModelSlots
	if m.autoCfg.DeskMode {
		deskSlots := make([]slotMeta, 0, 4)
		for _, meta := range configurableModelSlots {
			if meta.slot == setting.SlotDesk {
				deskSlots = append(deskSlots, meta)
			}
		}
		for _, meta := range configurableModelSlots {
			if meta.slot != setting.SlotDesk && isDeskRelevantSlot(meta.slot) {
				deskSlots = append(deskSlots, meta)
			}
		}
		slots = deskSlots
	}

	for _, meta := range slots {
		if !m.autoCfg.DeskMode && meta.slot == setting.SlotDesk {
			continue
		}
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
	rows, activeIdx := m.buildSlotPickerRowsFor(m.slotPicker.meta, string(m.slotPicker.query))
	m.slotPicker.rows = rows
	target := -1
	if selectCurrent {
		target = activeIdx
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

func (m *ModelPicker) buildSlotPickerRowsFor(meta slotMeta, rawQuery string) ([]slotPickRow, int) {
	curCfg := m.slotConfig(meta.slot)
	parentSlot := setting.ParentModelSlot(meta.slot)
	var parentCfg setting.ModelConfig
	if parentSlot != "" {
		parentCfg = m.slotConfig(parentSlot)
	}
	parentHasExplicit := parentSlot != "" && !parentCfg.IsZero() && !parentCfg.IsInherit()

	q := strings.ToLower(strings.TrimSpace(rawQuery))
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
	if meta.slot == setting.SlotImage {
		return m.buildImageSlotPickerRows(curCfg, matches)
	}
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
				subtitle: "override " + slotDisplayLabel(parentSlot),
				active:   curCfg.IsInherit(),
			})
		}
	} else if meta.slot == setting.SlotRouter || meta.slot == setting.SlotBlink {
		if matches("None", "clear", "unset", "reset") {
			rows = append(rows, slotPickRow{
				kind:     slotPickInheritParent,
				title:    "None (unset)",
				subtitle: "Fast model for System 1 (Blink) & Auto routing",
				active:   curCfg.IsZero() || curCfg.IsInherit(),
			})
		}
	} else if meta.slot == setting.SlotDesk {
		if matches("Default", "user default", "reset", "unset") {
			rows = append(rows, slotPickRow{
				kind:     slotPickInheritParent,
				title:    "Default (user default)",
				subtitle: "independent of project Main; pick Auto or any model below",
				active:   curCfg.IsZero() || curCfg.IsInherit(),
			})
		}
	} else {
		baseName := "Main"
		if m.autoCfg.DeskMode {
			baseName = "Desk"
		}
		if matches("Inherit from "+baseName, "inherit", "default", "main", "desk", "reset") {
			rows = append(rows, slotPickRow{
				kind:     slotPickInheritParent,
				title:    "Inherit from " + baseName,
				subtitle: "follow active session model",
				active:   curCfg.IsZero() || curCfg.IsInherit(),
			})
		}
	}

	if meta.slot != setting.SlotRouter && meta.slot != setting.SlotBlink {
		autoSub := "empty pool — configure in Auto tab"
		if len(m.autoCfg.Entries) > 0 {
			autoSub = "Auto pool · " + formatModelCount(len(m.autoCfg.Entries))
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

	activeIdx := -1
	for i, r := range rows {
		if r.focusable() && r.active {
			activeIdx = i
			break
		}
	}
	return rows, activeIdx
}

func (m *ModelPicker) buildImageSlotPickerRows(curCfg setting.ModelConfig, matches func(...string) bool) ([]slotPickRow, int) {
	rows := make([]slotPickRow, 0, len(m.autoCfg.ImageModels)+4)
	if matches("Auto", "default", "best available", "reset") {
		rows = append(rows, slotPickRow{
			kind:     slotPickInheritParent,
			title:    "Auto (best available)",
			subtitle: "pick from connected image providers",
			active:   curCfg.IsZero() || curCfg.IsInherit() || setting.IsAutoModel(curCfg.Model),
		})
	}
	type imgGroup struct {
		header string
		items  []llm.ImageModelEntry
	}
	groups := make(map[string]*imgGroup)
	var order []string
	for _, entry := range m.autoCfg.ImageModels {
		if !matches(entry.Name, entry.ModelID, entry.Provider, entry.Ref) {
			continue
		}
		hdr := imageProviderHeader(entry.Provider)
		g, ok := groups[entry.Provider]
		if !ok {
			g = &imgGroup{header: hdr}
			groups[entry.Provider] = g
			order = append(order, entry.Provider)
		}
		g.items = append(g.items, entry)
	}
	for _, key := range order {
		g := groups[key]
		rows = append(rows, slotPickRow{kind: slotPickHeader, title: g.header})
		for _, entry := range g.items {
			badge := "gen"
			if entry.SupportsReferences {
				badge = "gen+edit"
			}
			rows = append(rows, slotPickRow{
				kind:     slotPickModel,
				ref:      entry.Ref,
				subtitle: badge,
				choice: ModelChoice{
					ProviderID: entry.Provider,
					ModelID:    entry.ModelID,
					Display:    entry.Name,
				},
				active: strings.EqualFold(strings.TrimSpace(curCfg.Model), entry.Ref),
			})
		}
	}
	activeIdx := -1
	for i, r := range rows {
		if r.focusable() && r.active {
			activeIdx = i
			break
		}
	}
	return rows, activeIdx
}

func imageProviderHeader(provider string) string {
	switch provider {
	case "google:api_key":
		return "Google · Direct API"
	case "google:vertex":
		return "Google · Vertex AI"
	case "openai:api_key":
		return "OpenAI · Direct API"
	case "openrouter":
		return "OpenRouter"
	case "custom:api_key":
		return "Custom · Direct API"
	case "custom":
		return "Custom (imageModels)"
	default:
		return provider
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
		if m.canStepSlotEffort() {
			m.stepSlotEffort(1)
		} else if r, ok := m.focusedSlotRow(); ok {
			m.openSlotPicker(r.meta)
		}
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
			if r, ok := m.focusedSlotRow(); ok && r.meta.slot != setting.SlotRouter && r.meta.slot != setting.SlotImage {
				if setting.IsAutoModel(r.cfg.Model) {
					m.applySlotConfig(r.meta.slot, setting.ModelConfig{})
				} else {
					m.applySlotConfig(r.meta.slot, setting.ModelConfig{Model: setting.AutoRouteName})
				}
			}
			return true
		case 's', 'S':
			if r, ok := m.focusedSlotRow(); ok && r.meta.slot != setting.SlotImage && !r.cfg.IsZero() && !r.cfg.IsInherit() {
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

	case term.KeyTab:
		m.slotPicker = slotPickerState{}
		if k.Mod.Has(term.ModShift) {
			m.cycleTab(-1)
		} else {
			m.cycleTab(1)
		}
		return true

	case term.KeyLeft:
		if len(m.slotPicker.query) == 0 {
			m.slotPicker = slotPickerState{}
			m.Changed()
		}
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
		m.commitSlotPickerSelection()
		return true

	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			if k.Rune == ' ' && len(m.slotPicker.query) == 0 {
				m.commitSlotPickerSelection()
				return true
			}
			m.slotPicker.query = append(m.slotPicker.query, k.Rune)
			m.rebuildSlotPickerRows(false)
			m.Changed()
		}
		return true
	}
	return true
}

func (m *ModelPicker) commitSlotPickerSelection() {
	if m.slotPicker.selected < 0 || m.slotPicker.selected >= len(m.slotPicker.rows) {
		return
	}
	row := m.slotPicker.rows[m.slotPicker.selected]
	if !row.focusable() {
		return
	}
	slot := m.slotPicker.meta.slot
	if row.active {
		m.slotPicker = slotPickerState{}
		m.Changed()
		return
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

func (m *ModelPicker) canStepSlotEffort() bool {
	r, ok := m.focusedSlotRow()
	if !ok || r.cfg.IsZero() || r.cfg.IsInherit() || setting.IsAutoModel(r.cfg.Model) {
		return false
	}
	c, found := m.findChoiceForModelRef(r.cfg.Model)
	return found && len(c.Efforts) > 0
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
	m.rebuildAutoConfigRows()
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
		if len(m.slotPicker.query) > 0 {
			return "↑/↓ move · Enter select · Esc back · Tab"
		}
		return "↑/↓ move · type filter · Space/Enter select · ←/Esc back · Tab"
	}
	if r, ok := m.focusedSlotRow(); ok {
		allowAuto := r.meta.slot != setting.SlotRouter && r.meta.slot != setting.SlotImage
		parts := []string{"Enter/→ pick"}
		if m.canStepSlotEffort() {
			parts = []string{"Enter pick", "←/→ thinking"}
		}
		if allowAuto {
			parts = append(parts, "a auto")
		}
		if r.cfg.Strict && r.meta.slot != setting.SlotImage {
			parts = append(parts, "s strict")
		}
		if !r.cfg.IsZero() {
			parts = append(parts, "Bksp reset")
		}
		parts = append(parts, "Tab", "Esc")
		return strings.Join(parts, " · ")
	}
	return "Enter pick · Tab · Esc"
}

const rolesSplitMinW = 88

func (m *ModelPicker) renderSlotsSelectionDesc(th *theme.Theme, w int) []string {
	if w >= rolesSplitMinW {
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
	if len(m.slotRows) == 0 {
		return []string{"  " + th.Fg(th.Muted, "No configurable roles")}
	}
	if w < rolesSplitMinW {
		if m.slotPicker.active {
			return m.renderSlotPickerPane(th, w, bodyBudget, &m.slotPicker, true, false)
		}
		return m.renderSlotsListPane(th, w, bodyBudget, true)
	}

	leftW := min(54, max(48, (w*46)/100))
	if w-leftW-5 < 34 {
		leftW = max(38, w-39)
	}
	rightW := w - leftW - 5
	left := m.renderSlotsListPane(th, leftW, bodyBudget, !m.slotPicker.active)

	var right []string
	if m.slotPicker.active {
		right = m.renderSlotPickerPane(th, rightW, bodyBudget, &m.slotPicker, true, true)
	} else if r, ok := m.focusedSlotRow(); ok {
		rows, activeIdx := m.buildSlotPickerRowsFor(r.meta, "")
		if activeIdx < 0 {
			activeIdx = 0
		}
		preview := slotPickerState{
			meta:     r.meta,
			rows:     rows,
			selected: activeIdx,
		}
		right = m.renderSlotPickerPane(th, rightW, bodyBudget, &preview, false, true)
	}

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

func (m *ModelPicker) slotEffectiveStrict(slot setting.ModelSlot) bool {
	cfg := m.slotConfig(slot)
	if cfg.IsInherit() {
		return false
	}
	if cfg.Strict {
		return true
	}
	if parentSlot := setting.ParentModelSlot(slot); parentSlot != "" {
		pcfg := m.slotConfig(parentSlot)
		if !pcfg.IsZero() && !pcfg.IsInherit() && pcfg.Strict {
			return true
		}
	}
	return false
}

func (m *ModelPicker) renderSlotsListPane(th *theme.Theme, w, bodyBudget int, paneFocused bool) []string {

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

	const labelColW = 14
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

		case slotRowCurrent:
			paddedTitle := ansi.PadRight(ansi.Truncate(r.title, labelColW, "…"), labelColW)
			line := "    " + th.Fg(th.Focus, "◈") + "  " + th.Style().Fg(th.Muted).Bold().Render(paddedTitle) + "  " + th.Fg(th.Text, r.subtitle)
			body = append(body, ansi.Truncate(line, w, "…"))

		case slotRowSlot:
			label := r.meta.label
			if r.meta.indent {
				label = "  " + label
			}
			paddedLabel := ansi.PadRight(ansi.Truncate(label, labelColW, "…"), labelColW)
			dotText, dotStyle := "○", th.Style().Fg(th.Dim)
			if !r.cfg.IsZero() && !r.cfg.IsInherit() {
				dotText, dotStyle = "●", th.Style().Fg(th.Focus)
			}

			if isSel && paneFocused {
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: "   ", style: th.Style()},
					{text: dotText, style: dotStyle},
					{text: "  ", style: th.Style()},
					{text: paddedLabel, style: th.Style().Fg(th.TextBright).Bold()},
					{text: "  ", style: th.Style()},
				}
				spans = append(spans, m.slotValueSpans(r, true, th)...)
				body = append(body, renderSurfaceRow(th, w, spans...))
			} else if isSel {
				spans := []surfaceSpan{
					{text: "│", style: th.Style().Fg(th.Muted)},
					{text: "   ", style: th.Style()},
					{text: dotText, style: dotStyle},
					{text: "  ", style: th.Style()},
					{text: paddedLabel, style: th.Style().Fg(th.Text).Bold()},
					{text: "  ", style: th.Style()},
				}
				spans = append(spans, m.slotValueSpans(r, false, th)...)
				body = append(body, renderSurfaceRow(th, w, spans...))
			} else {
				valCell := m.renderSlotValueCell(r, false, th)
				overriding := !r.cfg.IsZero() && (!r.cfg.IsInherit() || m.childOverridesParent(r.meta.slot))
				lblStyle := th.Fg(th.Muted, paddedLabel)
				if overriding {
					lblStyle = th.Fg(th.Text, paddedLabel)
				}
				line := "    " + dotStyle.Render(dotText) + "  " + lblStyle + "  " + valCell
				body = append(body, ansi.Truncate(line, w, "…"))
			}
		}
		renderedEnd = i + 1
	}
	if renderedEnd < len(m.slotRows) && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}
	return body
}

func (m *ModelPicker) slotValueSpans(r slotListRow, isSel bool, th *theme.Theme) []surfaceSpan {
	cfg := r.cfg
	if r.meta.slot == setting.SlotImage {
		if cfg.IsZero() || cfg.IsInherit() || strings.TrimSpace(cfg.Model) == "" || setting.IsAutoModel(cfg.Model) {
			if len(m.autoCfg.ImageModels) == 0 {
				return []surfaceSpan{{text: "not configured", style: th.Style().Fg(th.Dim)}}
			}
			defName := strings.TrimSpace(m.autoCfg.DefaultImageModel)
			if defName == "" {
				defName = m.autoCfg.ImageModels[0].Name
			}
			return []surfaceSpan{{text: "auto · " + defName, style: th.Style().Fg(th.Dim)}}
		}
		disp := cfg.Model
		found := false
		for _, entry := range m.autoCfg.ImageModels {
			if strings.EqualFold(entry.Ref, cfg.Model) {
				disp = entry.Name
				found = true
				break
			}
		}
		if found {
			if isSel {
				return []surfaceSpan{{text: disp, style: th.Style().Fg(th.TextBright).Bold()}}
			}
			return []surfaceSpan{{text: disp, style: th.Style().Fg(th.Text)}}
		}
		return []surfaceSpan{
			{text: disp, style: th.Style().Fg(th.Warning)},
			{text: "  ", style: th.Style()},
			{text: "unverified", style: th.Style().Fg(th.Dim)},
		}
	}
	baseLabel := "Main"
	if m.autoCfg.DeskMode {
		baseLabel = "Desk"
	}
	if cfg.IsZero() {
		if r.meta.slot == setting.SlotDesk {
			return []surfaceSpan{{text: "user default", style: th.Style().Fg(th.Dim)}}
		}
		parentSlot := setting.ParentModelSlot(r.meta.slot)
		if parentSlot != "" {
			if pcfg := m.slotConfig(parentSlot); !pcfg.IsZero() && !pcfg.IsInherit() {
				short := m.formatSlotConfigShort(pcfg)
				return []surfaceSpan{{text: fmt.Sprintf("← %s (%s)", slotDisplayLabel(parentSlot), short), style: th.Style().Fg(th.Dim)}}
			}
		}
		return []surfaceSpan{{text: baseLabel, style: th.Style().Fg(th.Dim)}}
	}
	if cfg.IsInherit() {
		parentSlot := setting.ParentModelSlot(r.meta.slot)
		if parentSlot != "" {
			if pcfg := m.slotConfig(parentSlot); !pcfg.IsZero() && !pcfg.IsInherit() {
				return []surfaceSpan{{text: baseLabel + " (override)", style: th.Style().Fg(th.Muted)}}
			}
		}
		return []surfaceSpan{{text: baseLabel, style: th.Style().Fg(th.Dim)}}
	}
	if strings.TrimSpace(cfg.Model) == "" {
		base := baseLabel
		if parentSlot := setting.ParentModelSlot(r.meta.slot); parentSlot != "" {
			if pcfg := m.slotConfig(parentSlot); !pcfg.IsZero() && !pcfg.IsInherit() {
				base = fmt.Sprintf("← %s (%s)", slotDisplayLabel(parentSlot), m.formatSlotConfigShort(pcfg))
			}
		}
		spans := []surfaceSpan{{text: base, style: th.Style().Fg(th.Muted)}}
		if eff := strings.TrimSpace(cfg.Effort); eff != "" {
			spans = append(spans,
				surfaceSpan{text: "  ", style: th.Style()},
				surfaceSpan{text: "(" + eff + ")", style: th.Style().Fg(th.Focus)},
			)
		}
		if cfg.Strict {
			spans = append(spans,
				surfaceSpan{text: "  ", style: th.Style()},
				surfaceSpan{text: "strict", style: th.Style().Fg(th.Warning)},
			)
		}
		return spans
	}
	if setting.IsAutoModel(cfg.Model) {
		spans := []surfaceSpan{{text: "auto", style: th.Style().Fg(th.Focus).Bold()}}
		if len(m.autoCfg.Entries) == 0 {
			spans = append(spans,
				surfaceSpan{text: "  ", style: th.Style()},
				surfaceSpan{text: "pool empty", style: th.Style().Fg(th.Warning)},
			)
		} else {
			spans = append(spans,
				surfaceSpan{text: "  ", style: th.Style()},
				surfaceSpan{text: formatModelCount(len(m.autoCfg.Entries)), style: th.Style().Fg(th.Dim)},
			)
		}
		if cfg.Strict {
			spans = append(spans,
				surfaceSpan{text: "  ", style: th.Style()},
				surfaceSpan{text: "strict", style: th.Style().Fg(th.Warning)},
			)
		}
		return spans
	}

	disp, connected := m.formatModelRefShort(cfg.Model)
	var spans []surfaceSpan
	if connected {
		if isSel {
			spans = append(spans, surfaceSpan{text: disp, style: th.Style().Fg(th.TextBright).Bold()})
		} else {
			spans = append(spans, surfaceSpan{text: disp, style: th.Style().Fg(th.Text)})
		}
		if c, ok := m.findChoiceForModelRef(cfg.Model); ok && len(c.Efforts) > 0 {
			spans = append(spans, surfaceSpan{text: "  ", style: th.Style()})
			spans = append(spans, slotEffortSpans(cfg.Effort, c.Efforts, isSel, th)...)
		}
	} else {
		spans = append(spans,
			surfaceSpan{text: disp, style: th.Style().Fg(th.Warning)},
			surfaceSpan{text: "  ", style: th.Style()},
			surfaceSpan{text: "disconnected", style: th.Style().Fg(th.Dim)},
		)
		if cfg.Effort != "" {
			spans = append(spans,
				surfaceSpan{text: "  ", style: th.Style()},
				surfaceSpan{text: "(" + cfg.Effort + ")", style: th.Style().Fg(th.Dim)},
			)
		}
	}
	if cfg.Strict {
		spans = append(spans,
			surfaceSpan{text: "  ", style: th.Style()},
			surfaceSpan{text: "strict", style: th.Style().Fg(th.Warning)},
		)
	}
	return spans
}

func (m *ModelPicker) renderSlotValueCell(r slotListRow, isSel bool, th *theme.Theme) string {
	var b strings.Builder
	for _, sp := range m.slotValueSpans(r, isSel, th) {
		b.WriteString(sp.style.Render(sp.text))
	}
	return b.String()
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

func slotEffortSpans(current string, supported []string, focused bool, th *theme.Theme) []surfaceSpan {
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
			return []surfaceSpan{{text: label, style: th.Style().Fg(th.Dim)}}
		}
		return []surfaceSpan{{text: label, style: th.Style().Fg(th.Muted)}}
	}
	spans := make([]surfaceSpan, 0, 5)
	if !unknown && idx > 0 {
		spans = append(spans,
			surfaceSpan{text: "‹", style: th.Style().Fg(th.Focus)},
			surfaceSpan{text: " ", style: th.Style()},
		)
	}
	spans = append(spans, surfaceSpan{text: label, style: th.Style().Fg(th.TextBright)})
	if unknown || idx < len(options)-1 {
		spans = append(spans,
			surfaceSpan{text: " ", style: th.Style()},
			surfaceSpan{text: "›", style: th.Style().Fg(th.Focus)},
		)
	}
	return spans
}

func (m *ModelPicker) renderSlotPickerPane(th *theme.Theme, w, bodyBudget int, st *slotPickerState, focused, splitMode bool) []string {
	pad := ""
	if !splitMode {
		pad = "  "
	}
	title := st.meta.displayName()
	if st.meta.indent {
		title = st.meta.section + " · " + st.meta.label
	} else if st.meta.pickerName != "" {
		title = st.meta.pickerName + " (Default)"
	}
	titleStyle := th.Style().Fg(th.Muted).Bold()
	if focused {
		titleStyle = th.Style().Fg(th.TextBright).Bold()
	}
	header := pad + titleStyle.Render(title)
	if focused && !splitMode {
		header += "  " + th.Fg(th.Dim, "Esc back")
	} else if m.slotEffectiveStrict(st.meta.slot) {
		header += "  " + th.Fg(th.Warning, "· strict")
	} else if st.meta.desc != "" {
		header += "  " + th.Fg(th.Dim, strings.TrimSuffix(st.meta.desc, "."))
	}

	body := []string{ansi.Truncate(header, w, "…")}
	headerRows := 1
	if splitMode && bodyBudget >= 3 {
		body = append(body, "")
		headerRows = 2
	}

	if len(st.rows) == 0 {
		if len(body) < bodyBudget {
			body = append(body, pad+"  "+th.Fg(th.Muted, "No matching models"))
		}
		return body
	}
	listBudget := max(1, bodyBudget-headerRows)
	if st.scroll < 0 {
		st.scroll = 0
	}
	if st.scroll >= len(st.rows) {
		st.scroll = max(0, len(st.rows)-1)
	}
	if st.selected < st.scroll {
		st.scroll = st.selected
	}
	top := st.selected
	for top > 0 && !st.rows[top-1].focusable() {
		top--
	}
	if top < st.scroll {
		st.scroll = top
	}
	for st.scroll > 0 {
		need := len(st.rows) - (st.scroll - 1)
		if st.scroll-1 > 0 && listBudget > 1 {
			need++
		}
		if need <= listBudget {
			st.scroll--
		} else {
			break
		}
	}
	for st.scroll < st.selected {
		used := 0
		if st.scroll > 0 && listBudget > 1 {
			used++
		}
		used += st.selected - st.scroll + 1
		if st.selected < len(st.rows)-1 && listBudget > 1 {
			used++
		}
		if used <= listBudget {
			break
		}
		st.scroll++
	}

	if st.scroll > 0 && listBudget > 1 && len(body) < bodyBudget {
		body = append(body, pad+"  "+th.Fg(th.Dim, "↑ more above"))
	}

	nameColW := 18
	for _, r := range st.rows {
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

	renderedEnd := st.scroll
	for i := st.scroll; i < len(st.rows); i++ {
		reserveBelow := 0
		if i < len(st.rows)-1 && listBudget > 1 {
			reserveBelow = 1
		}
		if len(body)-headerRows+1+reserveBelow > listBudget && i > st.scroll {
			break
		}
		r := st.rows[i]
		isSel := focused && i == st.selected

		switch r.kind {
		case slotPickHeader:
			body = append(body, ansi.Truncate(pad+th.Style().Fg(th.Muted).Bold().Render(r.title), w, "…"))

		case slotPickInheritParent, slotPickFollowMain, slotPickAuto:
			bulletText, bulletStyle := "○", th.Style().Fg(th.Dim)
			if r.active {
				bulletText, bulletStyle = "●", th.Style().Fg(th.Focus)
			}
			if isSel {
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: pad + " ", style: th.Style()},
					{text: bulletText, style: bulletStyle},
					{text: "  ", style: th.Style()},
					{text: r.title, style: th.Style().Fg(th.TextBright).Bold()},
				}
				if r.subtitle != "" {
					spans = append(spans,
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: r.subtitle, style: th.Style().Fg(th.Muted)},
					)
				}
				body = append(body, renderSurfaceRow(th, w, spans...))
			} else {
				titleStyle := th.Fg(th.Muted, r.title)
				if focused || r.active {
					titleStyle = th.Fg(th.Text, r.title)
				}
				if r.kind == slotPickAuto {
					titleStyle = th.Style().Fg(th.Focus).Bold().Render(r.title)
				}
				line := pad + "  " + bulletStyle.Render(bulletText) + "  " + titleStyle + "  " + th.Fg(th.Dim, r.subtitle)
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case slotPickModel:
			bulletText, bulletStyle := "○", th.Style().Fg(th.Dim)
			if r.active {
				bulletText, bulletStyle = "●", th.Style().Fg(th.Focus)
			}
			name := r.choice.Display
			if name == "" {
				name = r.choice.ModelID
			}
			padded := ansi.PadRight(ansi.Truncate(name, nameColW, "…"), nameColW)
			winText := fmt.Sprintf("%5s", formatWindowColumn(r.choice.ContextWindow))
			if r.subtitle != "" {
				winText = r.subtitle
			}
			if isSel {
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: pad + " ", style: th.Style()},
					surfaceSpan{text: bulletText, style: bulletStyle},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: padded, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: winText, style: th.Style().Fg(th.Dim)},
				))
			} else {
				nameStyle := th.Fg(th.Muted, padded)
				if focused || r.active {
					nameStyle = th.Fg(th.Text, padded)
				}
				line := pad + "  " + bulletStyle.Render(bulletText) + "  " + nameStyle + "  " + th.Fg(th.Dim, winText)
				body = append(body, ansi.Truncate(line, w, "…"))
			}
		}
		renderedEnd = i + 1
	}
	if renderedEnd < len(st.rows) && listBudget > 1 && len(body) < bodyBudget {
		body = append(body, pad+"  "+th.Fg(th.Dim, "↓ more below"))
	}
	return body
}

func cloneSlotMap(src map[setting.ModelSlot]setting.ModelConfig) map[setting.ModelSlot]setting.ModelConfig {
	if len(src) == 0 {
		return nil
	}
	return maps.Clone(src)
}
