//go:build unix

package chat

import (
	"os"

	"github.com/genai-io/tui-go/ansi"
	"golang.org/x/sys/unix"
)

func DetectTerminalCellSize() ansi.CellSize {
	for _, f := range []*os.File{os.Stdout, os.Stdin} {
		if f == nil {
			continue
		}
		if ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ); err == nil {
			if sz, ok := cellSizeFromWinsize(int(ws.Col), int(ws.Row), int(ws.Xpixel), int(ws.Ypixel)); ok {
				return sz
			}
		}
	}
	return ansi.DefaultCellSize
}
