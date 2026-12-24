package image

import (
	"bytes"
	"fmt"
	stdimage "image"
	"image/png"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// CopyFileToClipboard copies an image file as PNG pixels into the OS clipboard
// so the user can paste it directly into chat apps, slides, or design tools.
func CopyFileToClipboard(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("image path is empty")
	}
	raw, err := os.ReadFile(path)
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
	_, format, err := stdimage.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid image: %w", err)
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
		// Pass the path via argv rather than interpolating into AppleScript source.
		cmd := exec.Command("osascript",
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
		script := `Add-Type -AssemblyName System.Windows.Forms; $img = [System.Drawing.Image]::FromFile($args[0]); try { [System.Windows.Forms.Clipboard]::SetImage($img) } finally { $img.Dispose() }`
		cmd := exec.Command("powershell", "-NoProfile", "-STA", "-Command", script, tmpPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("powershell clipboard copy failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil

	default:
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			if wlCopy, err := exec.LookPath("wl-copy"); err == nil {
				cmd := exec.Command(wlCopy, "--type", "image/png")
				cmd.Stdin = bytes.NewReader(pngBytes)
				if out, err := cmd.CombinedOutput(); err != nil {
					return fmt.Errorf("wl-copy failed: %v (%s)", err, strings.TrimSpace(string(out)))
				}
				return nil
			}
		}
		if xclip, err := exec.LookPath("xclip"); err == nil {
			cmd := exec.Command(xclip, "-selection", "clipboard", "-t", "image/png", "-i")
			cmd.Stdin = bytes.NewReader(pngBytes)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("xclip failed: %v (%s)", err, strings.TrimSpace(string(out)))
			}
			return nil
		}
		return fmt.Errorf("no clipboard utility found (install wl-copy or xclip)")
	}
}
