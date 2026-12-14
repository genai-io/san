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
// with keyboard navigation, mouse click on tabs & rows, and calm card chrome.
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

	// Layout hit geometry cached on render for accurate mouse clicking.
	tabSpans   []tabSpan
	tabRowY    int
	firstItemY int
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
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		// Click on a tab pill switches tabs immediately.
		if len(s.tabs) > 1 && e.Y == s.tabRowY {
			for i, sp := range s.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					if s.tabIdx != i {
						s.tabIdx = i
						s.selected = 0
						s.Invalidate()
					}
					return tui.MouseResult{Handled: true, Render: true}
				}
			}
		}
		// Click on an item selects it; clicking the already-selected item toggles/steps it.
		if cur != nil && e.Y >= s.firstItemY {
			idx := e.Y - s.firstItemY
			if idx >= 0 && idx < len(cur.Items) {
				if s.selected == idx {
					s.trigger(1)
				} else {
					s.selected = idx
					s.Invalidate()
				}
				return tui.MouseResult{Handled: true, Render: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (s *Settings) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)

		tabNames := make([]string, len(s.tabs))
		for i, t := range s.tabs {
			tabNames[i] = t.Title
		}
		if len(tabNames) > 1 {
			_, s.tabSpans = layoutTabStrip(th, tabNames, s.tabIdx, innerW)
			s.tabRowY = 3    // top border (0) + header (1) + blank (2) + tab row (3)
			s.firstItemY = 5 // + rule (4) -> first body row (5)
		} else {
			s.tabSpans = nil
			s.tabRowY = -1
			s.firstItemY = 3 // top border (0) + header (1) + rule (2) -> first body row (3)
		}

		var body []string
		var footer []string
		if cur := s.currentTab(); cur != nil {
			labelW := 22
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

		return RenderCard(ctx, cols, CardFrame{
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
