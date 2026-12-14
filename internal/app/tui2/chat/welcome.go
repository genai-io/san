package chat

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// Welcome renders the startup banner at the top of a fresh session.
// Because it stays mounted as a component, selecting a model updates it live.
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
		brand := th.Style().Fg(th.Focus).Bold().Render("✦ san")
		if w.version != "" {
			brand += th.Fg(th.Dim, " v"+w.version)
		}
		model := w.model
		if model == "" {
			model = "no model selected (/model)"
		}
		meta := th.Fg(th.Muted, fmt.Sprintf("%s  ·  %s", model, shortenHome(w.cwd)))
		hints := th.Fg(th.Dim, "/help commands · Ctrl+P palette · Ctrl+F search · Ctrl+O expand tools · Ctrl+T mode")
		inner := max(1, cols-2)
		return []string{
			"",
			"  " + ansi.Truncate(brand, inner, "…"),
			"  " + ansi.Truncate(meta, inner, "…"),
			"  " + ansi.Truncate(hints, inner, "…"),
			"",
		}
	})
}

func shortenHome(path string) string {
	if path == "" {
		return "."
	}
	if idx := strings.Index(path, "/Users/"); idx == 0 {
		parts := strings.SplitN(path[1:], "/", 3)
		if len(parts) == 3 {
			return "~/" + parts[2]
		}
		if len(parts) == 2 {
			return "~"
		}
	}
	return path
}
