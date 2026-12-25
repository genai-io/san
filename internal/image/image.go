// Package image provides image loading, validation, and encoding utilities.
package image

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	stdimage "image"
	"os"
	"path/filepath"
	"strings"

	"github.com/genai-io/sdk-go/pkg/ai"

	"github.com/genai-io/san/internal/core"
)

// supportedTypes maps file extensions to MIME types
var supportedTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

// Load reads, validates, and base64-encodes an image from the given path.
func Load(path string) (core.Attachment, error) {
	// Resolve path
	absPath, err := filepath.Abs(path)
	if err != nil {
		return core.Attachment{}, fmt.Errorf("invalid path: %w", err)
	}

	// Check if file exists
	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return core.Attachment{}, fmt.Errorf("file not found: %s", path)
		}
		return core.Attachment{}, fmt.Errorf("cannot access file: %w", err)
	}

	// Check extension before reading.
	ext := strings.ToLower(filepath.Ext(absPath))
	mediaType, ok := supportedTypes[ext]
	if !ok {
		return core.Attachment{}, fmt.Errorf("unsupported image format: %s", ext)
	}
	if info.Size() > maxInputSize {
		return core.Attachment{}, fmt.Errorf("image input too large: %d bytes (max %d)", info.Size(), maxInputSize)
	}
	f, err := os.Open(absPath)
	if err != nil {
		return core.Attachment{}, fmt.Errorf("failed to open file: %w", err)
	}
	defer f.Close()
	data, err := readImageBytes(f)
	if err != nil {
		return core.Attachment{}, fmt.Errorf("failed to read file: %w", err)
	}
	data, encodedType, err := normalize(data, mediaType)
	if err != nil {
		return core.Attachment{}, err
	}
	return newImage(encodedType, normalizedName(filepath.Base(absPath), encodedType), absPath, data), nil
}

// NormalizeBytes validates and normalizes raw raster image bytes (PNG, JPEG,
// WebP, GIF) so untrusted or oversized images (e.g. from an MCP server or image
// generator) cannot exceed model limits or carry a mismatched media type.
// It always labels the returned ai.Image with the sniffed/encoded media type.
func NormalizeBytes(raw []byte, fileName string) (ai.Image, error) {
	if len(raw) == 0 {
		return ai.Image{}, fmt.Errorf("empty image data")
	}
	if len(raw) > maxInputSize {
		return ai.Image{}, fmt.Errorf("image input too large: %d bytes (max %d)", len(raw), maxInputSize)
	}
	_, format, err := stdimage.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return ai.Image{}, fmt.Errorf("invalid or unsupported image: %w", err)
	}
	detected := "image/" + format
	switch detected {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
	default:
		return ai.Image{}, fmt.Errorf("unsupported image format: %s", detected)
	}
	out, encodedType, err := normalize(raw, detected)
	if err != nil {
		return ai.Image{}, err
	}
	name := fileName
	if name != "" {
		name = normalizedName(name, encodedType)
	}
	return ai.Image{
		MediaType: encodedType,
		Data:      base64.StdEncoding.EncodeToString(out),
		FileName:  name,
	}, nil
}

// DecodeBase64 decodes a base64-encoded image payload, tolerating optional
// whitespace, data URL prefixes ("data:image/png;base64,..."), and missing
// padding while bounding the input size.
func DecodeBase64(b64 string) ([]byte, error) {
	trimmed := strings.TrimSpace(b64)
	if trimmed == "" {
		return nil, fmt.Errorf("empty image data")
	}
	if strings.HasPrefix(trimmed, "data:") {
		if _, after, ok := strings.Cut(trimmed, ","); ok {
			trimmed = strings.TrimSpace(after)
		}
	}
	if len(trimmed) > base64.StdEncoding.EncodedLen(maxInputSize)+1024 {
		return nil, fmt.Errorf("image input too large")
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 image data: %w", err)
		}
	}
	return raw, nil
}

// NormalizeBase64 decodes a base64-encoded raster image and normalizes it for
// model and TUI consumption.
func NormalizeBase64(b64, fileName string) (ai.Image, error) {
	raw, err := DecodeBase64(b64)
	if err != nil {
		return ai.Image{}, err
	}
	return NormalizeBytes(raw, fileName)
}

// newImage builds a core.Attachment from raw bytes, base64-encoding the data.
func newImage(mediaType, fileName, path string, data []byte) core.Attachment {
	return core.Attachment{
		Image: ai.Image{
			MediaType: mediaType,
			Data:      base64.StdEncoding.EncodeToString(data),
			FileName:  fileName,
		},
		Path: path,
	}
}

// EnsureFilePath returns a filesystem path for an image, so a tool handed the
// path (an MCP image describer, say) can always open it. An image loaded from
// disk keeps its own path. A clipboard paste has no backing file, so its bytes
// are written under dir, named by their hash: pasting the same picture twice
// lands on one file, and the name says nothing about when it was pasted.
func EnsureFilePath(img core.Attachment, dir string) (string, error) {
	if img.Path != "" {
		return img.Path, nil
	}
	if img.Data == "" {
		return "", fmt.Errorf("image %s has neither a path nor data", img.FileName)
	}
	data, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil {
		return "", fmt.Errorf("decoding image data: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	path := filepath.Join(dir, hex.EncodeToString(sum[:8])+extForMediaType(img.MediaType))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// extForMediaType picks the file extension a pasted image should carry. It does
// not reverse supportedTypes: two extensions map to image/jpeg there, and Go
// randomises map iteration, so the same image would land on .jpg or .jpeg from
// run to run.
func extForMediaType(mediaType string) string {
	switch mediaType {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}
