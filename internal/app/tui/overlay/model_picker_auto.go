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
)

var modelPickerTabs = []string{"Models", "Auto"}

// AutoPoolConfig carries the current settings.auto pool and Auto slot toggles
// rendered across both tabs of /models.
type AutoPoolConfig struct {
	Entries         []setting.AutoModelEntry
	MainActive      bool
	MainSlotAuto    bool
	SubagentAuto    bool
	CustomAutoRoute bool
	ActiveModel     string
	ActiveEffort    string
	ActiveReason    string
}

type autoRowKind int

const (
	autoRowSection autoRowKind = iota
	autoRowNotice
	autoRowSlotMain
	autoRowSlotSubagent
	autoRowProvider
	autoRowModel
	autoRowEmpty
)

type autoListRow struct {
	kind         autoRowKind
	title        string
	subtitle     string
	choice       ModelChoice
	ref          string
	checked      bool
	disconnected bool
	efforts      []string // active efforts for this model in the pool
	allEfforts   []string // supported efforts reported by the model
	providerLbl  string
}

func (r autoListRow) focusable() bool {
	return r.kind == autoRowSlotMain || r.kind == autoRowSlotSubagent || r.kind == autoRowModel
}

func (m *ModelPicker) SetAutoConfig(cfg AutoPoolConfig) {
	cfg.Entries = cloneAutoEntries(cfg.Entries)
	m.autoCfg = cfg
	m.rebuildRows(false)
	m.rebuildAutoRows("")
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
		if c.IsRoute {
			continue
		}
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

func (m *ModelPicker) switchToAutoTab(focusRef string) {
	m.activeTab = modelTabAuto
	m.autoChipIdx = -1
	m.rebuildAutoRows(focusRef)
	m.Changed()
}

func (m *ModelPicker) rebuildAutoRows(focusRef string) {
	prevKind := autoRowEmpty
	prevRef := ""
	if focusRef == "" && m.autoSelected >= 0 && m.autoSelected < len(m.autoRows) {
		prevKind = m.autoRows[m.autoSelected].kind
		prevRef = m.autoRows[m.autoSelected].ref
	}

	m.autoRows = m.autoRows[:0]
	if m.autoCfg.CustomAutoRoute {
		m.autoRows = append(m.autoRows, autoListRow{
			kind:  autoRowNotice,
			title: "Custom settings.routes.auto currently takes precedence over settings.auto.",
		})
	}
	m.autoRows = append(m.autoRows,
		autoListRow{
			kind:     autoRowSection,
			title:    "Use Auto for",
			subtitle: "shared pool below",
		},
		autoListRow{
			kind:     autoRowSlotMain,
			title:    "Main conversation",
			subtitle: "cache-sticky · escalates on complex tasks",
			checked:  m.autoCfg.MainSlotAuto,
		},
		autoListRow{
			kind:     autoRowSlotSubagent,
			title:    "Subagents",
			subtitle: "routes each worker freshly by task",
			checked:  m.autoCfg.SubagentAuto,
		},
	)

	poolSubtitle := "select models & efforts"
	if len(m.autoCfg.Entries) > 0 {
		poolSubtitle = fmt.Sprintf("%d selected", len(m.autoCfg.Entries))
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
		if c.IsRoute {
			continue
		}
		prov, am, ok := m.findAuthMeta(c.ProviderID, llm.AuthMethod(c.AuthMethod))
		normAuth := llm.AuthMethod(c.AuthMethod)
		if normAuth == "" && ok {
			normAuth = am.AuthMethod
		}
		key := c.ProviderID
		if normAuth != "" {
			key += ":" + string(normAuth)
		}
		g, exists := groupMap[key]
		if !exists {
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
			g = &poolGroup{key: key, header: hdr}
			groupMap[key] = g
			groupOrder = append(groupOrder, key)
		}
		g.models = append(g.models, c)
	}
	sort.Strings(groupOrder)

	matchedEntries := make(map[int]bool, len(m.autoCfg.Entries))
	if len(groupOrder) == 0 && len(m.autoCfg.Entries) == 0 {
		m.autoRows = append(m.autoRows, autoListRow{
			kind:  autoRowEmpty,
			title: "Connect at least one provider in the Models tab first.",
		})
	} else {
		for _, key := range groupOrder {
			g := groupMap[key]
			m.autoRows = append(m.autoRows, autoListRow{
				kind:  autoRowProvider,
				title: g.header,
			})
			for _, c := range g.models {
				ref := canonicalChoiceRef(c)
				idx := m.findAutoEntryIndex(c)
				var activeEffs []string
				if idx >= 0 {
					matchedEntries[idx] = true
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
		var disconnectedRows []autoListRow
		for idx, entry := range m.autoCfg.Entries {
			if matchedEntries[idx] {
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
		if len(disconnectedRows) > 0 {
			m.autoRows = append(m.autoRows, autoListRow{
				kind:  autoRowProvider,
				title: "Disconnected (in pool — Space/Enter to remove)",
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
			if r.kind == prevKind && (prevKind != autoRowModel || r.ref == prevRef) {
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

func (m *ModelPicker) handleAutoTabKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyEscape:
		if m.callbacks.OnCancel != nil {
			m.callbacks.OnCancel()
		}
		return true

	case term.KeyTab:
		m.activeTab = modelTabModels
		m.autoChipIdx = -1
		m.Changed()
		return true

	case term.KeyUp:
		m.moveAutoSelection(-1)
		return true

	case term.KeyDown:
		m.moveAutoSelection(1)
		return true

	case term.KeyRight:
		if m.autoSelected >= 0 && m.autoSelected < len(m.autoRows) {
			r := m.autoRows[m.autoSelected]
			if r.kind == autoRowModel && r.checked && len(r.allEfforts) > 0 {
				if m.autoChipIdx < len(r.allEfforts)-1 {
					m.autoChipIdx++
					m.Changed()
				}
			}
		}
		return true

	case term.KeyLeft:
		if m.autoChipIdx >= 0 {
			m.autoChipIdx--
			m.Changed()
		}
		return true

	case term.KeyEnter:
		m.activateAutoRow(false)
		return true

	case term.KeyRune:
		if k.Rune == ' ' && !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			m.activateAutoRow(true)
			return true
		}
	}
	return true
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

func (m *ModelPicker) activateAutoRow(forceToggleRow bool) {
	if m.autoSelected < 0 || m.autoSelected >= len(m.autoRows) {
		return
	}
	row := m.autoRows[m.autoSelected]
	switch row.kind {
	case autoRowSlotMain:
		next := !m.autoCfg.MainSlotAuto
		m.autoCfg.MainSlotAuto = next
		if next && len(m.autoCfg.Entries) > 0 {
			m.autoCfg.MainActive = true
		} else if !next {
			m.autoCfg.MainActive = false
		}
		m.rebuildAutoRows("")
		m.rebuildRows(false)
		if m.callbacks.OnToggleAutoSlot != nil {
			m.callbacks.OnToggleAutoSlot(setting.SlotMain, next)
		}
		m.Changed()

	case autoRowSlotSubagent:
		next := !m.autoCfg.SubagentAuto
		m.autoCfg.SubagentAuto = next
		m.rebuildAutoRows("")
		if m.callbacks.OnToggleAutoSlot != nil {
			m.callbacks.OnToggleAutoSlot(setting.SlotSubagent, next)
		}
		m.Changed()

	case autoRowModel:
		if row.disconnected {
			m.removeAutoPoolByRef(row.ref)
			return
		}
		if !forceToggleRow && row.checked && m.autoChipIdx >= 0 && m.autoChipIdx < len(row.allEfforts) {
			m.toggleAutoModelEffort(row.choice, row.allEfforts[m.autoChipIdx])
			return
		}
		m.toggleAutoPoolModel(row.choice)
	}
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
	m.rebuildRows(false)
	if m.callbacks.OnUpdateAutoPool != nil {
		m.callbacks.OnUpdateAutoPool(cloneAutoEntries(entries))
	}
	m.Changed()
}

func (m *ModelPicker) autoFooterHints() string {
	if m.autoSelected >= 0 && m.autoSelected < len(m.autoRows) {
		r := m.autoRows[m.autoSelected]
		switch r.kind {
		case autoRowSlotMain, autoRowSlotSubagent:
			return "↑/↓ navigate · Space/Enter toggle · Tab Models · Esc close"
		case autoRowModel:
			if r.checked && len(r.allEfforts) > 0 {
				if m.autoChipIdx >= 0 {
					return "←/→ select effort · Enter toggle effort · Space toggle model · Tab Models · Esc close"
				}
				return "↑/↓ navigate · Space/Enter toggle model · → edit efforts · Tab Models · Esc close"
			}
			return "↑/↓ navigate · Space/Enter toggle in pool · Tab Models · Esc close"
		}
	}
	return "↑/↓ navigate · Tab Models · Esc close"
}

func (m *ModelPicker) renderAutoSelectionDesc(th *theme.Theme, w int) []string {
	if m.autoSelected < 0 || m.autoSelected >= len(m.autoRows) {
		return nil
	}
	r := m.autoRows[m.autoSelected]
	var text string
	switch r.kind {
	case autoRowSlotMain:
		text = "When enabled, San picks from your Auto pool per turn while protecting warm KV caches and escalating on complex tasks."
	case autoRowSlotSubagent:
		text = "When enabled, each spawned subagent routes freshly from your Auto pool based on its task prompt."
	case autoRowModel:
		if r.checked && len(r.allEfforts) > 0 {
			if len(r.efforts) == 0 {
				text = "In Auto pool (model default effort). Press → to pick specific allowed thinking levels."
			} else {
				text = fmt.Sprintf("In Auto pool with allowed efforts: %s. Press → to add/remove levels.", strings.Join(r.efforts, ", "))
			}
		} else if r.checked {
			text = "Included in the Auto pool. Press Space or Enter to remove."
		} else {
			text = "Press Space or Enter to include this model in the Auto pool."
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

func (m *ModelPicker) renderAutoBody(th *theme.Theme, w, bodyBudget int) []string {
	if len(m.autoRows) == 0 {
		return []string{"  " + th.Fg(th.Muted, "No models available")}
	}

	nameColW := 18
	for _, r := range m.autoRows {
		if r.kind != autoRowModel {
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
	nameColW = min(nameColW, max(16, w-34))

	if m.autoScroll < 0 {
		m.autoScroll = 0
	}
	if m.autoScroll >= len(m.autoRows) {
		m.autoScroll = max(0, len(m.autoRows)-1)
	}
	if m.autoSelected < m.autoScroll {
		m.autoScroll = m.autoSelected
	}
	// Include section/provider heading right above autoSelected when scrolling upward.
	if m.autoScroll > 0 && m.autoSelected == m.autoScroll && !m.autoRows[m.autoScroll-1].focusable() {
		m.autoScroll--
	}

	// Pull autoScroll upward when remaining rows fit inside bodyBudget.
	for m.autoScroll > 0 {
		need := len(m.autoRows) - (m.autoScroll - 1)
		if m.autoScroll-1 > 0 && bodyBudget > 1 {
			need++
		}
		if need <= bodyBudget {
			m.autoScroll--
		} else {
			break
		}
	}

	for m.autoScroll < m.autoSelected {
		used := 0
		if m.autoScroll > 0 && bodyBudget > 1 {
			used++
		}
		used += m.autoSelected - m.autoScroll + 1
		if m.autoSelected < len(m.autoRows)-1 && bodyBudget > 1 {
			used++
		}
		if used <= bodyBudget {
			break
		}
		m.autoScroll++
	}

	var body []string
	if m.autoScroll > 0 && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}

	renderedEnd := m.autoScroll
	for i := m.autoScroll; i < len(m.autoRows); i++ {
		reserveBelow := 0
		if i < len(m.autoRows)-1 && bodyBudget > 1 {
			reserveBelow = 1
		}
		if len(body)+1+reserveBelow > bodyBudget && i > m.autoScroll {
			break
		}
		r := m.autoRows[i]
		isSel := i == m.autoSelected

		switch r.kind {
		case autoRowNotice:
			body = append(body, ansi.Truncate("  "+th.Fg(th.Warning, "⚠ "+r.title), w, "…"))

		case autoRowSection:
			hdr := "  " + th.Style().Fg(th.TextBright).Bold().Render(r.title)
			if r.subtitle != "" {
				hdr += "  " + th.Fg(th.Dim, r.subtitle)
			}
			body = append(body, ansi.Truncate(hdr, w, "…"))

		case autoRowSlotMain, autoRowSlotSubagent:
			box := th.Fg(th.Dim, "[ ]")
			if r.checked {
				box = th.Style().Fg(th.Success).Bold().Render("[✓]")
			}
			title := ansi.PadRight(r.title, 20)
			var line string
			if isSel {
				line = "  " + th.Style().Fg(th.Focus).Bold().Render("▸ ") + box + "  " +
					th.Style().Fg(th.TextBright).Bold().Render(title) + "  " + th.Fg(th.Muted, r.subtitle)
			} else {
				line = "    " + box + "  " + th.Fg(th.Text, title) + "  " + th.Fg(th.Dim, r.subtitle)
			}
			body = append(body, ansi.Truncate(line, w, "…"))

		case autoRowProvider:
			line := "  " + th.Style().Fg(th.Muted).Bold().Render(r.title)
			body = append(body, ansi.Truncate(line, w, "…"))

		case autoRowModel:
			box := th.Fg(th.Dim, "[ ]")
			if r.checked {
				box = th.Style().Fg(th.Success).Bold().Render("[✓]")
			}
			name := r.choice.Display
			if name == "" {
				name = r.choice.ModelID
			}
			paddedName := ansi.PadRight(ansi.Truncate(name, nameColW, "…"), nameColW)
			winStr := formatWindowColumn(r.choice.ContextWindow)
			winCell := th.Fg(th.Dim, fmt.Sprintf("%5s", winStr))

			chips := renderAutoEffortChips(r, isSel, m.autoChipIdx, th)
			if chips != "" {
				chips = "  " + chips
			}

			var line string
			if isSel {
				line = "  " + th.Style().Fg(th.Focus).Bold().Render("▸ ") + box + "  " +
					th.Style().Fg(th.TextBright).Bold().Render(paddedName) + "  " + winCell + chips
			} else {
				nameStyle := th.Fg(th.Muted, paddedName)
				if r.checked {
					nameStyle = th.Fg(th.Text, paddedName)
				}
				line = "    " + box + "  " + nameStyle + "  " + winCell + chips
			}
			body = append(body, ansi.Truncate(line, w, "…"))

		case autoRowEmpty:
			body = append(body, "    "+th.Fg(th.Dim, r.title))
		}
		renderedEnd = i + 1
	}
	if renderedEnd < len(m.autoRows) && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}
	return body
}

func renderAutoEffortChips(r autoListRow, rowFocused bool, focusedChip int, th *theme.Theme) string {
	if len(r.allEfforts) == 0 {
		return ""
	}
	if !r.checked {
		return th.Fg(th.Dim, strings.Join(r.allEfforts, " / "))
	}
	parts := make([]string, 0, len(r.allEfforts))
	for j, eff := range r.allEfforts {
		active := slices.Contains(r.efforts, eff)
		isChipFocused := rowFocused && focusedChip == j
		switch {
		case isChipFocused && active:
			parts = append(parts, th.Style().Fg(activeTabTextColor(th)).Bg(th.Focus).Bold().Render(" "+eff+" "))
		case isChipFocused:
			parts = append(parts, th.Style().Fg(th.Focus).Bold().Render("["+eff+"]"))
		case active:
			parts = append(parts, th.Style().Fg(th.Focus).Bold().Render("("+eff+")"))
		default:
			parts = append(parts, th.Fg(th.Dim, eff))
		}
	}
	return strings.Join(parts, " ")
}
