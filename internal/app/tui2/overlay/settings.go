package overlay

import (
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// SettingItem is one toggle/stepper entry inside a SettingsTab.
type SettingItem struct {
	ID          string
	Label       string
	Value       string
	Description string
}

// SettingsTab is one tab inside the multi-tab Settings overlay.
type SettingsTab struct {
	Title string
	Items []SettingItem
}

// Settings renders San's canonical multi-tab rounded-card /settings panel
// ("⚙ Settings   configure San", tabs APPEARANCE / PERMISSIONS / GENERAL),
// matching internal/app/tui/input/panel_popup.go.
type Settings struct {
	tui.Cache
	glyph    string
	title    string
	tagline  string
	tabs     []SettingsTab
	tabIdx   int
	selected int
	focused  bool
	onToggle func(id string, step int)
	onCancel func()
}

func NewSettings(glyph, title, tagline string, tabs []SettingsTab, onToggle func(id string, step int), onCancel func()) *Settings {
	return &Settings{
		glyph:    glyph,
		title:    title,
		tagline:  tagline,
		tabs:     tabs,
		onToggle: onToggle,
		onCancel: onCancel,
	}
}

// UpdateTabs refreshes setting values in place after a toggle persists.
func (s *Settings) UpdateTabs(tabs []SettingsTab) {
	s.tabs = tabs
	if s.tabIdx >= len(s.tabs) {
		s.tabIdx = 0
	}
	if cur := s.currentTab(); cur != nil && s.selected >= len(cur.Items) {
		s.selected = max(0, len(cur.Items)-1)
	}
	s.Invalidate()
}

func (s *Settings) Focused() bool     { return s.focused }
func (s *Settings) SetFocused(f bool) { s.focused = f; s.Invalidate() }

func (s *Settings) currentTab() *SettingsTab {
	if s.tabIdx < 0 || s.tabIdx >= len(s.tabs) {
		return nil
	}
	return &s.tabs[s.tabIdx]
}

func (s *Settings) HandleKey(k term.KeyEvent) tui.KeyResult {
	cur := s.currentTab()
	switch k.Code {
	case term.KeyEscape:
		if s.onCancel != nil {
			s.onCancel()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyTab:
		if len(s.tabs) > 1 {
			if k.Mod.Has(term.ModShift) {
				s.tabIdx = (s.tabIdx - 1 + len(s.tabs)) % len(s.tabs)
			} else {
				s.tabIdx = (s.tabIdx + 1) % len(s.tabs)
			}
			s.selected = 0
			s.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		if cur != nil && len(cur.Items) > 0 {
			s.selected = (s.selected - 1 + len(cur.Items)) % len(cur.Items)
			s.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		if cur != nil && len(cur.Items) > 0 {
			s.selected = (s.selected + 1) % len(cur.Items)
			s.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyLeft:
		s.trigger(-1)
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRight, term.KeyEnter:
		s.trigger(1)
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if k.Rune == ' ' {
			s.trigger(1)
			return tui.KeyResult{Handled: true, Render: true}
		}
	}
	return tui.KeyResult{Handled: true}
}

func (s *Settings) trigger(step int) {
	cur := s.currentTab()
	if cur == nil || s.selected < 0 || s.selected >= len(cur.Items) {
		return
	}
	if s.onToggle != nil {
		s.onToggle(cur.Items[s.selected].ID, step)
	}
}

func (s *Settings) HandleMouse(e term.MouseEvent) tui.MouseResult {
	cur := s.currentTab()
	if e.Type == term.MouseWheel && cur != nil && len(cur.Items) > 0 {
		if e.WheelDelta < 0 {
			s.selected = max(0, s.selected-1)
		} else {
			s.selected = min(len(cur.Items)-1, s.selected+1)
		}
		s.Invalidate()
		return tui.MouseResult{Handled: true, Render: true}
	}
	return tui.MouseResult{Handled: true}
}

func (s *Settings) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-4)

		tabNames := make([]string, len(s.tabs))
		for i, t := range s.tabs {
			tabNames[i] = t.Title
		}

		var body []string
		var footer []string
		if cur := s.currentTab(); cur != nil {
			labelW := 24
			for _, it := range cur.Items {
				if lw := ansi.Width(it.Label); lw > labelW {
					labelW = lw
				}
			}
			labelW = min(labelW, max(16, innerW-20))

			for i, it := range cur.Items {
				isSel := i == s.selected
				padded := ansi.PadRight(ansi.Truncate(it.Label, labelW, "…"), labelW)
				var row string
				if isSel {
					val := th.Fg(th.Focus, "‹ ") + th.Style().Fg(th.TextBright).Bold().Render(it.Value) + th.Fg(th.Focus, " ›")
					row = th.Style().Fg(th.Focus).Bold().Render("▸ ") + th.Style().Fg(th.TextBright).Bold().Render(padded) + "  " + val
				} else {
					row = "  " + th.Fg(th.Text, padded) + "    " + th.Fg(th.Muted, it.Value)
				}
				body = append(body, ansi.Truncate(row, innerW, "…"))
			}
			if s.selected >= 0 && s.selected < len(cur.Items) && cur.Items[s.selected].Description != "" {
				for _, dl := range ansi.Wrap(th.Fg(th.Muted, cur.Items[s.selected].Description), max(1, innerW-2)) {
					footer = append(footer, "  "+dl)
				}
			}
		}

		hints := "↑/↓ navigate · ←/→ or Enter change · Esc close"
		if len(s.tabs) > 1 {
			hints = "↑/↓ navigate · ←/→ or Enter change · Tab switch tab · Esc close"
		}

		maxItems := 0
		for _, t := range s.tabs {
			if len(t.Items) > maxItems {
				maxItems = len(t.Items)
			}
		}

		return RenderPanelCard(ctx, cols, PanelChrome{
			Glyph:         s.glyph,
			Title:         s.title,
			Tagline:       s.tagline,
			Tabs:          tabNames,
			ActiveTab:     s.tabIdx,
			Focused:       s.focused,
			Body:          body,
			MinBodyHeight: max(3, maxItems+1),
			Footer:        footer,
			Hints:         hints,
		}).Rows
	})
}
