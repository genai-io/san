package input

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/llm"
)

// Render renders the unified model & provider selector as a full-screen overlay.
func (s *ProviderSelector) Render() string {
	if !s.active {
		return ""
	}

	if len(s.visibleItems) == 0 && len(s.allModels) == 0 && len(s.allProviders) == 0 {
		return s.renderEmptyState()
	}

	panel := s.panel()
	var sb strings.Builder

	// Separator above tabs
	sb.WriteString(panel.SeparatorLine())
	sb.WriteString("\n")

	// Tab header
	sb.WriteString(s.renderTabs())
	sb.WriteString("\n\n")

	// Search box
	sb.WriteString(s.renderSearchBox())
	sb.WriteString("\n\n")

	var body strings.Builder
	if len(s.visibleItems) == 0 {
		body.WriteString(s.emptyFilterMsg())
		body.WriteString("\n")
	} else {
		s.renderItemList(&body)
	}
	if description := s.renderModelDescription(); description != "" {
		lines := strings.Split(strings.TrimRight(body.String(), "\n"), "\n")
		for len(lines) < panel.BodyHeight()-2 {
			lines = append(lines, "")
		}
		body.Reset()
		body.WriteString(strings.Join(lines, "\n") + "\n" + description + "\n")
	}
	sb.WriteString(panel.PadViewport(body.String()))

	// Separator before hints
	sb.WriteString("\n")
	sb.WriteString(panel.SeparatorLine())
	sb.WriteString("\n")
	sb.WriteString(s.renderHints())

	return panel.Wrap(sb.String())
}

// panel supplies the shared selector sizing/frame primitives (content width,
// box/body height, separators, viewport padding, centered wrap).
func (s *ProviderSelector) panel() widgets.Panel {
	return widgets.Panel{Width: s.width, Height: s.height}
}

// emptyFilterMsg returns the "no matches" text for the current tab.
func (s *ProviderSelector) emptyFilterMsg() string {
	if s.activeTab == providerTabModels {
		return widgets.DimStyle().PaddingLeft(2).Render("No models match the filter")
	}
	return widgets.DimStyle().PaddingLeft(2).Render("No providers match the filter")
}

func (s *ProviderSelector) modelListLimit() int {
	if s.activeTab != providerTabModels {
		return s.maxVisible
	}
	// Reserve two detail rows and both paging indicators, independent of selection.
	return max(1, min(s.maxVisible, s.panel().BodyHeight()-4))
}

func (s *ProviderSelector) renderModelDescription() string {
	if s.activeTab != providerTabModels || s.selectedIdx < 0 || s.selectedIdx >= len(s.visibleItems) {
		return ""
	}
	item := s.visibleItems[s.selectedIdx]
	if item.Kind != providerItemModel || item.Model == nil {
		return ""
	}
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, ansi.Strip(item.Model.Description))
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	width := max(1, min(s.panel().ContentWidth()-6, s.width-10))
	lines := strings.Split(ansi.Hardwrap(text, width, true), "\n")
	if len(lines) > 2 {
		lines = lines[:2]
		lines[1] = widgets.TruncateText(lines[1]+"…", width)
	}
	for i := range lines {
		lines[i] = widgets.DimStyle().PaddingLeft(2).Render(widgets.TruncateText(lines[i], width))
	}
	return strings.Join(lines, "\n")
}

// renderItemList renders the scrollable item list into the builder.
func (s *ProviderSelector) renderItemList(sb *strings.Builder) {
	endIdx := min(s.scrollOffset+s.modelListLimit(), len(s.visibleItems))

	if s.scrollOffset > 0 {
		sb.WriteString(widgets.DimStyle().PaddingLeft(2).Render("↑ more above"))
		sb.WriteString("\n")
	}

	for i := s.scrollOffset; i < endIdx; i++ {
		item := s.visibleItems[i]
		isSelected := i == s.selectedIdx

		switch item.Kind {
		case providerItemProviderHeader:
			sb.WriteString(s.renderProviderHeader(item))
		case providerItemModel:
			sb.WriteString(s.renderModelRow(item, isSelected))
		case providerItemProvider:
			sb.WriteString(s.renderProviderRow(item, isSelected, i))
		case providerItemAuthMethod:
			sb.WriteString(s.renderAuthMethod(item, isSelected, i))
		}
		sb.WriteString("\n")

		// Inline credential form (render below the relevant item)
		if s.credForm.active && isSelected {
			sb.WriteString(s.renderCredentialForm())
			sb.WriteString("\n")
		}

		// Inline custom provider form (render below the relevant item)
		if s.customFormActive && isSelected {
			sb.WriteString(s.renderCustomForm())
			sb.WriteString("\n")
		}
		// Inline Ollama form (render below the relevant item)
		if s.ollamaFormActive && isSelected {
			sb.WriteString(s.renderOllamaForm())
			sb.WriteString("\n")
		}

		// Inline confirm-remove prompt (render below the relevant item)
		if s.confirmRemoveActive && i == s.confirmRemoveItemIdx {
			sb.WriteString(s.renderConfirmRemove())
			sb.WriteString("\n")
		}
	}

	if endIdx < len(s.visibleItems) {
		sb.WriteString(widgets.DimStyle().PaddingLeft(2).Render("↓ more below"))
		sb.WriteString("\n")
	}
}

// ── Tab header ──────────────────────────────────────────────────────────────

func (s *ProviderSelector) renderTabs() string {
	activeStyle := lipgloss.NewStyle().
		Foreground(widgets.TabActiveFg).
		Background(widgets.TabActiveBg).
		Bold(true).
		Padding(0, 2)
	inactiveStyle := lipgloss.NewStyle().
		Foreground(widgets.CurrentTheme.TextDim).
		Padding(0, 2)

	tabs := []struct {
		name string
		tab  providerTab
	}{
		{"Models", providerTabModels},
		{"Providers", providerTabProviders},
	}

	var parts []string
	for _, t := range tabs {
		if t.tab == s.activeTab {
			parts = append(parts, activeStyle.Render(t.name))
		} else {
			parts = append(parts, inactiveStyle.Render(t.name))
		}
	}

	return strings.Join(parts, "  ")
}

// ── Search box ──────────────────────────────────────────────────────────────

func (s *ProviderSelector) renderSearchBox() string {
	innerWidth := max(20, s.panel().ContentWidth()-8)

	var text string
	if s.activeTab == providerTabModels && s.searchQuery != "" {
		totalModels := len(s.allModels)
		filteredCount := len(s.filteredModels)
		text = fmt.Sprintf(" %s▏ (%d/%d)", s.searchQuery, filteredCount, totalModels)
	} else if s.searchQuery != "" {
		text = " " + s.searchQuery + "▏"
	} else {
		if s.activeTab == providerTabProviders {
			text = " Type to filter providers..."
		} else {
			text = " Type to filter models..."
		}
	}

	textFg := widgets.CurrentTheme.TextDim
	if s.searchQuery != "" {
		textFg = widgets.CurrentTheme.Text
	}

	searchBg := widgets.SearchBg
	return lipgloss.NewStyle().
		Foreground(textFg).
		Background(searchBg).
		Padding(0, 1).
		Width(innerWidth).
		Render(text)
}

// ── Empty / no providers ────────────────────────────────────────────────────

func (s *ProviderSelector) renderEmptyState() string {
	warningStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Warning).Bold(true)
	msgStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Text)
	cmdStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Primary).Bold(true)

	content := s.renderTabs() + "\n\n" +
		s.renderSearchBox() + "\n\n" +
		warningStyle.Render("  ⚠  No Models Available") + "\n\n" +
		msgStyle.Render("  No LLM provider is connected yet.") + "\n" +
		msgStyle.Render("  Press ") + cmdStyle.Render("Tab") + msgStyle.Render(" to switch to Providers tab and connect one.") + "\n\n" +
		widgets.HintLine("Tab switch tab · Esc cancel")

	return s.panel().Wrap(content)
}

// ── Models tab rows ─────────────────────────────────────────────────────────

func (s *ProviderSelector) renderProviderHeader(item providerListItem) string {
	style := lipgloss.NewStyle().
		Foreground(widgets.CurrentTheme.TextDim).
		Bold(true)
	name := item.Provider.DisplayName
	if name == "" {
		name = string(item.Provider.Provider)
	}
	return style.Render(name)
}

func (s *ProviderSelector) renderModelRow(item providerListItem, isSelected bool) string {
	m := item.Model

	// A grid, not a sentence. The name and the window each take a column of
	// their own, so the windows line up on their units; only the labels, which
	// have no shape to align, trail as free text.
	cols := s.modelColumns
	name := padRight(modelDisplayName(*m), cols.name)

	window, windowStyle := widgets.FormatTokenCount(m.ContextWindow), widgets.DimStyle()
	if m.ContextWindow == 0 {
		// With no window the context percentage cannot render and
		// auto-compaction cannot fire, which is worth flagging in its place.
		window, windowStyle = "⚠", lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Warning)
	}

	line := fmt.Sprintf("%s  %s  %s",
		widgets.RadioMark(m.IsCurrent), name,
		windowStyle.Render(padLeft(window, modelWindowColumnWidth)))
	if cols.effort > 0 {
		line += "  " + s.renderEffortCell(*m, isSelected, cols.effort)
	}

	// Then what the catalog says about the model, in whatever room is left on
	// the row, so a long list of labels never wraps.
	if labels := modelLabels(*m); labels != "" {
		const prefixAndGap = 6 // up to 4 cols of selection prefix + a 2-col gap
		budget := s.panel().ContentWidth() - lipgloss.Width(line) - prefixAndGap
		if budget >= 8 {
			line += "  " + widgets.DimStyle().Render(widgets.TruncateText(labels, budget))
		}
	}

	return widgets.RenderSelectableRow(line, isSelected)
}

// modelLabels says what the figures cannot. Every label is a claim the catalog
// actually made, and the absence of one is silence rather than a denial —
// which is what decides each label's direction, and the two capability labels
// go opposite ways. "text-only" names the exception, since nearly every model
// takes an image and the field is unset in listings cached by an older San.
// "thinking" names the norm, since a missing reasoning ladder means the catalog
// does not describe the model, not that it cannot reason.
//
// The wording and the separator live here rather than in the cached listing:
// "·" is East Asian Ambiguous, so a string measured anywhere but where it is
// drawn measures wrong.
func modelLabels(m providerModelItem) string {
	var labels []string
	switch m.Lifecycle {
	case llm.ModelPreview:
		labels = append(labels, "preview")
	case llm.ModelDeprecated:
		if m.Replacement != "" {
			labels = append(labels, "deprecated, use "+m.Replacement)
		} else {
			labels = append(labels, "deprecated")
		}
	}
	if m.TextOnly {
		labels = append(labels, "text-only")
	}
	if m.Thinks && len(m.Efforts) == 0 {
		labels = append(labels, "thinking")
	}
	return strings.Join(labels, " · ")
}

func (s *ProviderSelector) focusedModelHasEfforts() bool {
	if s.selectedIdx < 0 || s.selectedIdx >= len(s.visibleItems) {
		return false
	}
	item := s.visibleItems[s.selectedIdx]
	return item.Kind == providerItemModel && item.Model != nil && len(item.Model.Efforts) > 0
}

// modelEffort is the reasoning level a model row runs at: the one saved for
// it when the ladder still offers it, else the catalog default.
func (s *ProviderSelector) modelEffort(m providerModelItem) string {
	if s.store != nil {
		if saved := s.store.ThinkingEffort(m.ID); slices.Contains(m.Efforts, saved) {
			return saved
		}
	}
	if slices.Contains(m.Efforts, m.DefaultEffort) {
		return m.DefaultEffort
	}
	if len(m.Efforts) > 0 {
		return m.Efforts[0]
	}
	return ""
}

// renderEffortCell draws a row's reasoning level as a stepper. The focused
// row shows ‹ › on whichever sides ←/→ can still move; other rows show the
// bare level, so the arrows mark the one row the keys act on.
func (s *ProviderSelector) renderEffortCell(m providerModelItem, focused bool, width int) string {
	effort := s.modelEffort(m)
	if effort == "" {
		return strings.Repeat(" ", width+4)
	}
	cell := padRight(effort, width)
	if !focused {
		return widgets.DimStyle().Render("  " + cell + "  ")
	}
	i := slices.Index(m.Efforts, effort)
	left, right := "  ", "  "
	arrow := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Focus)
	if i > 0 {
		left = arrow.Render("‹") + " "
	}
	if i < len(m.Efforts)-1 {
		right = " " + arrow.Render("›")
	}
	return left + lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextBright).Render(cell) + right
}

// ── Providers tab rows ──────────────────────────────────────────────────────

// providerNameColumnWidth is the fixed width for provider/auth-method name
// alignment. It leaves a distinct gap after the longest auth label
// ("ChatGPT Subscription", 20 cols) before the right-hand connection info.
const providerNameColumnWidth = 28

func (s *ProviderSelector) renderProviderRow(item providerListItem, isSelected bool, itemIdx int) string {
	p := item.Provider
	if p == nil {
		return ""
	}

	bestStatus := providerBestAuthMethodStatus(p.AuthMethods)
	statusIcon, statusStyle, _ := providerGetStatusDisplay(bestStatus)

	// The status dot carries connected-or-not, so the info column drops the
	// redundant ✓/✗ and just names the reference for every row: the env var to
	// set, or that there are several methods to pick.
	envInfo := ""
	if len(p.AuthMethods) == 1 {
		envInfo = widgets.DimStyle().Render(providerFirstEnvVar(p.AuthMethods[0].EnvVars))
	} else if len(p.AuthMethods) > 1 {
		envInfo = widgets.DimStyle().Render(fmt.Sprintf("%d auth methods", len(p.AuthMethods)))
	}
	envInfo = s.appendConnectResult(envInfo, itemIdx)

	line := widgets.FormatAlignedRow(statusStyle.Render(statusIcon), p.DisplayName, providerNameColumnWidth, envInfo)
	return widgets.RenderSelectableRow(line, isSelected)
}

func (s *ProviderSelector) renderAuthMethod(item providerListItem, isSelected bool, itemIdx int) string {
	am := item.AuthMethod
	if am == nil {
		return ""
	}

	statusIcon, statusStyle, statusDesc := providerGetStatusDisplay(am.Status)

	envInfo := ""
	if am.Status != llm.StatusConnected {
		envInfo = widgets.RenderEnvVarStatus(providerFirstEnvVar(am.EnvVars))
	}
	if statusDesc != "" && envInfo == "" {
		envInfo = widgets.DimStyle().Render(statusDesc)
	}
	envInfo = s.appendConnectResult(envInfo, itemIdx)

	colWidth := providerNameColumnWidth - 2 // sub-item indent
	line := "  " + widgets.FormatAlignedRow(statusStyle.Render(statusIcon), am.DisplayName, colWidth, envInfo)
	return widgets.RenderSelectableRow(line, isSelected)
}

// ── Credential form ─────────────────────────────────────────────────────────

// renderCredentialForm renders the hint, one labeled input per env var, and
// the validation error underneath when present. Indented six columns to align
// with auth-method content (PaddingLeft(2) + "  " + "  ").
func (s *ProviderSelector) renderCredentialForm() string {
	f := &s.credForm
	inputBg := widgets.AdaptiveColor{Dark: "#1E293B", Light: "#F1F5F9"}
	boxStyle := lipgloss.NewStyle().
		Background(inputBg).
		Padding(0, 1)

	lines := make([]string, 0, len(f.inputs)+2)
	if f.hint != "" {
		lines = append(lines, "      "+widgets.DimStyle().Width(max(s.width-6, 20)).Render(f.hint))
	}
	for i, input := range f.inputs {
		label := widgets.DimStyle().Render(f.vars[i] + ": ")
		lines = append(lines, "      "+boxStyle.Render(label+input.View()))
	}
	if f.err != "" {
		errStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Error)
		lines = append(lines, "      "+errStyle.Render(f.err))
	}
	return strings.Join(lines, "\n")
}

// renderCustomForm renders the custom provider's two-field form (baseURL and
// apiKey) below its provider row, one labeled input per line, with the
// validation error underneath when present.
func (s *ProviderSelector) renderCustomForm() string {
	labels := [customFormFieldCount]string{"Base URL", "API Key"}

	inputBg := widgets.AdaptiveColor{Dark: "#1E293B", Light: "#F1F5F9"}
	boxStyle := lipgloss.NewStyle().
		Background(inputBg).
		Padding(0, 1)

	lines := make([]string, 0, customFormFieldCount+1)
	for i, input := range s.customFormInputs {
		label := widgets.DimStyle().Render(fmt.Sprintf("%-9s", labels[i]+":"))
		lines = append(lines, "      "+boxStyle.Render(label+input.View()))
	}
	if s.customFormErr != "" {
		errStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Error)
		lines = append(lines, "      "+errStyle.Render(s.customFormErr))
	}
	return strings.Join(lines, "\n")
}

// renderOllamaForm renders the Ollama provider's single-field form (base URL)
// below its provider row, with the validation error underneath when present.
func (s *ProviderSelector) renderOllamaForm() string {
	inputBg := widgets.AdaptiveColor{Dark: "#1E293B", Light: "#F1F5F9"}
	boxStyle := lipgloss.NewStyle().
		Background(inputBg).
		Padding(0, 1)

	label := widgets.DimStyle().Render("Base URL: ")
	line := "      " + boxStyle.Render(label+s.ollamaURLInput.View())
	if s.ollamaFormErr != "" {
		errStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Error)
		line += "\n" + "      " + errStyle.Render(s.ollamaFormErr)
	}
	return line
}

func (s *ProviderSelector) renderConfirmRemove() string {
	warnStyle := lipgloss.NewStyle().
		Foreground(widgets.AdaptiveColor{Dark: "#F87171", Light: "#DC2626"})
	msg := warnStyle.Render("Remove "+s.confirmRemoveEnvVar+"?") +
		widgets.DimStyle().Render("  y/N")

	inputBg := widgets.AdaptiveColor{Dark: "#1E293B", Light: "#F1F5F9"}
	boxStyle := lipgloss.NewStyle().
		Background(inputBg).
		Padding(0, 1)

	return "      " + boxStyle.Render(msg)
}

// ── Footer hints ────────────────────────────────────────────────────────────

func (s *ProviderSelector) renderHints() string {
	if s.customFormActive {
		return widgets.HintLine("Tab/↑/↓ switch field · Enter save & connect · Esc cancel")
	}
	if s.ollamaFormActive {
		return widgets.HintLine("Enter save & connect · Esc cancel")
	}
	if s.credForm.active {
		if len(s.credForm.inputs) > 1 {
			return widgets.HintLine("Enter connect · Tab next field · Esc cancel")
		}
		return widgets.HintLine("Paste API key · Enter confirm · Esc cancel")
	}
	if s.confirmRemoveActive {
		return widgets.HintLine("y confirm · any other key cancel")
	}

	// A sign-in waiting on the browser takes the footer once the modals above
	// have had their say — their keys are documented nowhere else, while the
	// device code can still be recovered from the log.
	if prompt := s.renderLoginPrompt(); prompt != "" {
		return prompt + widgets.HintLine(" · Esc cancel")
	}

	var parts []string
	parts = append(parts, "↑/↓ navigate")
	if s.activeTab == providerTabProviders {
		parts = append(parts, "Ctrl+E edit", "Ctrl+D remove", "Enter connect/refresh", "←/→/Tab switch tab")
	} else {
		if s.focusedModelHasEfforts() {
			parts = append(parts, "←/→ thinking")
		}
		enterHint := "Enter use in project"
		if s.store != nil && s.store.UserDefaultModel() == nil {
			enterHint = "Enter use as user default"
		}
		parts = append(parts, enterHint, "Ctrl+G set user default", "Tab providers")
	}
	parts = append(parts, "Esc cancel")
	return widgets.HintLine(parts...)
}

// renderLoginPrompt renders where to complete an interactive sign-in that is
// still waiting on the browser, or "" when none is pending. For a device flow
// the code itself rides on the provider's row next to the spinner, so this only
// carries the page to open.
func (s *ProviderSelector) renderLoginPrompt() string {
	if s.loginPrompt.URL == "" || !s.IsConnecting() {
		return ""
	}
	if s.loginPrompt.UserCode == "" {
		return widgets.DimStyle().Render("Finish the sign-in in your browser: " + s.loginPrompt.URL)
	}
	return widgets.DimStyle().Render("Enter the code at " + s.loginPrompt.URL)
}

// ── Connection result ───────────────────────────────────────────────────────

// appendConnectResult appends the inline connect/refresh result (an in-flight
// spinner, or e.g. "● 2 models" once done) to a row's info column when it
// belongs to itemIdx, separated from the env-var status by a gap.
func (s *ProviderSelector) appendConnectResult(envInfo string, itemIdx int) string {
	if s.lastConnectResult == "" || itemIdx != s.lastConnectAuthIdx {
		return envInfo
	}
	result := s.renderConnectResult()
	// Measure, don't compare: a styled empty string still carries ANSI codes, so
	// a provider with nothing in its info column would otherwise get the gap.
	if lipgloss.Width(envInfo) == 0 {
		return result
	}
	return envInfo + "   " + result
}

// connectResultStyle styles a completed (non-in-flight) result; the in-flight
// case is handled by renderConnectResult before this is called.
func (s *ProviderSelector) connectResultStyle() lipgloss.Style {
	if !s.lastConnectSuccess {
		return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Error)
	}
	if strings.HasPrefix(s.lastConnectResult, "⚠") {
		return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Warning)
	}
	// Plain success (e.g. "· 2 models") is supplementary info — the green status
	// dot and key ✓ already signal success, so keep it dim to avoid competing.
	return widgets.DimStyle()
}

func (s *ProviderSelector) renderConnectResult() string {
	if !s.IsConnecting() {
		return s.connectResultStyle().Render(s.lastConnectResult)
	}

	// While in flight the row shows the live dot, plus the
	// device code when one is pending. The code sits here rather than in the
	// footer because it belongs to this provider, and it is short enough to fit
	// the info column at any panel width; its URL is long and identical every
	// time, so that stays in the footer.
	frame := widgets.LiveDot(s.spinnerTick)
	if s.loginPrompt.UserCode == "" {
		return frame
	}
	return frame + " " + loginCodeStyle().Render(s.loginPrompt.UserCode)
}

// loginCodeStyle highlights the device code — it is the one thing on screen the
// user has to copy.
func loginCodeStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Accent).Bold(true)
}
