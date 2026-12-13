package docs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestIndexMatchesEmbeddedFiles(t *testing.T) {
	var indexed []string
	for _, g := range Index() {
		indexed = append(indexed, g.Paths...)
	}
	slices.Sort(indexed)
	if !slices.Equal(indexed, Entries()) {
		t.Fatalf("Index() = %v, want %v", indexed, Entries())
	}
}

func TestEnsureDirMaterializesAndCleansStaleDocs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "docs")
	stale := filepath.Join(dir, "guides", "obsolete.md")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := EnsureDir(dir); err != nil {
		t.Fatalf("EnsureDir failed: %v", err)
	}

	for _, rel := range Entries() {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("missing materialized doc %s: %v", rel, err)
		}
		want, err := Files.ReadFile(rel)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("content mismatch for %s", rel)
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale doc was not removed: %v", err)
	}

	// Second call is a fast no-op when fingerprint matches.
	fpInfoBefore, err := os.Stat(filepath.Join(dir, fingerprintFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(dir); err != nil {
		t.Fatalf("second EnsureDir failed: %v", err)
	}
	fpInfoAfter, err := os.Stat(filepath.Join(dir, fingerprintFile))
	if err != nil {
		t.Fatal(err)
	}
	if !fpInfoBefore.ModTime().Equal(fpInfoAfter.ModTime()) {
		t.Fatal("second EnsureDir rewrote fingerprint despite matching digest")
	}
}
