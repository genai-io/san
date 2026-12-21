package overlay

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/llm"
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
	OnPickModel          func(ModelChoice)
	OnChangeEffort       func(modelID, effort string)
	OnChangeChoiceEffort func(choice ModelChoice, effort string)
	OnConnect            func(providerID string, auth llm.AuthMethod, secrets map[string]string)
	OnLogin              func(providerID string, auth llm.AuthMethod)
	OnDisconnect         func(providerID string, auth llm.AuthMethod)
	OnRefresh            func(providerID string, auth llm.AuthMethod)
	OnCancel             func()
}

type modelRowKind int

const (
	rowKindProviderHeader modelRowKind = iota
	rowKindModel
	rowKindConnectToggle
	rowKindConnectAuth
)

type modelListRow struct {
	kind         modelRowKind
	vendor       string
	authDisplay  string
	choice       ModelChoice
	provider     ProviderEntry
	auth         AuthMethodEntry
	hasAuth      bool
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

	query           []rune
	rows            []modelListRow
	connectExpanded bool
	selected        int
	scrollTop       int
	focused         bool

	credForm   credFormState
	statusText string
	statusErr  bool
}

func NewModelPicker(choices []ModelChoice, providers []ProviderEntry, cb ModelPickerCallbacks) *ModelPicker {
	m := &ModelPicker{
		choices:   choices,
		providers: providers,
		callbacks: cb,
	}
	m.rebuildRows(true)
	return m
}

// Reload updates models and provider statuses in place after async connect,
// OAuth login, refresh, or disconnect completes.
func (m *ModelPicker) Reload(choices []ModelChoice, providers []ProviderEntry) {
	m.choices = choices
	m.providers = providers
	m.rebuildRows(false)
	m.Changed()
}

// SetStatus displays a live async status line inside the panel.
func (m *ModelPicker) SetStatus(text string, isErr bool) {
	m.statusText = text
	m.statusErr = isErr
	m.Changed()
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
		m.rows = append(m.rows, modelListRow{
			kind:        rowKindProviderHeader,
			vendor:      g.vendor,
			authDisplay: g.authDisp,
			provider:    g.provider,
			auth:        g.authMeta,
			hasAuth:     g.hasAuth,
		})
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
		provider ProviderEntry
		auth     AuthMethodEntry
	}
	var unconnected []unconnItem
	for _, p := range m.providers {
		for _, am := range p.AuthMethods {
			if am.Status == llm.StatusConnected {
				continue
			}
			if q != "" {
				hay := strings.ToLower(p.Name + " " + p.ID + " " + am.DisplayName + " " + string(am.AuthMethod) + " " + strings.Join(am.EnvVars, " "))
				if !strings.Contains(hay, q) {
					continue
				}
			}
			unconnected = append(unconnected, unconnItem{provider: p, auth: am})
		}
	}
	sort.SliceStable(unconnected, func(i, j int) bool {
		ai, aj := unconnected[i].auth.Status == llm.StatusAvailable, unconnected[j].auth.Status == llm.StatusAvailable
		if ai != aj {
			return ai
		}
		return false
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
	m.scrollTop = 0
	m.rebuildRows(true)
	return true
}

func (m *ModelPicker) HandleKey(k term.KeyEvent) bool {
	if m.credForm.active {
		return m.handleCredFormKey(k)
	}

	switch k.Code {
	case term.KeyEscape:
		if m.callbacks.OnCancel != nil {
			m.callbacks.OnCancel()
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
		m.stepEffort(-1)
		return true

	case term.KeyRight:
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
	if e.Type == term.MouseWheel && !m.credForm.active {
		if e.WheelDelta < 0 {
			m.moveSelection(-1)
		} else {
			m.moveSelection(1)
		}
		return tui.MouseResult{Handled: true}
	}
	return tui.MouseResult{Handled: true}
}

func (m *ModelPicker) Render(ctx tui.RenderContext, width int) []string {
	return m.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)

		budget := CardBodyHeight(ctx.Viewport.Height, false, true)
		footer := m.renderSelectionDesc(th, innerW)
		footerNeed := len(footer)
		if m.statusText != "" {
			footerNeed++
		}
		if footerNeed > 0 {
			footerNeed++ // separator blank line added by RenderCard
		}
		bodyBudget := max(2, budget-footerNeed)

		body := m.renderModelsBody(th, innerW, bodyBudget)

		searchCount := ""
		if len(m.query) > 0 {
			modelCnt, connCnt := 0, 0
			for _, r := range m.rows {
				switch r.kind {
				case rowKindModel:
					modelCnt++
				case rowKindConnectAuth:
					connCnt++
				}
			}
			if modelCnt > 0 || connCnt == 0 {
				searchCount = formatFilterCount(modelCnt, len(m.choices))
			} else {
				searchCount = fmt.Sprintf("(%d providers)", connCnt)
			}
		}

		hints := m.footerHints()

		return RenderCard(ctx, cols, CardFrame{
			Glyph:         "◈",
			Title:         "Models",
			Tagline:       "switch model or manage provider connections",
			Searchable:    true,
			SearchQuery:   string(m.query),
			SearchHint:    "Type to filter models or providers...",
			SearchCount:   searchCount,
			Focused:       m.focused,
			ShowCursor:    !m.credForm.active,
			Body:          body,
			MinBodyHeight: max(4, bodyBudget),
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
		case rowKindProviderHeader:
			if row.hasAuth && hasEditableVars(row.auth) {
				return "↑/↓ navigate · Enter/Ctrl+R refresh · Ctrl+E edit · Ctrl+D disconnect · Esc close"
			}
			return "↑/↓ navigate · Enter/Ctrl+R refresh · Ctrl+D disconnect · Esc close"
		case rowKindConnectToggle:
			return "↑/↓ navigate · Enter expand/collapse · Esc close"
		case rowKindConnectAuth:
			if row.hasAuth && hasEditableVars(row.auth) {
				return "↑/↓ navigate · Enter connect · Ctrl+E edit · Esc close"
			}
			return "↑/↓ navigate · Enter connect · Esc close"
		}
	}
	return "↑/↓ navigate · ←/→ effort · Enter select · Esc close"
}

func (m *ModelPicker) renderSelectionDesc(th *theme.Theme, w int) []string {
	if m.credForm.active || m.selected < 0 || m.selected >= len(m.rows) {
		return nil
	}
	row := m.rows[m.selected]
	var text string
	switch row.kind {
	case rowKindModel:
		text = strings.TrimSpace(row.choice.Description)
	case rowKindProviderHeader:
		var acts []string
		acts = append(acts, "Enter/Ctrl+R refresh")
		if row.hasAuth && hasEditableVars(row.auth) {
			acts = append(acts, "Ctrl+E edit")
		}
		acts = append(acts, "Ctrl+D disconnect")
		if row.hasAuth && row.auth.StatusDetail != "" {
			text = fmt.Sprintf("Connected (%s) — %s.", row.auth.StatusDetail, strings.Join(acts, ", "))
		} else {
			text = "Connected provider — " + strings.Join(acts, ", ") + "."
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
	for _, r := range m.rows {
		if r.kind != rowKindModel {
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
	nameColW = min(nameColW, max(16, w-28))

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
		if m.scrollTop > 0 {
			used++ // "↑ more above"
		}
		for i := m.scrollTop; i <= m.selected; i++ {
			used += rowHeight(i)
		}
		if m.selected < len(m.rows)-1 {
			used++ // reserve 1 line for "↓ more below"
		}
		if used <= bodyBudget {
			break
		}
		m.scrollTop++
	}

	var body []string
	if m.scrollTop > 0 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}

	renderedEnd := m.scrollTop
	for i := m.scrollTop; i < len(m.rows); i++ {
		h := rowHeight(i)
		reserveBelow := 0
		if i < len(m.rows)-1 {
			reserveBelow = 1
		}
		if len(body)+h+reserveBelow > bodyBudget && i > m.scrollTop {
			break
		}
		row := m.rows[i]
		isSel := i == m.selected

		switch row.kind {
		case rowKindProviderHeader:
			hdr := row.vendor
			if row.authDisplay != "" {
				hdr += " · " + row.authDisplay
			}
			right := th.Fg(th.Dim, "connected")
			if isSel && row.hasAuth {
				var acts []string
				acts = append(acts, "Ctrl+R refresh")
				if hasEditableVars(row.auth) {
					acts = append(acts, "Ctrl+E edit")
				}
				acts = append(acts, "Ctrl+D disconnect")
				right = th.Fg(th.Muted, strings.Join(acts, " · "))
			}
			var line string
			if isSel {
				line = th.Style().Fg(th.Focus).Bold().Render("▸ ") + th.Style().Fg(th.TextBright).Bold().Render(hdr) + "  " + right
			} else {
				line = "  " + th.Style().Fg(th.Muted).Bold().Render(hdr) + "  " + right
			}
			body = append(body, ansi.Truncate(line, w, "…"))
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
				effortCell = "  " + renderEffortCell(c, isSel, effortColW, th)
			}

			labels := modelLabels(c)
			labelCell := ""
			if labels != "" {
				labelCell = "  " + th.Fg(th.Dim, labels)
			}

			var line string
			if isSel {
				line = "  " + th.Style().Fg(th.Focus).Bold().Render("▸ ") + radio + "  " +
					th.Style().Fg(th.TextBright).Bold().Render(paddedName) + "  " + winCell + effortCell + labelCell
			} else {
				line = "    " + radio + "  " + th.Fg(th.Text, paddedName) + "  " + winCell + effortCell + labelCell
			}
			body = append(body, ansi.Truncate(line, w, "…"))

		case rowKindConnectToggle:
			prefix := "▸ "
			if row.expanded {
				prefix = "▾ "
			}
			label := fmt.Sprintf("+ Connect provider (%d available)", row.connectCount)
			var line string
			if isSel {
				line = th.Style().Fg(th.Focus).Bold().Render(prefix + label)
			} else {
				line = "  " + th.Fg(th.Focus, prefix+label)
			}
			body = append(body, ansi.Truncate(line, w, "…"))

		case rowKindConnectAuth:
			label := row.vendor
			if row.authDisplay != "" {
				label += " · " + row.authDisplay
			}
			const provColW = 28
			padded := ansi.PadRight(ansi.Truncate(label, provColW, "…"), provColW)
			info := providerStatusLabel(row.auth, th)
			var line string
			if isSel {
				line = "  " + th.Style().Fg(th.Focus).Bold().Render("▸ ") + th.Fg(th.Focus, "+") + "  " +
					th.Style().Fg(th.TextBright).Bold().Render(padded) + "  " + info
			} else {
				line = "    " + th.Fg(th.Dim, "+") + "  " + th.Fg(th.Text, padded) + "  " + info
			}
			body = append(body, ansi.Truncate(line, w, "…"))
			if m.credForm.active && isSel {
				body = append(body, credLines...)
			}
		}
		renderedEnd = i + 1
	}
	if renderedEnd < len(m.rows) {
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
