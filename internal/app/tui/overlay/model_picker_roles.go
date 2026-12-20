package overlay

import (
	"fmt"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// RoleAssignment describes one configurable slot under settings.models.
type RoleAssignment struct {
	Slot             setting.ModelSlot
	Label            string
	Description      string
	Config           setting.ModelConfig
	Effective        string
	Inherited        bool
	HasParent        bool
	ParentConfigured bool
	Efforts          []string
}

// SetRoles populates the Roles tab in the model picker.
func (m *ModelPicker) SetRoles(roles []RoleAssignment) {
	m.roles = slices.Clone(roles)
	m.rebuildRoleRows()
	m.Changed()
}

func (m *ModelPicker) tabs() []string {
	if len(m.roles) > 0 {
		return []string{"Models", "Providers", "Roles"}
	}
	return modelPickerTabs
}

func (m *ModelPicker) rebuildRoleRows() {
	q := strings.ToLower(strings.TrimSpace(string(m.query)))
	m.roleRows = m.roleRows[:0]
	for _, r := range m.roles {
		if q != "" {
			hay := strings.ToLower(string(r.Slot) + " " + r.Label + " " + r.Description + " " + r.Config.Model + " " + r.Effective)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		m.roleRows = append(m.roleRows, r)
	}
	if m.activeTab == 2 && m.selected >= len(m.roleRows) {
		m.selected = max(0, len(m.roleRows)-1)
	}
	m.Changed()
}

func (m *ModelPicker) selectRoleSlot(slot setting.ModelSlot) {
	for i, r := range m.roleRows {
		if r.Slot == slot {
			m.selected = i
			return
		}
	}
}

func (m *ModelPicker) startAssignRole() {
	if m.selected < 0 || m.selected >= len(m.roleRows) {
		return
	}
	role := m.roleRows[m.selected]
	m.assigningRole = &role
	m.activeTab = 0
	m.query = m.query[:0]
	m.scrollTop = 0
	m.statusText = fmt.Sprintf("Select a model for %s (Esc to cancel)", role.Slot)
	m.statusErr = false
	m.rebuildModelRows()
}

func (m *ModelPicker) finishAssignRole(choice ModelChoice) {
	role := m.assigningRole
	if role == nil {
		return
	}
	slot := role.Slot
	m.assigningRole = nil
	m.activeTab = 2
	m.query = m.query[:0]
	m.scrollTop = 0
	var next setting.ModelConfig
	if choice.ModelID == "__inherit__" {
		if role.HasParent && role.ParentConfigured {
			next = setting.ModelConfig{Model: "inherit"}
		}
	} else {
		ref := llm.FormatModelRef(llm.ProviderID(choice.ProviderID), llm.AuthMethod(choice.AuthMethod), choice.ModelID)
		next = setting.ModelConfig{
			Model:  ref,
			Strict: role.Config.Strict,
		}
	}
	if m.callbacks.OnSaveRole != nil {
		m.callbacks.OnSaveRole(slot, next)
	}
	m.rebuildRoleRows()
	m.selectRoleSlot(slot)
	m.Changed()
}

func (m *ModelPicker) stepRoleEffort(dir int) {
	if m.selected < 0 || m.selected >= len(m.roleRows) {
		return
	}
	r := m.roleRows[m.selected]
	if len(r.Efforts) == 0 {
		return
	}
	options := make([]string, 0, len(r.Efforts)+1)
	options = append(options, "")
	options = append(options, r.Efforts...)
	idx := slices.Index(options, r.Config.Effort)
	var nextIdx int
	if idx < 0 {
		if dir < 0 {
			nextIdx = 0
		} else {
			nextIdx = 1
		}
	} else {
		nextIdx = idx + dir
	}
	if nextIdx < 0 || nextIdx >= len(options) {
		return
	}
	next := r.Config
	next.Effort = options[nextIdx]
	if m.callbacks.OnSaveRole != nil {
		m.callbacks.OnSaveRole(r.Slot, next)
	}
}

func (m *ModelPicker) toggleRoleStrict() {
	if m.selected < 0 || m.selected >= len(m.roleRows) {
		return
	}
	r := m.roleRows[m.selected]
	next := r.Config
	next.Strict = !next.Strict
	if m.callbacks.OnSaveRole != nil {
		m.callbacks.OnSaveRole(r.Slot, next)
	}
}

func (m *ModelPicker) resetFocusedRole() {
	if m.selected < 0 || m.selected >= len(m.roleRows) {
		return
	}
	r := m.roleRows[m.selected]
	if m.callbacks.OnSaveRole != nil {
		m.callbacks.OnSaveRole(r.Slot, setting.ModelConfig{})
	}
}

func (m *ModelPicker) handleRoleKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyLeft:
		m.stepRoleEffort(-1)
		return true
	case term.KeyRight:
		m.stepRoleEffort(1)
		return true
	case term.KeyEnter:
		m.startAssignRole()
		return true
	case term.KeyDelete:
		m.resetFocusedRole()
		return true
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) {
			switch k.Rune {
			case 's', 'S':
				m.toggleRoleStrict()
			case 'x', 'X', 'r', 'R':
				m.resetFocusedRole()
			}
			return true
		}
		if k.Mod.Has(term.ModAlt) {
			return true
		}
		m.query = append(m.query, k.Rune)
		m.scrollTop = 0
		m.rebuildRoleRows()
		return true
	}
	return false
}

func (m *ModelPicker) renderRolesBody(th *theme.Theme, w, listLimit int) ([]string, []string) {
	if len(m.roleRows) == 0 {
		return []string{"  " + th.Fg(th.Muted, "No roles match the filter")}, nil
	}
	if maxScroll := max(0, len(m.roleRows)-listLimit); m.scrollTop > maxScroll {
		m.scrollTop = maxScroll
	}
	if m.selected < m.scrollTop {
		m.scrollTop = m.selected
	}
	if m.selected >= m.scrollTop+listLimit {
		m.scrollTop = m.selected - listLimit + 1
	}

	const slotColW = 18
	var body []string
	end := min(len(m.roleRows), m.scrollTop+listLimit)
	if m.scrollTop > 0 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
	}
	for i := m.scrollTop; i < end; i++ {
		r := m.roleRows[i]
		isSel := i == m.selected
		slotName := ansi.PadRight(ansi.Truncate(string(r.Slot), slotColW, "…"), slotColW)

		target := r.Effective
		if target == "" {
			target = "session model"
		}
		var targetStyled string
		if r.Inherited {
			targetStyled = th.Fg(th.Muted, target)
		} else if isSel {
			targetStyled = th.Style().Fg(th.Focus).Bold().Render(target)
		} else {
			targetStyled = th.Fg(th.Text, target)
		}

		var badges []string
		if r.Config.Effort != "" {
			if isSel && len(r.Efforts) > 0 {
				badges = append(badges, th.Fg(th.Focus, "◀ "+r.Config.Effort+" ▶"))
			} else {
				badges = append(badges, th.Fg(th.Accent, r.Config.Effort))
			}
		} else if isSel && len(r.Efforts) > 0 {
			badges = append(badges, th.Fg(th.Dim, "◀ default ▶"))
		}
		if r.Config.Strict {
			badges = append(badges, th.Fg(th.Warning, "strict"))
		}
		suffix := ""
		if len(badges) > 0 {
			suffix = "  " + strings.Join(badges, " · ")
		}

		var line string
		if isSel {
			line = th.Style().Fg(th.Focus).Bold().Render("▸ ") +
				th.Style().Fg(th.TextBright).Bold().Render(slotName) + "  " + targetStyled + suffix
		} else {
			line = "  " + th.Fg(th.Text, slotName) + "  " + targetStyled + suffix
		}
		body = append(body, ansi.Truncate(line, w, "…"))
	}
	if end < len(m.roleRows) {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}

	var desc []string
	if m.selected >= 0 && m.selected < len(m.roleRows) {
		r := m.roleRows[m.selected]
		if text := strings.TrimSpace(r.Description); text != "" {
			desc = append(desc, "  "+ansi.Truncate(th.Fg(th.Muted, text), max(1, w-2), "…"))
		}
	}
	return body, desc
}
