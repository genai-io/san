package chat

import (
	"math"

	"github.com/genai-io/tui-go/ansi"
)

func cellSizeFromWinsize(cols, rows, xpixel, ypixel int) (ansi.CellSize, bool) {
	if cols <= 0 || rows <= 0 || xpixel <= 0 || ypixel <= 0 {
		return ansi.CellSize{}, false
	}
	cellW := float64(xpixel) / float64(cols)
	cellH := float64(ypixel) / float64(rows)
	if cellW <= 0 || cellH <= 0 {
		return ansi.CellSize{}, false
	}
	ratio := cellH / cellW
	if ratio < 1.2 || ratio > 3.5 {
		return ansi.CellSize{}, false
	}
	const baseW = 16
	return ansi.CellSize{
		Width:  baseW,
		Height: max(1, int(math.Round(baseW*ratio))),
	}, true
}
