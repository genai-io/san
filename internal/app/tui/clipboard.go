package tui

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"runtime"
	"time"
	"unicode/utf16"
)

const clipboardWriteTimeout = 2 * time.Second

// writeSystemClipboard copies text to the native OS clipboard on a best-effort
// basis alongside OSC 52 so terminals that ignore OSC 52 (notably Windows
// ConHost, default Git Bash, and restricted SSH/tmux sessions) still copy cleanly.
func writeSystemClipboard(text string) {
	if text == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), clipboardWriteTimeout)
	defer cancel()

	var cmd *exec.Cmd
	var payload []byte
	switch runtime.GOOS {
	case "windows":
		// clip.exe natively detects a UTF-16LE BOM and writes CF_UNICODETEXT
		// without PowerShell startup latency, preserving CJK and emoji losslessly.
		cmd = exec.CommandContext(ctx, "clip.exe")
		payload = encodeUTF16LEWithBOM(text)
	case "darwin":
		cmd = exec.CommandContext(ctx, "pbcopy")
		payload = []byte(text)
	default:
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			if path, err := exec.LookPath("wl-copy"); err == nil {
				cmd = exec.CommandContext(ctx, path)
				payload = []byte(text)
			}
		}
		if cmd == nil {
			if path, err := exec.LookPath("xclip"); err == nil {
				cmd = exec.CommandContext(ctx, path, "-selection", "clipboard")
				payload = []byte(text)
			} else if path, err := exec.LookPath("xsel"); err == nil {
				cmd = exec.CommandContext(ctx, path, "--clipboard", "--input")
				payload = []byte(text)
			}
		}
	}
	if cmd == nil {
		return
	}
	cmd.Stdin = bytes.NewReader(payload)
	_ = cmd.Run()
}

// encodeUTF16LEWithBOM encodes UTF-8 text as UTF-16LE prefixed with a BOM
// (0xFF 0xFE) for Windows clip.exe.
func encodeUTF16LEWithBOM(s string) []byte {
	units := utf16.Encode([]rune(s))
	buf := make([]byte, 2+len(units)*2)
	buf[0] = 0xFF
	buf[1] = 0xFE
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[2+i*2:], u)
	}
	return buf
}
