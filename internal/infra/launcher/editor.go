package launcher

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// EditorCommand returns a command that opens filePath in the user's preferred
// editor: $EDITOR, then $VISUAL, skipping editors that are not installed, and
// finally falling back to the platform's usual terminal editors. Values may be
// a path containing spaces (e.g. C:\Program Files\...) or carry arguments
// (e.g. "code -w").
func EditorCommand(filePath string) *exec.Cmd {
	for _, env := range []string{"EDITOR", "VISUAL"} {
		value := strings.TrimSpace(os.Getenv(env))
		if value == "" {
			continue
		}
		if _, err := exec.LookPath(value); err == nil {
			return exec.Command(value, filePath)
		}
		if args := strings.Fields(value); len(args) > 1 {
			if _, err := exec.LookPath(args[0]); err == nil {
				return exec.Command(args[0], append(args[1:], filePath)...)
			}
		}
	}
	fallbacks := []string{"vim", "nano", "vi"}
	if runtime.GOOS == "windows" {
		fallbacks = []string{"notepad"}
	}
	for _, e := range fallbacks {
		if _, err := exec.LookPath(e); err == nil {
			return exec.Command(e, filePath)
		}
	}
	return exec.Command(fallbacks[len(fallbacks)-1], filePath)
}
