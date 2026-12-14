package chat

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// San's three-step half-block emblem from the Dao De Jing (1 -> 2 -> 3),
// matching internal/app/tui/welcome.go identically.
var sanLogoPatterns = [3]string{
	"▀▀▀▀▀▀▀▀",
	"▀▀▀  ▀▀▀",
	"▀▀ ▀▀ ▀▀",
}

const (
	welcomeLogoWidth     = 8
	welcomeLogoGap       = 3
	welcomeMinBlockWidth = 28
)

// Welcome renders San's canonical startup splash: the three-row half-block
// emblem beside the brand name, version, active model, and workspace path.
type Welcome struct {
	tui.Cache
	version string
	model   string
	cwd     string
}

func NewWelcome(version, model, cwd string) *Welcome {
	return &Welcome{version: version, model: model, cwd: cwd}
}

func (w *Welcome) SetModel(model string) {
	if w.model == model {
		return
	}
	w.model = model
	w.Invalidate()
}

func (w *Welcome) SetCWD(cwd string) {
	if w.cwd == cwd {
		return
	}
	w.cwd = cwd
	w.Invalidate()
}

func (w *Welcome) Render(ctx tui.RenderContext, width int) tui.Lines {
	return w.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		colors := logoColors(th)

		if cols > 0 && cols < welcomeMinBlockWidth {
			mark := th.Style().Fg(colors[0]).Bold().Render("S") +
				th.Style().Fg(colors[1]).Bold().Render("a") +
				th.Style().Fg(colors[2]).Bold().Render("n")
			line := mark
			if w.model != "" {
				line += th.Fg(th.Muted, "  ·  "+w.model)
			}
			return []string{"", ansi.Truncate(line, max(1, cols-1), "…"), ""}
		}

		budget := max(1, cols-1-welcomeLogoWidth-welcomeLogoGap)
		ver := formatWelcomeVersion(w.version)
		title := th.Style().Fg(th.TextBright).Bold().Render("San")
		if ver != "" && ansi.Width("San  "+ver) <= budget {
			title += th.Fg(th.Muted, "  "+ver)
		}

		meta := []string{title}
		if w.model != "" {
			meta = append(meta, th.Fg(th.Text, ansi.Truncate(w.model, budget, "…")))
		}
		if cwd := foldWelcomePath(w.cwd, budget); cwd != "" {
			meta = append(meta, th.Fg(th.Muted, cwd))
		}

		gap := strings.Repeat(" ", welcomeLogoGap)
		out := make([]string, 0, len(sanLogoPatterns)+2)
		out = append(out, "")
		for i, pat := range sanLogoPatterns {
			row := th.Fg(colors[i], pat)
			if i < len(meta) && meta[i] != "" {
				row += gap + meta[i]
			}
			out = append(out, row)
		}
		out = append(out, "")
		return out
	})
}

func formatWelcomeVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if v[0] >= '0' && v[0] <= '9' {
		return "v" + v
	}
	return v
}

func foldWelcomePath(p string, maxWidth int) string {
	if p == "" {
		return ""
	}
	display := foldHomeDir(p)
	if maxWidth <= 0 || ansi.Width(display) <= maxWidth {
		return display
	}
	sep := string(filepath.Separator)
	parts := strings.Split(display, sep)
	for i := 1; i < len(parts); i++ {
		if parts[i] == "" {
			continue
		}
		candidate := "…" + sep + strings.Join(parts[i:], sep)
		if ansi.Width(candidate) <= maxWidth {
			return candidate
		}
	}
	return ansi.Truncate(filepath.Base(p), maxWidth, "…")
}

func foldHomeDir(p string) string {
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

// Separator renders San's neutral horizontal rule framing the composer
// (matching chat.SeparatorStyle: #71717A dark / #A1A1AA light).
type Separator struct {
	tui.Cache
}

func NewSeparator() *Separator { return &Separator{} }

func (s *Separator) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		clr := separatorColor(th)
		return []string{th.Fg(clr, strings.Repeat("─", max(1, cols)))}
	})
}
