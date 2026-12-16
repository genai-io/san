package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/genai-io/san/internal/session"
)

func TestInputHistoryLoadContinuesAfterLargePaste(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()
	saveInputHistory(cwd, []string{"first", strings.Repeat("x", 300*1024), "later\nreply"})
	if got := loadInputHistory(cwd); !slices.Equal(got, []string{"first", "later\nreply"}) {
		t.Fatalf("loaded %d entries; want both ordinary prompts", len(got))
	}
}

func TestInputHistoryEscapeUnescapeRoundTrip(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"simple", "hello world", "hello world"},
		{"newline", "line1\nline2", "line1\nline2"},
		{"crlf", "line1\r\nline2\rline3", "line1\nline2\nline3"},
		{"backslash", `a\b`, `a\b`},
		{"backslash-n literal", `a\nb`, `a\nb`},
		{"double backslash", `a\\b`, `a\\b`},
		{"backslash before newline", "a\\\nb", "a\\\nb"},
		{"multiple newlines", "a\nb\nc", "a\nb\nc"},
		{"trailing backslash", `end\`, `end\`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			escaped := escapeHistoryEntry(tt.input)
			got := unescapeHistoryEntry(escaped)
			if got != tt.want {
				t.Errorf("roundtrip failed:\n  input:   %q\n  escaped: %q\n  got:     %q\n  want:    %q", tt.input, escaped, got, tt.want)
			}
		})
	}
}

func TestInputHistoryAppendDeduplicatesNormalizesAndPreservesConcurrentWrites(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	appendInputHistory("", "ignored")
	appendInputHistory(cwd, "   \r\n\t ")
	if got := loadInputHistory(""); got != nil {
		t.Fatalf("loadInputHistory empty cwd = %v, want nil", got)
	}
	if got := loadInputHistory(cwd); len(got) != 0 {
		t.Fatalf("loadInputHistory after empty append = %v, want empty", got)
	}

	appendInputHistory(cwd, "first")
	appendInputHistory(cwd, "first")
	appendInputHistory(cwd, "multi\r\nline")
	appendInputHistory(cwd, "first")
	if got := loadInputHistory(cwd); !slices.Equal(got, []string{"first", "multi\nline", "first"}) {
		t.Fatalf("loadInputHistory = %q, want [first multi\\nline first]", got)
	}

	const workers = 16
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			appendInputHistory(cwd, fmt.Sprintf("concurrent-%02d", id))
		}(i)
	}
	wg.Wait()

	got := loadInputHistory(cwd)
	for i := range workers {
		want := fmt.Sprintf("concurrent-%02d", i)
		if !slices.Contains(got, want) {
			t.Fatalf("missing concurrent entry %q in %v", want, got)
		}
	}
}

func TestInputHistoryAppendDoesNotOverwriteUnreadableHistory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0o000 read-deny check is Unix non-root only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	saveInputHistory(cwd, []string{"keep-1", "keep-2"})
	path := historyFilePath(cwd)
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("chmod 0000: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })

	appendInputHistory(cwd, "new-entry")

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod 0644: %v", err)
	}
	if got := loadInputHistory(cwd); !slices.Equal(got, []string{"keep-1", "keep-2"}) {
		t.Fatalf("unreadable history was clobbered: got %q, want [keep-1 keep-2]", got)
	}
}

func TestInputHistoryUsesCanonicalProjectDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	wantPath := filepath.Join(session.ProjectDir(repo), "history")
	if got := historyFilePath(repo); got != wantPath {
		t.Fatalf("historyFilePath(repo) = %q, want %q", got, wantPath)
	}
	if got := historyFilePath(sub); got != wantPath {
		t.Fatalf("historyFilePath(sub) = %q, want shared repo path %q", got, wantPath)
	}

	appendInputHistory(repo, "from-root")
	appendInputHistory(sub, "from-sub")
	if got := loadInputHistory(repo); !slices.Equal(got, []string{"from-root", "from-sub"}) {
		t.Fatalf("shared repo history = %q, want [from-root from-sub]", got)
	}
}
