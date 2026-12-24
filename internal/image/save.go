package image

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	stdimage "image"
	"os"
	"path/filepath"
	"strings"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// SavedImage holds the full-resolution file written to disk alongside a
// normalized preview safe for LLM context and inline TUI rendering.
type SavedImage struct {
	Path        string
	DisplayPath string
	Width       int
	Height      int
	Bytes       int64
	MediaType   string
	Preview     ai.Image
}

// SaveGenerated writes full-resolution generated image bytes to disk (either
// to outPath resolved against cwd, or to a content-hashed file under
// fallbackDir / os.TempDir()/san-images), and returns both the saved file
// metadata and a normalized ai.Image suitable for model inspection and TUI
// rendering.
func SaveGenerated(raw []byte, outPath, cwd, fallbackDir string) (SavedImage, error) {
	if len(raw) == 0 {
		return SavedImage{}, fmt.Errorf("empty generated image")
	}
	cfg, format, err := stdimage.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return SavedImage{}, fmt.Errorf("decoding generated image: %w", err)
	}
	mediaType := "image/" + format
	ext := extForMediaType(mediaType)

	destPath := strings.TrimSpace(outPath)
	if destPath != "" {
		if !filepath.IsAbs(destPath) && cwd != "" {
			destPath = filepath.Join(cwd, destPath)
		}
		if abs, err := filepath.Abs(destPath); err == nil {
			destPath = abs
		}
		// Ensure an extension matching the format if the caller omitted one.
		if filepath.Ext(destPath) == "" {
			destPath += ext
		}
	} else {
		dir := strings.TrimSpace(fallbackDir)
		if dir == "" {
			dir = filepath.Join(os.TempDir(), "san-images")
		}
		sum := sha256.Sum256(raw)
		destPath = filepath.Join(dir, "gen-"+hex.EncodeToString(sum[:8])+ext)
	}

	// Validate full image integrity, raster format whitelist, and limits before
	// creating directories or overwriting any file on disk.
	preview, err := NormalizeBytes(raw, filepath.Base(destPath))
	if err != nil {
		return SavedImage{}, fmt.Errorf("normalizing generated image preview: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return SavedImage{}, fmt.Errorf("creating output directory: %w", err)
	}
	if err := atomicfile.WriteFile(destPath, raw, 0o644); err != nil {
		return SavedImage{}, fmt.Errorf("saving generated image: %w", err)
	}

	displayPath := destPath
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, destPath); err == nil && !strings.HasPrefix(rel, "..") {
			displayPath = filepath.ToSlash(rel)
		}
	}

	return SavedImage{
		Path:        destPath,
		DisplayPath: displayPath,
		Width:       cfg.Width,
		Height:      cfg.Height,
		Bytes:       int64(len(raw)),
		MediaType:   mediaType,
		Preview:     preview,
	}, nil
}
