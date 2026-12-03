package input

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/widgets"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
)

// ApprovalModel manages the permission request UI with Claude Code style.
type ApprovalModel struct {
	active         bool
	request        *perm.PermissionRequest
	diffPreview    *approvalDiffPreview
	bashPreview    *approvalBashPreview
	skillPreview   *approvalSkillPreview
	width          int
	selectedIdx    int
	height         int
	rows           []approvalOption
	pending        *approvalOption
	scroll         int
	previousScroll int
	previewKey     approvalPreviewKey
	previewLines   []string
}

// Preview content is fixed for a shown request; only layout and colors vary.
type approvalPreviewKey struct {
	width                              int
	confirming, persist, compact, dark bool
	profile                            colorprofile.Profile
}

// NewApproval creates a new ApprovalModel instance
func NewApproval() ApprovalModel {
	return ApprovalModel{
		selectedIdx: 0,
	}
}

func (p *ApprovalModel) setRequest(req *perm.PermissionRequest, width int) {
	p.active = true
	p.request = req
	p.width = width
	p.rows = buildApprovalOptionRows(req)
	p.selectedIdx, p.scroll = 0, 0
	p.pending = nil
	p.previewLines = nil

	if req.DiffMeta != nil {
		p.diffPreview = newApprovalDiffPreview(req.DiffMeta, req.FilePath)
	} else {
		p.diffPreview = nil
	}

	if req.BashMeta != nil {
		p.bashPreview = newApprovalBashPreview(req.BashMeta)
	} else {
		p.bashPreview = nil
	}

	if req.SkillMeta != nil {
		p.skillPreview = newApprovalSkillPreview(req.SkillMeta)
	} else {
		p.skillPreview = nil
	}
}

// Show displays the permission prompt with the given request.
func (p *ApprovalModel) Show(req *perm.PermissionRequest, width, height int) {
	p.setRequest(req, width)
	p.Resize(width, height)
}

// Resize updates the available approval panel budget.
func (p *ApprovalModel) Resize(width, height int) {
	p.width, p.height = max(width, 1), max(height, 1)
}

// Hide hides the permission prompt
func (p *ApprovalModel) Hide() {
	p.active = false
	p.request = nil
	p.diffPreview = nil
	p.bashPreview = nil
	p.skillPreview = nil
	p.rows = nil
	p.pending = nil
	p.previewLines = nil
}

// IsActive returns whether the prompt is visible
func (p *ApprovalModel) IsActive() bool {
	return p.active
}

func (p *ApprovalModel) previewPageSize() int {
	_, _, budget := p.previewLayout()
	return max(1, budget)
}

func (p *ApprovalModel) TogglePreview() {
	p.scroll += p.previewPageSize()
}

// ApprovalResponseMsg is sent when the user responds to a permission request
type ApprovalResponseMsg struct {
	Approved bool
	AllowAll bool
	Persist  bool
	Request  *perm.PermissionRequest
}

// HandleKeypress consumes a keypress while the modal is open. When the user
// makes a decision it emits the ApprovalResponseMsg as a command, so the root
// model handles the result in Update like any other message. That keeps the
// modal a uniform overlayPanel rather than a special case in the key router.
func (p *ApprovalModel) HandleKeypress(msg tea.KeyMsg) tea.Cmd {
	cmd, resp := p.handleKeypress(msg)
	if resp == nil {
		return cmd
	}
	out := *resp
	return tea.Batch(cmd, func() tea.Msg { return out })
}

// handleKeypress advances modal state for a keypress, returning a response
// once the user has made a decision.
func (p *ApprovalModel) handleKeypress(msg tea.KeyMsg) (tea.Cmd, *ApprovalResponseMsg) {
	if !p.active || msg.Key().IsRepeat {
		return nil, nil
	}
	s := msg.String()
	switch s {
	case "pgdown", "ctrl+o":
		p.TogglePreview()
		return nil, nil
	case "pgup":
		p.scroll = max(0, p.scroll-p.previewPageSize())
		return nil, nil
	}
	if p.pending != nil {
		// Only an explicit confirmation key can apply a broader grant.
		switch s {
		case "c", "C":
			if _, _, budget := p.previewLayout(); budget > 0 {
				return p.respond(*p.pending)
			}
		case "esc", "ctrl+c", "n", "N":
			p.pending = nil
			p.scroll = p.previousScroll
		}
		return nil, nil
	}
	switch s {
	case "up", "ctrl+p", "shift+tab":
		p.selectedIdx = max(0, p.selectedIdx-1)
	case "down", "ctrl+n", "tab":
		p.selectedIdx = min(len(p.rows)-1, p.selectedIdx+1)
	case "esc", "ctrl+c", "n", "N":
		return p.respond(p.rows[1])
	case "y", "Y":
		return p.respond(p.rows[0])
	case "enter", "space", " ":
		return p.activate(p.selectedIdx)
	default:
		if len(s) == 1 && s[0] >= '1' && s[0] <= '9' {
			return p.activate(int(s[0] - '1'))
		}
	}
	return nil, nil
}

func (p *ApprovalModel) activate(i int) (tea.Cmd, *ApprovalResponseMsg) {
	if i < 0 || i >= len(p.rows) {
		return nil, nil
	}
	opt := &p.rows[i]
	if opt.AllowAll || opt.Persist {
		p.pending = opt
		p.selectedIdx = i
		p.previousScroll, p.scroll = p.scroll, 0
		return nil, nil
	}
	return p.respond(*opt)
}

func (p *ApprovalModel) respond(opt approvalOption) (tea.Cmd, *ApprovalResponseMsg) {
	req := p.request
	p.Hide()
	return nil, &ApprovalResponseMsg{
		Approved: opt.Approved, AllowAll: opt.AllowAll, Persist: opt.Persist, Request: req,
	}
}

// --- Approval style helpers ---

func approvalSeparatorStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Separator)
}

func approvalQuestionStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
}

func approvalSelectedStyle() lipgloss.Style {
	// Neutral bright+bold for the focused option; the FocusBar carries the
	// "selected" signal. Green is reserved for genuine success/confirm states.
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextBright).Bold(true)
}

func approvalUnselectedStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
}

func approvalHintStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted).Italic(true)
}

func approvalFooterStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)
}

func approvalTitleStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Primary).Bold(true)
}

func (p *ApprovalModel) wrappedPreview(width int, compact bool) []string {
	key := approvalPreviewKey{width: width, confirming: p.pending != nil, persist: p.pending != nil && p.pending.Persist,
		compact: compact, dark: widgets.IsDarkBackground(), profile: lipgloss.Writer.Profile}
	if p.previewLines != nil && p.previewKey == key {
		return p.previewLines
	}
	var preview string
	if p.diffPreview != nil {
		p.diffPreview.expanded = true
		preview = p.diffPreview.render(width)
	} else if p.bashPreview != nil {
		preview = p.bashPreview.render(width)
	} else if p.skillPreview != nil {
		preview = p.skillPreview.render(width)
	} else if p.request != nil && p.request.AgentMeta != nil {
		preview = renderAgentApproval(p.request.AgentMeta, width)
	} else {
		preview = renderApprovalArguments(p.request, width)
	}
	if p.pending != nil {
		var scope string
		if p.pending.Persist {
			scope = "Save exact allow rules: " + p.pending.Hint + "\nProject-local .san/settings.local.json"
		} else {
			scope = "Allow future calls to " + widgets.ToolDisplayName(p.request.ToolName) + " for this session, beyond this request. Safety checks and explicit ask rules still apply."
		}
		preview = chat.WrapProse(scope, width) + "\n\n" + preview
	}
	// Keep the compact header, but make the complete requester/title available
	// in the scrollable region rather than losing safety-relevant identity.
	if ansi.StringWidth("● "+p.getTitle()) > width {
		preview = p.getTitle() + "\n" + preview
	}
	if context := p.contextLine(); compact && context != "" {
		preview += "\n" + context
	}
	p.previewKey = key
	p.previewLines = strings.Split(strings.TrimRight(ansi.Hardwrap(preview, width, true), "\n"), "\n")
	return p.previewLines
}

// previewLayout reserves the numbered choices and key hints before allocating
// space for the operation, so scrolling and rendering use the same page size.
func (p *ApprovalModel) previewLayout() (compact bool, lines []string, budget int) {
	budget = p.height - len(p.rows) - 2 // operation title and shortcut line
	if p.contextLine() != "" {
		compact = budget < 2
		if !compact {
			budget--
		}
	}
	return compact, p.wrappedPreview(max(1, p.width), compact), max(0, budget)
}

func (p *ApprovalModel) renderInline() string {
	if !p.active || p.request == nil {
		return ""
	}
	w := max(1, p.width)
	compact, lines, budget := p.previewLayout()
	out := []string{approvalTitleStyle().Render(widgets.TruncateText("● "+p.getTitle(), w))}
	if context := p.contextLine(); !compact && context != "" {
		out = append(out, approvalHintStyle().Render(widgets.TruncateText(context, w)))
	}
	p.scroll = min(p.scroll, max(0, len(lines)-max(1, budget)))
	end := min(len(lines), p.scroll+budget)
	out = append(out, lines[p.scroll:end]...)
	// Breathing room on a roomy panel; the preview gets the rows first.
	if budget > len(lines) {
		out = append(out, "")
	}
	out = append(out, p.renderChoices(w)...)
	if budget > len(lines)+1 {
		out = append(out, "")
	}
	if p.pending != nil && budget == 0 {
		hint := widgets.HintLine("  Resize to review scope", "Esc cancel")
		return strings.Join(append(out, widgets.TruncateText(hint, w)), "\n")
	}
	return strings.Join(append(out, p.renderApprovalHint(w, budget > 0 && len(lines) > budget)), "\n")
}

func (p *ApprovalModel) renderChoices(w int) []string {
	const prefixWidth = 5 // cursor and "1. "
	labelWidth := 0
	labels := make([]string, len(p.rows))
	for i, row := range p.rows {
		label := row.Label
		if row.AllowAll && prefixWidth+ansi.StringWidth(label) > w {
			label = "Allow tool for this session"
		}
		labels[i] = label
		labelWidth = max(labelWidth, ansi.StringWidth(label))
	}
	detailWidth := w - prefixWidth - labelWidth - 2
	menu := make([]string, 0, len(p.rows))
	for i, row := range p.rows {
		selected := i == p.selectedIdx
		style := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Text)
		if selected {
			style = approvalSelectedStyle()
		}
		label := labels[i]
		line := widgets.Cursor(selected) + style.Render(fmt.Sprintf("%d. %s", i+1, label))
		if row.Hint != "" && detailWidth >= 12 {
			line += strings.Repeat(" ", labelWidth-ansi.StringWidth(label)+2) + widgets.DimStyle().Render(widgets.TruncateText(row.Hint, detailWidth))
		}
		menu = append(menu, widgets.TruncateText(line, w))
	}
	return menu
}

func (p *ApprovalModel) renderApprovalHint(w int, scrollable bool) string {
	hints := []string{"↑/↓ move · Enter select · y allow once · Esc deny", "Enter select · Esc deny", "Enter · Esc deny"}
	if p.pending != nil {
		hints = []string{"c confirm · Esc cancel", "c confirm · Esc"}
	}
	if scrollable {
		for _, scroll := range []string{"PgUp/PgDn scroll", "PgDn scroll", "PgDn"} {
			for _, hint := range hints {
				if text := "  " + hint + " · " + scroll; ansi.StringWidth(text) <= w {
					return widgets.HintLine(text)
				}
			}
		}
	}
	for _, hint := range hints {
		if text := "  " + hint; ansi.StringWidth(text) <= w {
			return widgets.HintLine(text)
		}
	}
	return widgets.HintLine(widgets.TruncateText(hints[len(hints)-1], w))
}

func (p *ApprovalModel) getTitle() string {
	var title string
	switch p.request.ToolName {
	case "Edit":
		title = "Edit file"
	case "Write":
		title = "Write to file"
	case tool.ToolBash, tool.ToolPowerShell:
		title = p.request.ToolName + " command"
		if meta := p.request.BashMeta; meta != nil {
			if description := strings.Join(strings.Fields(ansi.Strip(meta.Description)), " "); description != "" {
				title = description
			} else if meta.ShellLabel != "" {
				title = meta.ShellLabel + " command"
			}
		}
	case tool.ToolSkill:
		title = "Load skill"
	case tool.ToolAgent:
		title = "Spawn agent"
	case tool.ToolSendMessage:
		// "Message @web in group shop: <body>" — the body is previewed below.
		title, _, _ = strings.Cut(p.request.Description, ": ")
	default:
		title = widgets.ToolDisplayName(p.request.ToolName)
		if widgets.IsMCPToolName(p.request.ToolName) {
			title += " (MCP)"
		}
	}

	if p.request.CallerAgent != "" {
		title = "@" + p.request.CallerAgent + " · " + title
	}
	return title
}

// contextLine names the policy and directory a worker request runs under. A
// main-session request runs in the project and mode the status bar already
// shows, so repeating them would only push the operation down.
func (p *ApprovalModel) contextLine() string {
	if p.request == nil || p.request.CallerAgent == "" {
		return ""
	}
	var parts []string
	if mode := approvalModeLabel(p.request.PermissionMode); mode != "" {
		parts = append(parts, mode)
	}
	if p.request.WorkingDirectory != "" {
		parts = append(parts, "cwd: "+strconv.QuoteToGraphic(p.request.WorkingDirectory))
	}
	return strings.Join(parts, " · ")
}

// approvalModeLabel spells an operation mode's persisted name the way the
// status bar does.
func approvalModeLabel(mode string) string {
	switch mode {
	case "normal":
		return "default mode"
	case "auto-accept":
		return "accept edits"
	case "auto-pilot":
		return "autopilot"
	case "bypass":
		return "YOLO"
	case "dont-ask":
		return "don't ask"
	}
	return mode
}

// renderApprovalArguments previews a call without richer metadata — MCP and
// web tools — as its arguments, which is what the user is approving. The
// routine "mode: … requires confirmation" reason is dropped; a specific
// reason (a confirmation tier, a hook, an out-of-tree path) stays.
func renderApprovalArguments(req *perm.PermissionRequest, width int) string {
	keyStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
	var lines []string
	keys := make([]string, 0, len(req.Arguments))
	for k := range req.Arguments {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var value string
		switch v := req.Arguments[k].(type) {
		case string:
			value = v
		default:
			data, err := json.Marshal(v)
			if err != nil {
				continue
			}
			value = string(data)
		}
		value = strings.Join(strings.Fields(value), " ")
		lines = append(lines, chat.WrapProse(keyStyle.Render(k+": ")+value, width))
	}
	if reason := strings.TrimSpace(req.Description); reason != "" && !strings.HasPrefix(reason, "mode: ") {
		lines = append(lines, approvalHintStyle().Render(chat.WrapProse(reason, width)))
	}
	if len(lines) == 0 {
		return strings.TrimSpace(req.Description)
	}
	return strings.Join(lines, "\n")
}

// approvalOption describes an eligible outcome and its scope, if it extends
// beyond this request.
type approvalOption struct {
	Label    string
	Hint     string
	Approved bool
	AllowAll bool
	Persist  bool
}

// buildApprovalOptionRows lists eligible outcomes in display and shortcut order.
func buildApprovalOptionRows(req *perm.PermissionRequest) []approvalOption {
	rows := []approvalOption{{Label: "Allow once", Approved: true}, {Label: "Deny"}}
	if req != nil && !req.OnceOnly {
		rows = append(rows, approvalOption{Label: "Allow " + widgets.ToolDisplayName(req.ToolName) + " for this session", Approved: true, AllowAll: true})
		if len(req.AllowRules) > 0 {
			label := "Allow and save project rule"
			if len(req.AllowRules) > 1 {
				label += "s"
			}
			rows = append(rows, approvalOption{Label: label, Hint: strings.Join(req.AllowRules, ", "), Approved: true, Persist: true})
		}
	}
	return rows
}

// BuildApprovalOptions returns eligible outcome labels and scopes for tracing.
func BuildApprovalOptions(req *perm.PermissionRequest) []string {
	rows := buildApprovalOptionRows(req)
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Label
		if r.Hint != "" {
			out[i] += " · " + r.Hint
		}
	}
	return out
}

// Render renders the permission prompt (calls renderInline)
func (p *ApprovalModel) Render() string {
	return p.renderInline()
}

// --- Agent preview ---

func renderAgentApproval(agent *perm.AgentMetadata, width int) string {
	var sb strings.Builder

	nameStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Primary).Bold(true)
	dimStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
	labelStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)
	modeStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Success)

	sb.WriteString("   ")
	sb.WriteString(nameStyle.Render(agent.AgentName))
	if agent.Background {
		sb.WriteString(" ")
		sb.WriteString(modeStyle.Render("[background]"))
	}
	sb.WriteString("\n")

	if agent.Description != "" {
		sb.WriteString("   ")
		sb.WriteString(dimStyle.Render(agent.Description))
		sb.WriteString("\n")
	}

	sb.WriteString("\n")

	if agent.Model != "" {
		sb.WriteString("   ")
		sb.WriteString(labelStyle.Render("Model: "))
		sb.WriteString(dimStyle.Render(agent.Model))
		sb.WriteString("\n")
	}

	sb.WriteString("   ")
	sb.WriteString(labelStyle.Render("Permission mode: "))
	modeLabel := approvalFormatPermissionMode(agent.PermissionMode)
	sb.WriteString(dimStyle.Render(modeLabel))
	sb.WriteString("\n")

	sb.WriteString("   ")
	sb.WriteString(labelStyle.Render("Tool selection: "))
	sb.WriteString(dimStyle.Render(formatAgentTools(agent.Tools)))
	sb.WriteString("\n")

	sb.WriteString("\n")

	sb.WriteString("   ")
	sb.WriteString(labelStyle.Render("Task:"))
	sb.WriteString("\n")

	// Wrap prose separately; identities and tool/model descriptors stay on the
	// existing hard-wrap path.
	indent := strings.Repeat(" ", min(3, max(0, width-2)))
	budget := max(1, width-len(indent))
	var lines []string
	for _, line := range strings.Split(strings.TrimSuffix(sb.String(), "\n"), "\n") {
		line = strings.TrimPrefix(line, "   ")
		for _, wrapped := range strings.Split(ansi.Hardwrap(line, budget, true), "\n") {
			if wrapped == "" {
				lines = append(lines, "")
			} else {
				lines = append(lines, indent+wrapped)
			}
		}
	}
	prompt := chat.WrapProse(widgets.TruncateText(agent.Prompt, 500), budget)
	for _, line := range strings.Split(prompt, "\n") {
		if line != "" {
			line = indent + dimStyle.Render(line)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n") + "\n"
}

func approvalFormatPermissionMode(mode string) string {
	switch mode {
	case "explore":
		return "Explore mode"
	case "edit":
		return "Edit mode"
	case "default":
		return "Default mode"
	default:
		return mode
	}
}

// --- Skill preview ---

type approvalSkillPreview struct {
	skillMeta *perm.SkillMetadata
}

func newApprovalSkillPreview(meta *perm.SkillMetadata) *approvalSkillPreview {
	return &approvalSkillPreview{skillMeta: meta}
}

func (p *approvalSkillPreview) render(width int) string {
	if p.skillMeta == nil {
		return ""
	}

	var sb strings.Builder

	nameStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Primary).Bold(true)
	dimStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
	labelStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)

	sb.WriteString("   ")
	sb.WriteString(nameStyle.Render(p.skillMeta.SkillName))
	sb.WriteString("\n")

	if p.skillMeta.Description != "" {
		sb.WriteString("   ")
		sb.WriteString(dimStyle.Render(p.skillMeta.Description))
		sb.WriteString("\n")
	}

	if p.skillMeta.Args != "" {
		sb.WriteString("   ")
		sb.WriteString(labelStyle.Render("Args: "))
		sb.WriteString(dimStyle.Render(p.skillMeta.Args))
		sb.WriteString("\n")
	}

	sb.WriteString("\n")

	var resources []string
	if p.skillMeta.ScriptCount > 0 {
		if p.skillMeta.ScriptCount == 1 {
			resources = append(resources, "1 script")
		} else {
			resources = append(resources, fmt.Sprintf("%d scripts", p.skillMeta.ScriptCount))
		}
	}
	if p.skillMeta.RefCount > 0 {
		if p.skillMeta.RefCount == 1 {
			resources = append(resources, "1 reference")
		} else {
			resources = append(resources, fmt.Sprintf("%d references", p.skillMeta.RefCount))
		}
	}

	if len(resources) > 0 {
		sb.WriteString("   ")
		sb.WriteString(labelStyle.Render("Resources: "))
		sb.WriteString(dimStyle.Render(strings.Join(resources, ", ")))
		sb.WriteString("\n")
	}

	if len(p.skillMeta.Scripts) > 0 && len(p.skillMeta.Scripts) <= 5 {
		sb.WriteString("   ")
		sb.WriteString(labelStyle.Render("Scripts: "))
		sb.WriteString(dimStyle.Render(strings.Join(p.skillMeta.Scripts, ", ")))
		sb.WriteString("\n")
	}

	if len(p.skillMeta.References) > 0 && len(p.skillMeta.References) <= 5 {
		sb.WriteString("   ")
		sb.WriteString(labelStyle.Render("Refs: "))
		sb.WriteString(dimStyle.Render(strings.Join(p.skillMeta.References, ", ")))
		sb.WriteString("\n")
	}

	return sb.String()
}
