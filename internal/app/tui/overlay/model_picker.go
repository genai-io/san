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

// ModelChoice describes one selectable provider/model row matching San's
// columnar /model layout.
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

// ProviderEntry describes one provider group in the Providers tab.
type ProviderEntry struct {
	ID          string
	Name        string
	AuthMethods []AuthMethodEntry
}

// ModelPickerCallbacks wires real provider & model actions from Host into the
// overlay without coupling overlay to Host internals.
type ModelPickerCallbacks struct {
	OnPickModel          func(ModelChoice)
	OnChangeEffort       func(modelID, effort string)
	OnChangeChoiceEffort func(choice ModelChoice, effort string)
	OnSaveRole           func(slot setting.ModelSlot, cfg setting.ModelConfig)
	OnConnect            func(providerID string, auth llm.AuthMethod, secrets map[string]string)
	OnLogin              func(providerID string, auth llm.AuthMethod)
	OnDisconnect         func(providerID string, auth llm.AuthMethod)
	OnRefresh            func(providerID string, auth llm.AuthMethod)
	OnCancel             func()
}

type modelListRow struct {
	isHeader bool
	header   string
	choice   ModelChoice
}

type providerListRow struct {
	isAuth   bool
	provider ProviderEntry
	auth     AuthMethodEntry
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

// ModelPicker reproduces San's /model overlay inside a crisp rounded card
// border (separating it cleanly from the live transcript behind it):
//   - "Models" / "Providers" tabs + SurfaceBg search input with IME cursor
//   - Provider-grouped columnar model grid with radio marks, aligned context
//     window, ←/→ thinking effort stepper, labels, and 2-line description
//   - Real Providers tab: status dots, expandable multi-method auth list,
//     inline masked credential form with paste, OAuth login prompt, refresh,
//     and disconnect.
type ModelPicker struct {
	tui.Node
	choices   []ModelChoice
	providers []ProviderEntry
	roles     []RoleAssignment
	callbacks ModelPickerCallbacks

	activeTab     int // 0 = Models, 1 = Providers, 2 = Roles
	query         []rune
	modelRows     []modelListRow
	providerRows  []providerListRow
	roleRows      []RoleAssignment
	assigningRole *RoleAssignment
	expandedProv  map[string]bool
	selected      int
	scrollTop     int
	focused       bool

	credForm   credFormState
	statusText string
	statusErr  bool

	// Cached tab hit geometry from last render for mouse clicking.
	tabSpans []tabSpan
	tabRowY  int
}

func NewModelPicker(choices []ModelChoice, providers []ProviderEntry, cb ModelPickerCallbacks) *ModelPicker {
	m := &ModelPicker{
		choices:      choices,
		providers:    providers,
		callbacks:    cb,
		expandedProv: make(map[string]bool),
	}
	if len(choices) == 0 && len(providers) > 0 {
		m.activeTab = 1
	}
	m.rebuildModelRows()
	m.rebuildProviderRows()
	return m
}

// Reload updates models and provider statuses in place (e.g. after a connect,
// OAuth login, refresh, or disconnect finishes asynchronously).
func (m *ModelPicker) Reload(choices []ModelChoice, providers []ProviderEntry) {
	m.choices = choices
	m.providers = providers
	m.rebuildModelRows()
	m.rebuildProviderRows()
	m.Changed()
}

// SetStatus displays a live async status line inside the panel (e.g.,
// "Connecting…", OAuth URL/code, or "✓ Connected (12 models)").
func (m *ModelPicker) SetStatus(text string, isErr bool) {
	m.statusText = text
	m.statusErr = isErr
	m.Changed()
}

func (m *ModelPicker) Focused() bool     { return m.focused }
func (m *ModelPicker) SetFocused(f bool) { m.focused = f; m.Changed() }

func (m *ModelPicker) rebuildModelRows() {
	q := strings.ToLower(strings.TrimSpace(string(m.query)))
	var filtered []ModelChoice
	for _, c := range m.choices {
		if q == "" {
			filtered = append(filtered, c)
			continue
		}
		hay := strings.ToLower(c.Display + " " + c.ModelID + " " + c.ProviderName + " " + c.ProviderID + " " + c.AuthMethod + " " + c.ProviderID + ":" + c.AuthMethod + " " + c.Description)
		if strings.Contains(hay, q) {
			filtered = append(filtered, c)
		}
	}

	groups := make(map[string][]ModelChoice)
	var order []string
	activeGroup := ""
	for _, c := range filtered {
		gk := c.ProviderID
		if c.AuthMethod != "" {
			gk += ":" + c.AuthMethod
		}
		if c.Current {
			activeGroup = gk
		}
		if _, ok := groups[gk]; !ok {
			order = append(order, gk)
		}
		groups[gk] = append(groups[gk], c)
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i] == activeGroup {
			return true
		}
		if order[j] == activeGroup {
			return false
		}
		return order[i] < order[j]
	})

	m.modelRows = m.modelRows[:0]
	curIdx, firstSel := -1, -1
	if m.assigningRole != nil && (q == "" || strings.Contains("inherit default session", q)) {
		m.modelRows = append(m.modelRows, modelListRow{isHeader: true, header: "Inheritance"})
		firstSel = len(m.modelRows)
		label := "Inherit (default)"
		desc := "Inherit the active session model."
		if m.assigningRole.HasParent && m.assigningRole.ParentConfigured {
			label = "Inherit session model"
			desc = "Override parent category and inherit the active session model."
		} else if m.assigningRole.HasParent {
			desc = "Inherit from parent category or the active session model."
		}
		m.modelRows = append(m.modelRows, modelListRow{choice: ModelChoice{
			ModelID:     "__inherit__",
			Display:     label,
			Description: desc,
		}})
	}
	assignMatchIdx := -1
	for _, gk := range order {
		items := groups[gk]
		hdr := items[0].ProviderName
		if hdr == "" {
			hdr = llm.ProviderDisplayName(llm.ProviderID(items[0].ProviderID))
		}
		m.modelRows = append(m.modelRows, modelListRow{isHeader: true, header: hdr})
		for _, c := range items {
			idx := len(m.modelRows)
			if firstSel < 0 {
				firstSel = idx
			}
			if c.Current && curIdx < 0 {
				curIdx = idx
			}
			if m.assigningRole != nil && assignMatchIdx < 0 && m.assigningRole.Config.Model != "" {
				ref := llm.FormatModelRef(llm.ProviderID(c.ProviderID), llm.AuthMethod(c.AuthMethod), c.ModelID)
				if ref == m.assigningRole.Config.Model || c.ModelID == m.assigningRole.Config.Model {
					assignMatchIdx = idx
				}
			}
			m.modelRows = append(m.modelRows, modelListRow{choice: c})
		}
	}

	if m.activeTab == 0 {
		switch {
		case m.assigningRole != nil && assignMatchIdx >= 0:
			m.selected = assignMatchIdx
		case m.assigningRole != nil && firstSel >= 0:
			m.selected = firstSel
		case curIdx >= 0:
			m.selected = curIdx
		case firstSel >= 0:
			m.selected = firstSel
		default:
			m.selected = 0
		}
		m.scrollTop = 0
	}
	m.Changed()
}

func (m *ModelPicker) rebuildProviderRows() {
	q := strings.ToLower(strings.TrimSpace(string(m.query)))
	m.providerRows = m.providerRows[:0]
	for _, p := range m.providers {
		if q != "" {
			hay := strings.ToLower(p.Name + " " + p.ID)
			for _, am := range p.AuthMethods {
				hay += " " + strings.ToLower(am.DisplayName+" "+strings.Join(am.EnvVars, " "))
			}
			if !strings.Contains(hay, q) {
				continue
			}
		}
		m.providerRows = append(m.providerRows, providerListRow{provider: p})
		if m.expandedProv[p.ID] && len(p.AuthMethods) > 1 {
			for _, am := range p.AuthMethods {
				m.providerRows = append(m.providerRows, providerListRow{
					isAuth:   true,
					provider: p,
					auth:     am,
				})
			}
		}
	}
	if m.activeTab == 1 && m.selected >= len(m.providerRows) {
		m.selected = max(0, len(m.providerRows)-1)
	}
	m.Changed()
}

func (m *ModelPicker) HandlePaste(p term.PasteEvent) bool {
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
	m.query = append(m.query, []rune(clean)...)
	m.onQueryChanged()
	return true
}

func (m *ModelPicker) onQueryChanged() {
	m.scrollTop = 0
	switch m.activeTab {
	case 0:
		m.rebuildModelRows()
	case 1:
		m.rebuildProviderRows()
	case 2:
		m.rebuildRoleRows()
	}
}

func (m *ModelPicker) HandleKey(k term.KeyEvent) bool {
	if m.credForm.active {
		return m.handleCredFormKey(k)
	}

	switch k.Code {
	case term.KeyEscape:
		if m.assigningRole != nil {
			slot := m.assigningRole.Slot
			m.assigningRole = nil
			m.setActiveTab(2)
			m.selectRoleSlot(slot)
			return true
		}
		if m.callbacks.OnCancel != nil {
			m.callbacks.OnCancel()
		}
		return true

	case term.KeyTab:
		if m.assigningRole != nil {
			return true
		}
		m.setActiveTab((m.activeTab + 1) % len(m.tabs()))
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
			m.onQueryChanged()
		}
		return true
	}

	if m.activeTab == 2 {
		if m.handleRoleKey(k) {
			return true
		}
	}

	switch k.Code {
	case term.KeyLeft:
		if m.activeTab == 0 && m.assigningRole == nil {
			m.stepEffort(-1)
		}
		return true

	case term.KeyRight:
		if m.activeTab == 0 && m.assigningRole == nil {
			m.stepEffort(1)
		}
		return true

	case term.KeyEnter:
		if m.activeTab == 0 {
			if m.selected >= 0 && m.selected < len(m.modelRows) && !m.modelRows[m.selected].isHeader {
				if m.assigningRole != nil {
					m.finishAssignRole(m.modelRows[m.selected].choice)
					return true
				}
				if m.callbacks.OnPickModel != nil {
					m.callbacks.OnPickModel(m.modelRows[m.selected].choice)
				}
			}
			return true
		}
		m.activateProviderRow()
		return true

	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return true
		}
		if m.activeTab == 1 && len(m.query) == 0 {
			switch k.Rune {
			case 'd':
				m.disconnectFocusedProvider()
				return true
			case 'e':
				if m.editFocusedProvider() {
					return true
				}
			case 'r':
				m.refreshFocusedProvider()
				return true
			}
		}
		m.query = append(m.query, k.Rune)
		m.onQueryChanged()
		return true
	}
	return true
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

func (m *ModelPicker) moveSelection(step int) {
	if m.activeTab == 1 {
		if len(m.providerRows) == 0 {
			return
		}
		m.selected = (m.selected + step + len(m.providerRows)) % len(m.providerRows)
		m.Changed()
		return
	}
	if m.activeTab == 2 {
		if len(m.roleRows) == 0 {
			return
		}
		m.selected = (m.selected + step + len(m.roleRows)) % len(m.roleRows)
		m.Changed()
		return
	}
	if len(m.modelRows) == 0 {
		return
	}
	n := len(m.modelRows)
	for tries := 0; tries < n; tries++ {
		m.selected = (m.selected + step + n) % n
		if !m.modelRows[m.selected].isHeader {
			m.Changed()
			return
		}
	}
}

func (m *ModelPicker) stepEffort(dir int) {
	if m.selected < 0 || m.selected >= len(m.modelRows) || m.modelRows[m.selected].isHeader {
		return
	}
	c := &m.modelRows[m.selected].choice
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

func (m *ModelPicker) focusedAuthMethod() (AuthMethodEntry, bool) {
	if m.selected < 0 || m.selected >= len(m.providerRows) {
		return AuthMethodEntry{}, false
	}
	row := m.providerRows[m.selected]
	if row.isAuth {
		return row.auth, true
	}
	if len(row.provider.AuthMethods) == 1 {
		return row.provider.AuthMethods[0], true
	}
	// If multi-method provider has a connected method, return it for disconnect/refresh.
	for _, am := range row.provider.AuthMethods {
		if am.Status == llm.StatusConnected {
			return am, true
		}
	}
	return AuthMethodEntry{}, false
}

func (m *ModelPicker) activateProviderRow() {
	if m.selected < 0 || m.selected >= len(m.providerRows) {
		return
	}
	row := m.providerRows[m.selected]
	if !row.isAuth && len(row.provider.AuthMethods) > 1 {
		m.expandedProv[row.provider.ID] = !m.expandedProv[row.provider.ID]
		m.rebuildProviderRows()
		return
	}
	var am AuthMethodEntry
	if row.isAuth {
		am = row.auth
	} else if len(row.provider.AuthMethods) == 1 {
		am = row.provider.AuthMethods[0]
	} else {
		return
	}

	switch am.Status {
	case llm.StatusConnected:
		m.SetStatus("Refreshing models…", false)
		if m.callbacks.OnRefresh != nil {
			m.callbacks.OnRefresh(am.ProviderID, am.AuthMethod)
		}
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

func (m *ModelPicker) editFocusedProvider() bool {
	am, ok := m.focusedAuthMethod()
	if !ok || (len(am.EnvVars) == 0 && len(am.OptionalEnvVars) == 0) {
		return false
	}
	m.openCredentialForm(am)
	return true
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

func (m *ModelPicker) disconnectFocusedProvider() {
	am, ok := m.focusedAuthMethod()
	if !ok || am.Status != llm.StatusConnected {
		return
	}
	m.SetStatus("Disconnecting…", false)
	if m.callbacks.OnDisconnect != nil {
		m.callbacks.OnDisconnect(am.ProviderID, am.AuthMethod)
	}
}

func (m *ModelPicker) refreshFocusedProvider() {
	am, ok := m.focusedAuthMethod()
	if !ok || am.Status != llm.StatusConnected {
		return
	}
	m.SetStatus("Refreshing models…", false)
	if m.callbacks.OnRefresh != nil {
		m.callbacks.OnRefresh(am.ProviderID, am.AuthMethod)
	}
}

func (m *ModelPicker) setActiveTab(tab int) {
	tabs := m.tabs()
	if tab < 0 || tab >= len(tabs) {
		return
	}
	m.activeTab = tab
	m.assigningRole = nil
	m.query = m.query[:0]
	m.scrollTop = 0
	m.statusText = ""
	switch m.activeTab {
	case 0:
		m.rebuildModelRows()
	case 1:
		m.selected = 0
		m.rebuildProviderRows()
	case 2:
		m.selected = 0
		m.rebuildRoleRows()
	}
}

func (m *ModelPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel && !m.credForm.active {
		if e.WheelDelta < 0 {
			m.moveSelection(-1)
		} else {
			m.moveSelection(1)
		}
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft && !m.credForm.active && m.assigningRole == nil {
		if e.Y == m.tabRowY {
			for i, sp := range m.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					if m.activeTab != i {
						m.setActiveTab(i)
					}
					return tui.MouseResult{Handled: true}
				}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

var modelPickerTabs = []string{"Models", "Providers"}

func (m *ModelPicker) Render(ctx tui.RenderContext, width int) []string {
	return m.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)

		tabs := m.tabs()
		_, m.tabSpans = layoutTabStrip(th, tabs, m.activeTab, innerW)
		m.tabRowY = cardTabRowY

		budget := CardBodyHeight(ctx.Viewport.Height, true, true)
		listLimit := max(2, budget-3)

		var body []string
		var footer []string
		switch m.activeTab {
		case 0:
			body, footer = m.renderModelsBody(th, innerW, listLimit)
		case 1:
			body = m.renderProvidersBody(th, innerW, listLimit)
		case 2:
			body, footer = m.renderRolesBody(th, innerW, listLimit)
		}

		searchHint := "Type to filter models..."
		searchCount := ""
		switch m.activeTab {
		case 1:
			searchHint = "Type to filter providers..."
		case 2:
			searchHint = "Type to filter roles..."
			if len(m.query) > 0 {
				searchCount = formatFilterCount(len(m.roleRows), len(m.roles))
			}
		default:
			if len(m.query) > 0 {
				cnt := 0
				for _, r := range m.modelRows {
					if !r.isHeader && r.choice.ModelID != "__inherit__" {
						cnt++
					}
				}
				searchCount = formatFilterCount(cnt, len(m.choices))
			}
		}

		var hints string
		switch {
		case m.credForm.active:
			noun := "key"
			if !m.credForm.masked {
				noun = "value"
			}
			if len(m.credForm.vars) > 1 {
				hints = "Type or paste " + noun + " · Tab next field · Enter save & connect · Esc cancel"
			} else {
				hints = "Type or paste " + noun + " · Enter save & connect · Esc cancel"
			}
		case m.assigningRole != nil:
			hints = "↑/↓ navigate · Enter assign to " + string(m.assigningRole.Slot) + " · Esc cancel"
		case m.activeTab == 0:
			hints = "↑/↓ navigate · ←/→ effort · Tab switch tab · Enter select · Esc close"
		case m.activeTab == 2:
			hints = "↑/↓ navigate · Enter pick model · ←/→ effort · Ctrl+S strict · Ctrl+X/Del reset · Tab switch · Esc close"
		default:
			hints = "↑/↓ navigate · Enter connect/expand · e edit · d disconnect · r refresh · Tab switch tab · Esc close"
		}

		return RenderCard(ctx, cols, CardFrame{
			Glyph:         "◈",
			Title:         "Models",
			Tagline:       "switch model, roles, or configure providers",
			Tabs:          tabs,
			ActiveTab:     m.activeTab,
			Searchable:    true,
			SearchQuery:   string(m.query),
			SearchHint:    searchHint,
			SearchCount:   searchCount,
			Focused:       m.focused,
			ShowCursor:    !m.credForm.active,
			Body:          body,
			MinBodyHeight: max(4, budget-len(footer)-1),
			Footer:        footer,
			Status:        m.statusText,
			StatusErr:     m.statusErr,
			Hints:         hints,
		})
	})
}

func (m *ModelPicker) renderModelsBody(th *theme.Theme, w, listLimit int) ([]string, []string) {
	if len(m.choices) == 0 && m.assigningRole == nil {
		return []string{
			"  " + th.Style().Fg(th.Warning).Bold().Render("⚠  No Models Available"),
			"",
			"  " + th.Fg(th.Text, "No LLM provider is connected yet."),
			"  " + th.Fg(th.Text, "Press ") + th.Style().Fg(th.Focus).Bold().Render("Tab") + th.Fg(th.Text, " to switch to Providers and connect one."),
		}, nil
	}
	if len(m.modelRows) == 0 {
		return []string{"  " + th.Fg(th.Muted, "No models match the filter")}, nil
	}

	nameColW := 18
	effortColW := 0
	for _, r := range m.modelRows {
		if r.isHeader {
			continue
		}
		name := r.choice.Display
		if name == "" {
			name = r.choice.ModelID
		}
		if nw := ansi.Width(name); nw > nameColW {
			nameColW = nw
		}
		for _, ef := range r.choice.Efforts {
			if ew := ansi.Width(ef); ew > effortColW {
				effortColW = ew
			}
		}
	}
	nameColW = min(nameColW, max(16, w-26))

	if m.selected < m.scrollTop {
		m.scrollTop = m.selected
	}
	if m.selected >= m.scrollTop+listLimit {
		m.scrollTop = m.selected - listLimit + 1
	}
	if m.scrollTop > 0 && !m.modelRows[m.scrollTop].isHeader && m.modelRows[m.scrollTop-1].isHeader && m.selected == m.scrollTop {
		m.scrollTop--
	}

	var body []string
	end := min(len(m.modelRows), m.scrollTop+listLimit)
	if m.scrollTop > 0 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}
	for i := m.scrollTop; i < end; i++ {
		row := m.modelRows[i]
		if row.isHeader {
			body = append(body, th.Style().Fg(th.Muted).Bold().Render(row.header))
			continue
		}
		c := row.choice
		isSel := i == m.selected
		name := c.Display
		if name == "" {
			name = c.ModelID
		}
		paddedName := ansi.PadRight(ansi.Truncate(name, nameColW, "…"), nameColW)

		radio := th.Fg(th.Dim, "○")
		if c.Current {
			radio = th.Fg(th.Focus, "●")
		}
		winStr := formatWindowColumn(c.ContextWindow)
		winCell := th.Fg(th.Dim, fmt.Sprintf("%5s", winStr))
		if c.ModelID == "__inherit__" {
			winCell = th.Fg(th.Dim, "     ")
		} else if c.ContextWindow == 0 {
			winCell = th.Fg(th.Warning, "    ⚠")
		}

		effortCell := ""
		if effortColW > 0 {
			effortCell = "  " + renderEffortCell(c, isSel, effortColW, th)
		}

		labels := modelLabels(c)
		labelCell := ""
		if labels != "" {
			labelCell = "  " + th.Fg(th.Dim, labels)
		}

		var line string
		if isSel {
			line = th.Style().Fg(th.Focus).Bold().Render("▸ ") + radio + "  " +
				th.Style().Fg(th.TextBright).Bold().Render(paddedName) + "  " + winCell + effortCell + labelCell
		} else {
			line = "  " + radio + "  " + th.Fg(th.Text, paddedName) + "  " + winCell + effortCell + labelCell
		}
		body = append(body, ansi.Truncate(line, w, "…"))
	}
	if end < len(m.modelRows) {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}

	var desc []string
	if m.selected >= 0 && m.selected < len(m.modelRows) && !m.modelRows[m.selected].isHeader {
		if text := strings.TrimSpace(m.modelRows[m.selected].choice.Description); text != "" {
			wrapped := ansi.Wrap(th.Fg(th.Muted, text), max(1, w-2))
			if len(wrapped) > 2 {
				wrapped = wrapped[:2]
				wrapped[1] = ansi.Truncate(wrapped[1], max(1, w-3), "…")
			}
			for _, dl := range wrapped {
				desc = append(desc, "  "+dl)
			}
		}
	}
	return body, desc
}

func (m *ModelPicker) renderProvidersBody(th *theme.Theme, w, listLimit int) []string {
	if len(m.providerRows) == 0 {
		return []string{"  " + th.Fg(th.Muted, "No providers match the filter")}
	}
	if m.selected < m.scrollTop {
		m.scrollTop = m.selected
	}
	if m.selected >= m.scrollTop+listLimit {
		m.scrollTop = m.selected - listLimit + 1
	}

	var body []string
	end := min(len(m.providerRows), m.scrollTop+listLimit)
	if m.scrollTop > 0 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}
	const nameColW = 26
	for i := m.scrollTop; i < end; i++ {
		row := m.providerRows[i]
		isSel := i == m.selected
		if !row.isAuth {
			best := bestProviderStatus(row.provider.AuthMethods)
			dot := providerStatusDot(best, th)
			info := ""
			if len(row.provider.AuthMethods) == 1 {
				if len(row.provider.AuthMethods[0].EnvVars) > 0 {
					info = th.Fg(th.Dim, row.provider.AuthMethods[0].EnvVars[0])
				}
			} else {
				arrow := "▸"
				if m.expandedProv[row.provider.ID] {
					arrow = "▾"
				}
				info = th.Fg(th.Dim, fmt.Sprintf("%s %d auth methods", arrow, len(row.provider.AuthMethods)))
			}
			padded := ansi.PadRight(ansi.Truncate(row.provider.Name, nameColW, "…"), nameColW)
			if isSel {
				body = append(body, ansi.Truncate(th.Style().Fg(th.Focus).Bold().Render("▸ ")+dot+" "+th.Style().Fg(th.TextBright).Bold().Render(padded)+"  "+info, w, "…"))
			} else {
				body = append(body, ansi.Truncate("  "+dot+" "+th.Fg(th.Text, padded)+"  "+info, w, "…"))
			}
		} else {
			am := row.auth
			dot := providerStatusDot(am.Status, th)
			info := providerStatusLabel(am, th)
			padded := ansi.PadRight(ansi.Truncate(am.DisplayName, nameColW-2, "…"), nameColW-2)
			if isSel {
				body = append(body, ansi.Truncate("  "+th.Style().Fg(th.Focus).Bold().Render("▸ ")+dot+" "+th.Style().Fg(th.TextBright).Bold().Render(padded)+"  "+info, w, "…"))
			} else {
				body = append(body, ansi.Truncate("    "+dot+" "+th.Fg(th.Text, padded)+"  "+info, w, "…"))
			}
		}

		// Render inline credential form right under the active row.
		if m.credForm.active && isSel {
			body = append(body, m.renderCredForm(th, w)...)
		}
	}
	if end < len(m.providerRows) {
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

func renderEffortCell(c ModelChoice, focused bool, width int, th *theme.Theme) string {
	if c.Effort == "" || len(c.Efforts) == 0 {
		return strings.Repeat(" ", width+4)
	}
	cell := ansi.PadRight(c.Effort, width)
	if !focused {
		return th.Fg(th.Dim, "  "+cell+"  ")
	}
	idx := slices.Index(c.Efforts, c.Effort)
	left, right := "  ", "  "
	if idx > 0 {
		left = th.Fg(th.Focus, "‹") + " "
	}
	if idx >= 0 && idx < len(c.Efforts)-1 {
		right = " " + th.Fg(th.Focus, "›")
	}
	return left + th.Fg(th.TextBright, cell) + right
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

func bestProviderStatus(methods []AuthMethodEntry) llm.Status {
	best := llm.StatusNotConfigured
	for _, am := range methods {
		if am.Status == llm.StatusConnected {
			return llm.StatusConnected
		}
		if am.Status == llm.StatusAvailable {
			best = llm.StatusAvailable
		}
	}
	return best
}

func providerStatusDot(st llm.Status, th *theme.Theme) string {
	return dotForState(st == llm.StatusConnected, st == llm.StatusAvailable, false, th)
}

func providerStatusLabel(am AuthMethodEntry, th *theme.Theme) string {
	switch am.Status {
	case llm.StatusConnected:
		if am.StatusDetail != "" {
			return th.Fg(th.Success, fmt.Sprintf("connected (%s)", am.StatusDetail))
		}
		return th.Fg(th.Success, "connected")
	case llm.StatusAvailable:
		if am.StatusDetail != "" {
			return th.Fg(th.Warning, fmt.Sprintf("ready (%s) · Enter to connect", am.StatusDetail))
		}
		return th.Fg(th.Warning, "ready · Enter to connect")
	default:
		if am.InteractiveLogin {
			return th.Fg(th.Dim, "Enter to sign in")
		}
		if len(am.EnvVars) > 0 {
			return th.Fg(th.Dim, am.EnvVars[0])
		}
		return th.Fg(th.Dim, "not configured")
	}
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
