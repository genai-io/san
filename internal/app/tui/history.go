package tui

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/session"
)

const maxHistoryEntries = 500

func historyFilePath(cwd string) string {
	dir := session.ProjectDir(cwd)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "history")
}

func normalizeHistoryNewlines(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
}

func escapeHistoryEntry(entry string) string {
	entry = normalizeHistoryNewlines(entry)
	entry = strings.ReplaceAll(entry, "\\", "\\\\")
	return strings.ReplaceAll(entry, "\n", "\\n")
}

func unescapeHistoryEntry(line string) string {
	line = strings.ReplaceAll(line, "\\\\", "\x00")
	line = strings.ReplaceAll(line, "\\n", "\n")
	return strings.ReplaceAll(line, "\x00", "\\")
}

func truncateHistory(entries []string) []string {
	if len(entries) > maxHistoryEntries {
		return entries[len(entries)-maxHistoryEntries:]
	}
	return entries
}

func loadHistoryFromPath(path string) ([]string, error) {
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
				entries = append(entries, unescapeHistoryEntry(text))
			}
		}
		if err == io.EOF {
			break
		}
		oversized = false
	}
	return truncateHistory(entries), nil
}

func writeHistoryToPath(path string, entries []string) error {
	var b strings.Builder
	for _, entry := range truncateHistory(entries) {
		b.WriteString(escapeHistoryEntry(entry))
		b.WriteByte('\n')
	}
	return atomicfile.Write(path, []byte(b.String()), 0o644)
}

// loadInputHistory reads persisted input history for cwd, returning nil when
// none exists or the file cannot be read.
func loadInputHistory(cwd string) []string {
	path := historyFilePath(cwd)
	if path == "" {
		return nil
	}
	entries, err := loadHistoryFromPath(path)
	if err != nil {
		return nil
	}
	return entries
}

// saveInputHistory atomically replaces the persisted input history for cwd.
func saveInputHistory(cwd string, entries []string) {
	path := historyFilePath(cwd)
	if path == "" {
		return
	}
	_ = atomicfile.WithWriteLock(path, func() error {
		return writeHistoryToPath(path, entries)
	})
}

// appendInputHistory adds one submitted entry to cwd's persisted history under
// a cross-process write lock, collapsing consecutive identical entries.
func appendInputHistory(cwd, entry string) {
	path := historyFilePath(cwd)
	if path == "" {
		return
	}
	entry = strings.TrimSpace(normalizeHistoryNewlines(entry))
	if entry == "" {
		return
	}
	_ = atomicfile.WithWriteLock(path, func() error {
		entries, err := loadHistoryFromPath(path)
		if err != nil {
			return err
		}
		if len(entries) > 0 && entries[len(entries)-1] == entry {
			return nil
		}
		entries = append(entries, entry)
		return writeHistoryToPath(path, entries)
	})
}
