package history

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestLoadContinuesAfterLargePaste(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()
	Save(cwd, []string{"first", strings.Repeat("x", 300*1024), "later\nreply"})
	if got := Load(cwd); !slices.Equal(got, []string{"first", "later\nreply"}) {
		t.Fatalf("loaded %d entries; want both ordinary prompts", len(got))
	}
}

func TestEscapeUnescapeRoundTrip(t *testing.T) {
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
			escaped := escapeEntry(tt.input)
			got := unescapeEntry(escaped)
			if got != tt.want {
				t.Errorf("roundtrip failed:\n  input:   %q\n  escaped: %q\n  got:     %q\n  want:    %q", tt.input, escaped, got, tt.want)
			}
		})
	}
}

func TestAppendDeduplicatesNormalizesAndPreservesConcurrentWrites(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	// Empty cwd or whitespace entries must be safe no-ops.
	Append("", "ignored")
	Append(cwd, "   \r\n\t ")
	if got := Load(""); got != nil {
		t.Fatalf("Load empty cwd = %v, want nil", got)
	}
	if got := Load(cwd); len(got) != 0 {
		t.Fatalf("Load after empty append = %v, want empty", got)
	}

	// Consecutive identical entries collapse; non-consecutive repeats stay.
	Append(cwd, "first")
	Append(cwd, "first")
	Append(cwd, "multi\r\nline")
	Append(cwd, "first")
	if got := Load(cwd); !slices.Equal(got, []string{"first", "multi\nline", "first"}) {
		t.Fatalf("Load = %q, want [first multi\\nline first]", got)
	}

	// Concurrent Append calls in the same workspace must not lose entries.
	const workers = 16
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			Append(cwd, fmt.Sprintf("concurrent-%02d", id))
		}(i)
	}
	wg.Wait()

	got := Load(cwd)
	for i := range workers {
		want := fmt.Sprintf("concurrent-%02d", i)
		if !slices.Contains(got, want) {
			t.Fatalf("missing concurrent entry %q in %v", want, got)
		}
	}
}

func TestAppendDoesNotOverwriteUnreadableHistory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0o000 read-deny check is Unix non-root only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	Save(cwd, []string{"keep-1", "keep-2"})
	path := historyFilePath(cwd)
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("chmod 0000: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })

	Append(cwd, "new-entry")

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod 0644: %v", err)
	}
	if got := Load(cwd); !slices.Equal(got, []string{"keep-1", "keep-2"}) {
		t.Fatalf("unreadable history was clobbered: got %q, want [keep-1 keep-2]", got)
	}
}

func TestEncodeHistoryPathAcrossPlatforms(t *testing.T) {
	tests := []struct {
		name string
		goos string
		cwd  string
		want string
	}{
		{"unix path", "linux", "/Users/alice/repo", "-Users-alice-repo"},
		{"unix trailing slash", "darwin", "/Users/alice/repo/", "-Users-alice-repo"},
		{"windows backslash", "windows", `C:\Users\alice\repo`, "C--Users-alice-repo"},
		{"windows trailing backslash", "windows", `C:\Users\alice\repo\`, "C--Users-alice-repo"},
		{"windows forward slash", "windows", "C:/Users/alice/repo/", "C--Users-alice-repo"},
		{"windows drive root", "windows", `C:\`, "C-"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := encodeHistoryPath(tt.cwd, tt.goos); got != tt.want {
				t.Errorf("encodeHistoryPath(%q, %q) = %q, want %q", tt.cwd, tt.goos, got, tt.want)
			}
		})
	}
}
