package image

import (
	"bytes"
	"encoding/base64"
	stdimage "image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

func encodeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func encodeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestIsWSLEnv(t *testing.T) {
	noEnv := func(string) string { return "" }
	if !isWSLEnv(func(k string) string {
		if k == "WSL_DISTRO_NAME" {
			return "Ubuntu"
		}
		return ""
	}, func() string { return "Linux version 6.8.0" }) {
		t.Fatal("expected WSL_DISTRO_NAME to detect WSL")
	}
	if !isWSLEnv(func(k string) string {
		if k == "WSL_INTEROP" {
			return "/run/WSL/1_interop"
		}
		return ""
	}, func() string { return "" }) {
		t.Fatal("expected WSL_INTEROP to detect WSL")
	}
	if !isWSLEnv(noEnv, func() string { return "Linux version 5.15.153.1-microsoft-standard-WSL2" }) {
		t.Fatal("expected /proc/version microsoft marker to detect WSL")
	}
	if isWSLEnv(noEnv, func() string { return "Linux version 6.8.0-generic" }) {
		t.Fatal("did not expect standard Linux kernel to detect WSL")
	}
}

func TestPickClipboardImageMIME(t *testing.T) {
	for _, tc := range []struct {
		name      string
		available string
		want      string
	}{
		{"prefers png over jpeg", "text/plain\nimage/jpeg\nimage/png\n", "image/png"},
		{"picks jpeg when no png", "TIMESTAMP\nTARGETS\nimage/jpeg\n", "image/jpeg"},
		{"picks webp case-insensitively", "text/html\nIMAGE/WEBP\n", "image/webp"},
		{"picks gif", "image/gif\n", "image/gif"},
		{"ignores plain text only", "UTF8_STRING\ntext/plain;charset=utf-8\n", ""},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pickClipboardImageMIME(tc.available); got != tc.want {
				t.Fatalf("pickClipboardImageMIME() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParsePowerShellClipboardOutput(t *testing.T) {
	pngBytes := encodeTestPNG(t)
	b64 := base64.StdEncoding.EncodeToString(pngBytes)

	data, mime, err := parsePowerShellClipboardOutput("image/png\r\n" + b64[:12] + "\r\n" + b64[12:] + "\r\n")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mime != "image/png" || !bytes.Equal(data, pngBytes) {
		t.Fatalf("parsed (%q, %d bytes), want (image/png, %d bytes)", mime, len(data), len(pngBytes))
	}

	for _, empty := range []string{"", "  \r\n", "no image\r\n"} {
		data, mime, err = parsePowerShellClipboardOutput(empty)
		if err != nil || data != nil || mime != "" {
			t.Fatalf("empty input %q = (%v, %q, %v), want nil", empty, data, mime, err)
		}
	}

	textWant := "你好 San 🎉\nline 2"
	textB64 := base64.StdEncoding.EncodeToString([]byte(textWant))
	data, mime, err = parsePowerShellClipboardOutput("text/plain\r\n" + textB64 + "\r\n")
	if err != nil {
		t.Fatalf("unexpected text/plain error: %v", err)
	}
	if mime != "text/plain" || string(data) != textWant {
		t.Fatalf("parsed (%q, %q), want (text/plain, %q)", mime, string(data), textWant)
	}

	if _, _, err := parsePowerShellClipboardOutput("too large\r\n"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected too large error, got %v", err)
	}
	if _, _, err := parsePowerShellClipboardOutput("text too large\r\n"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected text too large error, got %v", err)
	}
	if _, _, err := parsePowerShellClipboardOutput("unexpected text"); err == nil {
		t.Fatal("expected error for unexpected output")
	}
}

func TestNewClipboardImageWithTypeSupportsJPEG(t *testing.T) {
	jpgBytes := encodeTestJPEG(t)
	att, err := newClipboardImageWithType(jpgBytes, "image/jpeg")
	if err != nil {
		t.Fatalf("newClipboardImageWithType(jpeg): %v", err)
	}
	if att == nil || att.MediaType != "image/jpeg" || !strings.HasSuffix(att.FileName, ".jpg") {
		t.Fatalf("unexpected attachment: %+v", att)
	}
}
