package chat

import (
	_ "embed"
	"os"
	"path/filepath"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
	"github.com/genai-io/tui-go/widget"
)

//go:embed logo_dark.png
var sanLogoDarkPNG []byte

//go:embed logo_light.png
var sanLogoLightPNG []byte

const (
	welcomeLeftInset     = 2
	welcomeLogoWidth     = 8
	welcomeLogoGap       = 3
	welcomeImageMaxCols  = 10
	welcomeImageMaxRows  = 3
	welcomeMinBlockWidth = 28
)

type Welcome struct {
	tui.Node
	cwd       string
	cellSize  ansi.CellSize
	darkImg   *widget.Image
	lightImg  *widget.Image
	lastProto ansi.ImageProtocol
}

func NewWelcome(cwd string) *Welcome {
	return &Welcome{cwd: cwd, cellSize: ansi.DefaultCellSize}
}

func (w *Welcome) SetCellSize(sz ansi.CellSize) {
	if sz.Width <= 0 || sz.Height <= 0 {
		sz = ansi.DefaultCellSize
	}
	if w.cellSize == sz {
		return
	}
	w.cellSize = sz
	w.darkImg = nil
	w.lightImg = nil
	w.Changed()
}

func (w *Welcome) effectiveCellSize() ansi.CellSize {
	if w.cellSize.Width <= 0 || w.cellSize.Height <= 0 {
		return ansi.DefaultCellSize
	}
	return w.cellSize
}

func (w *Welcome) SetCWD(cwd string) {
	if w.cwd == cwd {
		return
	}
	w.cwd = cwd
	w.Changed()
}

func (w *Welcome) Invalidate() {
	if w.darkImg != nil {
		w.darkImg.Invalidate()
	}
	if w.lightImg != nil {
		w.lightImg.Invalidate()
	}
	w.Node.Invalidate()
}

func (w *Welcome) logoImage(light bool) *widget.Image {
	opts := widget.ImageOptions{
		Filename:  "san.png",
		MIMEType:  "image/png",
		Indent:    strings.Repeat(" ", welcomeLeftInset),
		MaxWidth:  welcomeImageMaxCols,
		MaxHeight: welcomeImageMaxRows,
		CellSize:  w.effectiveCellSize(),
	}
	if light {
		if w.lightImg == nil && len(sanLogoLightPNG) > 0 {
			w.lightImg = widget.NewImage(sanLogoLightPNG, opts)
		}
		return w.lightImg
	}
	if w.darkImg == nil && len(sanLogoDarkPNG) > 0 {
		w.darkImg = widget.NewImage(sanLogoDarkPNG, opts)
	}
	return w.darkImg
}

func (w *Welcome) Render(ctx tui.RenderContext, width int) []string {
	if ctx.ImageProtocol != w.lastProto {
		w.lastProto = ctx.ImageProtocol
		w.Invalidate()
	}
	return w.Cache(ctx, width, func(cols int) []string {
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

		if cols >= welcomeMinBlockWidth && ctx.ImageProtocol != ansi.ImageProtocolNone {
			if rows := w.renderImageSplash(ctx, cols, th); len(rows) > 0 {
				return rows
			}
		}

		margin := strings.Repeat(" ", welcomeLeftInset)
		budget := max(1, cols-1-welcomeLeftInset-welcomeLogoWidth-welcomeLogoGap)
		cwd := foldWelcomePath(w.cwd, budget)
		if cwd != "" {
			cwd = th.Fg(th.Muted, cwd)
		}

		bar := strings.Repeat("▀", welcomeLogoWidth)
		out := make([]string, 0, len(colors)+2)
		out = append(out, "")
		for i, color := range colors {
			row := margin + th.Fg(color, bar)
			if i == 1 && cwd != "" {
				row += strings.Repeat(" ", welcomeLogoGap) + cwd
			}
			out = append(out, row)
		}
		out = append(out, "")
		return out
	})
}

func (w *Welcome) renderImageSplash(ctx tui.RenderContext, cols int, th *theme.Theme) []string {
	img := w.logoImage(isLight(th))
	if img == nil {
		return nil
	}
	dims, ok := img.Dimensions()
	if !ok {
		return nil
	}
	availW := max(1, cols-welcomeLeftInset)
	imgCols, imgRows := ansi.FitImageCells(dims, min(availW, welcomeImageMaxCols), welcomeImageMaxRows, w.effectiveCellSize())
	if imgCols <= 0 || imgRows <= 0 {
		return nil
	}
	rendered := img.Render(ctx, cols)
	if len(rendered) != imgRows {
		return nil
	}
	out := make([]string, 0, len(rendered)+3)
	out = append(out, "")
	out = append(out, rendered...)

	mid := len(rendered) / 2
	switch {
	case ctx.ImageProtocol == ansi.ImageProtocolKittyPlaceholder:
		budget := max(1, cols-1-welcomeLeftInset-imgCols-welcomeLogoGap)
		if cwd := foldWelcomePath(w.cwd, budget); cwd != "" {
			out[1+mid] += strings.Repeat(" ", welcomeLogoGap) + th.Fg(th.Muted, cwd)
		}
	case rendered[mid] == "":
		prefixW := welcomeLeftInset + imgCols + welcomeLogoGap
		budget := max(1, cols-1-prefixW)
		if cwd := foldWelcomePath(w.cwd, budget); cwd != "" {
			out[1+mid] = strings.Repeat(" ", prefixW) + th.Fg(th.Muted, cwd)
		}
	default:
		budget := max(1, cols-1-welcomeLeftInset)
		if cwd := foldWelcomePath(w.cwd, budget); cwd != "" {
			out = append(out, strings.Repeat(" ", welcomeLeftInset)+th.Fg(th.Muted, cwd))
		}
	}
	out = append(out, "")
	return out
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

type Separator struct {
	tui.Node
}

func NewSeparator() *Separator { return &Separator{} }

func (s *Separator) Render(ctx tui.RenderContext, width int) []string {
	return s.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		clr := separatorColor(th)
		return []string{th.Fg(clr, strings.Repeat("─", max(1, cols-1)))}
	})
}
