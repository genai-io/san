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
	"github.com/genai-io/tui-go/widget"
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
	EnvVars          []string
	OptionalEnvVars  []string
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
	OnPickModel    func(ModelChoice)
	OnChangeEffort func(modelID, effort string)
	OnConnect      func(providerID string, auth llm.AuthMethod, secrets map[string]string)
	OnLogin        func(providerID string, auth llm.AuthMethod)
	OnDisconnect   func(providerID string, auth llm.AuthMethod)
	OnRefresh      func(providerID string, auth llm.AuthMethod)
	OnCancel       func()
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
	tui.Cache
	choices   []ModelChoice
	providers []ProviderEntry
	callbacks ModelPickerCallbacks

	activeTab    int // 0 = Models, 1 = Providers
	query        []rune
	modelRows    []modelListRow
	providerRows []providerListRow
	expandedProv map[string]bool
	selected     int
	scrollTop    int
	focused      bool

	credForm   credFormState
	statusText string
	statusErr  bool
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
	m.Invalidate()
}

// SetStatus displays a live async status line inside the panel (e.g.,
// "Connecting…", OAuth URL/code, or "✓ Connected (12 models)").
func (m *ModelPicker) SetStatus(text string, isErr bool) {
	m.statusText = text
	m.statusErr = isErr
	m.Invalidate()
}

func (m *ModelPicker) Focused() bool     { return m.focused }
func (m *ModelPicker) SetFocused(f bool) { m.focused = f; m.Invalidate() }

func (m *ModelPicker) rebuildModelRows() {
	q := strings.ToLower(strings.TrimSpace(string(m.query)))
	var filtered []ModelChoice
	for _, c := range m.choices {
		if q == "" {
			filtered = append(filtered, c)
			continue
		}
		hay := strings.ToLower(c.Display + " " + c.ModelID + " " + c.ProviderName + " " + c.ProviderID + " " + c.Description)
		if strings.Contains(hay, q) {
			filtered = append(filtered, c)
		}
	}

	groups := make(map[string][]ModelChoice)
	var order []string
	activeProv := ""
	for _, c := range filtered {
		if c.Current {
			activeProv = c.ProviderID
		}
		if _, ok := groups[c.ProviderID]; !ok {
			order = append(order, c.ProviderID)
		}
		groups[c.ProviderID] = append(groups[c.ProviderID], c)
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i] == activeProv {
			return true
		}
		if order[j] == activeProv {
			return false
		}
		return order[i] < order[j]
	})

	m.modelRows = m.modelRows[:0]
	curIdx, firstSel := -1, -1
	for _, pid := range order {
		items := groups[pid]
		hdr := items[0].ProviderName
		if hdr == "" {
			hdr = llm.ProviderDisplayName(llm.ProviderID(pid))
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
			m.modelRows = append(m.modelRows, modelListRow{choice: c})
		}
	}

	if m.activeTab == 0 {
		if curIdx >= 0 {
			m.selected = curIdx
		} else if firstSel >= 0 {
			m.selected = firstSel
		} else {
			m.selected = 0
		}
		m.scrollTop = 0
	}
	m.Invalidate()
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
	m.Invalidate()
}

func (m *ModelPicker) HandlePaste(p term.PasteEvent) tui.KeyResult {
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(p.Text))
	if clean == "" {
		return tui.KeyResult{Handled: true}
	}
	if m.credForm.active {
		m.credForm.values[m.credForm.focus] = append(m.credForm.values[m.credForm.focus], []rune(clean)...)
		m.credForm.errMsg = ""
		m.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	}
	m.query = append(m.query, []rune(clean)...)
	m.onQueryChanged()
	return tui.KeyResult{Handled: true, Render: true}
}

func (m *ModelPicker) onQueryChanged() {
	if m.activeTab == 0 {
		m.rebuildModelRows()
	} else {
		m.rebuildProviderRows()
	}
}

func (m *ModelPicker) HandleKey(k term.KeyEvent) tui.KeyResult {
	if m.credForm.active {
		return m.handleCredFormKey(k)
	}

	switch k.Code {
	case term.KeyEscape:
		if m.callbacks.OnCancel != nil {
			m.callbacks.OnCancel()
		}
		return tui.KeyResult{Handled: true, Render: true}

	case term.KeyTab:
		m.activeTab = (m.activeTab + 1) % 2
		m.query = m.query[:0]
		m.scrollTop = 0
		m.statusText = ""
		if m.activeTab == 0 {
			m.rebuildModelRows()
		} else {
			m.selected = 0
			m.rebuildProviderRows()
		}
		return tui.KeyResult{Handled: true, Render: true}

	case term.KeyUp:
		m.moveSelection(-1)
		return tui.KeyResult{Handled: true, Render: true}

	case term.KeyDown:
		m.moveSelection(1)
		return tui.KeyResult{Handled: true, Render: true}

	case term.KeyLeft:
		if m.activeTab == 0 {
			m.stepEffort(-1)
		}
		return tui.KeyResult{Handled: true, Render: true}

	case term.KeyRight:
		if m.activeTab == 0 {
			m.stepEffort(1)
		}
		return tui.KeyResult{Handled: true, Render: true}

	case term.KeyEnter:
		if m.activeTab == 0 {
			if m.selected >= 0 && m.selected < len(m.modelRows) && !m.modelRows[m.selected].isHeader {
				if m.callbacks.OnPickModel != nil {
					m.callbacks.OnPickModel(m.modelRows[m.selected].choice)
				}
			}
			return tui.KeyResult{Handled: true, Render: true}
		}
		m.activateProviderRow()
		return tui.KeyResult{Handled: true, Render: true}

	case term.KeyBackspace:
		if len(m.query) > 0 {
			m.query = m.query[:len(m.query)-1]
			m.onQueryChanged()
		}
		return tui.KeyResult{Handled: true, Render: true}

	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return tui.KeyResult{Handled: true}
		}
		// In Providers tab with empty search query, 'd' disconnects and 'r' refreshes.
		if m.activeTab == 1 && len(m.query) == 0 {
			switch k.Rune {
			case 'd':
				m.disconnectFocusedProvider()
				return tui.KeyResult{Handled: true, Render: true}
			case 'r':
				m.refreshFocusedProvider()
				return tui.KeyResult{Handled: true, Render: true}
			}
		}
		m.query = append(m.query, k.Rune)
		m.onQueryChanged()
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (m *ModelPicker) handleCredFormKey(k term.KeyEvent) tui.KeyResult {
	switch k.Code {
	case term.KeyEscape:
		m.credForm = credFormState{}
		m.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyTab, term.KeyDown:
		if len(m.credForm.vars) > 1 {
			m.credForm.focus = (m.credForm.focus + 1) % len(m.credForm.vars)
			m.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		if len(m.credForm.vars) > 1 {
			m.credForm.focus = (m.credForm.focus - 1 + len(m.credForm.vars)) % len(m.credForm.vars)
			m.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyBackspace:
		cur := m.credForm.values[m.credForm.focus]
		if len(cur) > 0 {
			m.credForm.values[m.credForm.focus] = cur[:len(cur)-1]
			m.credForm.errMsg = ""
			m.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		secrets := make(map[string]string, len(m.credForm.vars))
		for i, name := range m.credForm.vars {
			val := strings.TrimSpace(string(m.credForm.values[i]))
			if i < m.credForm.required && val == "" {
				m.credForm.errMsg = fmt.Sprintf("%s is required", name)
				m.credForm.focus = i
				m.Invalidate()
				return tui.KeyResult{Handled: true, Render: true}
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
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			m.credForm.values[m.credForm.focus] = append(m.credForm.values[m.credForm.focus], k.Rune)
			m.credForm.errMsg = ""
			m.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (m *ModelPicker) moveSelection(step int) {
	if m.activeTab == 1 {
		if len(m.providerRows) == 0 {
			return
		}
		m.selected = (m.selected + step + len(m.providerRows)) % len(m.providerRows)
		m.Invalidate()
		return
	}
	if len(m.modelRows) == 0 {
		return
	}
	n := len(m.modelRows)
	for tries := 0; tries < n; tries++ {
		m.selected = (m.selected + step + n) % n
		if !m.modelRows[m.selected].isHeader {
			m.Invalidate()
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
		if m.choices[i].ProviderID == c.ProviderID && m.choices[i].ModelID == c.ModelID {
			m.choices[i].Effort = c.Effort
		}
	}
	if m.callbacks.OnChangeEffort != nil {
		m.callbacks.OnChangeEffort(c.ModelID, c.Effort)
	}
	m.Invalidate()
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
	m.credForm = credFormState{
		active:     true,
		providerID: am.ProviderID,
		auth:       am.AuthMethod,
		vars:       vars,
		required:   required,
		values:     make([][]rune, len(vars)),
		masked:     am.AuthMethod != llm.AuthVertex,
		hint:       am.Hint,
	}
	m.Invalidate()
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

func (m *ModelPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel && !m.credForm.active {
		if e.WheelDelta < 0 {
			m.moveSelection(-1)
		} else {
			m.moveSelection(1)
		}
		return tui.MouseResult{Handled: true, Render: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft && !m.credForm.active {
		// Row 1 inside the rounded box (top border=0, tabs=1) hosts Models / Providers pills.
		if e.Y == 1 {
			modelsEnd := 1 + cardPadX + ansi.Width("  Models  ")
			provStart := modelsEnd + 2
			provEnd := provStart + ansi.Width("  Providers  ")
			if e.X >= 1+cardPadX && e.X < modelsEnd && m.activeTab != 0 {
				m.activeTab = 0
				m.query = nil
				m.rebuildModelRows()
				m.Invalidate()
				return tui.MouseResult{Handled: true, Render: true}
			}
			if e.X >= provStart && e.X < provEnd && m.activeTab != 1 {
				m.activeTab = 1
				m.query = nil
				m.rebuildProviderRows()
				m.Invalidate()
				return tui.MouseResult{Handled: true, Render: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (m *ModelPicker) Render(ctx tui.RenderContext, width int) tui.Lines {
	// Outer rounded border box gives the floating Overlay a calm, crisp boundary.
	innerW := max(1, width-cardFrameWidth)
	content := m.Cache.Render(ctx, innerW, func(w int) []string {
		return m.renderInner(ctx, w)
	})
	box := widget.NewBox(modelLines(content.Rows), widget.BoxOptions{
		Border: widget.BorderRounded,
		PadX:   cardPadX,
	})
	return box.Render(ctx, width)
}

func (m *ModelPicker) renderInner(ctx tui.RenderContext, w int) []string {
	th := ctx.ThemeOrDefault()
	rule := th.Style().Fg(th.Border).Faint().Render(strings.Repeat("─", max(1, w)))

	// Tabs: "Models" / "Providers" with guaranteed high-contrast foreground on th.Focus.
	activePill := th.Style().Fg(activeTabTextColor(th)).Bg(th.Focus).Bold()
	inactiveTab := th.Style().Fg(th.Muted).Bold()
	var tabs string
	if m.activeTab == 0 {
		tabs = activePill.Render("  Models  ") + "  " + inactiveTab.Render("  Providers  ")
	} else {
		tabs = inactiveTab.Render("  Models  ") + "  " + activePill.Render("  Providers  ")
	}

	// Search bar (SurfaceBg pill + IME hardware cursor when credForm is inactive).
	q := string(m.query)
	ph := "Type to filter models..."
	if m.activeTab == 1 {
		ph = "Type to filter providers..."
	}
	var searchText string
	showSearchCursor := m.focused && !m.credForm.active
	if q == "" {
		if showSearchCursor {
			searchText = " " + ansi.CursorMarker + ansi.SoftCursor(" ") + th.Fg(th.Muted, ph)
		} else {
			searchText = " " + th.Fg(th.Muted, ph)
		}
	} else {
		suffix := ""
		if m.activeTab == 0 {
			cnt := 0
			for _, r := range m.modelRows {
				if !r.isHeader {
					cnt++
				}
			}
			suffix = fmt.Sprintf(" (%d/%d)", cnt, len(m.choices))
		}
		if showSearchCursor {
			searchText = " " + th.Fg(th.TextBright, q) + ansi.CursorMarker + ansi.SoftCursor(" ") + th.Fg(th.Muted, suffix)
		} else {
			searchText = " " + th.Fg(th.TextBright, q) + th.Fg(th.Muted, suffix)
		}
	}
	searchRow := th.Style().Bg(th.SurfaceBg).Render(ansi.PadRight(searchText, w))

	// Reserve rows for tabs/search/rule/hints (7) + Box border (2) + overlay margin.
	maxCard := max(12, (ctx.Viewport.Height*85)/100-2)
	bodyHeight := max(4, min(16, maxCard-9))
	listLimit := max(2, bodyHeight-3)

	var body []string
	var footerLines []string

	if m.activeTab == 0 {
		body, footerLines = m.renderModelsBody(th, w, listLimit)
	} else {
		body = m.renderProvidersBody(th, w, listLimit)
	}

	if m.statusText != "" {
		clr := th.Success
		if m.statusErr {
			clr = th.Error
		}
		footerLines = append(footerLines, "  "+th.Fg(clr, ansi.Truncate(m.statusText, max(1, w-2), "…")))
	}

	targetBody := max(0, bodyHeight-len(footerLines))
	if len(body) > targetBody {
		body = body[:targetBody]
	}
	for len(body) < targetBody {
		body = append(body, "")
	}
	body = append(body, footerLines...)

	var hints string
	switch {
	case m.credForm.active:
		hints = "Type or paste key · Tab next field · Enter save & connect · Esc cancel"
	case m.activeTab == 0:
		hints = "↑/↓ navigate · ←/→ effort · Tab providers · Enter select · Esc close"
	default:
		hints = "↑/↓ navigate · Enter connect/expand · d disconnect · r refresh · Tab models · Esc close"
	}

	out := make([]string, 0, len(body)+8)
	out = append(out, tabs)
	out = append(out, "")
	out = append(out, searchRow)
	out = append(out, "")
	out = append(out, body...)
	out = append(out, rule)
	out = append(out, th.Fg(th.Muted, ansi.Truncate(hints, w, "…")))
	return out
}

func (m *ModelPicker) renderModelsBody(th *theme.Theme, w, listLimit int) ([]string, []string) {
	if len(m.choices) == 0 {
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
		out = append(out, "      "+th.Fg(th.Muted, ansi.Truncate(m.credForm.hint, max(1, w-6), "…")))
	}
	for i, varName := range m.credForm.vars {
		val := string(m.credForm.values[i])
		display := val
		if m.credForm.masked && len(m.credForm.values[i]) > 0 {
			display = strings.Repeat("•", len(m.credForm.values[i]))
		}
		isFoc := i == m.credForm.focus
		var field string
		if isFoc {
			field = th.Fg(th.TextBright, display) + ansi.CursorMarker + ansi.SoftCursor(" ")
		} else {
			field = th.Fg(th.Muted, display)
		}
		if display == "" && !isFoc {
			field = th.Fg(th.Dim, "(empty)")
		}
		label := th.Fg(th.Muted, varName+": ")
		if isFoc {
			label = th.Style().Fg(th.Focus).Bold().Render(varName + ": ")
		}
		inputBox := th.Style().Bg(th.SurfaceBg).Render(ansi.PadRight(" "+field, max(12, min(42, w-len(varName)-10))))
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
	switch st {
	case llm.StatusConnected:
		return th.Fg(th.Success, "●")
	case llm.StatusAvailable:
		return th.Fg(th.Warning, "◐")
	default:
		return th.Fg(th.Dim, "○")
	}
}

func providerStatusLabel(am AuthMethodEntry, th *theme.Theme) string {
	switch am.Status {
	case llm.StatusConnected:
		return th.Fg(th.Success, "connected")
	case llm.StatusAvailable:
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

type modelLines []string

func (l modelLines) Render(_ tui.RenderContext, width int) tui.Lines {
	return tui.Lines{Rows: l, Width: width}
}
