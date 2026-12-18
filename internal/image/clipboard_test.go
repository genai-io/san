package image

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	stdimage "image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/genai-io/san/internal/core"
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

	data, mime, err := parsePowerShellClipboardOutput("\xef\xbb\xbfimage/png\r\n" + b64[:12] + "\r\n" + b64[12:] + "\r\n")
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

func TestPickX11TextTarget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		available string
		want      string
	}{
		{"prefers UTF8_STRING", "STRING\ntext/plain;charset=utf-8\nUTF8_STRING\n", "UTF8_STRING"},
		{"falls back to utf-8 text/plain preserving case", "TIMESTAMP\ntext/plain;charset=UTF-8\nSTRING\n", "text/plain;charset=UTF-8"},
		{"none when only STRING", "TIMESTAMP\nTARGETS\nSTRING\n", ""},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pickX11TextTarget(tc.available); got != tc.want {
				t.Fatalf("pickX11TextTarget() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadClipboardWSLWithFallback(t *testing.T) {
	t.Run("exec failure falls back to native reader", func(t *testing.T) {
		nativeCalls := 0
		att, text, err := readClipboardWSLWithFallback(
			"powershell.exe",
			func(string) (*core.Attachment, string, error) {
				return nil, "", clipboardExecError{err: errors.New("interop disabled")}
			},
			func() (*core.Attachment, string, bool, error) {
				nativeCalls++
				return nil, "from wayland", true, nil
			},
		)
		if err != nil || att != nil || text != "from wayland" || nativeCalls != 1 {
			t.Fatalf("got (%v, %q, %v, nativeCalls=%d), want (nil, %q, nil, 1)", att, text, err, nativeCalls, "from wayland")
		}
	})

	t.Run("semantic error is preserved without native fallback", func(t *testing.T) {
		nativeCalls := 0
		sizeErr := errors.New("clipboard image input too large")
		_, _, err := readClipboardWSLWithFallback(
			"powershell.exe",
			func(string) (*core.Attachment, string, error) {
				return nil, "", sizeErr
			},
			func() (*core.Attachment, string, bool, error) {
				nativeCalls++
				return nil, "", true, nil
			},
		)
		if !errors.Is(err, sizeErr) || nativeCalls != 0 {
			t.Fatalf("got (err=%v, nativeCalls=%d), want (sizeErr, 0)", err, nativeCalls)
		}
	})

	t.Run("exec failure returns original error when no native tool exists", func(t *testing.T) {
		execErr := clipboardExecError{err: errors.New("exit status 1")}
		_, _, err := readClipboardWSLWithFallback(
			"powershell.exe",
			func(string) (*core.Attachment, string, error) {
				return nil, "", execErr
			},
			func() (*core.Attachment, string, bool, error) {
				return nil, "", false, nil
			},
		)
		if !errors.Is(err, execErr) {
			t.Fatalf("got err=%v, want %v", err, execErr)
		}
	})
}

func TestEncodePowerShellCommandAndStderrSummary(t *testing.T) {
	encoded := encodePowerShellCommand("Write-Output 'ok'\n")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("DecodeString: %v", err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("expected even UTF-16LE byte length, got %d", len(raw))
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
	if got := string(utf16.Decode(units)); got != "Write-Output 'ok'\n" {
		t.Fatalf("decoded script = %q, want %q", got, "Write-Output 'ok'\n")
	}

	gotErr := summarizeCommandStderr("#< CLIXML\n<Objs Version=\"1.1\"></Objs>\n  Add-Type : Cannot add type  \nsecond line")
	if gotErr != "Add-Type : Cannot add type" {
		t.Fatalf("summarizeCommandStderr = %q", gotErr)
	}

	ce := clipboardExecError{err: errors.New("exit status 1"), stderr: "OpenClipboard failed"}
	if got := ce.Error(); got != "failed to read clipboard: OpenClipboard failed (exit status 1)" {
		t.Fatalf("clipboardExecError.Error() = %q", got)
	}
}
