package overlay

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

const (
	modelTabModels = 0
	modelTabAuto   = 1
	modelTabSlots  = 2
)

var modelPickerTabs = []string{"Models", "Auto", "Roles"}

// AutoPoolConfig carries the current settings.auto pool, active main model
// summary, and per-slot assignments rendered across the /models tabs.
type AutoPoolConfig struct {
	Entries               []setting.AutoModelEntry
	DeskMode              bool
	MainActive            bool
	MainSlotAuto          bool
	SubagentAuto          bool
	MainLabel             string
	ActiveModel           string
	RoutingStats          string
	AutoInstruction       string
	AutoInstructionSource string
	AutoInstructionCustom string
	Slots                 map[setting.ModelSlot]setting.ModelConfig
	ImageModels           []llm.ImageModelEntry
	DefaultImageModel     string
}

type autoRowKind int

var routerSlotMeta = slotMeta{
	slot:  setting.SlotFast,
	label: "Fast model (System 1)",
	desc:  "Fast System 1 model for Auto quick replies, steering, and routing.",
}

const (
	autoRowSection autoRowKind = iota
	autoRowProvider
	autoRowModel
	autoRowEmpty
)

type autoConfigRowKind int

const (
	autoConfigSection autoConfigRowKind = iota
	autoConfigActivate
	autoConfigRouter
	autoConfigPoolModel
	autoConfigAddModels
	autoConfigInstruction
)

type autoConfigRow struct {
	kind     autoConfigRowKind
	title    string
	subtitle string
	entry    setting.AutoModelEntry
}

func (r autoConfigRow) focusable() bool {
	return r.kind != autoConfigSection
}

type autoListRow struct {
	kind          autoRowKind
	groupKey      string
	title         string
	subtitle      string
	choice        ModelChoice
	ref           string
	checked       bool
	disconnected  bool
	collapsed     bool
	modelCount    int
	selectedCount int
	efforts       []string // active efforts for this model in the pool
	allEfforts    []string // supported efforts reported by the model
	providerLbl   string
}

func (r autoListRow) focusable() bool {
	return (r.kind == autoRowProvider && r.groupKey != "") || r.kind == autoRowModel
}

func (m *ModelPicker) SetAutoConfig(cfg AutoPoolConfig) {
	cfg.Entries = cloneAutoEntries(cfg.Entries)
	cfg.Slots = cloneSlotMap(cfg.Slots)
	if cfg.SubagentAuto {
		if cfg.Slots == nil {
			cfg.Slots = make(map[setting.ModelSlot]setting.ModelConfig)
		}
		if cfg.Slots[setting.SlotSubagent].IsZero() {
			cfg.Slots[setting.SlotSubagent] = setting.ModelConfig{Model: setting.AutoRouteName}
		}
	}
	m.autoCfg = cfg
	m.rebuildRows(!m.interacted)
	m.rebuildAutoRows("")
	m.rebuildAutoConfigRows()
	m.rebuildSlotRows()
	if m.slotPicker.active {
		m.rebuildSlotPickerRows(false)
	}
	m.Changed()
}

func cloneAutoEntries(entries []setting.AutoModelEntry) []setting.AutoModelEntry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]setting.AutoModelEntry, len(entries))
	for i, e := range entries {
		out[i] = e.Clone()
	}
	return out
}

func canonicalChoiceRef(c ModelChoice) string {
	return llm.FormatModelRef(llm.ProviderID(c.ProviderID), llm.AuthMethod(c.AuthMethod), c.ModelID)
}

func autoEntryMatchesChoice(entry setting.AutoModelEntry, c ModelChoice) bool {
	parsed, err := llm.ParseModelRef(entry.Model)
	if err != nil || parsed.ModelID == "" {
		return strings.EqualFold(strings.TrimSpace(entry.Model), c.ModelID)
	}
	if !strings.EqualFold(parsed.ModelID, c.ModelID) {
		return false
	}
	if parsed.Provider != "" && !strings.EqualFold(string(parsed.Provider), c.ProviderID) {
		return false
	}
	if parsed.AuthMethod != "" && c.AuthMethod != "" && !strings.EqualFold(string(parsed.AuthMethod), c.AuthMethod) {
		return false
	}
	return true
}

func (m *ModelPicker) findAutoEntryIndex(c ModelChoice) int {
	for i, e := range m.autoCfg.Entries {
		if autoEntryMatchesChoice(e, c) {
			return i
		}
	}
	return -1
}

func (m *ModelPicker) resolveAutoEntryChoice(entry setting.AutoModelEntry) (ModelChoice, string, bool) {
	for _, c := range m.choices {
		if autoEntryMatchesChoice(entry, c) {
			prov, am, ok := m.findAuthMeta(c.ProviderID, llm.AuthMethod(c.AuthMethod))
			lbl := c.ProviderName
			if ok {
				lbl = prov.Name
				if len(prov.AuthMethods) > 1 || am.AuthMethod != llm.AuthAPIKey {
					lbl += " · " + am.DisplayName
				}
			}
			return c, lbl, true
		}
	}
	return ModelChoice{}, "", false
}

func (m *ModelPicker) OpenAutoTab() {
	m.switchToAutoTab("")
}

func (m *ModelPicker) switchToAutoTab(focusRef string) {
	m.activeTab = modelTabAuto
	if focusRef != "" {
		m.autoQuery = nil
		m.autoPoolFocused = true
	} else {
		m.autoPoolFocused = false
	}
	m.autoChipIdx = -1
	m.autoScroll = 0
	m.rebuildAutoRows(focusRef)
	m.rebuildAutoConfigRows()
	m.Changed()
}

func (m *ModelPicker) countDisconnectedAutoEntries() int {
	if len(m.autoCfg.Entries) == 0 {
		return 0
	}
	matched := make(map[int]bool, len(m.autoCfg.Entries))
	for _, c := range m.choices {
		if idx := m.findAutoEntryIndex(c); idx >= 0 {
			matched[idx] = true
		}
	}
	return len(m.autoCfg.Entries) - len(matched)
}

func (m *ModelPicker) rebuildAutoRows(focusRef string) {
	prevKind := autoRowEmpty
	prevRef := ""
	prevGroupKey := ""
	if focusRef == "" && m.autoSelected >= 0 && m.autoSelected < len(m.autoRows) {
		prevKind = m.autoRows[m.autoSelected].kind
		prevRef = m.autoRows[m.autoSelected].ref
		prevGroupKey = m.autoRows[m.autoSelected].groupKey
	}

	q := strings.ToLower(strings.TrimSpace(string(m.autoQuery)))

	m.autoRows = m.autoRows[:0]

	poolSubtitle := m.autoUsedBySummary()
	if len(m.autoCfg.Entries) > 0 {
		poolSubtitle = fmt.Sprintf("%d selected · %s", len(m.autoCfg.Entries), poolSubtitle)
	}
	m.autoRows = append(m.autoRows, autoListRow{
		kind:     autoRowSection,
		title:    "Auto Pool",
		subtitle: poolSubtitle,
	})

	type poolGroup struct {
		key    string
		header string
		models []ModelChoice
	}
	groupMap := make(map[string]*poolGroup)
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
		if q != "" {
			hay := strings.ToLower(c.Display + " " + c.ModelID + " " + c.ProviderID + " " + hdr + " " + canonicalChoiceRef(c))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		key := c.ProviderID
		if normAuth != "" {
			key += ":" + string(normAuth)
		}
		g, exists := groupMap[key]
		if !exists {
			g = &poolGroup{key: key, header: hdr}
			groupMap[key] = g
			groupOrder = append(groupOrder, key)
		}
		g.models = append(g.models, c)
	}
	sort.Strings(groupOrder)

	if focusRef != "" && len(m.autoCollapsedProviders) > 0 {
		wantEntry := setting.AutoModelEntry{Model: focusRef}
		for _, key := range groupOrder {
			for _, c := range groupMap[key].models {
				if strings.EqualFold(canonicalChoiceRef(c), focusRef) || autoEntryMatchesChoice(wantEntry, c) {
					delete(m.autoCollapsedProviders, key)
					break
				}
			}
		}
	}

	matchedEntries := make(map[int]bool, len(m.autoCfg.Entries))
	for _, c := range m.choices {
		if idx := m.findAutoEntryIndex(c); idx >= 0 {
			matchedEntries[idx] = true
		}
	}

	var disconnectedRows []autoListRow
	for idx, entry := range m.autoCfg.Entries {
		if matchedEntries[idx] {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(entry.Model), q) {
			continue
		}
		disconnectedRows = append(disconnectedRows, autoListRow{
			kind:         autoRowModel,
			choice:       ModelChoice{ModelID: entry.Model, Display: entry.Model},
			ref:          entry.Model,
			checked:      true,
			disconnected: true,
			efforts:      append([]string(nil), entry.Efforts...),
		})
	}

	if len(groupOrder) == 0 && len(disconnectedRows) == 0 {
		emptyMsg := "Connect at least one provider in the Models tab first."
		if q != "" {
			emptyMsg = "No models match the filter."
		}
		m.autoRows = append(m.autoRows, autoListRow{
			kind:  autoRowEmpty,
			title: emptyMsg,
		})
	} else {
		for _, key := range groupOrder {
			g := groupMap[key]
			selCount := 0
			for _, c := range g.models {
				if idx := m.findAutoEntryIndex(c); idx >= 0 {
					selCount++
				}
			}
			collapsed := q == "" && m.autoCollapsedProviders[key]
			m.autoRows = append(m.autoRows, autoListRow{
				kind:          autoRowProvider,
				groupKey:      key,
				title:         g.header,
				modelCount:    len(g.models),
				selectedCount: selCount,
				collapsed:     collapsed,
			})
			if collapsed {
				continue
			}
			for _, c := range g.models {
				ref := canonicalChoiceRef(c)
				idx := m.findAutoEntryIndex(c)
				var activeEffs []string
				if idx >= 0 {
					activeEffs = append([]string(nil), m.autoCfg.Entries[idx].Efforts...)
				}
				m.autoRows = append(m.autoRows, autoListRow{
					kind:        autoRowModel,
					choice:      c,
					ref:         ref,
					checked:     idx >= 0,
					efforts:     activeEffs,
					allEfforts:  append([]string(nil), c.Efforts...),
					providerLbl: g.header,
				})
			}
		}
		if len(disconnectedRows) > 0 {
			m.autoRows = append(m.autoRows, autoListRow{
				kind:  autoRowProvider,
				title: "Disconnected (Enter to remove)",
			})
			m.autoRows = append(m.autoRows, disconnectedRows...)
		}
	}

	target := -1
	if focusRef != "" {
		wantEntry := setting.AutoModelEntry{Model: focusRef}
		for i, r := range m.autoRows {
			if r.kind == autoRowModel && (strings.EqualFold(r.ref, focusRef) || autoEntryMatchesChoice(wantEntry, r.choice)) {
				target = i
				break
			}
		}
	}
	if target < 0 && prevKind != autoRowEmpty {
		for i, r := range m.autoRows {
			if r.kind != prevKind {
				continue
			}
			switch prevKind {
			case autoRowModel:
				if r.ref == prevRef {
					target = i
				}
			case autoRowProvider:
				if r.groupKey == prevGroupKey {
					target = i
				}
			}
			if target >= 0 {
				break
			}
		}
	}
	if target < 0 {
		for i, r := range m.autoRows {
			if r.kind == autoRowModel {
				target = i
				break
			}
		}
	}
	if target < 0 {
		for i, r := range m.autoRows {
			if r.focusable() {
				target = i
				break
			}
		}
	}
	if target < 0 {
		target = 0
	}
	m.autoSelected = target
	if m.autoSelected >= 0 && m.autoSelected < len(m.autoRows) {
		r := m.autoRows[m.autoSelected]
		if !r.checked || len(r.allEfforts) == 0 || m.autoChipIdx >= len(r.allEfforts) {
			m.autoChipIdx = -1
		}
	} else {
		m.autoChipIdx = -1
	}
}

func (m *ModelPicker) rebuildAutoConfigRows() {
	var prevKind autoConfigRowKind
	prevModel := ""
	hasPrev := false
	if m.autoConfigSelected >= 0 && m.autoConfigSelected < len(m.autoConfigRows) {
		prev := m.autoConfigRows[m.autoConfigSelected]
		prevKind = prev.kind
		prevModel = prev.entry.Model
		hasPrev = true
	}

	m.autoConfigRows = m.autoConfigRows[:0]
	m.autoConfigRows = append(m.autoConfigRows,
		autoConfigRow{kind: autoConfigActivate, title: "Use Auto"},
		autoConfigRow{kind: autoConfigSection, title: "Fast model (System 1)"},
		autoConfigRow{kind: autoConfigRouter, title: "Model"},
	)

	poolSub := "none"
	if n := len(m.autoCfg.Entries); n > 0 {
		poolSub = fmt.Sprintf("%d selected", n)
	}
	m.autoConfigRows = append(m.autoConfigRows, autoConfigRow{
		kind:     autoConfigSection,
		title:    "Reasoning models (System 2)",
		subtitle: poolSub,
	})
	for _, entry := range m.autoCfg.Entries {
		m.autoConfigRows = append(m.autoConfigRows, autoConfigRow{
			kind:  autoConfigPoolModel,
			entry: entry,
		})
	}
	m.autoConfigRows = append(m.autoConfigRows, autoConfigRow{
		kind:  autoConfigAddModels,
		title: "Add / edit models",
	})

	instSub := "default"
	if src := strings.TrimSpace(m.autoCfg.AutoInstructionSource); src != "" {
		instSub = src
	}
	m.autoConfigRows = append(m.autoConfigRows,
		autoConfigRow{
			kind:     autoConfigSection,
			title:    "Switch rule",
			subtitle: "Fast → Reasoning · " + instSub,
		},
		autoConfigRow{
			kind:  autoConfigInstruction,
			title: "Switch rule",
		},
	)

	target := -1
	if hasPrev {
		for i, r := range m.autoConfigRows {
			if r.kind != prevKind {
				continue
			}
			if prevKind == autoConfigPoolModel && !strings.EqualFold(r.entry.Model, prevModel) {
				continue
			}
			target = i
			break
		}
	}
	if target < 0 {
		for i, r := range m.autoConfigRows {
			if r.focusable() {
				target = i
				break
			}
		}
	}
	if target < 0 {
		target = 0
	}
	m.autoConfigSelected = target
}

func (m *ModelPicker) handleAutoTabKey(k term.KeyEvent) bool {
	if m.autoInstEditing {
		return m.handleAutoInstructionKey(k)
	}
	if m.slotPicker.active && m.slotPicker.meta.slot == setting.SlotFast {
		return m.handleSlotPickerKey(k)
	}
	if !m.autoPoolFocused {
		return m.handleAutoConfigKey(k)
	}
	switch k.Code {
	case term.KeyEscape:
		if len(m.autoQuery) > 0 {
			m.autoQuery = nil
			m.autoScroll = 0
			m.autoChipIdx = -1
			m.rebuildAutoRows("")
			m.Changed()
			return true
		}
		m.autoPoolFocused = false
		m.autoChipIdx = -1
		m.Changed()
		return true

	case term.KeyTab:
		m.autoPoolFocused = false
		if len(m.autoQuery) > 0 {
			m.autoQuery = nil
			m.autoScroll = 0
			m.autoChipIdx = -1
			m.rebuildAutoRows("")
		}
		if k.Mod.Has(term.ModShift) {
			m.cycleTab(-1)
		} else {
			m.cycleTab(1)
		}
		return true

	case term.KeyUp:
		m.moveAutoSelection(-1)
		return true

	case term.KeyDown:
		m.moveAutoSelection(1)
		return true

	case term.KeyBackspace:
		if len(m.autoQuery) > 0 {
			m.autoQuery = m.autoQuery[:len(m.autoQuery)-1]
			m.autoScroll = 0
			m.autoChipIdx = -1
			m.rebuildAutoRows("")
			m.Changed()
		}
		return true

	case term.KeyRight:
		if m.autoSelected >= 0 && m.autoSelected < len(m.autoRows) {
			r := m.autoRows[m.autoSelected]
			if r.kind == autoRowProvider && r.collapsed && r.groupKey != "" && strings.TrimSpace(string(m.autoQuery)) == "" {
				m.setAutoProviderCollapsed(r.groupKey, false)
				return true
			}
			if r.kind == autoRowModel && r.checked && len(r.allEfforts) > 0 {
				if m.autoChipIdx < len(r.allEfforts)-1 {
					m.autoChipIdx++
					m.Changed()
				}
			}
		}
		return true

	case term.KeyLeft:
		if m.autoSelected >= 0 && m.autoSelected < len(m.autoRows) {
			r := m.autoRows[m.autoSelected]
			if r.kind == autoRowProvider && !r.collapsed && r.groupKey != "" && strings.TrimSpace(string(m.autoQuery)) == "" {
				m.setAutoProviderCollapsed(r.groupKey, true)
				return true
			}
		}
		if m.autoChipIdx >= 0 {
			m.autoChipIdx--
			m.Changed()
		}
		return true

	case term.KeyEnter:
		m.activateAutoRow()
		return true

	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return true
		}
		if k.Rune == ' ' && (m.autoChipIdx >= 0 || strings.TrimSpace(string(m.autoQuery)) == "") {
			m.activateAutoRow()
			return true
		}
		m.autoQuery = append(m.autoQuery, k.Rune)
		m.autoScroll = 0
		m.autoChipIdx = -1
		m.rebuildAutoRows("")
		m.Changed()
		return true
	}
	return true
}

func (m *ModelPicker) handleAutoConfigKey(k term.KeyEvent) bool {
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
		m.moveAutoConfigSelection(-1)
		return true
	case term.KeyDown:
		m.moveAutoConfigSelection(1)
		return true
	case term.KeyEnter:
		m.activateAutoConfigRow()
		return true
	case term.KeyLeft:
		if m.autoConfigSelected >= 0 && m.autoConfigSelected < len(m.autoConfigRows) &&
			m.autoConfigRows[m.autoConfigSelected].kind == autoConfigRouter {
			m.stepRouterEffort(-1)
		}
		return true
	case term.KeyRight:
		if m.autoConfigSelected >= 0 && m.autoConfigSelected < len(m.autoConfigRows) {
			switch m.autoConfigRows[m.autoConfigSelected].kind {
			case autoConfigActivate:
				return true
			case autoConfigRouter:
				if m.canStepRouterEffort() {
					m.stepRouterEffort(1)
					return true
				}
			}
		}
		m.activateAutoConfigRow()
		return true
	case term.KeyBackspace, term.KeyDelete:
		if m.autoConfigSelected >= 0 && m.autoConfigSelected < len(m.autoConfigRows) {
			r := m.autoConfigRows[m.autoConfigSelected]
			switch r.kind {
			case autoConfigRouter:
				if !m.slotConfig(setting.SlotFast).IsZero() {
					m.applySlotConfig(setting.SlotFast, setting.ModelConfig{})
				}
			case autoConfigPoolModel:
				m.removeAutoPoolByRef(r.entry.Model)
			case autoConfigInstruction:
				if strings.TrimSpace(m.autoCfg.AutoInstructionCustom) != "" || m.autoCfg.AutoInstructionSource == "settings.json" {
					m.applyAutoInstruction("")
				}
			}
		}
		return true
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) && k.Rune == ' ' {
			m.activateAutoConfigRow()
		}
		return true
	}
	return true
}

func (m *ModelPicker) moveAutoConfigSelection(step int) {
	n := len(m.autoConfigRows)
	if n == 0 {
		return
	}
	cur := m.autoConfigSelected
	for range n {
		cur = (cur + step + n) % n
		if m.autoConfigRows[cur].focusable() {
			m.autoConfigSelected = cur
			m.Changed()
			return
		}
	}
}

func (m *ModelPicker) activateAutoConfigRow() {
	if m.autoConfigSelected < 0 || m.autoConfigSelected >= len(m.autoConfigRows) {
		return
	}
	r := m.autoConfigRows[m.autoConfigSelected]
	switch r.kind {
	case autoConfigActivate:
		if m.autoCfg.MainActive {
			if m.callbacks.OnDeactivateAuto != nil {
				m.callbacks.OnDeactivateAuto()
			}
		} else if m.callbacks.OnActivateAuto != nil {
			m.callbacks.OnActivateAuto()
		}
	case autoConfigRouter:
		m.openSlotPicker(routerSlotMeta)
	case autoConfigPoolModel:
		m.autoPoolFocused = true
		m.autoQuery = nil
		m.autoChipIdx = -1
		m.rebuildAutoRows(r.entry.Model)
		m.Changed()
	case autoConfigAddModels:
		m.autoPoolFocused = true
		m.autoChipIdx = -1
		m.Changed()
	case autoConfigInstruction:
		m.autoInstEditing = true
		initial := strings.TrimSpace(m.autoCfg.AutoInstructionCustom)
		if initial == "" {
			initial = strings.TrimSpace(m.autoCfg.AutoInstruction)
		}
		m.autoInstOriginal = initial
		m.autoInstBuf = []rune(initial)
		m.autoInstCursor = len(m.autoInstBuf)
		m.Changed()
	}
}

func (m *ModelPicker) handleAutoInstructionKey(k term.KeyEvent) bool {
	pos := max(0, min(m.autoInstCursor, len(m.autoInstBuf)))
	switch k.Code {
	case term.KeyEscape:
		m.autoInstEditing = false
		m.autoInstBuf = nil
		m.autoInstCursor = 0
		m.autoInstOriginal = ""
		m.Changed()
		return true
	case term.KeyEnter:
		next := strings.TrimSpace(string(m.autoInstBuf))
		orig := m.autoInstOriginal
		m.autoInstEditing = false
		m.autoInstBuf = nil
		m.autoInstCursor = 0
		m.autoInstOriginal = ""
		if next == orig {
			m.Changed()
			return true
		}
		m.applyAutoInstruction(next)
		return true
	case term.KeyLeft:
		if pos > 0 {
			m.autoInstCursor = pos - 1
			m.Changed()
		}
		return true
	case term.KeyRight:
		if pos < len(m.autoInstBuf) {
			m.autoInstCursor = pos + 1
			m.Changed()
		}
		return true
	case term.KeyHome:
		m.autoInstCursor = 0
		m.Changed()
		return true
	case term.KeyEnd:
		m.autoInstCursor = len(m.autoInstBuf)
		m.Changed()
		return true
	case term.KeyBackspace:
		if pos > 0 {
			m.autoInstBuf = slices.Delete(m.autoInstBuf, pos-1, pos)
			m.autoInstCursor = pos - 1
			m.Changed()
		}
		return true
	case term.KeyDelete:
		if pos < len(m.autoInstBuf) {
			m.autoInstBuf = slices.Delete(m.autoInstBuf, pos, pos+1)
			m.Changed()
		}
		return true
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) {
			switch k.Rune {
			case 'a', 'A':
				m.autoInstCursor = 0
				m.Changed()
			case 'e', 'E':
				m.autoInstCursor = len(m.autoInstBuf)
				m.Changed()
			case 'u', 'U':
				if pos > 0 {
					m.autoInstBuf = slices.Delete(m.autoInstBuf, 0, pos)
					m.autoInstCursor = 0
				} else {
					m.autoInstBuf = nil
					m.autoInstCursor = 0
				}
				m.Changed()
			case 'k', 'K':
				if pos < len(m.autoInstBuf) {
					m.autoInstBuf = m.autoInstBuf[:pos]
					m.Changed()
				}
			}
			return true
		}
		if k.Mod.Has(term.ModAlt) {
			return true
		}
		m.autoInstBuf = slices.Insert(m.autoInstBuf, pos, k.Rune)
		m.autoInstCursor = pos + 1
		m.Changed()
		return true
	}
	return true
}

func (m *ModelPicker) applyAutoInstruction(instruction string) {
	instruction = strings.TrimSpace(instruction)
	m.autoCfg.AutoInstructionCustom = instruction
	if instruction == "" {
		if m.autoCfg.AutoInstructionSource == "settings.json" {
			m.autoCfg.AutoInstructionSource = ""
			m.autoCfg.AutoInstruction = llm.DefaultAutoRoutingInstruction
		}
	} else if m.autoCfg.AutoInstructionSource == "" || m.autoCfg.AutoInstructionSource == "settings.json" {
		m.autoCfg.AutoInstruction = instruction
		m.autoCfg.AutoInstructionSource = "settings.json"
	}
	m.rebuildAutoConfigRows()
	if m.callbacks.OnUpdateAutoInstruction != nil {
		m.callbacks.OnUpdateAutoInstruction(instruction)
	}
	m.Changed()
}

func (m *ModelPicker) canStepRouterEffort() bool {
	cfg := m.slotConfig(setting.SlotFast)
	if cfg.IsZero() || cfg.IsInherit() || setting.IsAutoModel(cfg.Model) {
		return false
	}
	c, found := m.findChoiceForModelRef(cfg.Model)
	return found && len(c.Efforts) > 0
}

func (m *ModelPicker) stepRouterEffort(dir int) {
	cfg := m.slotConfig(setting.SlotFast)
	if cfg.IsZero() || cfg.IsInherit() || setting.IsAutoModel(cfg.Model) {
		return
	}
	c, found := m.findChoiceForModelRef(cfg.Model)
	if !found || len(c.Efforts) == 0 {
		return
	}
	options := make([]string, 0, len(c.Efforts)+1)
	options = append(options, "")
	options = append(options, c.Efforts...)
	idx := slices.Index(options, strings.ToLower(strings.TrimSpace(cfg.Effort)))
	if idx < 0 {
		idx = 0
	}
	nextIdx := idx + dir
	if nextIdx < 0 || nextIdx >= len(options) {
		return
	}
	next := cfg
	next.Effort = options[nextIdx]
	m.applySlotConfig(setting.SlotFast, next)
}

func (m *ModelPicker) moveAutoSelection(step int) {
	n := len(m.autoRows)
	if n == 0 {
		return
	}
	cur := m.autoSelected
	for range n {
		cur = (cur + step + n) % n
		if m.autoRows[cur].focusable() {
			m.autoSelected = cur
			m.autoChipIdx = -1
			m.Changed()
			return
		}
	}
}

func (m *ModelPicker) activateAutoRow() {
	if m.autoSelected < 0 || m.autoSelected >= len(m.autoRows) {
		return
	}
	row := m.autoRows[m.autoSelected]
	switch row.kind {
	case autoRowProvider:
		if row.groupKey != "" && strings.TrimSpace(string(m.autoQuery)) == "" {
			m.setAutoProviderCollapsed(row.groupKey, !row.collapsed)
		}
	case autoRowModel:
		if row.disconnected {
			m.removeAutoPoolByRef(row.ref)
			return
		}
		if row.checked && m.autoChipIdx >= 0 && m.autoChipIdx < len(row.allEfforts) {
			m.toggleAutoModelEffort(row.choice, row.allEfforts[m.autoChipIdx])
			return
		}
		m.toggleAutoPoolModel(row.choice)
	}
}

func (m *ModelPicker) setAutoProviderCollapsed(key string, collapsed bool) {
	if key == "" {
		return
	}
	if m.autoCollapsedProviders == nil {
		m.autoCollapsedProviders = make(map[string]bool)
	}
	if collapsed {
		m.autoCollapsedProviders[key] = true
	} else {
		delete(m.autoCollapsedProviders, key)
	}
	m.rebuildAutoRows("")
	m.Changed()
}

func (m *ModelPicker) removeAutoPoolByRef(ref string) {
	entries := cloneAutoEntries(m.autoCfg.Entries)
	filtered := entries[:0]
	for _, e := range entries {
		if !strings.EqualFold(strings.TrimSpace(e.Model), strings.TrimSpace(ref)) {
			filtered = append(filtered, e)
		}
	}
	if len(filtered) == 0 {
		filtered = nil
	}
	m.autoCfg.Entries = filtered
	m.autoChipIdx = -1
	m.rebuildAutoRows("")
	m.rebuildAutoConfigRows()
	m.rebuildRows(false)
	if m.callbacks.OnUpdateAutoPool != nil {
		m.callbacks.OnUpdateAutoPool(cloneAutoEntries(filtered))
	}
	m.Changed()
}

func (m *ModelPicker) toggleAutoPoolModel(c ModelChoice) {
	idx := m.findAutoEntryIndex(c)
	entries := cloneAutoEntries(m.autoCfg.Entries)
	if idx >= 0 {
		entries = append(entries[:idx], entries[idx+1:]...)
		m.autoChipIdx = -1
	} else {
		entries = append(entries, setting.AutoModelEntry{
			Model: canonicalChoiceRef(c),
		})
	}
	m.autoCfg.Entries = entries
	m.rebuildAutoRows("")
	m.rebuildAutoConfigRows()
	m.rebuildRows(false)
	if m.callbacks.OnUpdateAutoPool != nil {
		m.callbacks.OnUpdateAutoPool(cloneAutoEntries(entries))
	}
	m.Changed()
}

func (m *ModelPicker) toggleAutoModelEffort(c ModelChoice, eff string) {
	idx := m.findAutoEntryIndex(c)
	if idx < 0 {
		return
	}
	entries := cloneAutoEntries(m.autoCfg.Entries)
	cur := entries[idx].Efforts
	if slices.Contains(cur, eff) {
		var next []string
		for _, e := range cur {
			if e != eff {
				next = append(next, e)
			}
		}
		entries[idx].Efforts = next
	} else {
		set := make(map[string]bool, len(cur)+1)
		for _, e := range cur {
			set[e] = true
		}
		set[eff] = true
		var ordered []string
		for _, sup := range c.Efforts {
			if set[sup] {
				ordered = append(ordered, sup)
			}
		}
		entries[idx].Efforts = ordered
	}
	m.autoCfg.Entries = entries
	m.rebuildAutoRows("")
	m.rebuildAutoConfigRows()
	m.rebuildRows(false)
	if m.callbacks.OnUpdateAutoPool != nil {
		m.callbacks.OnUpdateAutoPool(cloneAutoEntries(entries))
	}
	m.Changed()
}

func (m *ModelPicker) autoFooterHints() string {
	if m.autoInstEditing {
		return "←/→ move · Enter save · Ctrl+U clear · Esc cancel"
	}
	if m.slotPicker.active && m.slotPicker.meta.slot == setting.SlotFast {
		return m.slotsFooterHints()
	}
	if !m.autoPoolFocused {
		if m.autoConfigSelected >= 0 && m.autoConfigSelected < len(m.autoConfigRows) {
			switch m.autoConfigRows[m.autoConfigSelected].kind {
			case autoConfigActivate:
				if m.autoCfg.MainActive {
					return "Space/Enter disable Auto · ↑/↓ configure · Tab · Esc"
				}
				return "Space/Enter enable Auto · ↑/↓ configure · Tab · Esc"
			case autoConfigRouter:
				if !m.slotConfig(setting.SlotFast).IsZero() {
					if m.canStepRouterEffort() {
						return "Enter pick · ←/→ thinking · Bksp clear · Tab · Esc"
					}
					return "Enter/→ pick · Bksp clear · Tab · Esc"
				}
				return "Enter/→ pick fast model · Tab · Esc"
			case autoConfigPoolModel:
				return "Enter/→ edit efforts · Bksp remove · Tab · Esc"
			case autoConfigAddModels:
				return "Enter/→ edit models · Tab · Esc"
			case autoConfigInstruction:
				if strings.TrimSpace(m.autoCfg.AutoInstructionCustom) != "" || m.autoCfg.AutoInstructionSource == "settings.json" {
					return "Enter/→ edit · Bksp reset default · Tab · Esc"
				}
				return "Enter/→ edit switch rule · Tab · Esc"
			}
		}
		return "↑/↓ move · Enter/→ edit · Tab · Esc"
	}
	filtering := strings.TrimSpace(string(m.autoQuery)) != ""
	escHint := "Esc back"
	if len(m.autoQuery) > 0 {
		escHint = "Esc clear"
	}
	if m.autoSelected >= 0 && m.autoSelected < len(m.autoRows) {
		r := m.autoRows[m.autoSelected]
		switch r.kind {
		case autoRowProvider:
			if filtering {
				return "Tab · " + escHint
			}
			return "Space/Enter fold · Tab · " + escHint
		case autoRowModel:
			if r.disconnected {
				if filtering {
					return "Enter remove · Tab · " + escHint
				}
				return "Space/Enter remove · Tab · " + escHint
			}
			if r.checked && len(r.allEfforts) > 0 {
				if m.autoChipIdx >= 0 {
					return "←/→ thinking · Space/Enter toggle · ↑/↓ models · Tab · " + escHint
				}
				if filtering {
					return "Enter toggle · → thinking · Tab · " + escHint
				}
				return "Space/Enter toggle · → thinking · Tab · " + escHint
			}
			if filtering {
				return "Enter toggle · Tab · " + escHint
			}
			return "Space/Enter toggle · Tab · " + escHint
		}
	}
	return "Tab · " + escHint
}

func (m *ModelPicker) renderAutoBody(th *theme.Theme, w, bodyBudget int) []string {
	if len(m.autoConfigRows) == 0 {
		m.rebuildAutoConfigRows()
	}

	const splitMinW = 80
	if w < splitMinW {
		if m.autoInstEditing {
			return m.renderAutoInstructionPane(th, w, bodyBudget, true)
		}
		if m.slotPicker.active && m.slotPicker.meta.slot == setting.SlotFast {
			return m.renderSlotPickerPane(th, w, bodyBudget, &m.slotPicker, true, false)
		}
		if m.autoPoolFocused {
			return m.renderAutoListPane(th, w, bodyBudget, false, true)
		}
		return m.renderAutoConfigPane(th, w, bodyBudget, true)
	}

	leftW := min(54, max(48, (w*46)/100))
	if w-leftW-5 < 34 {
		leftW = max(38, w-39)
	}
	rightW := w - leftW - 5

	routerFocused := m.autoConfigSelected >= 0 && m.autoConfigSelected < len(m.autoConfigRows) &&
		m.autoConfigRows[m.autoConfigSelected].kind == autoConfigRouter
	instFocused := m.autoConfigSelected >= 0 && m.autoConfigSelected < len(m.autoConfigRows) &&
		m.autoConfigRows[m.autoConfigSelected].kind == autoConfigInstruction
	leftFocused := !m.autoPoolFocused && !m.autoInstEditing && !(m.slotPicker.active && m.slotPicker.meta.slot == setting.SlotFast)

	left := m.renderAutoConfigPane(th, leftW, bodyBudget, leftFocused)
	var right []string
	if m.autoInstEditing {
		right = m.renderAutoInstructionPane(th, rightW, bodyBudget, true)
	} else if m.slotPicker.active && m.slotPicker.meta.slot == setting.SlotFast {
		right = m.renderSlotPickerPane(th, rightW, bodyBudget, &m.slotPicker, true, true)
	} else if !m.autoPoolFocused && routerFocused {
		rows, activeIdx := m.buildSlotPickerRowsFor(routerSlotMeta, "")
		preview := slotPickerState{
			active:   false,
			meta:     routerSlotMeta,
			rows:     rows,
			selected: max(0, activeIdx),
		}
		right = m.renderSlotPickerPane(th, rightW, bodyBudget, &preview, false, true)
	} else if !m.autoPoolFocused && instFocused {
		right = m.renderAutoInstructionPane(th, rightW, bodyBudget, false)
	} else {
		right = m.renderAutoListPane(th, rightW, bodyBudget, true, m.autoPoolFocused)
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

func (m *ModelPicker) renderAutoConfigPane(th *theme.Theme, w, bodyBudget int, paneFocused bool) []string {
	n := len(m.autoConfigRows)
	if n == 0 || bodyBudget <= 0 {
		return nil
	}
	if m.autoConfigScroll < 0 {
		m.autoConfigScroll = 0
	}
	if m.autoConfigScroll >= n {
		m.autoConfigScroll = max(0, n-1)
	}
	selIdx := max(0, min(m.autoConfigSelected, n-1))
	if selIdx < m.autoConfigScroll {
		m.autoConfigScroll = selIdx
	}
	if m.autoConfigScroll > 0 && !m.autoConfigRows[m.autoConfigScroll-1].focusable() && selIdx == m.autoConfigScroll {
		m.autoConfigScroll--
	}
	for m.autoConfigScroll < selIdx {
		used := 0
		if m.autoConfigScroll > 0 && bodyBudget > 1 {
			used++
		}
		for i := m.autoConfigScroll; i <= selIdx; i++ {
			if m.autoConfigRows[i].kind == autoConfigSection && used > 0 {
				used++
			}
			used++
		}
		if selIdx < n-1 && bodyBudget > 1 {
			used++
		}
		if used <= bodyBudget {
			break
		}
		m.autoConfigScroll++
	}

	var body []string
	if m.autoConfigScroll > 0 && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}
	renderedEnd := m.autoConfigScroll
	for i := m.autoConfigScroll; i < n; i++ {
		reserveBelow := 0
		if i < n-1 && bodyBudget > 1 {
			reserveBelow = 1
		}
		if len(body)+1+reserveBelow > bodyBudget && i > m.autoConfigScroll {
			break
		}
		r := m.autoConfigRows[i]
		isSel := i == m.autoConfigSelected
		switch r.kind {
		case autoConfigActivate:
			box, boxStyle := "[ ]", th.Style().Fg(th.Dim)
			status := "Enter to enable"
			statusStyle := th.Style().Fg(th.Dim)
			if m.autoCfg.MainActive {
				box, boxStyle = "[✓]", th.Style().Fg(th.Focus).Bold()
				status = "active"
				if m.autoCfg.ActiveModel != "" {
					status = "active · " + m.autoCfg.ActiveModel
				}
				if m.autoCfg.RoutingStats != "" {
					status += " · " + m.autoCfg.RoutingStats
				}
				statusStyle = th.Style().Fg(th.Focus)
			} else if len(m.autoCfg.Entries) == 0 || m.slotConfig(setting.SlotFast).IsZero() || m.slotConfig(setting.SlotFast).IsInherit() {
				status = "set Fast & Reasoning models"
				statusStyle = th.Style().Fg(th.Warning)
			}
			label := "Use Auto"
			if m.autoCfg.DeskMode {
				label = "Use Auto for Desk"
			}
			statusText := ansi.Truncate(status, max(8, w-ansi.Width(label)-10), "…")
			if isSel && paneFocused {
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: " ", style: th.Style()},
					surfaceSpan{text: box, style: boxStyle},
					surfaceSpan{text: " ", style: th.Style()},
					surfaceSpan{text: label, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: statusText, style: statusStyle},
				))
			} else {
				prefix := "  "
				if isSel {
					prefix = th.Fg(th.Dim, "▎") + " "
				}
				line := prefix + boxStyle.Render(box) + " " + th.Style().Fg(th.Text).Bold().Render(label) + "  " + statusStyle.Render(statusText)
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case autoConfigSection:
			if len(body) > 0 && len(body)+2+reserveBelow <= bodyBudget {
				body = append(body, "")
			}
			hdr := "  " + th.Style().Fg(th.Muted).Bold().Render(r.title)
			if r.subtitle != "" {
				hdr += "  " + th.Fg(th.Dim, r.subtitle)
			}
			body = append(body, ansi.Truncate(hdr, w, "…"))

		case autoConfigRouter:
			rcfg := m.slotConfig(setting.SlotFast)
			if rcfg.IsZero() || rcfg.IsInherit() {
				val := ansi.Truncate("Not set (required)", max(10, w-15), "…")
				if isSel && paneFocused {
					body = append(body, renderSurfaceRow(th, w,
						surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: "○", style: th.Style().Fg(th.Warning)},
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: "Model", style: th.Style().Fg(th.TextBright).Bold()},
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: val, style: th.Style().Fg(th.Warning)},
					))
				} else {
					prefix := "   "
					if isSel {
						prefix = th.Fg(th.Dim, "▎") + "  "
					}
					line := prefix + th.Fg(th.Warning, "○") + "  " + th.Fg(th.Text, "Model") + "  " + th.Fg(th.Warning, val)
					body = append(body, ansi.Truncate(line, w, "…"))
				}
				break
			}
			short, _ := m.formatModelRefShort(rcfg.Model)
			effLabel := ""
			if m.canStepRouterEffort() {
				eff := strings.TrimSpace(rcfg.Effort)
				if eff == "" {
					eff = "default"
				}
				if isSel && paneFocused {
					effLabel = "‹ " + eff + " ›"
				} else {
					effLabel = "(" + eff + ")"
				}
			}
			nameW := max(10, w-8)
			if effLabel != "" {
				nameW = max(10, w-8-ansi.Width(effLabel)-2)
			}
			disp := ansi.Truncate(short, nameW, "…")
			if isSel && paneFocused {
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: "  ", style: th.Style()},
					{text: "●", style: th.Style().Fg(th.Focus)},
					{text: "  ", style: th.Style()},
					{text: disp, style: th.Style().Fg(th.TextBright).Bold()},
				}
				if effLabel != "" {
					spans = append(spans,
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: effLabel, style: th.Style().Fg(th.Focus)},
					)
				}
				body = append(body, renderSurfaceRow(th, w, spans...))
			} else {
				prefix := "   "
				if isSel {
					prefix = th.Fg(th.Dim, "▎") + "  "
				}
				line := prefix + th.Fg(th.Focus, "●") + "  " + th.Fg(th.Text, disp)
				if effLabel != "" {
					line += "  " + th.Fg(th.Dim, effLabel)
				}
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case autoConfigPoolModel:
			choice, _, found := m.resolveAutoEntryChoice(r.entry)
			name := r.entry.Model
			if found {
				if choice.Display != "" {
					name = choice.Display
				} else if choice.ModelID != "" {
					name = choice.ModelID
				}
			}
			tag := ""
			if len(r.entry.Efforts) > 0 {
				tag = strings.Join(r.entry.Efforts, ", ")
			} else if !found {
				tag = "disconnected"
			} else if len(choice.Efforts) > 0 {
				tag = "default"
			}
			dotStyle := th.Style().Fg(th.Focus)
			nameStyle := th.Style().Fg(th.Text)
			if !found {
				dotStyle = th.Style().Fg(th.Warning)
				nameStyle = th.Style().Fg(th.Warning)
			}
			nameW := max(10, w-18)
			if tag == "" {
				nameW = max(10, w-8)
			}
			dispName := ansi.Truncate(name, nameW, "…")
			if isSel && paneFocused {
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: "  ", style: th.Style()},
					{text: "●", style: dotStyle},
					{text: "  ", style: th.Style()},
					{text: dispName, style: th.Style().Fg(th.TextBright).Bold()},
				}
				if tag != "" {
					spans = append(spans,
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: tag, style: th.Style().Fg(th.Muted)},
					)
				}
				body = append(body, renderSurfaceRow(th, w, spans...))
			} else {
				prefix := "   "
				if isSel {
					prefix = th.Fg(th.Dim, "▎") + "  "
				}
				line := prefix + dotStyle.Render("●") + "  " + nameStyle.Render(dispName)
				if tag != "" {
					line += "  " + th.Fg(th.Dim, tag)
				}
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case autoConfigAddModels:
			if isSel && paneFocused {
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: "+", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: r.title, style: th.Style().Fg(th.TextBright).Bold()},
				))
			} else {
				prefix := "   "
				if isSel {
					prefix = th.Fg(th.Dim, "▎") + "  "
				}
				line := prefix + th.Fg(th.Focus, "+") + "  " + th.Fg(th.Muted, r.title)
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case autoConfigInstruction:
			text := strings.TrimSpace(m.autoCfg.AutoInstruction)
			if text == "" {
				text = llm.DefaultAutoRoutingInstruction
			}
			text = strings.Join(strings.Fields(text), " ")
			isCustom := strings.TrimSpace(m.autoCfg.AutoInstructionSource) != ""
			glyph := "○"
			glyphStyle := th.Style().Fg(th.Dim)
			if isCustom {
				glyph = "●"
				glyphStyle = th.Style().Fg(th.Focus)
			}
			preview := ansi.Truncate(text, max(10, w-8), "…")
			if isSel && paneFocused {
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: glyph, style: glyphStyle},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: preview, style: th.Style().Fg(th.TextBright).Bold()},
				))
			} else {
				prefix := "   "
				if isSel {
					prefix = th.Fg(th.Dim, "▎") + "  "
				}
				textStyle := th.Style().Fg(th.Muted)
				if isCustom {
					textStyle = th.Style().Fg(th.Text)
				}
				line := prefix + glyphStyle.Render(glyph) + "  " + textStyle.Render(preview)
				body = append(body, ansi.Truncate(line, w, "…"))
			}
		}
		renderedEnd = i + 1
	}
	if renderedEnd < n && bodyBudget > 1 && len(body) < bodyBudget {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}
	return body
}

func (m *ModelPicker) renderAutoListPane(th *theme.Theme, w, bodyBudget int, splitMode, paneFocused bool) []string {
	startIdx := 0
	if splitMode && len(m.autoRows) > 0 && m.autoRows[0].kind == autoRowSection {
		startIdx = 1
	}
	if startIdx >= len(m.autoRows) {
		return nil
	}

	nameColW := 18
	for _, r := range m.autoRows[startIdx:] {
		if r.kind != autoRowModel || r.disconnected {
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
	nameColW = min(nameColW, min(32, max(16, w-24)))

	hasThinkingLine := func(idx int) bool {
		if !paneFocused || bodyBudget < 3 || idx != m.autoSelected || idx < startIdx || idx >= len(m.autoRows) {
			return false
		}
		r := m.autoRows[idx]
		return r.kind == autoRowModel && r.checked && !r.disconnected && len(r.allEfforts) > 0
	}
	rowHeight := func(idx int) int {
		if hasThinkingLine(idx) {
			return 2
		}
		return 1
	}

	if m.autoScroll < startIdx {
		m.autoScroll = startIdx
	}
	if m.autoScroll >= len(m.autoRows) {
		m.autoScroll = max(startIdx, len(m.autoRows)-1)
	}
	selIdx := max(startIdx, min(m.autoSelected, len(m.autoRows)-1))
	if selIdx < m.autoScroll {
		m.autoScroll = selIdx
	}
	top := selIdx
	for top > startIdx && !m.autoRows[top-1].focusable() {
		top--
	}
	if top < m.autoScroll {
		m.autoScroll = top
	}

	for m.autoScroll > startIdx {
		need := 0
		for i := m.autoScroll - 1; i < len(m.autoRows); i++ {
			need += rowHeight(i)
		}
		if m.autoScroll-1 > startIdx && bodyBudget > 1 {
			need++
		}
		if need <= bodyBudget {
			m.autoScroll--
		} else {
			break
		}
	}

	for m.autoScroll < selIdx {
		used := 0
		if m.autoScroll > startIdx && bodyBudget > 1 {
			used++
		}
		for i := m.autoScroll; i <= selIdx; i++ {
			used += rowHeight(i)
		}
		if selIdx < len(m.autoRows)-1 && bodyBudget > 1 {
			used++
		}
		if used <= bodyBudget {
			break
		}
		m.autoScroll++
	}

	var body []string
	if m.autoScroll > startIdx && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}

	renderedEnd := m.autoScroll
	for i := m.autoScroll; i < len(m.autoRows); i++ {
		h := rowHeight(i)
		reserveBelow := 0
		if i < len(m.autoRows)-1 && bodyBudget > 1 {
			reserveBelow = 1
		}
		if len(body)+h+reserveBelow > bodyBudget && i > m.autoScroll {
			break
		}
		r := m.autoRows[i]
		isSel := paneFocused && i == m.autoSelected

		switch r.kind {
		case autoRowSection:
			hdr := "  " + th.Style().Fg(th.Muted).Bold().Render(r.title)
			if r.subtitle != "" {
				hdr += "  " + th.Fg(th.Dim, r.subtitle)
			}
			body = append(body, ansi.Truncate(hdr, w, "…"))

		case autoRowProvider:
			if r.groupKey == "" {
				body = append(body, ansi.Truncate("  "+th.Style().Fg(th.Muted).Bold().Render(r.title), w, "…"))
				break
			}
			chev := "▾ "
			if r.collapsed {
				chev = "› "
			}
			var meta []string
			if r.modelCount > 0 {
				meta = append(meta, formatModelCount(r.modelCount))
			}
			if r.selectedCount > 0 {
				meta = append(meta, fmt.Sprintf("%d selected", r.selectedCount))
			}
			metaStr := strings.Join(meta, " · ")
			if isSel {
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: " ", style: th.Style()},
					{text: chev, style: th.Style().Fg(th.Focus)},
					{text: r.title, style: th.Style().Fg(th.TextBright).Bold()},
				}
				if metaStr != "" {
					spans = append(spans,
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: metaStr, style: th.Style().Fg(th.Muted)},
					)
				}
				body = append(body, renderSurfaceRow(th, w, spans...))
			} else {
				line := "  " + th.Fg(th.Dim, chev) + th.Style().Fg(th.Muted).Bold().Render(r.title)
				if metaStr != "" {
					line += "  " + th.Fg(th.Dim, metaStr)
				}
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case autoRowModel:
			boxText, boxStyle := "[ ]", th.Style().Fg(th.Dim)
			if r.checked {
				boxText, boxStyle = "[✓]", th.Style().Fg(th.Focus).Bold()
			}
			name := r.choice.Display
			if name == "" {
				name = r.choice.ModelID
			}
			if r.disconnected {
				disp := ansi.Truncate(name, max(12, w-10), "…")
				if isSel {
					body = append(body, renderSurfaceRow(th, w,
						surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
						surfaceSpan{text: "   ", style: th.Style()},
						surfaceSpan{text: boxText, style: boxStyle},
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: disp, style: th.Style().Fg(th.Warning).Bold()},
					))
				} else {
					body = append(body, ansi.Truncate("    "+boxStyle.Render(boxText)+"  "+th.Fg(th.Warning, disp), w, "…"))
				}
				break
			}
			paddedName := ansi.PadRight(ansi.Truncate(name, nameColW, "…"), nameColW)
			winStr := fmt.Sprintf("%5s", formatWindowColumn(r.choice.ContextWindow))

			if isSel {
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: "   ", style: th.Style()},
					surfaceSpan{text: boxText, style: boxStyle},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: paddedName, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: winStr, style: th.Style().Fg(th.Dim)},
				))
			} else {
				nameStyle := th.Fg(th.Muted, paddedName)
				if r.checked {
					nameStyle = th.Fg(th.Text, paddedName)
				}
				effSummary := ""
				if r.checked && len(r.efforts) > 0 {
					effSummary = "  " + th.Fg(th.Muted, strings.Join(r.efforts, ", "))
				}
				line := "    " + boxStyle.Render(boxText) + "  " + nameStyle + "  " + th.Fg(th.Dim, winStr) + effSummary
				body = append(body, ansi.Truncate(line, w, "…"))
			}
			if hasThinkingLine(i) && len(body) < bodyBudget {
				body = append(body, ansi.Truncate(renderAutoThinkingSubRow(r, m.autoChipIdx, w, th), w, "…"))
			}

		case autoRowEmpty:
			body = append(body, ansi.Truncate("    "+th.Fg(th.Dim, r.title), w, "…"))
		}
		renderedEnd = i + 1
	}
	if renderedEnd < len(m.autoRows) && bodyBudget > 1 && len(body) < bodyBudget {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}
	return body
}

func renderAutoThinkingSubRow(r autoListRow, focusedChip, w int, th *theme.Theme) string {
	parts := make([]string, 0, len(r.allEfforts))
	for j, eff := range r.allEfforts {
		active := slices.Contains(r.efforts, eff)
		isChipFocused := focusedChip == j
		switch {
		case isChipFocused && active:
			parts = append(parts, th.Style().Fg(activeTabTextColor(th)).Bg(th.Focus).Bold().Render(" ✓ "+eff+" "))
		case isChipFocused:
			parts = append(parts, th.Style().Fg(activeTabTextColor(th)).Bg(th.Focus).Bold().Render(" "+eff+" "))
		case active:
			parts = append(parts, th.Style().Fg(th.Text).Bold().Render("✓ "+eff))
		default:
			parts = append(parts, th.Fg(th.Dim, eff))
		}
	}
	label := th.Fg(th.Muted, "Thinking →")
	if focusedChip >= 0 {
		label = th.Style().Fg(th.Text).Bold().Render("Thinking:")
	}
	spacious := "         " + label + "  " + strings.Join(parts, "  ")
	if ansi.Width(spacious) <= w {
		return spacious
	}
	compact := "    " + label + " " + strings.Join(parts, " ")
	if ansi.Width(compact) <= w {
		return compact
	}
	shortLabel := th.Fg(th.Muted, "→")
	if focusedChip >= 0 {
		shortLabel = th.Style().Fg(th.Text).Bold().Render("·")
	}
	return "    " + shortLabel + " " + strings.Join(parts, " ")
}

func (m *ModelPicker) renderAutoInstructionPane(th *theme.Theme, w, bodyBudget int, editing bool) []string {
	if bodyBudget <= 0 || w <= 0 {
		return nil
	}
	var lines []string
	title := "Fast (System 1) → Reasoning (System 2)"
	lines = append(lines, ansi.Truncate("  "+th.Style().Fg(th.TextBright).Bold().Render(title), w, "…"))

	source := strings.TrimSpace(m.autoCfg.AutoInstructionSource)
	if source == "" {
		source = "built-in default"
	}
	if editing {
		lines = append(lines, ansi.Truncate("  "+th.Fg(th.Focus, "Editing · saves to settings.json"), w, "…"))
	} else {
		lines = append(lines, ansi.Truncate("  "+th.Fg(th.Dim, "Source: "+source), w, "…"))
	}
	lines = append(lines, "")

	contentW := max(12, w-4)
	if editing {
		footerRows := 2
		if source != "built-in default" && source != "settings.json" {
			footerRows = 3
		}
		maxContentLines := max(1, bodyBudget-len(lines)-footerRows)
		if len(m.autoInstBuf) == 0 {
			ph := wrapProse("Describe when to keep Fast model vs switch to Reasoning models…", max(8, contentW-1))
			for i, wl := range ph {
				if i >= maxContentLines {
					break
				}
				if i == 0 {
					lines = append(lines, ansi.Truncate("  "+th.Fg(th.Focus, "▏")+th.Fg(th.Dim, wl), w, "…"))
				} else {
					lines = append(lines, ansi.Truncate("   "+th.Fg(th.Dim, wl), w, "…"))
				}
			}
		} else {
			pos := max(0, min(m.autoInstCursor, len(m.autoInstBuf)))
			const cursorSentinel = "\x00"
			withMarker := string(m.autoInstBuf[:pos]) + cursorSentinel + string(m.autoInstBuf[pos:])
			wrapped := wrapProse(withMarker, max(8, contentW-1))
			if len(wrapped) == 0 {
				wrapped = []string{withMarker}
			}
			cursorLine := 0
			for i, wl := range wrapped {
				if strings.Contains(wl, cursorSentinel) {
					cursorLine = i
					break
				}
			}
			start := 0
			if len(wrapped) > maxContentLines {
				start = max(0, cursorLine-maxContentLines+1)
				if start+maxContentLines > len(wrapped) {
					start = len(wrapped) - maxContentLines
				}
			}
			end := min(len(wrapped), start+maxContentLines)
			for _, wl := range wrapped[start:end] {
				if before, after, ok := strings.Cut(wl, cursorSentinel); ok {
					lines = append(lines, "  "+th.Fg(th.TextBright, before)+th.Fg(th.Focus, "▏")+th.Fg(th.TextBright, after))
				} else {
					lines = append(lines, "  "+th.Fg(th.TextBright, wl))
				}
			}
		}
		if len(lines) < bodyBudget {
			lines = append(lines, "")
		}
		if len(lines) < bodyBudget {
			lines = append(lines, ansi.Truncate("  "+th.Fg(th.Dim, "←/→ move · Enter save · Ctrl+U clear · Esc cancel"), w, "…"))
		}
		if source != "built-in default" && source != "settings.json" && len(lines) < bodyBudget {
			lines = append(lines, ansi.Truncate("  "+th.Fg(th.Warning, "Note: "+source+" currently takes precedence over settings.json"), w, "…"))
		}
		return lines
	}

	text := strings.TrimSpace(m.autoCfg.AutoInstruction)
	if text == "" {
		text = llm.DefaultAutoRoutingInstruction
	}
	for _, wl := range wrapProse(text, contentW) {
		if len(lines) >= bodyBudget-2 {
			break
		}
		lines = append(lines, "  "+th.Fg(th.Text, wl))
	}
	if len(lines) < bodyBudget {
		lines = append(lines, "")
	}
	if len(lines) < bodyBudget {
		hint := "Enter edit · /models auto init [project] for Markdown"
		if strings.TrimSpace(m.autoCfg.AutoInstructionCustom) != "" || source == "settings.json" {
			hint = "Enter edit · Backspace reset to default"
		}
		lines = append(lines, ansi.Truncate("  "+th.Fg(th.Dim, hint), w, "…"))
	}
	return lines
}
