package fs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readOutputLines(output string) []string {
	raw := strings.TrimSuffix(output, "\n")
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, "\n")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		_, text, ok := strings.Cut(p, "\t")
		if ok {
			out = append(out, text)
		} else {
			out = append(out, p)
		}
	}
	return out
}

// A line longer than any read buffer is cut, not an error for the whole file.
func TestReadCutsLineLongerThanBuffer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bundle.min.js")
	long := strings.Repeat("é", 2<<20)
	if err := os.WriteFile(path, []byte("first\n"+long+"\nlast"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := (&ReadTool{}).Execute(context.Background(), map[string]any{"file_path": path}, "")
	if !r.Success {
		t.Fatalf("Read failed: %s", r.Error)
	}
	lines := readOutputLines(r.Output)
	if len(lines) != 3 || lines[0] != "first" || lines[2] != "last" {
		t.Fatalf("lines = %d, want first/long/last", len(lines))
	}
	want := strings.Repeat("é", maxLineLen) + lineTruncationMarker
	if lines[1] != want {
		t.Errorf("long line not cut to %d runes plus marker (got %d bytes)", maxLineLen, len(lines[1]))
	}
}

func TestReadLineEndings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.txt")
	exact := strings.Repeat("x", maxLineLen)
	if err := os.WriteFile(path, []byte("a\r\n\n"+exact+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := (&ReadTool{}).Execute(context.Background(), map[string]any{"file_path": path}, "")
	got := readOutputLines(r.Output)
	if strings.Join(got, "|") != "a||"+exact {
		t.Errorf("lines = %q", got)
	}
}

func TestReadKeepsFinalLineAtBufferBoundary(t *testing.T) {
	for _, length := range []int{4096, 8192} {
		path := filepath.Join(t.TempDir(), "no-newline.txt")
		if err := os.WriteFile(path, []byte(strings.Repeat("x", length)), 0o644); err != nil {
			t.Fatal(err)
		}
		got := (&ReadTool{}).Execute(context.Background(), map[string]any{"file_path": path}, "")
		lines := readOutputLines(got.Output)
		want := strings.Repeat("x", maxLineLen) + lineTruncationMarker
		if !got.Success || len(lines) != 1 || lines[0] != want {
			t.Errorf("last line of %d bytes: got %d lines, error %q", length, len(lines), got.Error)
		}
	}
}
