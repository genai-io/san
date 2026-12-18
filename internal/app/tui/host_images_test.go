package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

	slashed := filepath.ToSlash(spaced)
	uriPath := slashed
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	encodedURI := "file://" + strings.ReplaceAll(uriPath, " ", "%20")
	if got, ok := resolvePastedImagePath(encodedURI, dir, false); !ok || got != spaced {
		t.Fatalf("file URI %q = (%q, %v), want (%q, true)", encodedURI, got, ok, spaced)
	}
	localhostURI := "file://localhost" + strings.ReplaceAll(uriPath, " ", "%20")
	if got, ok := resolvePastedImagePath(localhostURI, dir, false); !ok || got != spaced {
		t.Fatalf("localhost file URI %q = (%q, %v), want (%q, true)", localhostURI, got, ok, spaced)
	}

	if runtime.GOOS != "windows" {
		escaped := filepath.Join(dir, `my\ screen\ shot.png`)
		if got, ok := resolvePastedImagePath(escaped, dir, false); !ok || got != spaced {
			t.Fatalf("escaped path = (%q, %v), want (%q, true)", got, ok, spaced)
		}
	}

	// Non-image files, remote file URIs, multi-line pastes, and plain text are ignored.
	note := filepath.Join(dir, "readme.txt")
	if err := os.WriteFile(note, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{note, "hello world", spaced + "\nsecond line", "file://remote-host/share/shot.png", ""} {
		if got, ok := resolvePastedImagePath(raw, dir, false); ok {
			t.Fatalf("expected %q to not match as pasted image, got %q", raw, got)
		}
	}
}

func TestNormalizePastedImagePath(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		wsl  bool
		want string
		ok   bool
	}{
		{"wsl drive path", `C:\Users\me\my shot.png`, true, "/mnt/c/Users/me/my shot.png", true},
		{"wsl quoted drive path", `"D:\Pics\shot.JPG"`, true, "/mnt/d/Pics/shot.JPG", true},
		{"wsl three-slash file URI", "file:///C:/Users/me/my%20shot.png", true, "/mnt/c/Users/me/my shot.png", true},
		{"windows three-slash file URI", "file:///C:/Users/me/my%20shot.png", false, "C:/Users/me/my shot.png", true},
		{"windows two-slash file URI", "file://C:/Users/me/shot.png", false, "C:/Users/me/shot.png", true},
		{"uppercase file URI with localhost", "FILE://localhost/C:/Users/me/shot.png", false, "C:/Users/me/shot.png", true},
		{"remote file URI rejected", "file://fileserver/share/shot.png", false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, ok := normalizePastedImagePath(tc.raw, tc.wsl)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("normalizePastedImagePath(%q, wsl=%v) = (%q, %v), want (%q, %v)", tc.raw, tc.wsl, got, ok, tc.want, tc.ok)
			}
		})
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
