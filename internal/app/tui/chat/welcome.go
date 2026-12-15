package chat

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// San's three-step half-block emblem from the Dao De Jing (1 -> 2 -> 3),
// aligned on San's 2-column content rail so the solid emblem breathes off
// the left edge and lines up flush with prompt/body text below:
//
//	▀▀▀▀▀▀▀▀
//	▀▀▀  ▀▀▀   ~/Workspace/...
//	▀▀ ▀▀ ▀▀
var sanLogoPatterns = [3]string{
	"▀▀▀▀▀▀▀▀",
	"▀▀▀  ▀▀▀",
	"▀▀ ▀▀ ▀▀",
}

const (
	welcomeLeftInset     = 2
	welcomeLogoWidth     = 8
	welcomeLogoGap       = 3
	welcomeMinBlockWidth = 28
)

// Welcome renders San's startup splash: the three-row half-block emblem beside
// the workspace path (no redundant version or model row, matching upstream/main).
type Welcome struct {
	tui.Cache
	cwd string
}

func NewWelcome(cwd string) *Welcome {
	return &Welcome{cwd: cwd}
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
			inset := 0
			if cols >= 16 {
				inset = welcomeLeftInset
			}
			margin := strings.Repeat(" ", inset)
			mark := th.Style().Fg(colors[0]).Bold().Render("S") +
				th.Style().Fg(colors[1]).Bold().Render("a") +
				th.Style().Fg(colors[2]).Bold().Render("n")
			line := margin + mark
			if w.cwd != "" {
				budget := max(1, cols-1-inset-ansi.Width("San")-ansi.Width("  ·  "))
				if cwd := foldWelcomePath(w.cwd, budget); cwd != "" {
					line += th.Fg(th.Muted, "  ·  "+cwd)
				}
			}
			return []string{"", ansi.Truncate(line, max(1, cols-1), "…"), ""}
		}

		margin := strings.Repeat(" ", welcomeLeftInset)
		budget := max(1, cols-1-welcomeLeftInset-welcomeLogoWidth-welcomeLogoGap)
		cwd := foldWelcomePath(w.cwd, budget)
		if cwd != "" {
			cwd = th.Fg(th.Muted, cwd)
		}
		gap := strings.Repeat(" ", welcomeLogoGap)

		out := make([]string, 0, len(sanLogoPatterns)+2)
		out = append(out, "")
		for i, pat := range sanLogoPatterns {
			row := margin + th.Fg(colors[i], pat)
			if i == 1 && cwd != "" {
				row += gap + cwd
			}
			out = append(out, row)
		}
		out = append(out, "")
		return out
	})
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
		// Match original San (view.go): one column short of the terminal edge,
		// aligning flush with the cols-1 status bar and git bar below it.
		return []string{th.Fg(clr, strings.Repeat("─", max(1, cols-1)))}
	})
}
