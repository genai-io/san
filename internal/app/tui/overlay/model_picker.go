package overlay

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// ModelChoice describes one selectable provider/model row in /models.
type ModelChoice struct {
	ProviderID    string
	ProviderName  string
	AuthMethod    string
	ModelID       string
	Display       string
	Description   string
	ContextWindow int
	Efforts       []string
	Effort        string
	Thinks        bool
	TextOnly      bool
	Current       bool
}

// AuthMethodEntry describes one auth method under a provider.
type AuthMethodEntry struct {
	ProviderID       string
	AuthMethod       llm.AuthMethod
	DisplayName      string
	Status           llm.Status
	StatusDetail     string
	EnvVars          []string
	OptionalEnvVars  []string
	EnvDefaults      map[string]string
	Hint             string
	InteractiveLogin bool
}

// ProviderEntry describes one provider group and its auth methods.
type ProviderEntry struct {
	ID          string
	Name        string
	AuthMethods []AuthMethodEntry
}

// ModelPickerCallbacks wires real provider & model actions from Host into the
// overlay without coupling overlay to Host internals.
type ModelPickerCallbacks struct {
	OnPickModel             func(ModelChoice)
	OnActivateAuto          func()
	OnUpdateAutoPool        func(entries []setting.AutoModelEntry)
	OnUpdateAutoInstruction func(instruction string)
	OnUpdateModelSlot       func(slot setting.ModelSlot, cfg setting.ModelConfig)
	OnChangeEffort          func(modelID, effort string)
	OnChangeChoiceEffort    func(choice ModelChoice, effort string)
	OnConnect               func(providerID string, auth llm.AuthMethod, secrets map[string]string)
	OnLogin                 func(providerID string, auth llm.AuthMethod)
	OnDisconnect            func(providerID string, auth llm.AuthMethod)
	OnRefresh               func(providerID string, auth llm.AuthMethod)
	OnCancel                func()
}

type modelRowKind int

const (
	rowKindAutoHeader modelRowKind = iota
	rowKindAutoConfigure
	rowKindAutoPoolModel
	rowKindProviderHeader
	rowKindModel
	rowKindConnectToggle
	rowKindConnectAuth
)

type modelListRow struct {
	kind         modelRowKind
	groupKey     string
	vendor       string
	authDisplay  string
	choice       ModelChoice
	autoEntry    setting.AutoModelEntry
	autoMetaLbl  string
	provider     ProviderEntry
	auth         AuthMethodEntry
	hasAuth      bool
	modelCount   int
	collapsed    bool
	connectCount int
	expanded     bool
}

type rowIdentity struct {
	valid      bool
	kind       modelRowKind
	providerID string
	auth       llm.AuthMethod
	modelID    string
}

func (r modelListRow) identity() rowIdentity {
	switch r.kind {
	case rowKindAutoHeader, rowKindAutoConfigure:
		return rowIdentity{valid: true, kind: r.kind}
	case rowKindAutoPoolModel:
		return rowIdentity{valid: true, kind: rowKindAutoPoolModel, modelID: r.autoEntry.Model}
	case rowKindModel:
		return rowIdentity{
			valid:      true,
			kind:       rowKindModel,
			providerID: r.choice.ProviderID,
			auth:       llm.AuthMethod(r.choice.AuthMethod),
			modelID:    r.choice.ModelID,
		}
	case rowKindProviderHeader, rowKindConnectAuth:
		pid := r.provider.ID
		auth := r.auth.AuthMethod
		if pid == "" {
			pid = r.auth.ProviderID
		}
		return rowIdentity{
			valid:      true,
			kind:       r.kind,
			providerID: pid,
			auth:       auth,
		}
	case rowKindConnectToggle:
		return rowIdentity{valid: true, kind: rowKindConnectToggle}
	default:
		return rowIdentity{}
	}
}

type credFormState struct {
	active     bool
	providerID string
	auth       llm.AuthMethod
	vars       []string
	required   int
	values     [][]rune
	focus      int
	masked     bool
	hint       string
	errMsg     string
}

// ModelPicker renders San's unified /models overlay inside a rounded card:
//   - Search input with live filtering across models and providers
//   - Connected providers as clean group headers (focusable for Ctrl+R refresh,
//     Ctrl+E edit credentials, Ctrl+D disconnect) with indented model rows
//     (single ● indicator on the active model, context window, ←/→ effort)
//   - Collapsible "+ Connect provider" section at the bottom (auto-expanded
//     when no providers are connected or while searching) with inline
//     credential form and OAuth login support.
type ModelPicker struct {
	tui.Node
	choices   []ModelChoice
	providers []ProviderEntry
	callbacks ModelPickerCallbacks

	activeTab int
	tabSpans  []tabSpan

	autoCfg                AutoPoolConfig
	autoQuery              []rune
	autoRows               []autoListRow
	autoSelected           int
	autoScroll             int
	autoChipIdx            int
	autoCollapsedProviders map[string]bool
	autoConfigRows         []autoConfigRow
	autoConfigSelected     int
	autoConfigScroll       int
	autoPoolFocused        bool
	autoInstEditing        bool
	autoInstBuf            []rune

	slotRows           []slotListRow
	slotSelected       int
	slotScroll         int
	slotPicker         slotPickerState
	shownOptionalSlots map[setting.ModelSlot]bool

	query              []rune
	rows               []modelListRow
	collapsedProviders map[string]bool
	connectExpanded    bool
	selected           int
	scrollTop          int
	maxHeightPct       int
	focused            bool
	interacted         bool

	credForm   credFormState
	statusText string
	statusErr  bool
}

func NewModelPicker(choices []ModelChoice, providers []ProviderEntry, cb ModelPickerCallbacks) *ModelPicker {
	m := &ModelPicker{
		choices:     choices,
		providers:   providers,
		callbacks:   cb,
		autoChipIdx: -1,
	}
	m.rebuildRows(true)
	m.rebuildAutoRows("")
	m.rebuildSlotRows()
	return m
}

// Reload updates models and provider statuses in place after async connect,
// OAuth login, refresh, or disconnect completes.
func (m *ModelPicker) Reload(choices []ModelChoice, providers []ProviderEntry) {
	m.choices = choices
	m.providers = providers
	m.rebuildRows(false)
	m.rebuildAutoRows("")
	m.rebuildSlotRows()
	if m.slotPicker.active {
		m.rebuildSlotPickerRows(false)
	}
	m.Changed()
}

// SetStatus displays a live async status line inside the panel.
func (m *ModelPicker) SetStatus(text string, isErr bool) {
	m.statusText = text
	m.statusErr = isErr
	m.Changed()
}

// SetMaxHeightPct configures the card's viewport height budget percentage
// (defaults to 85 when unset).
func (m *ModelPicker) SetMaxHeightPct(pct int) {
	if pct > 0 && pct <= 96 {
		m.maxHeightPct = pct
		m.Changed()
	}
}

func (m *ModelPicker) Focused() bool     { return m.focused }
func (m *ModelPicker) SetFocused(f bool) { m.focused = f; m.Changed() }

func (m *ModelPicker) findAuthMeta(pid string, auth llm.AuthMethod) (ProviderEntry, AuthMethodEntry, bool) {
	for _, p := range m.providers {
		if p.ID != pid {
			continue
		}
		for _, am := range p.AuthMethods {
			if am.AuthMethod == auth || (auth == "" && len(p.AuthMethods) == 1) {
				return p, am, true
			}
		}
	}
	return ProviderEntry{}, AuthMethodEntry{}, false
}

func hasEditableVars(am AuthMethodEntry) bool {
	return len(am.EnvVars) > 0 || len(am.OptionalEnvVars) > 0
}

func (m *ModelPicker) rebuildRows(selectCurrent bool) {
	var prevID rowIdentity
	if !selectCurrent && m.selected >= 0 && m.selected < len(m.rows) {
		prevID = m.rows[m.selected].identity()
	}

	q := strings.ToLower(strings.TrimSpace(string(m.query)))

	type connGroup struct {
		key      string
		pid      string
		auth     llm.AuthMethod
		vendor   string
		authDisp string
		provider ProviderEntry
		authMeta AuthMethodEntry
		hasAuth  bool
		models   []ModelChoice
		hasCur   bool
	}

	groupMap := make(map[string]*connGroup)
	var groupOrder []string
	ensureGroup := func(pid string, auth llm.AuthMethod, fallbackHeader string) *connGroup {
		prov, am, ok := m.findAuthMeta(pid, auth)
		normAuth := auth
		if normAuth == "" && ok {
			normAuth = am.AuthMethod
		}
		key := pid
		if normAuth != "" {
			key += ":" + string(normAuth)
		}
		if g, exists := groupMap[key]; exists {
			return g
		}
		vendor := prov.Name
		if vendor == "" {
			vendor = fallbackHeader
		}
		if vendor == "" {
			vendor = llm.ProviderDisplayName(llm.ProviderID(pid))
		}
		authDisp := ""
		if ok {
			if len(prov.AuthMethods) > 1 || am.AuthMethod != llm.AuthAPIKey {
				authDisp = am.DisplayName
			}
		} else if idx := strings.Index(fallbackHeader, " · "); idx >= 0 {
			vendor = fallbackHeader[:idx]
			authDisp = fallbackHeader[idx+3:]
		}
		g := &connGroup{
			key:      key,
			pid:      pid,
			auth:     normAuth,
			vendor:   vendor,
			authDisp: authDisp,
			provider: prov,
			authMeta: am,
			hasAuth:  ok,
		}
		groupMap[key] = g
		groupOrder = append(groupOrder, key)
		return g
	}

	for _, p := range m.providers {
		for _, am := range p.AuthMethods {
			if am.Status == llm.StatusConnected {
				ensureGroup(p.ID, am.AuthMethod, p.Name)
			}
		}
	}

	for _, c := range m.choices {
		g := ensureGroup(c.ProviderID, llm.AuthMethod(c.AuthMethod), c.ProviderName)
		if q != "" {
			hay := strings.ToLower(
				c.Display + " " + c.ModelID + " " + c.ProviderName + " " +
					g.vendor + " " + g.authDisp + " " +
					c.ProviderID + " " + string(g.auth) + " " +
					c.ProviderID + ":" + string(g.auth) + " " + c.Description,
			)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		g.models = append(g.models, c)
		if c.Current {
			g.hasCur = true
		}
	}

	sort.SliceStable(groupOrder, func(i, j int) bool {
		gi, gj := groupMap[groupOrder[i]], groupMap[groupOrder[j]]
		if gi.hasCur != gj.hasCur {
			return gi.hasCur
		}
		return groupOrder[i] < groupOrder[j]
	})

	m.rows = m.rows[:0]
	curIdx, firstModelIdx, firstAnyIdx := -1, -1, -1

	// Auto · Virtual Provider section (shown once at least one provider is connected or pool is configured).
	const autoProviderGroupKey = "auto:virtual"
	if len(groupOrder) > 0 || len(m.autoCfg.Entries) > 0 {
		headerMatches := q == "" || strings.Contains("auto virtual provider pool", q)
		var matchedPool []modelListRow
		for _, entry := range m.autoCfg.Entries {
			choice, provLbl, found := m.resolveAutoEntryChoice(entry)
			if !found {
				choice = ModelChoice{ModelID: entry.Model, Display: entry.Model}
			}
			if q != "" && !headerMatches {
				hay := strings.ToLower(entry.Model + " " + choice.Display + " " + provLbl + " " + strings.Join(entry.Efforts, " "))
				if !strings.Contains(hay, q) {
					continue
				}
			}
			matchedPool = append(matchedPool, modelListRow{
				kind:        rowKindAutoPoolModel,
				choice:      choice,
				autoEntry:   entry,
				autoMetaLbl: provLbl,
			})
		}
		if headerMatches || len(matchedPool) > 0 {
			hdrIdx := len(m.rows)
			if firstAnyIdx < 0 {
				firstAnyIdx = hdrIdx
			}
			collapsed := q == "" && m.collapsedProviders[autoProviderGroupKey]
			m.rows = append(m.rows, modelListRow{
				kind:        rowKindAutoHeader,
				groupKey:    autoProviderGroupKey,
				vendor:      "Auto",
				authDisplay: "Virtual Provider",
				collapsed:   collapsed,
			})
			if collapsed {
				if m.autoCfg.MainActive && curIdx < 0 {
					curIdx = hdrIdx
				}
			} else if len(m.autoCfg.Entries) == 0 {
				if m.autoCfg.MainActive && curIdx < 0 {
					curIdx = hdrIdx
				}
				m.rows = append(m.rows, modelListRow{
					kind: rowKindAutoConfigure,
				})
			} else {
				for _, pr := range matchedPool {
					idx := len(m.rows)
					if m.autoCfg.MainActive && curIdx < 0 {
						curIdx = idx
					}
					m.rows = append(m.rows, pr)
				}
			}
		}
	}

	connectedCount := 0
	for _, key := range groupOrder {
		g := groupMap[key]
		if q != "" && len(g.models) == 0 {
			hay := strings.ToLower(g.vendor + " " + g.authDisp + " " + g.pid + " " + string(g.auth))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		connectedCount++
		if firstAnyIdx < 0 {
			firstAnyIdx = len(m.rows)
		}
		collapsed := q == "" && m.collapsedProviders[g.key]
		headerIdx := len(m.rows)
		m.rows = append(m.rows, modelListRow{
			kind:        rowKindProviderHeader,
			groupKey:    g.key,
			vendor:      g.vendor,
			authDisplay: g.authDisp,
			provider:    g.provider,
			auth:        g.authMeta,
			hasAuth:     g.hasAuth,
			modelCount:  len(g.models),
			collapsed:   collapsed,
		})
		if collapsed {
			if g.hasCur && curIdx < 0 {
				curIdx = headerIdx
			}
			continue
		}
		for _, c := range g.models {
			idx := len(m.rows)
			if firstModelIdx < 0 {
				firstModelIdx = idx
			}
			if c.Current && curIdx < 0 {
				curIdx = idx
			}
			m.rows = append(m.rows, modelListRow{
				kind:   rowKindModel,
				choice: c,
			})
		}
	}

	type unconnItem struct {
		provider      ProviderEntry
		auth          AuthMethodEntry
		provAvailable bool
	}
	var unconnected []unconnItem
	for _, p := range m.providers {
		provMatches := q == ""
		provAvail := false
		var availPending, otherPending []AuthMethodEntry
		for _, am := range p.AuthMethods {
			if am.Status == llm.StatusConnected {
				continue
			}
			if !provMatches {
				hay := strings.ToLower(p.Name + " " + p.ID + " " + am.DisplayName + " " + string(am.AuthMethod) + " " + strings.Join(am.EnvVars, " "))
				if strings.Contains(hay, q) {
					provMatches = true
				}
			}
			if am.Status == llm.StatusAvailable {
				provAvail = true
				availPending = append(availPending, am)
			} else {
				otherPending = append(otherPending, am)
			}
		}
		if !provMatches || (len(availPending) == 0 && len(otherPending) == 0) {
			continue
		}
		for _, am := range append(availPending, otherPending...) {
			unconnected = append(unconnected, unconnItem{
				provider:      p,
				auth:          am,
				provAvailable: provAvail,
			})
		}
	}
	sort.SliceStable(unconnected, func(i, j int) bool {
		return unconnected[i].provAvailable && !unconnected[j].provAvailable
	})

	if len(unconnected) > 0 {
		expanded := connectedCount == 0 || m.connectExpanded || q != ""
		if connectedCount > 0 && q == "" {
			m.rows = append(m.rows, modelListRow{
				kind:         rowKindConnectToggle,
				connectCount: len(unconnected),
				expanded:     expanded,
			})
		}
		if expanded {
			for _, u := range unconnected {
				if firstAnyIdx < 0 {
					firstAnyIdx = len(m.rows)
				}
				authDisp := ""
				if len(u.provider.AuthMethods) > 1 || u.auth.AuthMethod != llm.AuthAPIKey {
					authDisp = u.auth.DisplayName
				}
				m.rows = append(m.rows, modelListRow{
					kind:        rowKindConnectAuth,
					vendor:      u.provider.Name,
					authDisplay: authDisp,
					provider:    u.provider,
					auth:        u.auth,
					hasAuth:     true,
				})
			}
		}
	}

	if m.credForm.active {
		if idx := m.findRowByCredForm(); idx >= 0 {
			m.selected = idx
			m.Changed()
			return
		}
	}

	if selectCurrent {
		switch {
		case curIdx >= 0:
			m.selected = curIdx
		case firstModelIdx >= 0:
			m.selected = firstModelIdx
		case firstAnyIdx >= 0:
			m.selected = firstAnyIdx
		default:
			m.selected = 0
		}
		m.scrollTop = 0
	} else if len(m.rows) == 0 {
		m.selected = 0
		m.scrollTop = 0
	} else if prevID.valid {
		if idx := m.findRowByIdentity(prevID); idx >= 0 {
			m.selected = idx
		} else if m.selected >= len(m.rows) {
			m.selected = len(m.rows) - 1
		}
	} else if m.selected >= len(m.rows) {
		m.selected = len(m.rows) - 1
	}
	m.Changed()
}

func (m *ModelPicker) findRowByCredForm() int {
	for i, r := range m.rows {
		if (r.kind == rowKindProviderHeader || r.kind == rowKindConnectAuth) &&
			r.hasAuth && r.auth.ProviderID == m.credForm.providerID && r.auth.AuthMethod == m.credForm.auth {
			return i
		}
	}
	return -1
}

func (m *ModelPicker) findRowByIdentity(id rowIdentity) int {
	for i, r := range m.rows {
		if r.identity() == id {
			return i
		}
	}
	// If a connected provider just became unconnected (or vice versa), match on provider+auth.
	if id.kind == rowKindProviderHeader || id.kind == rowKindConnectAuth {
		for i, r := range m.rows {
			ri := r.identity()
			if (ri.kind == rowKindProviderHeader || ri.kind == rowKindConnectAuth) &&
				ri.providerID == id.providerID && ri.auth == id.auth {
				return i
			}
		}
	}
	return -1
}

func (m *ModelPicker) HandlePaste(p term.PasteEvent) bool {
	m.interacted = true
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(p.Text))
	if clean == "" {
		return true
	}
	if m.credForm.active {
		m.credForm.values[m.credForm.focus] = append(m.credForm.values[m.credForm.focus], []rune(clean)...)
		m.credForm.errMsg = ""
		m.Changed()
		return true
	}
	if m.activeTab == modelTabAuto {
		if m.autoInstEditing {
			m.autoInstBuf = append(m.autoInstBuf, []rune(clean)...)
			m.Changed()
		} else if m.slotPicker.active && m.slotPicker.meta.slot == setting.SlotBlink {
			m.slotPicker.query = append(m.slotPicker.query, []rune(clean)...)
			m.rebuildSlotPickerRows(false)
			m.Changed()
		} else if m.autoPoolFocused {
			m.autoQuery = append(m.autoQuery, []rune(clean)...)
			m.autoScroll = 0
			m.autoChipIdx = -1
			m.rebuildAutoRows("")
			m.Changed()
		}
		return true
	}
	if m.activeTab == modelTabSlots && m.slotPicker.active {
		m.slotPicker.query = append(m.slotPicker.query, []rune(clean)...)
		m.rebuildSlotPickerRows(false)
		m.Changed()
		return true
	}
	if m.activeTab != modelTabModels {
		return true
	}
	m.query = append(m.query, []rune(clean)...)
	m.scrollTop = 0
	m.rebuildRows(true)
	return true
}

func (m *ModelPicker) HandleKey(k term.KeyEvent) bool {
	m.interacted = true
	if m.credForm.active {
		return m.handleCredFormKey(k)
	}
	if m.activeTab == modelTabAuto {
		return m.handleAutoTabKey(k)
	}
	if m.activeTab == modelTabSlots {
		return m.handleSlotsTabKey(k)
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
		m.moveSelection(-1)
		return true

	case term.KeyDown:
		m.moveSelection(1)
		return true

	case term.KeyBackspace:
		if len(m.query) > 0 {
			m.query = m.query[:len(m.query)-1]
			m.scrollTop = 0
			m.rebuildRows(true)
		}
		return true

	case term.KeyLeft:
		if strings.TrimSpace(string(m.query)) == "" && m.selected >= 0 && m.selected < len(m.rows) &&
			(m.rows[m.selected].kind == rowKindProviderHeader || m.rows[m.selected].kind == rowKindAutoHeader) &&
			!m.rows[m.selected].collapsed {
			m.setProviderCollapsed(m.rows[m.selected].groupKey, true)
			return true
		}
		m.stepEffort(-1)
		return true

	case term.KeyRight:
		if strings.TrimSpace(string(m.query)) == "" && m.selected >= 0 && m.selected < len(m.rows) &&
			(m.rows[m.selected].kind == rowKindProviderHeader || m.rows[m.selected].kind == rowKindAutoHeader) &&
			m.rows[m.selected].collapsed {
			m.setProviderCollapsed(m.rows[m.selected].groupKey, false)
			return true
		}
		m.stepEffort(1)
		return true

	case term.KeyEnter:
		m.activateFocusedRow()
		return true

	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) {
			m.handleProviderCtrlKey(k.Rune)
			return true
		}
		if k.Mod.Has(term.ModAlt) {
			return true
		}
		if k.Rune == ' ' && strings.TrimSpace(string(m.query)) == "" {
			if m.selected >= 0 && m.selected < len(m.rows) {
				switch m.rows[m.selected].kind {
				case rowKindProviderHeader, rowKindAutoHeader:
					m.toggleProviderCollapsed(m.rows[m.selected].groupKey)
					return true
				case rowKindConnectToggle:
					m.connectExpanded = !m.connectExpanded
					m.rebuildRows(false)
					return true
				}
			}
			return true
		}
		m.query = append(m.query, k.Rune)
		m.scrollTop = 0
		m.rebuildRows(true)
		return true
	}
	return true
}

func (m *ModelPicker) handleProviderCtrlKey(r rune) bool {
	if m.selected < 0 || m.selected >= len(m.rows) {
		return false
	}
	row := m.rows[m.selected]
	if row.kind == rowKindAutoHeader || row.kind == rowKindAutoConfigure || row.kind == rowKindAutoPoolModel {
		if r == 'e' || r == 'E' {
			m.switchToAutoTab(row.autoEntry.Model)
			return true
		}
		return false
	}
	if (row.kind != rowKindProviderHeader && row.kind != rowKindConnectAuth) || !row.hasAuth {
		return false
	}
	switch r {
	case 'd', 'D':
		if row.auth.Status == llm.StatusConnected {
			m.SetStatus("Disconnecting…", false)
			if m.callbacks.OnDisconnect != nil {
				m.callbacks.OnDisconnect(row.auth.ProviderID, row.auth.AuthMethod)
			}
			return true
		}
	case 'r', 'R':
		if row.auth.Status == llm.StatusConnected {
			m.SetStatus("Refreshing models…", false)
			if m.callbacks.OnRefresh != nil {
				m.callbacks.OnRefresh(row.auth.ProviderID, row.auth.AuthMethod)
			}
			return true
		}
	case 'e', 'E':
		if hasEditableVars(row.auth) {
			m.openCredentialForm(row.auth)
			return true
		}
	}
	return false
}

func (m *ModelPicker) activateFocusedRow() {
	if m.selected < 0 || m.selected >= len(m.rows) {
		return
	}
	row := m.rows[m.selected]
	switch row.kind {
	case rowKindAutoHeader:
		if len(m.autoCfg.Entries) == 0 || m.autoCfg.MainActive {
			m.switchToAutoTab("")
			return
		}
		if m.callbacks.OnActivateAuto != nil {
			m.callbacks.OnActivateAuto()
		}
	case rowKindAutoConfigure:
		m.switchToAutoTab("")
	case rowKindAutoPoolModel:
		if m.autoCfg.MainActive {
			m.switchToAutoTab(row.autoEntry.Model)
			return
		}
		if m.callbacks.OnActivateAuto != nil {
			m.callbacks.OnActivateAuto()
		}
	case rowKindModel:
		if m.callbacks.OnPickModel != nil {
			m.callbacks.OnPickModel(row.choice)
		}
	case rowKindProviderHeader:
		if row.hasAuth && row.auth.Status == llm.StatusConnected {
			m.SetStatus("Refreshing models…", false)
			if m.callbacks.OnRefresh != nil {
				m.callbacks.OnRefresh(row.auth.ProviderID, row.auth.AuthMethod)
			}
		}
	case rowKindConnectToggle:
		m.connectExpanded = !m.connectExpanded
		m.rebuildRows(false)
	case rowKindConnectAuth:
		if !row.hasAuth {
			return
		}
		am := row.auth
		switch am.Status {
		case llm.StatusAvailable:
			m.SetStatus("Connecting…", false)
			if m.callbacks.OnConnect != nil {
				m.callbacks.OnConnect(am.ProviderID, am.AuthMethod, nil)
			}
		default:
			if am.InteractiveLogin {
				m.SetStatus("Starting sign-in…", false)
				if m.callbacks.OnLogin != nil {
					m.callbacks.OnLogin(am.ProviderID, am.AuthMethod)
				}
				return
			}
			m.openCredentialForm(am)
		}
	}
}

func (m *ModelPicker) handleCredFormKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyEscape:
		m.credForm = credFormState{}
		m.Changed()
		return true
	case term.KeyTab, term.KeyDown:
		if len(m.credForm.vars) > 1 {
			m.credForm.focus = (m.credForm.focus + 1) % len(m.credForm.vars)
			m.Changed()
		}
		return true
	case term.KeyUp:
		if len(m.credForm.vars) > 1 {
			m.credForm.focus = (m.credForm.focus - 1 + len(m.credForm.vars)) % len(m.credForm.vars)
			m.Changed()
		}
		return true
	case term.KeyBackspace:
		cur := m.credForm.values[m.credForm.focus]
		if len(cur) > 0 {
			m.credForm.values[m.credForm.focus] = cur[:len(cur)-1]
			m.credForm.errMsg = ""
			m.Changed()
		}
		return true
	case term.KeyEnter:
		secrets := make(map[string]string, len(m.credForm.vars))
		for i, name := range m.credForm.vars {
			val := strings.TrimSpace(string(m.credForm.values[i]))
			if i < m.credForm.required && val == "" {
				m.credForm.errMsg = fmt.Sprintf("%s is required", name)
				m.credForm.focus = i
				m.Changed()
				return true
			}
			if val != "" {
				secrets[name] = val
			}
		}
		pid, auth := m.credForm.providerID, m.credForm.auth
		m.credForm = credFormState{}
		m.SetStatus("Connecting…", false)
		if m.callbacks.OnConnect != nil {
			m.callbacks.OnConnect(pid, auth, secrets)
		}
		return true
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			m.credForm.values[m.credForm.focus] = append(m.credForm.values[m.credForm.focus], k.Rune)
			m.credForm.errMsg = ""
			m.Changed()
		}
		return true
	}
	return true
}

func (m *ModelPicker) toggleProviderCollapsed(key string) {
	if key == "" {
		return
	}
	m.setProviderCollapsed(key, !m.collapsedProviders[key])
}

func (m *ModelPicker) setProviderCollapsed(key string, collapsed bool) {
	if key == "" {
		return
	}
	if m.collapsedProviders == nil {
		m.collapsedProviders = make(map[string]bool)
	}
	if collapsed {
		m.collapsedProviders[key] = true
	} else {
		delete(m.collapsedProviders, key)
	}
	m.rebuildRows(false)
}

func (m *ModelPicker) moveSelection(step int) {
	if len(m.rows) == 0 {
		return
	}
	m.selected = (m.selected + step + len(m.rows)) % len(m.rows)
	m.Changed()
}

func (m *ModelPicker) stepEffort(dir int) {
	if m.selected < 0 || m.selected >= len(m.rows) || m.rows[m.selected].kind != rowKindModel {
		return
	}
	c := &m.rows[m.selected].choice
	if len(c.Efforts) == 0 {
		return
	}
	idx := slices.Index(c.Efforts, c.Effort)
	if idx < 0 {
		idx = 0
	}
	next := idx + dir
	if next < 0 || next >= len(c.Efforts) {
		return
	}
	c.Effort = c.Efforts[next]
	for i := range m.choices {
		if m.choices[i].ProviderID == c.ProviderID && m.choices[i].AuthMethod == c.AuthMethod && m.choices[i].ModelID == c.ModelID {
			m.choices[i].Effort = c.Effort
		}
	}
	if m.callbacks.OnChangeChoiceEffort != nil {
		m.callbacks.OnChangeChoiceEffort(*c, c.Effort)
	} else if m.callbacks.OnChangeEffort != nil {
		m.callbacks.OnChangeEffort(c.ModelID, c.Effort)
	}
	m.Changed()
}

func (m *ModelPicker) openCredentialForm(am AuthMethodEntry) {
	var vars []string
	required := 0
	for _, v := range am.EnvVars {
		if v != "" {
			vars = append(vars, v)
			required++
		}
	}
	for _, v := range am.OptionalEnvVars {
		if v != "" {
			vars = append(vars, v)
		}
	}
	if len(vars) == 0 {
		m.SetStatus("No configurable credentials for "+am.DisplayName, true)
		return
	}
	values := make([][]rune, len(vars))
	for i, name := range vars {
		if initVal := strings.TrimSpace(am.EnvDefaults[name]); initVal != "" {
			values[i] = []rune(initVal)
		}
	}
	m.credForm = credFormState{
		active:     true,
		providerID: am.ProviderID,
		auth:       am.AuthMethod,
		vars:       vars,
		required:   required,
		values:     values,
		masked:     am.AuthMethod != llm.AuthVertex,
		hint:       am.Hint,
	}
	m.Changed()
}

func (m *ModelPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if m.credForm.active {
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft && e.Y == cardTabRowY {
		m.interacted = true
		for idx, sp := range m.tabSpans {
			if e.X >= sp.StartX && e.X < sp.EndX {
				m.switchToTab(idx)
				return tui.MouseResult{Handled: true}
			}
		}
	}
	if e.Type == term.MouseWheel {
		m.interacted = true
		step := 1
		if e.WheelDelta < 0 {
			step = -1
		}
		switch m.activeTab {
		case modelTabAuto:
			if m.slotPicker.active && m.slotPicker.meta.slot == setting.SlotBlink {
				m.moveSlotPickerSelection(step)
			} else if m.autoPoolFocused {
				m.moveAutoSelection(step)
			} else {
				m.moveAutoConfigSelection(step)
			}
		case modelTabSlots:
			if m.slotPicker.active {
				m.moveSlotPickerSelection(step)
			} else {
				m.moveSlotSelection(step)
			}
		default:
			m.moveSelection(step)
		}
		return tui.MouseResult{Handled: true}
	}
	return tui.MouseResult{Handled: true}
}

func (m *ModelPicker) Render(ctx tui.RenderContext, width int) []string {
	return m.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		_, m.tabSpans = layoutTabStrip(th, modelPickerTabs, m.activeTab, innerW)

		const searchable = true
		maxPct := m.maxHeightPct
		if maxPct <= 0 {
			maxPct = 85
		}
		budget := CardBodyHeightFor(ctx.Viewport.Height, maxPct, 80, true, searchable)

		var footer []string
		switch m.activeTab {
		case modelTabAuto:
		case modelTabSlots:
			footer = m.renderSlotsSelectionDesc(th, innerW)
		default:
			footer = m.renderSelectionDesc(th, innerW)
		}
		footerNeed := len(footer)
		if m.statusText != "" {
			footerNeed++
		}
		if footerNeed > 0 {
			footerNeed++ // separator blank line added by RenderCard
		}
		bodyBudget := max(1, budget-footerNeed)

		var body []string
		var hints string
		switch m.activeTab {
		case modelTabAuto:
			body = m.renderAutoBody(th, innerW, bodyBudget)
			hints = m.autoFooterHints()
		case modelTabSlots:
			body = m.renderSlotsBody(th, innerW, bodyBudget)
			hints = m.slotsFooterHints()
		default:
			body = m.renderModelsBody(th, innerW, bodyBudget)
			hints = m.footerHints()
		}

		searchQuery := string(m.query)
		searchHint := "Type to filter models or providers..."
		searchCount := ""
		if m.activeTab == modelTabAuto {
			if m.autoInstEditing {
				searchQuery = ""
				searchHint = "Editing System 1 → System 2 instruction · Enter save · Esc cancel"
			} else if m.slotPicker.active && m.slotPicker.meta.slot == setting.SlotBlink {
				searchHint = "Type to filter models for Fast model..."
				searchQuery = string(m.slotPicker.query)
				if len(m.slotPicker.query) > 0 {
					cnt := 0
					for _, r := range m.slotPicker.rows {
						if r.focusable() {
							cnt++
						}
					}
					searchCount = fmt.Sprintf(" (%d)", cnt)
				}
			} else if m.autoPoolFocused {
				searchQuery = string(m.autoQuery)
				searchHint = "Type to filter models for Reasoning models..."
				if len(m.autoQuery) > 0 {
					cnt := 0
					for _, r := range m.autoRows {
						if r.kind == autoRowModel {
							cnt++
						}
					}
					searchCount = formatFilterCount(cnt, len(m.choices)+m.countDisconnectedAutoEntries())
				}
			} else {
				searchQuery = ""
				if m.autoConfigSelected >= 0 && m.autoConfigSelected < len(m.autoConfigRows) {
					switch m.autoConfigRows[m.autoConfigSelected].kind {
					case autoConfigRouter:
						searchHint = "Press Enter to pick & filter models for Fast model..."
					case autoConfigInstruction:
						searchHint = "Press Enter to edit System 1 → System 2 instruction..."
					default:
						searchHint = "Press Enter to edit & filter Reasoning models..."
					}
				} else {
					searchHint = "Press Enter to edit & filter Reasoning models..."
				}
			}
		} else if m.activeTab == modelTabSlots {
			roleName := ""
			if m.slotPicker.active {
				roleName = m.slotPicker.meta.displayName()
			} else if r, ok := m.focusedSlotRow(); ok {
				roleName = r.meta.displayName()
			}
			if m.slotPicker.active {
				if roleName != "" {
					searchHint = fmt.Sprintf("Type to filter models for %s...", roleName)
				} else {
					searchHint = "Type to filter models..."
				}
				searchQuery = string(m.slotPicker.query)
				if len(m.slotPicker.query) > 0 {
					cnt := 0
					for _, r := range m.slotPicker.rows {
						if r.focusable() {
							cnt++
						}
					}
					searchCount = fmt.Sprintf(" (%d)", cnt)
				}
			} else {
				if roleName != "" {
					searchHint = fmt.Sprintf("Press Enter to pick & filter models for %s...", roleName)
				} else {
					searchHint = "Press Enter to pick & filter models..."
				}
				searchQuery = ""
			}
		} else if len(m.query) > 0 {
			modelCnt, autoCnt, connCnt := 0, 0, 0
			for _, r := range m.rows {
				switch r.kind {
				case rowKindModel:
					modelCnt++
				case rowKindAutoPoolModel:
					autoCnt++
				case rowKindAutoHeader:
					if len(m.autoCfg.Entries) == 0 {
						autoCnt++
					}
				case rowKindConnectAuth:
					connCnt++
				}
			}
			switch {
			case modelCnt > 0:
				searchCount = formatFilterCount(modelCnt, len(m.choices))
			case autoCnt > 0:
				searchCount = fmt.Sprintf("(%d auto)", autoCnt)
			case connCnt > 0:
				searchCount = fmt.Sprintf("(%d providers)", connCnt)
			default:
				searchCount = formatFilterCount(0, len(m.choices))
			}
		}

		tagline := "main model, Auto pool, and role models"
		if m.autoCfg.DeskMode {
			tagline = "Desk model (independent of Main), Auto pool, and Desk roles"
		}
		return RenderCard(ctx, cols, CardFrame{
			Glyph:         "◈",
			Title:         "Models",
			Tagline:       tagline,
			Tabs:          modelPickerTabs,
			ActiveTab:     m.activeTab,
			Searchable:    searchable,
			SearchQuery:   searchQuery,
			SearchHint:    searchHint,
			SearchCount:   searchCount,
			Focused:       m.focused,
			ShowCursor:    !m.credForm.active && (m.activeTab == modelTabModels || (m.activeTab == modelTabSlots && m.slotPicker.active) || (m.activeTab == modelTabAuto && (m.autoPoolFocused || m.slotPicker.active))),
			Body:          body,
			MinBodyHeight: max(4, bodyBudget),
			MaxBodyHeight: budget,
			Footer:        footer,
			Status:        m.statusText,
			StatusErr:     m.statusErr,
			Hints:         hints,
		})
	})
}

func (m *ModelPicker) footerHints() string {
	if m.credForm.active {
		noun := "key"
		if !m.credForm.masked {
			noun = "value"
		}
		if len(m.credForm.vars) > 1 {
			return "Type or paste " + noun + " · Tab next field · Enter save & connect · Esc cancel"
		}
		return "Type or paste " + noun + " · Enter save & connect · Esc cancel"
	}
	if m.selected >= 0 && m.selected < len(m.rows) {
		row := m.rows[m.selected]
		switch row.kind {
		case rowKindAutoHeader:
			var parts []string
			if strings.TrimSpace(string(m.query)) == "" {
				parts = append(parts, "Space fold")
			}
			switch {
			case len(m.autoCfg.Entries) == 0:
				parts = append(parts, "Enter configure")
			case m.autoCfg.MainActive:
				parts = append(parts, "Enter edit")
			default:
				parts = append(parts, "Enter activate", "Ctrl+E edit")
			}
			parts = append(parts, "Tab", "Esc")
			return strings.Join(parts, " · ")
		case rowKindAutoConfigure:
			return "Enter configure · Tab · Esc"
		case rowKindAutoPoolModel:
			if m.autoCfg.MainActive {
				return "Enter edit · Tab · Esc"
			}
			return "Enter activate · Ctrl+E edit · Tab · Esc"
		case rowKindProviderHeader:
			var parts []string
			if strings.TrimSpace(string(m.query)) == "" {
				parts = append(parts, "Space fold")
			}
			if row.hasAuth {
				parts = append(parts, "Enter refresh")
				if hasEditableVars(row.auth) {
					parts = append(parts, "Ctrl+E edit")
				}
				parts = append(parts, "Ctrl+D disconnect")
			}
			parts = append(parts, "Tab", "Esc")
			return strings.Join(parts, " · ")
		case rowKindConnectToggle:
			if row.expanded {
				return "Space/Enter collapse · Tab · Esc"
			}
			return "Space/Enter expand · Tab · Esc"
		case rowKindConnectAuth:
			if row.hasAuth && hasEditableVars(row.auth) {
				return "Enter connect · Ctrl+E edit · Tab · Esc"
			}
			return "Enter connect · Tab · Esc"
		case rowKindModel:
			if len(row.choice.Efforts) > 0 {
				return "Enter select · ←/→ thinking · Tab · Esc"
			}
			return "Enter select · Tab · Esc"
		}
	}
	return "Enter select · Tab · Esc"
}

func (m *ModelPicker) renderSelectionDesc(th *theme.Theme, w int) []string {
	if m.credForm.active || m.selected < 0 || m.selected >= len(m.rows) {
		return nil
	}
	row := m.rows[m.selected]
	var text string
	switch row.kind {
	case rowKindAutoHeader:
		if len(m.autoCfg.Entries) == 0 {
			text = "Auto routes each task across your chosen models & efforts while keeping warm KV caches hot. Press Enter to configure."
		} else if m.autoCfg.MainActive && m.autoCfg.ActiveModel != "" {
			extra := m.autoCfg.ActiveModel
			if m.autoCfg.ActiveEffort != "" {
				extra += " (" + m.autoCfg.ActiveEffort + ")"
			}
			if m.autoCfg.ActiveReason != "" {
				extra += " · " + m.autoCfg.ActiveReason
			}
			text = "Auto active → " + extra + ". Press Enter to edit pool."
		} else {
			text = fmt.Sprintf("Auto pool (%s) — routes Main while protecting warm KV caches. Press Enter to activate for Main, or Ctrl+E to edit.", formatModelCount(len(m.autoCfg.Entries)))
		}
	case rowKindAutoConfigure:
		text = "Open the Auto tab to pick models and thinking levels for automatic routing."
	case rowKindAutoPoolModel:
		if m.autoCfg.MainActive {
			text = "Included in the active Auto pool. Press Enter to edit models & efforts in the Auto tab."
		} else {
			text = "Included in the Auto pool. Press Enter to activate Auto, or Ctrl+E to edit the pool."
		}
	case rowKindModel:
		text = strings.TrimSpace(row.choice.Description)
	case rowKindProviderHeader:
		if row.hasAuth && row.auth.StatusDetail != "" {
			text = fmt.Sprintf("Connected (%s)", row.auth.StatusDetail)
		}
	case rowKindConnectToggle:
		text = "Expand to connect another provider or add another auth method."
	case rowKindConnectAuth:
		if row.hasAuth && row.auth.Hint != "" {
			text = row.auth.Hint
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

func (m *ModelPicker) renderModelsBody(th *theme.Theme, w, bodyBudget int) []string {
	if len(m.rows) == 0 {
		if len(m.query) > 0 {
			return []string{"  " + th.Fg(th.Muted, "No models or providers match the filter")}
		}
		return []string{
			"  " + th.Style().Fg(th.Warning).Bold().Render("⚠  No Providers Available"),
		}
	}

	nameColW := 18
	effortColW := 0
	provColW := 24
	for _, r := range m.rows {
		if r.kind == rowKindConnectAuth {
			lbl := r.vendor
			if r.authDisplay != "" {
				lbl += " · " + r.authDisplay
			}
			if lw := ansi.Width(lbl); lw > provColW {
				provColW = lw
			}
			continue
		}
		if r.kind != rowKindModel && r.kind != rowKindAutoPoolModel {
			continue
		}
		name := r.choice.Display
		if name == "" {
			name = r.choice.ModelID
		}
		if nw := ansi.Width(name); nw > nameColW {
			nameColW = nw
		}
		if r.kind == rowKindModel {
			for _, ef := range r.choice.Efforts {
				if ew := ansi.Width(ef); ew > effortColW {
					effortColW = ew
				}
			}
		}
	}
	nameColW = min(nameColW, max(16, w-28))
	provColW = min(provColW, min(34, max(20, w-40)))

	var credLines []string
	if m.credForm.active {
		credLines = m.renderCredForm(th, w)
	}
	rowHeight := func(idx int) int {
		if m.credForm.active && idx == m.selected &&
			(m.rows[idx].kind == rowKindProviderHeader || m.rows[idx].kind == rowKindConnectAuth) {
			return 1 + len(credLines)
		}
		return 1
	}

	// Clamp scrollTop against both shrinking rows and the selected row (+ inline credForm).
	if m.scrollTop < 0 {
		m.scrollTop = 0
	}
	if m.scrollTop >= len(m.rows) {
		m.scrollTop = max(0, len(m.rows)-1)
	}
	if m.selected < m.scrollTop {
		m.scrollTop = m.selected
	}

	// Pull scrollTop upward when remaining rows fit inside bodyBudget so collapsing
	// sections never leaves stale empty space below an "↑ more above" indicator.
	for m.scrollTop > 0 {
		need := 0
		for i := m.scrollTop - 1; i < len(m.rows); i++ {
			need += rowHeight(i)
		}
		if m.scrollTop-1 > 0 {
			need++ // "↑ more above"
		}
		if need <= bodyBudget {
			m.scrollTop--
		} else {
			break
		}
	}

	// Advance scrollTop until the selected row (and its full inline credForm) fit inside bodyBudget.
	for m.scrollTop < m.selected {
		used := 0
		if m.scrollTop > 0 && bodyBudget > 1 {
			used++ // "↑ more above"
		}
		for i := m.scrollTop; i <= m.selected; i++ {
			used += rowHeight(i)
		}
		if m.selected < len(m.rows)-1 && bodyBudget > 1 {
			used++ // reserve 1 line for "↓ more below"
		}
		if used <= bodyBudget {
			break
		}
		m.scrollTop++
	}

	var body []string
	if m.scrollTop > 0 && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}

	renderedEnd := m.scrollTop
	for i := m.scrollTop; i < len(m.rows); i++ {
		h := rowHeight(i)
		reserveBelow := 0
		if i < len(m.rows)-1 && bodyBudget > 1 {
			reserveBelow = 1
		}
		if len(body)+h+reserveBelow > bodyBudget && i > m.scrollTop {
			break
		}
		row := m.rows[i]
		isSel := i == m.selected

		switch row.kind {
		case rowKindAutoHeader:
			hdr := row.vendor + " · " + row.authDisplay
			chev := "▾ "
			if row.collapsed {
				chev = "› "
			}
			var meta string
			switch {
			case len(m.autoCfg.Entries) == 0:
				meta = "not configured"
			case m.autoCfg.MainActive:
				meta = "active · " + formatModelCount(len(m.autoCfg.Entries))
			default:
				meta = formatModelCount(len(m.autoCfg.Entries))
			}
			if isSel {
				metaStyle := th.Style().Fg(th.Muted)
				if m.autoCfg.MainActive && len(m.autoCfg.Entries) > 0 {
					metaStyle = th.Style().Fg(th.Focus)
				}
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: " ", style: th.Style()},
					surfaceSpan{text: chev, style: th.Style().Fg(th.Focus)},
					surfaceSpan{text: hdr, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: meta, style: metaStyle},
				))
			} else {
				metaStyled := th.Fg(th.Dim, meta)
				if m.autoCfg.MainActive && len(m.autoCfg.Entries) > 0 {
					metaStyled = th.Fg(th.Focus, meta)
				}
				line := "  " + th.Fg(th.Dim, chev) + th.Style().Fg(th.Muted).Bold().Render(hdr) + "  " + metaStyled
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case rowKindAutoConfigure:
			label := "+ Configure Auto pool"
			if isSel {
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: "   ", style: th.Style()},
					surfaceSpan{text: label, style: th.Style().Fg(th.Focus).Bold()},
				))
			} else {
				body = append(body, ansi.Truncate("    "+th.Fg(th.Focus, label), w, "…"))
			}

		case rowKindAutoPoolModel:
			c := row.choice
			name := c.Display
			if name == "" {
				name = c.ModelID
			}
			paddedName := ansi.PadRight(ansi.Truncate(name, nameColW, "…"), nameColW)

			winStr := fmt.Sprintf("%5s", formatWindowColumn(c.ContextWindow))

			var metaParts []string
			if len(row.autoEntry.Efforts) > 0 {
				metaParts = append(metaParts, strings.Join(row.autoEntry.Efforts, " / "))
			}
			if row.autoMetaLbl != "" {
				metaParts = append(metaParts, row.autoMetaLbl)
			}
			metaText := strings.Join(metaParts, " · ")

			if isSel {
				radioText, radioStyle := "○", th.Style().Fg(th.Dim)
				if m.autoCfg.MainActive {
					radioText, radioStyle = "●", th.Style().Fg(th.Focus)
				}
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: "   ", style: th.Style()},
					{text: radioText, style: radioStyle},
					{text: "  ", style: th.Style()},
					{text: paddedName, style: th.Style().Fg(th.TextBright).Bold()},
					{text: "  ", style: th.Style()},
					{text: winStr, style: th.Style().Fg(th.Dim)},
				}
				if metaText != "" {
					spans = append(spans,
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: metaText, style: th.Style().Fg(th.Dim)},
					)
				}
				body = append(body, renderSurfaceRow(th, w, spans...))
			} else {
				radio := th.Fg(th.Dim, "○")
				if m.autoCfg.MainActive {
					radio = th.Fg(th.Focus, "●")
				}
				metaCell := ""
				if metaText != "" {
					metaCell = "  " + th.Fg(th.Dim, metaText)
				}
				line := "    " + radio + "  " + th.Fg(th.Text, paddedName) + "  " + th.Fg(th.Dim, winStr) + metaCell
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case rowKindProviderHeader:
			hdr := row.vendor
			if row.authDisplay != "" {
				hdr += " · " + row.authDisplay
			}
			chev := "▾ "
			if row.collapsed {
				chev = "› "
			}
			meta := "connected"
			if row.modelCount > 0 {
				meta = formatModelCount(row.modelCount)
			}
			if isSel {
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: " ", style: th.Style()},
					surfaceSpan{text: chev, style: th.Style().Fg(th.Focus)},
					surfaceSpan{text: hdr, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: meta, style: th.Style().Fg(th.Muted)},
				))
			} else {
				line := "  " + th.Fg(th.Dim, chev) + th.Style().Fg(th.Muted).Bold().Render(hdr) + "  " + th.Fg(th.Dim, meta)
				body = append(body, ansi.Truncate(line, w, "…"))
			}
			if m.credForm.active && isSel {
				body = append(body, credLines...)
			}

		case rowKindModel:
			c := row.choice
			name := c.Display
			if name == "" {
				name = c.ModelID
			}
			paddedName := ansi.PadRight(ansi.Truncate(name, nameColW, "…"), nameColW)
			labels := modelLabels(c)

			if isSel {
				radioText, radioStyle := "○", th.Style().Fg(th.Dim)
				if c.Current {
					radioText, radioStyle = "●", th.Style().Fg(th.Focus)
				}
				winText, winStyle := fmt.Sprintf("%5s", formatWindowColumn(c.ContextWindow)), th.Style().Fg(th.Dim)
				if c.ContextWindow == 0 {
					winText, winStyle = "    ⚠", th.Style().Fg(th.Warning)
				}
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: "   ", style: th.Style()},
					{text: radioText, style: radioStyle},
					{text: "  ", style: th.Style()},
					{text: paddedName, style: th.Style().Fg(th.TextBright).Bold()},
					{text: "  ", style: th.Style()},
					{text: winText, style: winStyle},
				}
				if effortColW > 0 {
					spans = append(spans, surfaceSpan{text: "  ", style: th.Style()})
					spans = append(spans, effortCellSpans(c, effortColW, th)...)
				}
				if labels != "" {
					spans = append(spans,
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: labels, style: th.Style().Fg(th.Dim)},
					)
				}
				body = append(body, renderSurfaceRow(th, w, spans...))
			} else {
				radio := th.Fg(th.Dim, "○")
				if c.Current {
					radio = th.Fg(th.Focus, "●")
				}
				winStr := formatWindowColumn(c.ContextWindow)
				winCell := th.Fg(th.Dim, fmt.Sprintf("%5s", winStr))
				if c.ContextWindow == 0 {
					winCell = th.Fg(th.Warning, "    ⚠")
				}
				effortCell := ""
				if effortColW > 0 {
					effortCell = "  " + renderEffortCell(c, effortColW, th)
				}
				labelCell := ""
				if labels != "" {
					labelCell = "  " + th.Fg(th.Dim, labels)
				}
				line := "    " + radio + "  " + th.Fg(th.Text, paddedName) + "  " + winCell + effortCell + labelCell
				body = append(body, ansi.Truncate(line, w, "…"))
			}

		case rowKindConnectToggle:
			chev := "› "
			if row.expanded {
				chev = "▾ "
			}
			label := fmt.Sprintf("+ Connect provider (%d available)", row.connectCount)
			if isSel {
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: " ", style: th.Style()},
					surfaceSpan{text: chev, style: th.Style().Fg(th.Focus)},
					surfaceSpan{text: label, style: th.Style().Fg(th.Focus).Bold()},
				))
			} else {
				body = append(body, ansi.Truncate("  "+th.Fg(th.Focus, chev+label), w, "…"))
			}

		case rowKindConnectAuth:
			label := row.vendor
			if row.authDisplay != "" {
				label += " · " + row.authDisplay
			}
			padded := ansi.PadRight(ansi.Truncate(label, provColW, "…"), provColW)
			if isSel {
				infoSpan := providerStatusSpan(row.auth, th)
				body = append(body, renderSurfaceRow(th, w,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: "   ", style: th.Style()},
					surfaceSpan{text: "+", style: th.Style().Fg(th.Focus)},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: padded, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: "  ", style: th.Style()},
					infoSpan,
				))
			} else {
				info := providerStatusLabel(row.auth, th)
				line := "    " + th.Fg(th.Dim, "+") + "  " + th.Fg(th.Text, padded) + "  " + info
				body = append(body, ansi.Truncate(line, w, "…"))
			}
			if m.credForm.active && isSel {
				body = append(body, credLines...)
			}
		}
		renderedEnd = i + 1
	}
	if renderedEnd < len(m.rows) && bodyBudget > 1 {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}
	return body
}

func (m *ModelPicker) renderCredForm(th *theme.Theme, w int) []string {
	var out []string
	if m.credForm.hint != "" {
		for _, line := range ansi.Wrap(th.Fg(th.Muted, m.credForm.hint), max(1, w-6)) {
			out = append(out, "      "+line)
		}
	}
	for i, varName := range m.credForm.vars {
		val := string(m.credForm.values[i])
		display := val
		if m.credForm.masked && len(m.credForm.values[i]) > 0 {
			display = strings.Repeat("•", len(m.credForm.values[i]))
		}
		isFoc := i == m.credForm.focus
		label := th.Fg(th.Muted, varName+": ")
		if isFoc {
			label = th.Style().Fg(th.Focus).Bold().Render(varName + ": ")
		}
		boxW := max(12, min(42, w-len(varName)-10))
		var spans []surfaceSpan
		spans = append(spans, surfaceSpan{text: " ", style: th.Style()})
		if isFoc {
			spans = append(spans,
				surfaceSpan{text: clipInputTail(display, max(1, boxW-3)), style: th.Style().Fg(th.TextBright)},
				surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")},
			)
		} else if display == "" {
			spans = append(spans, surfaceSpan{text: "(empty)", style: th.Style().Fg(th.Dim)})
		} else {
			spans = append(spans, surfaceSpan{text: clipInputTail(display, max(1, boxW-2)), style: th.Style().Fg(th.Muted)})
		}
		inputBox := renderSurfaceRow(th, boxW, spans...)
		out = append(out, "      "+label+inputBox)
	}
	if m.credForm.errMsg != "" {
		out = append(out, "      "+th.Fg(th.Error, m.credForm.errMsg))
	}
	return out
}

func effortCellSpans(c ModelChoice, width int, th *theme.Theme) []surfaceSpan {
	if c.Effort == "" || len(c.Efforts) == 0 {
		return []surfaceSpan{{text: strings.Repeat(" ", width+4), style: th.Style()}}
	}
	cell := ansi.PadRight(c.Effort, width)
	idx := slices.Index(c.Efforts, c.Effort)
	spans := make([]surfaceSpan, 0, 5)
	if idx > 0 {
		spans = append(spans,
			surfaceSpan{text: "‹", style: th.Style().Fg(th.Focus)},
			surfaceSpan{text: " ", style: th.Style()},
		)
	} else {
		spans = append(spans, surfaceSpan{text: "  ", style: th.Style()})
	}
	spans = append(spans, surfaceSpan{text: cell, style: th.Style().Fg(th.TextBright)})
	if idx >= 0 && idx < len(c.Efforts)-1 {
		spans = append(spans,
			surfaceSpan{text: " ", style: th.Style()},
			surfaceSpan{text: "›", style: th.Style().Fg(th.Focus)},
		)
	} else {
		spans = append(spans, surfaceSpan{text: "  ", style: th.Style()})
	}
	return spans
}

func renderEffortCell(c ModelChoice, width int, th *theme.Theme) string {
	if c.Effort == "" || len(c.Efforts) == 0 {
		return strings.Repeat(" ", width+4)
	}
	return th.Fg(th.Dim, "  "+ansi.PadRight(c.Effort, width)+"  ")
}

func modelLabels(c ModelChoice) string {
	var labels []string
	if c.TextOnly {
		labels = append(labels, "text-only")
	}
	if c.Thinks && len(c.Efforts) == 0 {
		labels = append(labels, "thinking")
	}
	return strings.Join(labels, " · ")
}

func providerStatusSpan(am AuthMethodEntry, th *theme.Theme) surfaceSpan {
	switch am.Status {
	case llm.StatusConnected:
		if am.StatusDetail != "" {
			return surfaceSpan{text: fmt.Sprintf("connected (%s)", am.StatusDetail), style: th.Style().Fg(th.Success)}
		}
		return surfaceSpan{text: "connected", style: th.Style().Fg(th.Success)}
	case llm.StatusAvailable:
		if am.StatusDetail != "" {
			return surfaceSpan{text: fmt.Sprintf("ready (%s) · Enter to connect", am.StatusDetail), style: th.Style().Fg(th.Warning)}
		}
		return surfaceSpan{text: "ready · Enter to connect", style: th.Style().Fg(th.Warning)}
	default:
		if am.InteractiveLogin {
			return surfaceSpan{text: "Enter to sign in", style: th.Style().Fg(th.Dim)}
		}
		if len(am.EnvVars) > 0 {
			return surfaceSpan{text: am.EnvVars[0], style: th.Style().Fg(th.Dim)}
		}
		return surfaceSpan{text: "not configured", style: th.Style().Fg(th.Dim)}
	}
}

func providerStatusLabel(am AuthMethodEntry, th *theme.Theme) string {
	sp := providerStatusSpan(am, th)
	return sp.style.Render(sp.text)
}

func formatWindowColumn(tokens int) string {
	switch {
	case tokens >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(tokens)/1_000_000)
	case tokens >= 1_000:
		return fmt.Sprintf("%dk", tokens/1_000)
	case tokens > 0:
		return fmt.Sprintf("%d", tokens)
	default:
		return ""
	}
}
