package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	stdimage "image"
	"image/png"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

const windowsClipboardWriteScript = `
$ProgressPreference = 'SilentlyContinue'
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$b64 = [Console]::In.ReadToEnd().Trim()
$bytes = [Convert]::FromBase64String($b64)
$ms = New-Object System.IO.MemoryStream(,$bytes)
try {
  $img = [System.Drawing.Image]::FromStream($ms)
  try {
    for ($i = 0; $i -lt 3; $i++) {
      try {
        [System.Windows.Forms.Clipboard]::SetImage($img)
        break
      } catch [System.Runtime.InteropServices.ExternalException] {
        if ($i -eq 2) { throw }
        Start-Sleep -Milliseconds 60
      }
    }
  } finally {
    $img.Dispose()
  }
} finally {
  $ms.Dispose()
}
`

// CopyFileToClipboard copies an image file as PNG pixels into the OS clipboard
// so the user can paste it directly into chat apps, slides, or design tools.
func CopyFileToClipboard(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("image path is empty")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	raw, err := readImageBytes(f)
	if err != nil {
		return err
	}
	pngBytes, err := ensurePNGBytes(raw)
	if err != nil {
		return err
	}
	return copyPNGToClipboard(pngBytes)
}

func ensurePNGBytes(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("invalid image: empty data")
	}
	if len(raw) > maxInputSize {
		return nil, fmt.Errorf("image input too large (max %d bytes)", maxInputSize)
	}
	cfg, format, err := stdimage.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid image: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, fmt.Errorf("image dimensions %dx%d exceed %d pixels", cfg.Width, cfg.Height, maxPixels)
	}
	if format == "png" {
		return raw, nil
	}
	img, _, err := stdimage.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decoding image: %w", err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encoding png: %w", err)
	}
	return buf.Bytes(), nil
}

func copyPNGPowerShell(bin string, pngBytes []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), powershellTimeout)
	defer cancel()
	cmd := exec.CommandContext(
		ctx, bin,
		"-NoLogo", "-NoProfile", "-NonInteractive", "-STA",
		"-EncodedCommand", encodePowerShellCommand(windowsClipboardWriteScript),
	)
	cmd.Stdin = strings.NewReader(base64.StdEncoding.EncodeToString(pngBytes))
	errBuf := &cappedBuffer{limit: maxStderrCapture}
	cmd.Stderr = errBuf
	if err := cmd.Run(); err != nil {
		if msg := summarizeCommandStderr(errBuf.buf.String()); msg != "" {
			return fmt.Errorf("powershell clipboard copy failed: %s (%v)", msg, err)
		}
		return fmt.Errorf("powershell clipboard copy failed: %w", err)
	}
	return nil
}

func copyPNGLinuxNative(pngBytes []byte) (bool, error) {
	// Both wl-copy and xclip fork background processes to own the clipboard
	// selection. Leave Stdout/Stderr nil (os.DevNull) so cmd.Run does not wait
	// on inherited pipe EOF from the forked selection owner.
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if wlCopy, err := exec.LookPath("wl-copy"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, wlCopy, "--type", "image/png")
			cmd.Stdin = bytes.NewReader(pngBytes)
			if err := cmd.Run(); err != nil {
				return true, fmt.Errorf("wl-copy failed: %w", err)
			}
			return true, nil
		}
	}
	if xclip, err := exec.LookPath("xclip"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, xclip, "-selection", "clipboard", "-t", "image/png", "-i")
		cmd.Stdin = bytes.NewReader(pngBytes)
		if err := cmd.Run(); err != nil {
			return true, fmt.Errorf("xclip failed: %w", err)
		}
		return true, nil
	}
	return false, nil
}

func copyPNGToClipboard(pngBytes []byte) error {
	switch runtime.GOOS {
	case "darwin":
		tmp, err := os.CreateTemp("", "san-clip-*.png")
		if err != nil {
			return err
		}
		tmpPath := tmp.Name()
		defer func() { _ = os.Remove(tmpPath) }()
		if _, err := tmp.Write(pngBytes); err != nil {
			_ = tmp.Close()
			return err
		}
		if err := tmp.Close(); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
		defer cancel()
		// Pass the path via argv rather than interpolating into AppleScript source.
		cmd := exec.CommandContext(ctx, "osascript",
			"-e", "on run argv",
			"-e", "set the clipboard to (read (POSIX file (item 1 of argv)) as «class PNGf»)",
			"-e", "end run",
			"--", tmpPath,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("osascript clipboard copy failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil

	case "windows":
		ps := findWindowsPowerShell()
		if ps == "" {
			return fmt.Errorf("clipboard copy requires PowerShell")
		}
		return copyPNGPowerShell(ps, pngBytes)

	default:
		if IsWSL() {
			if ps := findWSLPowerShell(); ps != "" {
				if err := copyPNGPowerShell(ps, pngBytes); err == nil {
					return nil
				} else if tried, nativeErr := copyPNGLinuxNative(pngBytes); tried {
					return nativeErr
				} else {
					return err
				}
			}
		}
		if tried, err := copyPNGLinuxNative(pngBytes); tried {
			return err
		}
		return fmt.Errorf("no clipboard utility found (install wl-copy or xclip)")
	}
}
