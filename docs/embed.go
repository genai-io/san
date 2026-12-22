// Package docs embeds San's user-facing documentation and materializes it to a
// local directory so agents can read guides on demand without inflating the
// system prompt.
package docs

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Files contains the curated, non-overlapping user-facing docs shipped in the
// binary for on-demand reading. Contributor, migration, and internal-design
// docs are deliberately excluded.
//
//go:embed guides/configuration.md
//go:embed guides/slash-commands.md
//go:embed concepts/permission-model.md
//go:embed concepts/persona.md
//go:embed concepts/auto-memory.md
//go:embed guides/writing-a-skill.md
//go:embed guides/writing-a-subagent.md
//go:embed guides/writing-a-plugin.md
//go:embed guides/loop.md
//go:embed guides/autopilot.md
//go:embed guides/desk.md
var Files embed.FS

// Group organizes embedded docs by topic for the compact system-prompt index.
type Group struct {
	Label string
	Paths []string
}

// Index returns the embedded documentation grouped by topic.
func Index() []Group {
	return []Group{
		{Label: "Config & commands", Paths: []string{"guides/configuration.md", "guides/slash-commands.md"}},
		{Label: "Permissions, personas & memory", Paths: []string{"concepts/permission-model.md", "concepts/persona.md", "concepts/auto-memory.md"}},
		{Label: "Extensions", Paths: []string{"guides/writing-a-skill.md", "guides/writing-a-subagent.md", "guides/writing-a-plugin.md"}},
		{Label: "Automation & collaboration", Paths: []string{"guides/loop.md", "guides/autopilot.md", "guides/desk.md"}},
	}
}

const fingerprintFile = ".fingerprint"

var (
	cachedEntries = sync.OnceValue(func() []string {
		var paths []string
		_ = fs.WalkDir(Files, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			paths = append(paths, p)
			return nil
		})
		slices.Sort(paths)
		return paths
	})

	cachedFingerprint = sync.OnceValue(func() string {
		h := sha256.New()
		for _, p := range cachedEntries() {
			data, err := Files.ReadFile(p)
			if err != nil {
				continue
			}
			_, _ = h.Write([]byte(p))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write(data)
			_, _ = h.Write([]byte{0})
		}
		return hex.EncodeToString(h.Sum(nil))
	})
)

// Entries returns the sorted relative paths of all embedded documentation files.
func Entries() []string {
	return slices.Clone(cachedEntries())
}

// Fingerprint returns a deterministic SHA-256 hex digest of all embedded docs.
func Fingerprint() string {
	return cachedFingerprint()
}

// EnsureDir materializes Files into dir when missing or out of date.
// A matching .fingerprint file makes repeated calls a single read with no writes.
func EnsureDir(dir string) error {
	if dir == "" {
		return errors.New("docs directory is empty")
	}
	want := Fingerprint()
	fpPath := filepath.Join(dir, fingerprintFile)
	if got, err := os.ReadFile(fpPath); err == nil && strings.TrimSpace(string(got)) == want {
		return nil
	}

	entries := Entries()
	keep := make(map[string]struct{}, len(entries))
	for _, rel := range entries {
		keep[rel] = struct{}{}
		data, err := Files.ReadFile(rel)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if err := writeAtomic(dst, data); err != nil {
			return err
		}
	}

	// Remove stale markdown files left over from older versions.
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		slashed := filepath.ToSlash(rel)
		if slashed == fingerprintFile || path.Ext(slashed) != ".md" {
			return nil
		}
		if _, ok := keep[slashed]; !ok {
			_ = os.Remove(p)
		}
		return nil
	})

	return writeAtomic(fpPath, []byte(want+"\n"))
}

func writeAtomic(dst string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".docs-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
