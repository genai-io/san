package tui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePastedImagePath(t *testing.T) {
	dir := t.TempDir()
	spaced := filepath.Join(dir, "my screen shot.png")
	if err := os.WriteFile(spaced, []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got, ok := resolvePastedImagePath(`"`+spaced+`"`, dir, false); !ok || got != spaced {
		t.Fatalf("double-quoted path = (%q, %v), want (%q, true)", got, ok, spaced)
	}
	if got, ok := resolvePastedImagePath("'"+spaced+"'", dir, false); !ok || got != spaced {
		t.Fatalf("single-quoted path = (%q, %v), want (%q, true)", got, ok, spaced)
	}
	if got, ok := resolvePastedImagePath("file://"+filepath.ToSlash(spaced), dir, false); !ok || got != spaced {
		t.Fatalf("file URI = (%q, %v), want (%q, true)", got, ok, spaced)
	}
	escaped := filepath.Join(dir, `my\ screen\ shot.png`)
	if got, ok := resolvePastedImagePath(escaped, dir, false); !ok || got != spaced {
		t.Fatalf("escaped path = (%q, %v), want (%q, true)", got, ok, spaced)
	}

	// Non-image files, multi-line pastes, and plain text are ignored.
	note := filepath.Join(dir, "readme.txt")
	if err := os.WriteFile(note, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{note, "hello world", spaced + "\nsecond line", ""} {
		if got, ok := resolvePastedImagePath(raw, dir, false); ok {
			t.Fatalf("expected %q to not match as pasted image, got %q", raw, got)
		}
	}
}

func TestIsWindowsDrivePath(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{`C:\Users\me\shot.png`, true},
		{`d:/tmp/a.jpg`, true},
		{`/mnt/c/Users/me/shot.png`, false},
		{`https://example.com/a.png`, false},
	} {
		if got := isWindowsDrivePath(tc.in); got != tc.want {
			t.Errorf("isWindowsDrivePath(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
