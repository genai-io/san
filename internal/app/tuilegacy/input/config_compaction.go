package input

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/setting"
)

// CompactionSavedMsg asks the app to reload the policy saved to user settings.
type CompactionSavedMsg struct{}

const thresholdRows = 2

const (
	compactionPercent = iota
	compactionTokens
)

var compactionLabels = [...]string{"Window usage", "Token usage"}

type compactionMode int

const (
	compactBrowse compactionMode = iota
	compactThreshold
	compactName
	compactPrompt
)

type compactionPanel struct {
	settings     *setting.Settings
	preview      func() (window, budget int)
	policy       core.CompactionPolicy
	promptNames  []string // sorted custom names; Default is a separate row
	cursor       int
	edit         compactionMode
	input        textinput.Model
	promptEditor textarea.Model
	promptName   string
	err          error
}

func (p *compactionPanel) Title() string { return "Compaction" }
func (p *compactionPanel) Modal() bool   { return p.edit != compactBrowse }
func (p *compactionPanel) Dirty() bool {
	switch p.edit {
	case compactThreshold:
		return p.input.Value() != p.fieldValue(p.cursor)
	case compactName:
		return p.input.Value() != ""
	case compactPrompt:
		text, exists := p.policy.Prompts[p.promptName]
		return !exists || p.promptEditor.Value() != text
	default:
		return false
	}
}

func (p *compactionPanel) Breadcrumb() string {
	switch p.edit {
	case compactName:
		return "New prompt"
	case compactPrompt:
		return p.promptName
	default:
		return ""
	}
}

func (p *compactionPanel) HintLine() string {
	switch p.edit {
	case compactThreshold:
		return keycap("Enter") + " save  " + keycap("Esc") + " cancel"
	case compactName:
		return keycap("Enter") + " next  " + keycap("Esc") + " cancel"
	case compactPrompt:
		return keycap("Ctrl+S") + " save  " + keycap("Esc") + " cancel"
	}
	line := keycap("↑↓") + " navigate"
	switch {
	case p.cursor < thresholdRows:
		return line + "  " + keycap("Enter") + " edit"
	case p.cursor == p.newPromptRow():
		return line + "  " + keycap("Enter") + " add"
	case p.cursor == thresholdRows:
		return line + "  " + keycap("Enter") + " use"
	default:
		return line + "  " + keycap("Enter") + " use  " + keycap("e") + " edit"
	}
}

func (p *compactionPanel) Enter() {
	p.policy = p.settings.Compaction()
	p.sortPrompts()
	p.cursor, p.edit, p.err = 0, compactBrowse, nil
}

func (p *compactionPanel) sortPrompts() {
	p.promptNames = slices.Sorted(maps.Keys(p.policy.Prompts))
}

func (p *compactionPanel) newPromptRow() int { return thresholdRows + 1 + len(p.promptNames) }

func (p *compactionPanel) refresh() {
	policy := p.settings.Compaction()
	if policy.Equal(p.policy) {
		return
	}
	if !p.Modal() {
		p.err = errors.New("Overridden by higher-priority settings.")
	}
	p.policy = policy
	p.sortPrompts()
	p.cursor = min(p.cursor, p.newPromptRow())
}

func (p *compactionPanel) fieldValue(field int) string {
	n := p.policy.Percent
	if field == compactionTokens {
		n = p.policy.TokensK
	}
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func (p *compactionPanel) HandleKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	if p.Modal() {
		return p.handleEdit(msg), false
	}
	switch msg.String() {
	case "up", "k":
		p.cursor, p.err = max(0, p.cursor-1), nil
	case "down", "j":
		p.cursor, p.err = min(p.newPromptRow(), p.cursor+1), nil
	case "enter":
		switch {
		case p.cursor < thresholdRows:
			return p.openInput(compactThreshold, p.fieldValue(p.cursor), ""), false
		case p.cursor == p.newPromptRow():
			return p.openInput(compactName, "", "Prompt name"), false
		default:
			policy := p.policy
			policy.Prompt = ""
			if p.cursor > thresholdRows {
				policy.Prompt = p.promptNames[p.cursor-thresholdRows-1]
			}
			return p.save(policy), false
		}
	case "e":
		if p.cursor > thresholdRows && p.cursor < p.newPromptRow() {
			name := p.promptNames[p.cursor-thresholdRows-1]
			return p.openPrompt(name, p.policy.Prompts[name]), false
		}
	}
	return nil, false
}

func (p *compactionPanel) openInput(edit compactionMode, value, placeholder string) tea.Cmd {
	p.input = textinput.New()
	p.input.Prompt, p.input.Placeholder = "", placeholder
	p.input.SetValue(value)
	p.input.CursorEnd()
	p.edit, p.err = edit, nil
	return p.input.Focus()
}

func (p *compactionPanel) openPrompt(name, text string) tea.Cmd {
	p.input.Blur()
	p.promptEditor = newChromelessTextarea()
	p.promptEditor.SetValue(text)
	p.promptEditor.CursorEnd()
	p.promptName = name
	p.edit, p.err = compactPrompt, nil
	return p.promptEditor.Focus()
}

func (p *compactionPanel) handleEdit(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	if key == "esc" {
		p.finishEdit()
		return nil
	}
	p.err = nil
	var cmd tea.Cmd
	switch p.edit {
	case compactPrompt:
		if key == "ctrl+s" {
			policy := p.policy.Clone()
			if policy.Prompts == nil {
				policy.Prompts = make(map[string]string)
			}
			policy.Prompts[p.promptName] = strings.TrimSpace(p.promptEditor.Value())
			cmd = p.save(policy)
			if p.err == nil {
				p.cursor = thresholdRows + 1 + slices.Index(p.promptNames, p.promptName)
				p.finishEdit()
			}
			return cmd
		}
		p.promptEditor, cmd = p.promptEditor.Update(msg)
	case compactName:
		if key == "enter" {
			name := strings.TrimSpace(p.input.Value())
			for _, existing := range p.promptNames {
				if strings.EqualFold(name, existing) {
					p.err = errors.New("A prompt already uses this name.")
					return nil
				}
			}
			candidate := core.CompactionPolicy{Prompts: map[string]string{name: "template"}}
			if p.err = candidate.Validate(); p.err != nil {
				return nil
			}
			return p.openPrompt(name, system.CompactPrompt())
		}
		p.input, cmd = p.input.Update(msg)
	case compactThreshold:
		if key == "enter" {
			policy, err := p.draftThreshold()
			if err != nil {
				p.err = err
				return nil
			}
			cmd = p.save(policy)
			if p.err == nil {
				p.finishEdit()
			}
			return cmd
		}
		p.input, cmd = p.input.Update(msg)
	}
	return cmd
}

func (p *compactionPanel) save(policy core.CompactionPolicy) tea.Cmd {
	p.err = nil
	if policy.WithDefaults().Equal(p.policy) {
		return nil
	}
	if err := setting.SaveCompaction(policy); err != nil {
		p.err = err
		return nil
	}
	p.policy = policy.WithDefaults()
	p.sortPrompts()
	return func() tea.Msg { return CompactionSavedMsg{} }
}

func (p *compactionPanel) finishEdit() {
	p.input.Blur()
	p.promptEditor.Blur()
	p.edit, p.err = compactBrowse, nil
}

func (p *compactionPanel) HandlePaste(content string) {
	switch p.edit {
	case compactPrompt:
		p.err = nil
		p.promptEditor.InsertString(content)
	case compactThreshold, compactName:
		p.err = nil
		p.input, _ = p.input.Update(tea.PasteMsg{Content: content})
	}
}

func (p *compactionPanel) draftThreshold() (core.CompactionPolicy, error) {
	policy := p.policy
	n, err := parseThreshold(p.cursor, p.input.Value())
	if p.cursor == compactionPercent {
		policy.Percent = n
	} else {
		policy.TokensK = n
	}
	return policy, err
}

func parseThreshold(field int, input string) (int, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return 0, nil
	}
	limit, suffix, message := 100, "%", "Enter 1–100, or leave blank."
	if field == compactionTokens {
		limit, suffix, message = math.MaxInt/1000, "k", "Enter a whole number in K (e.g. 120k)."
	}
	s = strings.TrimSuffix(strings.ToLower(s), suffix)
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > limit || strings.Trim(s, "0123456789") != "" {
		return 0, errors.New(message)
	}
	return n, nil
}

func (p *compactionPanel) Render(width, height int) string {
	width, height = max(1, width), max(1, height)
	available := height
	if p.err != nil && height > 1 {
		available--
	}
	var lines []string
	switch p.edit {
	case compactName:
		p.input.SetWidth(width)
		lines = []string{p.input.View()}
	case compactPrompt:
		p.promptEditor.SetWidth(width)
		p.promptEditor.SetHeight(available)
		lines = strings.Split(p.promptEditor.View(), "\n")
	default:
		lines = p.renderRows(width, available)
	}
	if p.err != nil && height > 1 {
		lines = append(lines, appearanceErrorStyle.Render(p.err.Error()))
	}
	for i, line := range lines {
		lines[i] = widgets.TruncateText(line, width)
	}
	return strings.Join(lines, "\n")
}

func (p *compactionPanel) renderRows(width, height int) []string {
	when := "When"
	var automatic string
	if p.policy.DisableAuto {
		when += " · Paused"
	} else if p.preview != nil {
		policy := p.policy
		var err error
		if p.edit == compactThreshold {
			policy, err = p.draftThreshold()
		}
		window, budget := p.preview()
		if trigger := policy.Threshold(window, budget); err == nil && trigger > 0 {
			count := formatCompactionThreshold(trigger)
			if p.edit == compactThreshold || policy.TokensK > 0 {
				when += " · Triggers at " + count
			} else {
				automatic = count + " (auto)"
			}
		}
	}
	lines := []string{appearanceSectionStyle.Render(when)}
	for i, label := range compactionLabels {
		value := p.fieldValue(i)
		if p.edit == compactThreshold && p.cursor == i {
			p.input.SetWidth(max(1, width-18))
			value = p.input.View()
		} else if value == "" {
			value = "—"
			if i == compactionTokens && automatic != "" {
				value = automatic
			}
		} else if i == compactionPercent {
			value += "%"
		} else {
			value += "K"
		}
		marker := " "
		if p.cursor == i {
			marker = "›"
		}
		lines = append(lines, compactFocus(fmt.Sprintf("%s %-14s %s", marker, label, value), p.cursor == i))
	}
	lines = append(lines, "", appearanceSectionStyle.Render("How"))
	active := p.policy.Prompt
	if p.policy.PromptText() == "" {
		active = ""
	}
	lines = append(lines, p.promptRow("Default", "", active, thresholdRows))
	for i, name := range p.promptNames {
		lines = append(lines, p.promptRow(name, name, active, thresholdRows+1+i))
	}
	lines = append(lines, compactFocus("+ New prompt", p.cursor == p.newPromptRow()))
	selected := p.cursor + 1
	if p.cursor >= thresholdRows {
		selected += 2
	}
	start := max(0, selected-height+1)
	return lines[start:min(len(lines), start+height)]
}

func formatCompactionThreshold(tokens int) string {
	count := strings.ToUpper(widgets.FormatTokenCount(tokens))
	number := strings.TrimRight(count, "KM")
	return strings.TrimSuffix(number, ".0") + count[len(number):]
}

func (p *compactionPanel) promptRow(label, name, active string, row int) string {
	mark := "○"
	if name == active {
		mark = "●"
	}
	return compactFocus(mark+" "+label, p.cursor == row)
}

func compactFocus(s string, focused bool) string {
	if !focused {
		return s
	}
	return lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Focus).Bold(true).Render(s)
}
