package launcher

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestFileURL(t *testing.T) {
	if got := FileURL(""); got != "" {
		t.Fatalf("FileURL empty = %q, want empty", got)
	}
	if got := FileURL("   "); got != "" {
		t.Fatalf("FileURL whitespace = %q, want empty", got)
	}

	abs := filepath.Join(t.TempDir(), "my exports", "san-session-#1.html")
	got := FileURL(abs)
	if !strings.HasPrefix(got, "file:///") {
		t.Fatalf("FileURL(%q) = %q, want file:/// prefix", abs, got)
	}
	if !strings.Contains(got, "my%20exports/san-session-%231.html") {
		t.Fatalf("FileURL(%q) = %q, expected percent-encoded space and #", abs, got)
	}
}
