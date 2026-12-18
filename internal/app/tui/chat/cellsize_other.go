//go:build !unix

package chat

import "github.com/genai-io/tui-go/ansi"

// DetectTerminalCellSize returns a cell size normalized to a fixed width to
// preserve the terminal's cell aspect ratio (not raw pixel dimensions).
func DetectTerminalCellSize() ansi.CellSize {
	return ansi.DefaultCellSize
}
