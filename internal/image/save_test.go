package image

import (
	"bytes"
	"encoding/base64"
	stdimage "image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 20, G: 120, B: 220, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 220, G: 80, B: 40, A: 255})
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSaveGeneratedPathsAndValidationOrder(t *testing.T) {
	cwd := t.TempDir()
	pngBytes := makeTestPNG(t, 12, 8)

	// Relative path without extension appends format extension.
	saved, err := SaveGenerated(pngBytes, "out/hero", cwd, "")
	if err != nil {
		t.Fatalf("SaveGenerated(relative) error = %v", err)
	}
	wantPath := filepath.Join(cwd, "out", "hero.png")
	if saved.Path != wantPath || saved.DisplayPath != "out/hero.png" || saved.Width != 12 || saved.Height != 8 {
		t.Fatalf("unexpected saved metadata: %+v", saved)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected file at %s: %v", wantPath, err)
	}

	// Fallback dir used when outPath is empty.
	fallback := t.TempDir()
	savedFB, err := SaveGenerated(pngBytes, "", cwd, fallback)
	if err != nil {
		t.Fatalf("SaveGenerated(fallback) error = %v", err)
	}
	if filepath.Dir(savedFB.Path) != fallback {
		t.Fatalf("fallback dir = %q, want %q", filepath.Dir(savedFB.Path), fallback)
	}

	// Corrupt/truncated PNG must fail BEFORE overwriting an existing file.
	existing := filepath.Join(cwd, "keep.png")
	if err := os.WriteFile(existing, []byte("original-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Valid PNG header/IHDR so DecodeConfig succeeds, but truncated IDAT so full Decode fails.
	truncated := append([]byte(nil), pngBytes[:len(pngBytes)-12]...)
	if _, err := SaveGenerated(truncated, "keep.png", cwd, ""); err == nil {
		t.Fatal("expected SaveGenerated to reject truncated PNG")
	}
	after, err := os.ReadFile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != "original-content" {
		t.Fatalf("existing file was overwritten on failed SaveGenerated: %q", string(after))
	}
}

func TestEnsurePNGBytesAndDecodeBase64(t *testing.T) {
	pngBytes := makeTestPNG(t, 4, 4)
	jpegBytes := makeTestJPEG(t, 4, 4)

	gotPNG, err := ensurePNGBytes(pngBytes)
	if err != nil || !bytes.Equal(gotPNG, pngBytes) {
		t.Fatalf("ensurePNGBytes(png) err=%v same=%v", err, bytes.Equal(gotPNG, pngBytes))
	}

	converted, err := ensurePNGBytes(jpegBytes)
	if err != nil {
		t.Fatalf("ensurePNGBytes(jpeg) err=%v", err)
	}
	if _, format, err := stdimage.DecodeConfig(bytes.NewReader(converted)); err != nil || format != "png" {
		t.Fatalf("converted format=%q err=%v, want png", format, err)
	}

	if _, err := ensurePNGBytes([]byte("not an image")); err == nil {
		t.Fatal("expected error for invalid image bytes")
	}

	rawB64 := base64.RawStdEncoding.EncodeToString(pngBytes)
	dec1, err := DecodeBase64(rawB64)
	if err != nil || !bytes.Equal(dec1, pngBytes) {
		t.Fatalf("DecodeBase64(raw unpadded) err=%v", err)
	}
	dec2, err := DecodeBase64("data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes))
	if err != nil || !bytes.Equal(dec2, pngBytes) {
		t.Fatalf("DecodeBase64(data url) err=%v", err)
	}
}
