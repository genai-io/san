package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/genai-io/san/internal/core"
)

const (
	clipboardTimeout  = 5 * time.Second
	powershellTimeout = 10 * time.Second
	maxTextPasteSize  = 1 * 1024 * 1024
	maxStderrCapture  = 4 * 1024
	defaultWSLPowerSh = "/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"
)

var clipboardImageMIMEs = []string{
	"image/png",
	"image/jpeg",
	"image/webp",
	"image/gif",
}

var x11TextTargets = []string{
	"UTF8_STRING",
	"text/plain;charset=utf-8",
}

const windowsClipboardImageScript = `
$ProgressPreference = 'SilentlyContinue'
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing

function Invoke-ClipboardOp([scriptblock]$Op) {
  for ($i = 0; $i -lt 3; $i++) {
    try {
      return & $Op
    } catch [System.Runtime.InteropServices.ExternalException] {
      if ($i -eq 2) { throw }
      Start-Sleep -Milliseconds 60
    }
  }
}

$rawPng = $null
try {
  $rawPng = Invoke-ClipboardOp {
    if ([System.Windows.Forms.Clipboard]::ContainsData('PNG')) {
      return [System.Windows.Forms.Clipboard]::GetData('PNG')
    }
    return $null
  }
} catch {}
if ($rawPng -is [System.IO.MemoryStream]) {
  try {
    if ($rawPng.Length -gt 33554432) {
      Write-Output 'too large'
      return
    }
    if ($rawPng.Length -gt 0) {
      Write-Output 'image/png'
      Write-Output ([Convert]::ToBase64String($rawPng.ToArray()))
      return
    }
  } finally {
    $rawPng.Dispose()
  }
} elseif ($rawPng -is [byte[]]) {
  if ($rawPng.Length -gt 33554432) {
    Write-Output 'too large'
    return
  }
  if ($rawPng.Length -gt 0) {
    Write-Output 'image/png'
    Write-Output ([Convert]::ToBase64String($rawPng))
    return
  }
}

$img = Invoke-ClipboardOp { [System.Windows.Forms.Clipboard]::GetImage() }
if ($null -ne $img) {
  $ms = New-Object System.IO.MemoryStream
  try {
    try {
      $img.Save($ms, [System.Drawing.Imaging.ImageFormat]::Png)
    } catch {
      $ms.SetLength(0)
      $clone = New-Object System.Drawing.Bitmap $img
      try {
        $clone.Save($ms, [System.Drawing.Imaging.ImageFormat]::Png)
      } finally {
        $clone.Dispose()
      }
    }
    if ($ms.Length -le 33554432) {
      Write-Output 'image/png'
      Write-Output ([Convert]::ToBase64String($ms.ToArray()))
    } else {
      Write-Output 'too large'
    }
  } finally {
    $ms.Dispose()
    $img.Dispose()
  }
  return
}

$files = $null
try {
  $files = Invoke-ClipboardOp { [System.Windows.Forms.Clipboard]::GetFileDropList() }
} catch {}
if ($null -ne $files -and $files.Count -gt 0) {
  $p = $files[0]
  if ([System.IO.File]::Exists($p)) {
    $ext = [System.IO.Path]::GetExtension($p).ToLowerInvariant()
    $mime = switch ($ext) {
      '.png'  { 'image/png' }
      '.jpg'  { 'image/jpeg' }
      '.jpeg' { 'image/jpeg' }
      '.gif'  { 'image/gif' }
      '.webp' { 'image/webp' }
      '.bmp'  { 'image/bmp' }
      default { '' }
    }
    if ($mime -ne '') {
      $len = (New-Object System.IO.FileInfo $p).Length
      if ($len -gt 33554432) {
        Write-Output 'too large'
        return
      }
      if ($mime -eq 'image/bmp') {
        $bmp = [System.Drawing.Image]::FromFile($p)
        $ms = New-Object System.IO.MemoryStream
        try {
          $bmp.Save($ms, [System.Drawing.Imaging.ImageFormat]::Png)
          if ($ms.Length -le 33554432) {
            Write-Output 'image/png'
            Write-Output ([Convert]::ToBase64String($ms.ToArray()))
          } else {
            Write-Output 'too large'
          }
        } finally {
          $ms.Dispose()
          $bmp.Dispose()
        }
        return
      }
      Write-Output $mime
      Write-Output ([Convert]::ToBase64String([System.IO.File]::ReadAllBytes($p)))
      return
    }
  }
}
`

const windowsClipboardTextTail = `
$txt = Invoke-ClipboardOp { [System.Windows.Forms.Clipboard]::GetText() }
if (-not [string]::IsNullOrEmpty($txt)) {
  $bytes = [System.Text.Encoding]::UTF8.GetBytes($txt)
  if ($bytes.Length -le 1048576) {
    Write-Output 'text/plain'
    Write-Output ([Convert]::ToBase64String($bytes))
    return
  }
  Write-Output 'text too large'
  return
}
Write-Output 'no image'
`

const windowsClipboardScript = windowsClipboardImageScript + windowsClipboardTextTail

func newClipboardImage(data []byte) (*core.Attachment, error) {
	return newClipboardImageWithType(data, "image/png")
}

func newClipboardImageWithType(data []byte, expectedType string) (*core.Attachment, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if len(data) > maxInputSize {
		return nil, fmt.Errorf("clipboard image input too large: %d bytes (max %d)", len(data), maxInputSize)
	}
	if expectedType == "" {
		expectedType = "image/png"
	}
	encoded, mediaType, err := normalize(data, expectedType)
	if err != nil {
		return nil, fmt.Errorf("clipboard image: %w", err)
	}
	fileName := normalizedName(fmt.Sprintf("clipboard_%s.png", time.Now().Format("150405")), mediaType)
	img := newImage(mediaType, fileName, "", encoded)
	return &img, nil
}

var isWSLCached = sync.OnceValue(func() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	return isWSLEnv(os.Getenv, func() string {
		b, err := os.ReadFile("/proc/version")
		if err != nil {
			return ""
		}
		return string(b)
	})
})

// IsWSL reports whether the process is running inside Windows Subsystem for Linux.
func IsWSL() bool { return isWSLCached() }

func isWSLEnv(getenv func(string) string, procVersion func() string) bool {
	if getenv("WSL_DISTRO_NAME") != "" || getenv("WSL_INTEROP") != "" {
		return true
	}
	return strings.Contains(strings.ToLower(procVersion()), "microsoft")
}

func pickClipboardImageMIME(available string) string {
	present := make(map[string]bool)
	for line := range strings.SplitSeq(available, "\n") {
		if t := strings.ToLower(strings.TrimSpace(line)); t != "" {
			present[t] = true
		}
	}
	for _, mime := range clipboardImageMIMEs {
		if present[mime] {
			return mime
		}
	}
	return ""
}

func pickX11TextTarget(available string) string {
	present := make(map[string]string)
	for line := range strings.SplitSeq(available, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			present[strings.ToLower(t)] = t
		}
	}
	for _, target := range x11TextTargets {
		if exact, ok := present[strings.ToLower(target)]; ok {
			return exact
		}
	}
	return ""
}

func parsePowerShellClipboardOutput(raw string) ([]byte, string, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(raw, "\xef\xbb\xbf"))
	if trimmed == "" || trimmed == "no image" {
		return nil, "", nil
	}
	header, body, ok := strings.Cut(trimmed, "\n")
	header = strings.TrimSpace(header)
	if header == "no image" {
		return nil, "", nil
	}
	if header == "too large" {
		return nil, "", fmt.Errorf("clipboard image input too large (max %d bytes)", maxInputSize)
	}
	if header == "text too large" {
		return nil, "", fmt.Errorf("clipboard text too large (max %d bytes)", maxTextPasteSize)
	}
	if !ok || (!strings.HasPrefix(header, "image/") && header != "text/plain") {
		return nil, "", fmt.Errorf("unexpected clipboard output")
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, body)
	if cleaned == "" {
		return nil, "", nil
	}
	data, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		return nil, "", fmt.Errorf("failed to decode clipboard payload: %w", err)
	}
	return data, header, nil
}

type boundedBuffer struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		b.exceeded = true
		return 0, errImageLimit
	}
	return b.buf.Write(p)
}

func encodePowerShellCommand(script string) string {
	units := utf16.Encode([]rune(script))
	buf := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[i*2:], u)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func summarizeCommandStderr(raw string) string {
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#< CLIXML") || strings.HasPrefix(line, "<Objs ") {
			continue
		}
		if runes := []rune(line); len(runes) > 180 {
			return string(runes[:179]) + "…"
		}
		return line
	}
	return ""
}

type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if rem := b.limit - b.buf.Len(); rem > 0 {
		_, _ = b.buf.Write(p[:min(len(p), rem)])
	}
	return len(p), nil
}

func runBoundedCommand(timeout time.Duration, limit int, name string, args ...string) ([]byte, string, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out := &boundedBuffer{limit: limit}
	errBuf := &cappedBuffer{limit: maxStderrCapture}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = out
	cmd.Stderr = errBuf
	err := cmd.Run()
	if out.exceeded || errors.Is(err, errImageLimit) {
		return nil, "", true, nil
	}
	return out.buf.Bytes(), summarizeCommandStderr(errBuf.buf.String()), false, err
}

func readClipboardMacOS() (*core.Attachment, error) {
	tmp, err := os.CreateTemp("", "clipboard_*.png")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpFile := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(tmpFile) }()

	script := fmt.Sprintf(`
		set theFile to POSIX file "%s"
		try
			set imgData to the clipboard as «class PNGf»
			set fileRef to open for access theFile with write permission
			write imgData to fileRef
			close access fileRef
			return "ok"
		on error
			return "no image"
		end try
	`, tmpFile)

	ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "osascript", "-e", script)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to read clipboard: %w", err)
	}

	if strings.TrimSpace(string(output)) == "no image" {
		return nil, nil
	}

	f, err := os.Open(tmpFile)
	if err != nil {
		return nil, fmt.Errorf("failed to open clipboard image: %w", err)
	}
	defer f.Close()
	data, err := readImageBytes(f)
	if err != nil {
		return nil, fmt.Errorf("failed to read clipboard image: %w", err)
	}

	return newClipboardImage(data)
}

func readClipboardTextMacOS() (string, error) {
	out, _, truncated, err := runBoundedCommand(clipboardTimeout, maxTextPasteSize, "pbpaste")
	if truncated {
		return "", fmt.Errorf("clipboard text too large (max %d bytes)", maxTextPasteSize)
	}
	if err != nil {
		return "", nil
	}
	return string(out), nil
}

func findWSLPowerShell() string {
	if path, err := exec.LookPath("powershell.exe"); err == nil {
		return path
	}
	if info, err := os.Stat(defaultWSLPowerSh); err == nil && !info.IsDir() {
		return defaultWSLPowerSh
	}
	return ""
}

func findWindowsPowerShell() string {
	for _, name := range []string{"powershell.exe", "powershell", "pwsh.exe", "pwsh"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

type clipboardExecError struct {
	err    error
	stderr string
}

func (e clipboardExecError) Error() string {
	if e.stderr != "" {
		return fmt.Sprintf("failed to read clipboard: %s (%v)", e.stderr, e.err)
	}
	return fmt.Sprintf("failed to read clipboard: %v", e.err)
}

func (e clipboardExecError) Unwrap() error { return e.err }

func readClipboardPowerShell(bin string) (*core.Attachment, string, error) {
	b64Limit := base64.StdEncoding.EncodedLen(maxInputSize) + 1024
	out, stderr, truncated, err := runBoundedCommand(
		powershellTimeout, b64Limit,
		bin, "-NoLogo", "-NoProfile", "-NonInteractive", "-STA", "-EncodedCommand", encodePowerShellCommand(windowsClipboardScript),
	)
	if truncated {
		return nil, "", fmt.Errorf("clipboard image input too large (max %d bytes)", maxInputSize)
	}
	if err != nil {
		return nil, "", clipboardExecError{err: err, stderr: stderr}
	}
	data, mediaType, err := parsePowerShellClipboardOutput(string(out))
	if err != nil || len(data) == 0 {
		return nil, "", err
	}
	if mediaType == "text/plain" {
		return nil, string(data), nil
	}
	att, err := newClipboardImageWithType(data, mediaType)
	return att, "", err
}

func readClipboardLinuxNative() (*core.Attachment, string, bool, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if wlPaste, err := exec.LookPath("wl-paste"); err == nil {
			typesOut, _, _, listErr := runBoundedCommand(clipboardTimeout, 64*1024, wlPaste, "--list-types")
			if listErr != nil {
				return nil, "", true, nil
			}
			if mime := pickClipboardImageMIME(string(typesOut)); mime != "" {
				data, _, truncated, readErr := runBoundedCommand(clipboardTimeout, maxInputSize, wlPaste, "--no-newline", "--type", mime)
				if truncated {
					return nil, "", true, fmt.Errorf("clipboard image input too large (max %d bytes)", maxInputSize)
				}
				if readErr != nil {
					return nil, "", true, nil
				}
				att, err := newClipboardImageWithType(data, mime)
				return att, "", true, err
			}
			textOut, _, truncated, readErr := runBoundedCommand(clipboardTimeout, maxTextPasteSize, wlPaste, "--no-newline")
			if truncated {
				return nil, "", true, fmt.Errorf("clipboard text too large (max %d bytes)", maxTextPasteSize)
			}
			if readErr == nil && len(textOut) > 0 {
				return nil, string(textOut), true, nil
			}
			return nil, "", true, nil
		}
	}
	if xclip, err := exec.LookPath("xclip"); err == nil {
		targetsOut, _, _, listErr := runBoundedCommand(clipboardTimeout, 64*1024, xclip, "-selection", "clipboard", "-t", "TARGETS", "-o")
		mime := "image/png"
		if listErr == nil {
			mime = pickClipboardImageMIME(string(targetsOut))
		}
		if mime != "" {
			data, _, truncated, readErr := runBoundedCommand(clipboardTimeout, maxInputSize, xclip, "-selection", "clipboard", "-t", mime, "-o")
			if truncated {
				return nil, "", true, fmt.Errorf("clipboard image input too large (max %d bytes)", maxInputSize)
			}
			if readErr == nil && len(data) > 0 {
				att, err := newClipboardImageWithType(data, mime)
				return att, "", true, err
			}
		}
		target := "UTF8_STRING"
		if listErr == nil {
			target = pickX11TextTarget(string(targetsOut))
		}
		var textOut []byte
		var truncated bool
		var readErr error
		if target != "" {
			textOut, _, truncated, readErr = runBoundedCommand(clipboardTimeout, maxTextPasteSize, xclip, "-selection", "clipboard", "-t", target, "-o")
			if truncated {
				return nil, "", true, fmt.Errorf("clipboard text too large (max %d bytes)", maxTextPasteSize)
			}
		}
		if target == "" || readErr != nil {
			textOut, _, truncated, readErr = runBoundedCommand(clipboardTimeout, maxTextPasteSize, xclip, "-selection", "clipboard", "-o")
			if truncated {
				return nil, "", true, fmt.Errorf("clipboard text too large (max %d bytes)", maxTextPasteSize)
			}
		}
		if readErr == nil && len(textOut) > 0 {
			return nil, string(textOut), true, nil
		}
		return nil, "", true, nil
	}
	if xsel, err := exec.LookPath("xsel"); err == nil {
		textOut, _, truncated, readErr := runBoundedCommand(clipboardTimeout, maxTextPasteSize, xsel, "--clipboard", "--output")
		if truncated {
			return nil, "", true, fmt.Errorf("clipboard text too large (max %d bytes)", maxTextPasteSize)
		}
		if readErr == nil && len(textOut) > 0 {
			return nil, string(textOut), true, nil
		}
		return nil, "", true, nil
	}
	return nil, "", false, nil
}

func readClipboardWSLWithFallback(
	ps string,
	psReader func(bin string) (*core.Attachment, string, error),
	nativeReader func() (*core.Attachment, string, bool, error),
) (*core.Attachment, string, error) {
	att, text, err := psReader(ps)
	if err == nil {
		return att, text, nil
	}
	var execErr clipboardExecError
	if errors.As(err, &execErr) {
		if nativeAtt, nativeText, tried, nativeErr := nativeReader(); tried {
			return nativeAtt, nativeText, nativeErr
		}
	}
	return nil, "", err
}

func readClipboardLinux() (*core.Attachment, string, error) {
	if IsWSL() {
		if ps := findWSLPowerShell(); ps != "" {
			return readClipboardWSLWithFallback(ps, readClipboardPowerShell, readClipboardLinuxNative)
		}
	}
	att, text, tried, err := readClipboardLinuxNative()
	if tried || err != nil {
		return att, text, err
	}
	if IsWSL() {
		return nil, "", fmt.Errorf("clipboard paste requires powershell.exe (WSL interop), wl-paste, or xclip")
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		return nil, "", fmt.Errorf("clipboard paste requires wl-paste (wl-clipboard) or xclip")
	}
	return nil, "", fmt.Errorf("clipboard paste requires xclip (or wl-paste on Wayland)")
}

func readClipboardWindows() (*core.Attachment, string, error) {
	ps := findWindowsPowerShell()
	if ps == "" {
		return nil, "", fmt.Errorf("clipboard paste requires PowerShell")
	}
	return readClipboardPowerShell(ps)
}

// ReadClipboardContent reads an image from the clipboard when available, or
// falls back to plain clipboard text so a single shortcut can paste either.
func ReadClipboardContent() (*core.Attachment, string, error) {
	switch runtime.GOOS {
	case "darwin":
		att, err := readClipboardMacOS()
		if err != nil || att != nil {
			return att, "", err
		}
		text, err := readClipboardTextMacOS()
		return nil, text, err
	case "linux":
		return readClipboardLinux()
	case "windows":
		return readClipboardWindows()
	default:
		return nil, "", fmt.Errorf("clipboard not supported on %s", runtime.GOOS)
	}
}
