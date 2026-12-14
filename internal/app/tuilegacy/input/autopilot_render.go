package input

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
)

// Render implements overlayPanel: it frames whichever sub-view is active in a
// centered box matching the /settings overlay.
func (p *AutopilotSelector) Render() string {
	if !p.active {
		return ""
	}
	switch p.view {
	case apSystemPrompt:
		return p.frame(
			p.header("System prompt"),
			apDescStyle.Render("Safety rules are fixed and always apply; this edits how it drives. Applies to this session only.")+
				"\n\n"+p.prompt.View(),
			widgets.HintLine(keycap("esc")+" back"),
		)
	case apMission:
		return p.frame(p.header("Mission"), p.renderMission(), p.missionHint())
	case apExport:
		return p.frame(p.header("Save preset"), p.renderExport(), p.exportHint())
	case apImport:
		return p.frame(p.header("Load preset"), p.renderImport(), p.importHint())
	case apModel:
		return p.frame(p.header(p.modelCrumb()), p.renderModel(), p.modelHint())
	default:
		return p.frame(
			p.header(""),
			p.renderMenu(p.innerWidth()),
			widgets.HintLine(
				keycap("↑↓")+" navigate", keycap("enter")+" edit/toggle", keycap("←→")+" adjust",
				keycap("esc")+" save & close",
			),
		)
	}
}

func (p *AutopilotSelector) frame(header, body, hint string) string {
	return panelFrame(p.width, p.height, p.innerWidth(), header, body, hint)
}

// panelFrame stacks header + a faint hairline + body + hint into a column of
// exactly w cells, wraps it in a rounded card, and centers it. The card adds
// border+padding around the column without re-setting a width, so nothing
// re-wraps.
func panelFrame(width, height, w int, header, body, hint string) string {
	rule := apFaintRuleStyle.Render(strings.Repeat("─", w))
	col := lipgloss.NewStyle().Width(w).Render(header + "\n" + rule + "\n\n" + body + "\n\n" + hint)
	return lipgloss.Place(width, height-2, lipgloss.Center, lipgloss.Center, apCardStyle.Render(col))
}

// header renders the title lockup ("✦ Autopilot") with a sub-view crumb when
// inside an editor.
func (p *AutopilotSelector) header(sub string) string {
	left := apTitleGlyphStyle.Render("✦ ") + apTitleStyle.Render("Autopilot")
	if sub != "" {
		left += apBreadcrumbDimStyle.Render("  ›  ") + apBreadcrumbSubStyle.Render(sub)
	}
	return left
}

// ── Menu ────────────────────────────────────────────────────────────────

func (p *AutopilotSelector) renderMenu(width int) string {
	rows := p.rows()
	labelWidth := 0
	for _, row := range rows {
		if row.selectable() {
			labelWidth = max(labelWidth, lipgloss.Width(row.label))
		}
	}
	// On narrow panels skip column padding so long labels don't crowd out values.
	if width < 2*labelWidth+6 {
		labelWidth = 0
	}
	lines := make([]string, 0, len(rows)+2)
	for i, row := range rows {
		var line string
		switch row.kind {
		case apRowSection:
			line = apSectionStyle.Render(strings.ToUpper(row.label))
			if row.desc != "" {
				line += apSummaryStyle.Render(" · " + row.desc)
			}
		case apRowEntry:
			line = p.renderEntry(i, row, width, labelWidth)
		case apRowToggle:
			line = p.renderToggle(i, row, labelWidth)
		}
		lines = append(lines, widgets.TruncateText(line, width))
	}
	if p.status != "" {
		lines = append(lines, "", apSummaryStyle.Render(widgets.TruncateText(p.status, width)))
	}
	return strings.Join(lines, "\n")
}

func (p *AutopilotSelector) cursorMark(i int) string {
	if i == p.cursor {
		return widgets.Cursor(true)
	}
	return "  "
}

// renderEntry draws "▸ Mission   the goal it works toward …   ship it · ready":
// label, muted description, and the current value right-aligned. The
// description is truncated first on a narrow card so the value always shows.
func (p *AutopilotSelector) renderEntry(i int, row apRow, width, labelWidth int) string {
	labelStyle, descStyle := apLabelStyle, apDescStyle
	if row.idle {
		labelStyle, descStyle = apSummaryStyle, apSummaryStyle
	}
	// The blank where a toggle draws its "[✓] " keeps every label in one column.
	label := p.cursorMark(i) + "    " + labelStyle.Render(apPad(row.label, labelWidth))
	var right string
	if room := width - lipgloss.Width(label) - 1; room > 0 {
		right = apSummaryStyle.Render(widgets.TruncateText(row.value, room))
	}
	room := width - lipgloss.Width(label) - lipgloss.Width(right) - 4
	desc := ""
	if row.desc != "" && room > 0 {
		desc = "  " + descStyle.Render(widgets.TruncateText(row.desc, room))
	}
	left := label + desc
	if right == "" {
		return left
	}
	gap := max(width-lipgloss.Width(left)-lipgloss.Width(right), 1)
	return left + strings.Repeat(" ", gap) + right
}

// renderToggle draws "▸ [✓] Suggest   your next input · Tab to accept". A
// disabled or idle row is drawn dim end to end; an idle one keeps its check.
func (p *AutopilotSelector) renderToggle(i int, row apRow, labelWidth int) string {
	mark, labelStyle, descStyle := "[ ]", apLabelStyle, apDescStyle
	if row.on && !row.disabled {
		mark = "[✓]"
	}
	switch {
	case row.disabled || row.idle:
		mark, labelStyle, descStyle = apSummaryStyle.Render(mark), apSummaryStyle, apSummaryStyle
	case row.on:
		mark = apCheckStyle.Render(mark)
	}
	return p.cursorMark(i) + mark + " " + labelStyle.Render(apPad(row.label, labelWidth)) + "  " + descStyle.Render(row.desc)
}

// apPad pads a label to w cells; a longer one is left whole.
func apPad(s string, w int) string {
	return s + strings.Repeat(" ", max(w-lipgloss.Width(s), 0))
}

// ── Styles ──────────────────────────────────────────────────────────────

var (
	// Title lockup: focus-colored star + accent-bold wordmark + a muted tagline.
	apTitleGlyphStyle    = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Focus)
	apTitleStyle         = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Accent).Bold(true)
	apBreadcrumbDimStyle = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
	apBreadcrumbSubStyle = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Text).Bold(true)

	// Rounded card that frames the whole panel.
	apCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(widgets.CurrentTheme.Border).
			Padding(1, 2)

	// apFaintRuleStyle is the barely-there hairline used for the header
	// separator and the section dividers so they don't overshadow content.
	apFaintRuleStyle = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim).Faint(true)
	// Section labels sit quietly (muted, not accent-bold) so "STEER" / "MISSION"
	// read as soft signposts, not headings competing with the copilot breadcrumb.
	apSectionStyle = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted).Bold(true)
	apLabelStyle   = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Text)
	apDescStyle    = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)
	apSummaryStyle = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
	apCursorStyle  = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Accent).Bold(true)
	apCheckStyle   = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Success)
	apValueStyle   = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Accent).Underline(true)
)
