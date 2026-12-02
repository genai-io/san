package widgets

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// Panel is a sizing helper for the expansive full-screen selector layout
// shared by the model, skills, and agents overlays.
//
// All dimensions derive from the terminal size; callers feed in (width, height)
// from the TUI window-size message.
type Panel struct {
	Width  int // terminal width
	Height int // terminal height
}

func (p Panel) ContentWidth() int {
	return max(60, p.Width-6)
}

func (p Panel) BoxHeight() int {
	return max(18, p.Height-4)
}

// BodyHeight is BoxHeight minus space for tabs, search box, separators, and hints.
func (p Panel) BodyHeight() int {
	return max(6, p.BoxHeight()-10)
}

// SeparatorLine returns a horizontal rule that spans the full inner width
// of the panel (content width minus the box's horizontal Padding(_, 2)).
func (p Panel) SeparatorLine() string {
	style := lipgloss.NewStyle().Foreground(CurrentTheme.TextDim)
	return style.Render(strings.Repeat("─", max(1, p.ContentWidth()-4)))
}

// PadViewport pads the body content with blank lines so the panel keeps a
// stable height regardless of how many list items render.
func (p Panel) PadViewport(content string) string {
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	visible := p.BodyHeight()
	if visible <= 0 {
		return ""
	}
	for len(lines) < visible {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n") + "\n"
}

// Wrap renders the assembled content inside a fixed-size box and centers it
// near the top of the terminal — matching the /models overlay placement.
func (p Panel) Wrap(content string) string {
	box := lipgloss.NewStyle().
		Width(p.ContentWidth()).
		Height(p.BoxHeight()).
		Padding(1, 2).
		Render(content)
	return lipgloss.Place(p.Width, p.Height-2, lipgloss.Center, lipgloss.Top, box)
}

// PanelTab is one entry in the panel's tab header.
type PanelTab struct {
	Name    string
	Count   int  // appended after the name when > 0; count-less tabs show just the name
	Show    bool // when false the tab is hidden
	Disable bool // dim/grey the tab and skip it in navigation
}

// RenderPanelTabs renders a row of tab pills with the given active index.
// Disabled tabs are dimmed; hidden tabs are skipped.
func RenderPanelTabs(tabs []PanelTab, active int) string {
	activeStyle := lipgloss.NewStyle().
		Foreground(TabActiveFg).
		Background(TabActiveBg).
		Bold(true).
		Padding(0, 2)
	inactiveStyle := lipgloss.NewStyle().
		Foreground(CurrentTheme.TextDim).
		Padding(0, 2)
	disabledStyle := lipgloss.NewStyle().
		Foreground(CurrentTheme.TextDim).
		Faint(true).
		Padding(0, 2)

	var parts []string
	for i, t := range tabs {
		if !t.Show {
			continue
		}
		label := t.Name
		if t.Count > 0 {
			label = fmt.Sprintf("%s %d", t.Name, t.Count)
		}
		switch {
		case t.Disable:
			parts = append(parts, disabledStyle.Render(label))
		case i == active:
			parts = append(parts, activeStyle.Render(label))
		default:
			parts = append(parts, inactiveStyle.Render(label))
		}
	}
	return strings.Join(parts, "  ")
}

// SearchBoxOpts configures RenderSearchBox.
type SearchBoxOpts struct {
	Query       string // current search text
	Placeholder string // shown when Query is empty
	Filtered    int    // number of items after filter (shown only when Query != "")
	Total       int    // total items
	Width       int    // target inner width of the search box
}

// RenderSearchBox renders the magnifier-prefixed search input with optional
// "(filtered/total)" count, matching the /models overlay style.
func RenderSearchBox(opts SearchBoxOpts) string {
	// Fill the panel's inner content area; the panel adds Padding(_, 2) so
	// callers pass ContentWidth() and we subtract that 4 here.
	innerWidth := max(20, opts.Width-4)

	var text string
	switch {
	case opts.Query == "":
		text = " " + opts.Placeholder
	case opts.Total > 0:
		text = fmt.Sprintf(" %s▏ (%d/%d)", opts.Query, opts.Filtered, opts.Total)
	default:
		text = " " + opts.Query + "▏"
	}

	textFg := CurrentTheme.TextDim
	if opts.Query != "" {
		textFg = CurrentTheme.Text
	}
	return lipgloss.NewStyle().
		Foreground(textFg).
		Background(SearchBg).
		Padding(0, 1).
		Width(innerWidth).
		Render(text)
}

// MoreAbove returns the "↑ more above" pagination hint.
func MoreAbove() string {
	return DimStyle().PaddingLeft(2).Render("↑ more above")
}

// MoreBelow returns the "↓ more below" pagination hint.
func MoreBelow() string {
	return DimStyle().PaddingLeft(2).Render("↓ more below")
}

// HintLine renders a dim footer of "key action" hints joined by " · ". Each
// hint's key is spelled one way everywhere (Esc, Enter, Tab, Space, Ctrl+N,
// ↑/↓, PgUp/PgDn), whatever the caller wrote. A part may already hold several
// hints joined by " · " or lines split by "\n"; pre-styled parts pass through.
func HintLine(parts ...string) string {
	joined := strings.Join(parts, " · ")
	if strings.Contains(joined, "\x1b") {
		return DimStyle().Render(joined)
	}
	lines := strings.Split(joined, "\n")
	for i, line := range lines {
		segs := strings.Split(line, " · ")
		for j, seg := range segs {
			if key, action, _ := strings.Cut(seg, " "); isHintKey(key) {
				segs[j] = strings.TrimSuffix(normalizeHintKey(key)+" "+action, " ")
			}
		}
		lines[i] = strings.Join(segs, " · ")
	}
	return DimStyle().Render(strings.Join(lines, "\n"))
}

var hintKeyNames = map[string]string{
	"esc": "Esc", "enter": "Enter", "tab": "Tab", "space": "Space", "home": "Home", "end": "End",
	"pgup": "PgUp", "pgdn": "PgDn", "pgdown": "PgDn", "dn": "PgDn", "ctrl": "Ctrl", "shift": "Shift",
	"alt": "Alt", "backspace": "Backspace", "del": "Del", "↑↓": "↑/↓", "←→": "←/→",
}

// isHintKey reports whether a hint's first word names a key rather than
// starting a sentence such as "Type to filter".
func isHintKey(word string) bool {
	if word == "" {
		return false
	}
	if strings.ContainsAny(word, "↑↓←→^") || len([]rune(word)) == 1 {
		return true
	}
	for _, part := range strings.FieldsFunc(word, func(r rune) bool { return r == '/' || r == '+' }) {
		if _, ok := hintKeyNames[strings.ToLower(part)]; !ok && len([]rune(part)) != 1 {
			return false
		}
	}
	return true
}

func normalizeHintKey(key string) string {
	if name, ok := hintKeyNames[strings.ToLower(key)]; ok {
		return name
	}
	if strings.EqualFold(key, "pgup/dn") {
		return "PgUp/PgDn"
	}
	if rest, ok := strings.CutPrefix(key, "^"); ok && len(rest) == 1 {
		return "Ctrl+" + strings.ToUpper(rest)
	}
	var b strings.Builder
	afterPlus := false
	for i := 0; i < len(key); {
		j := strings.IndexAny(key[i:], "/+")
		if j < 0 {
			j = len(key) - i
		}
		word := key[i : i+j]
		if name, ok := hintKeyNames[strings.ToLower(word)]; ok {
			word = name
		} else if afterPlus && len([]rune(word)) == 1 {
			word = strings.ToUpper(word)
		}
		b.WriteString(word)
		i += j
		if i < len(key) {
			afterPlus = key[i] == '+'
			b.WriteByte(key[i])
			i++
		}
	}
	return b.String()
}

// BadgeStyle returns the style used for inline source/scope badges
// (e.g. "[Plugin: foo]" or "[Project]") shown next to list items.
func BadgeStyle() lipgloss.Style {
	return lipgloss.NewStyle().
		Foreground(CurrentTheme.TextDim).
		Faint(true)
}

// SelectorHint is HintLine set one blank row below a selector's list.
func SelectorHint(parts ...string) string {
	return lipgloss.NewStyle().MarginTop(1).Render(HintLine(parts...))
}

// HintKey renders one key name the way HintLine draws its keys, for panels
// that compose their own hint rows.
func HintKey(key string) string {
	return DimStyle().Render(normalizeHintKey(key))
}
