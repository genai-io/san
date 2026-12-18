//go:build !unix

package chat

import "github.com/genai-io/tui-go/ansi"

func DetectTerminalCellSize() ansi.CellSize {
	return ansi.DefaultCellSize
}
