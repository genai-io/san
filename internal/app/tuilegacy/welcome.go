// Interactive-mode splash: a three-row half-block emblem ("one begets two, two
// begets three") beside the workspace path. Rendered to a string and shown in
// the live view from launch (see view.go's liveWelcome), then frozen into
// scrollback on the first commit (see model_scrollback.go). Bubbletea draws
// inline, so the committed splash stays in scrollback above the live view.
package tuilegacy

import (
	"os"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
)

type welcomeInfo struct {
	CWD   string
	Width int
}

// welcomeBanner returns the splash as a string for deferred emission into
// scrollback. Falls back to plain text when stdout is not a TTY or NO_COLOR
// is set. The leading newline matches a rendered message, so the banner spaces
// correctly when prepended to the first commit.
func welcomeBanner(info welcomeInfo) string {
	if !welcomeUseColor() {
		return plainWelcome(info)
	}
	return renderWelcome(info)
}

func welcomeUseColor() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return term.IsTerminal(int(os.Stdout.Fd()))
}

type welcomeLogoRow struct {
	pattern string
	color   widgets.AdaptiveColor
}

// sanLogoRows draws the three-step progression from the Dao De Jing (1 → 2 → 3)
// in symmetric 8-column upper-half-block tiers (8, 3+2+3, 2+1+2+1+2), flowing
// from begonia rose through wisteria into the TUI's Focus blue. Each bar sits
// within one terminal row so terminals with inter-row gaps never split a stroke.
var sanLogoRows = []welcomeLogoRow{
	{pattern: "▀▀▀▀▀▀▀▀", color: widgets.AdaptiveColor{Dark: "#F29CB8", Light: "#C94E78"}},
	{pattern: "▀▀▀  ▀▀▀", color: widgets.AdaptiveColor{Dark: "#BC9DF9", Light: "#7A4CE0"}},
	{pattern: "▀▀ ▀▀ ▀▀", color: widgets.CurrentTheme.Focus},
}

const (
	welcomeLeftInset      = 2
	welcomeLogoWidth      = 8
	welcomeLogoGap        = 3
	welcomeMinBlockWidth  = 28
	welcomeBrandPlainName = "San"
)

var brandMutedStyle = lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)

// brandMark renders the compact single-line wordmark in the logo's three hues,
// used on the cold-start loading line and ultra-narrow terminals.
func brandMark() string {
	return lipgloss.NewStyle().Foreground(sanLogoRows[0].color).Bold(true).Render("S") +
		lipgloss.NewStyle().Foreground(sanLogoRows[1].color).Bold(true).Render("a") +
		lipgloss.NewStyle().Foreground(sanLogoRows[2].color).Bold(true).Render("n")
}

func renderWelcome(info welcomeInfo) string {
	return formatWelcome(info, true)
}

func plainWelcome(info welcomeInfo) string {
	return formatWelcome(info, false)
}

func formatWelcome(info welcomeInfo, colored bool) string {
	if info.Width > 0 && info.Width < welcomeMinBlockWidth {
		return formatNarrowWelcome(info, colored)
	}

	budget := 0
	if info.Width > 0 {
		budget = max(1, info.Width-1-welcomeLeftInset-welcomeLogoWidth-welcomeLogoGap)
	}

	cwd := welcomePath(info.CWD, budget)
	if colored && cwd != "" {
		cwd = brandMutedStyle.Render(cwd)
	}
	margin := strings.Repeat(" ", welcomeLeftInset)
	gap := strings.Repeat(" ", welcomeLogoGap)

	lines := make([]string, len(sanLogoRows))
	for i, row := range sanLogoRows {
		logo := row.pattern
		if colored {
			logo = lipgloss.NewStyle().Foreground(row.color).Render(logo)
		}
		if i == 1 && cwd != "" {
			lines[i] = margin + logo + gap + cwd
		} else {
			lines[i] = margin + logo
		}
	}
	return "\n" + strings.Join(lines, "\n")
}

func formatNarrowWelcome(info welcomeInfo, colored bool) string {
	inset := 0
	if info.Width <= 0 || info.Width >= 16 {
		inset = welcomeLeftInset
	}
	margin := strings.Repeat(" ", inset)
	brand := welcomeBrandPlainName
	if colored {
		brand = brandMark()
	}
	sep := "  ·  "
	if colored {
		sep = brandMutedStyle.Render(sep)
	}
	parts := []string{brand}
	if info.CWD != "" {
		budget := 0
		if info.Width > 0 {
			budget = max(1, info.Width-1-inset-ansi.StringWidth(welcomeBrandPlainName)-ansi.StringWidth("  ·  "))
		}
		if cwd := welcomePath(info.CWD, budget); cwd != "" {
			if colored {
				cwd = brandMutedStyle.Render(cwd)
			}
			parts = append(parts, cwd)
		}
	}
	line := margin + strings.Join(parts, sep)
	if info.Width > 1 {
		line = ansi.Truncate(line, info.Width-1, "…")
	}
	return "\n" + line
}

// welcomePath formats the working directory for the splash — folding $HOME to
// "~" and, when constrained by maxWidth, trimming leading path segments so the
// leaf directory stays readable.
func welcomePath(p string, maxWidth int) string {
	if p == "" {
		return ""
	}
	display := foldHomePath(p)
	if maxWidth <= 0 || ansi.StringWidth(display) <= maxWidth {
		return display
	}
	sep := string(filepath.Separator)
	parts := strings.Split(display, sep)
	for i := 1; i < len(parts); i++ {
		if parts[i] == "" {
			continue
		}
		candidate := "…" + sep + strings.Join(parts[i:], sep)
		if ansi.StringWidth(candidate) <= maxWidth {
			return candidate
		}
	}
	base := filepath.Base(p)
	if base != "" && base != "." && base != sep {
		return widgets.TruncateText(base, maxWidth)
	}
	return widgets.TruncateText(display, maxWidth)
}

func foldHomePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	home = filepath.Clean(home)
	clean := filepath.Clean(p)
	if clean == home {
		return "~"
	}
	prefix := home + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return "~" + string(filepath.Separator) + strings.TrimPrefix(clean, prefix)
	}
	return p
}
