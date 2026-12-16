package history

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/confdir"
)

const maxHistoryEntries = 500

func encodeHistoryPath(cwd, goos string) string {
	path := strings.TrimRight(cwd, "/")
	if goos == "windows" {
		path = strings.TrimRight(path, `\/`)
		path = strings.ReplaceAll(path, ":", "-")
		path = strings.ReplaceAll(path, `\`, "-")
	}
	return strings.ReplaceAll(path, "/", "-")
}

func historyFilePath(cwd string) string {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(confdir.Dir(cwd), "history")
	}
	return filepath.Join(confdir.Dir(homeDir), "projects", encodeHistoryPath(cwd, runtime.GOOS), "history")
}

func normalizeNewlines(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
}

func escapeEntry(entry string) string {
	entry = normalizeNewlines(entry)
	entry = strings.ReplaceAll(entry, "\\", "\\\\")
	return strings.ReplaceAll(entry, "\n", "\\n")
}

func unescapeEntry(line string) string {
	line = strings.ReplaceAll(line, "\\\\", "\x00")
	line = strings.ReplaceAll(line, "\\n", "\n")
	return strings.ReplaceAll(line, "\x00", "\\")
}

func truncate(entries []string) []string {
	if len(entries) > maxHistoryEntries {
		return entries[len(entries)-maxHistoryEntries:]
	}
	return entries
}

func loadFromPath(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var entries []string
	r := bufio.NewReaderSize(f, 256*1024)
	var oversized bool
	for {
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			oversized = true
			continue
		}
		if err != nil && err != io.EOF {
			return nil, err
		}
		if !oversized {
			text := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
			if text != "" {
				entries = append(entries, unescapeEntry(text))
			}
		}
		if err == io.EOF {
			break
		}
		oversized = false
	}
	return truncate(entries), nil
}

func writeToPath(path string, entries []string) error {
	var b strings.Builder
	for _, entry := range truncate(entries) {
		b.WriteString(escapeEntry(entry))
		b.WriteByte('\n')
	}
	return atomicfile.Write(path, []byte(b.String()), 0o644)
}

// Load reads persisted input history for cwd, returning nil when none exists or
// the file cannot be read.
func Load(cwd string) []string {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	entries, err := loadFromPath(historyFilePath(cwd))
	if err != nil {
		return nil
	}
	return entries
}

// Save atomically replaces the persisted input history for cwd.
func Save(cwd string, entries []string) {
	if strings.TrimSpace(cwd) == "" {
		return
	}
	path := historyFilePath(cwd)
	// Best-effort: losing shell history is not worth surfacing to the user.
	_ = atomicfile.WithWriteLock(path, func() error {
		return writeToPath(path, entries)
	})
}

// Append adds one submitted entry to cwd's persisted history under a
// cross-process write lock so concurrent sessions in the same workspace do not
// clobber each other's entries. Consecutive identical entries are collapsed.
func Append(cwd, entry string) {
	if strings.TrimSpace(cwd) == "" {
		return
	}
	entry = strings.TrimSpace(normalizeNewlines(entry))
	if entry == "" {
		return
	}
	path := historyFilePath(cwd)
	// Best-effort: never abort user work on I/O errors, and never overwrite an
	// unreadable existing history file with a single entry.
	_ = atomicfile.WithWriteLock(path, func() error {
		entries, err := loadFromPath(path)
		if err != nil {
			return err
		}
		if len(entries) > 0 && entries[len(entries)-1] == entry {
			return nil
		}
		entries = append(entries, entry)
		return writeToPath(path, entries)
	})
}
