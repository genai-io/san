package filecache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoredLineCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recent.txt")
	if err := os.WriteFile(path, []byte("kept\n"+strings.Repeat("x", 21_000)), 0600); err != nil {
		t.Fatal(err)
	}
	cache := New()
	cache.Touch(path)
	files, tokens := cache.RestoreRecent()
	if len(files) != 1 || files[0].Content != "kept" || tokens != 1 {
		t.Fatal("expected only the short line to be restored")
	}
	if got := FormatRestoredFiles(files); !strings.Contains(got, " lines=1>\nkept\n</file>") {
		t.Errorf("wrong restored line count: %s", got)
	}
}

func TestRestoreSkipsBinaryFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}, 0600); err != nil {
		t.Fatal(err)
	}
	cache := New()
	cache.Touch(path)
	if files, tokens := cache.RestoreRecent(); len(files) != 0 || tokens != 0 {
		t.Fatalf("binary file should not be restored as text: files=%+v tokens=%d", files, tokens)
	}
}
