package launcher

import (
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// FileURL converts a local filesystem path into an RFC 8089 file:// URI.
func FileURL(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	slashed := filepath.ToSlash(path)
	if strings.HasPrefix(slashed, "//") {
		rest := strings.TrimPrefix(slashed, "//")
		if host, p, ok := strings.Cut(rest, "/"); ok && host != "" {
			return (&url.URL{Scheme: "file", Host: host, Path: "/" + p}).String()
		}
	}
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

// OpenURL launches the OS default handler for a URL without blocking the
// caller. It is best-effort: sign-in flows call it as a convenience and still
// show the URL, because there is no handler to launch on a headless box or
// over SSH.
func OpenURL(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		// rundll32 invokes ShellExecute directly without cmd.exe metacharacter parsing.
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return startDetached(cmd)
}

// RevealInFileManager opens the OS file manager (Finder on macOS, Explorer on
// Windows, xdg-open on Linux) with path selected or its parent folder opened.
func RevealInFileManager(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", "-R", path)
	case "windows":
		cmd = exec.Command("explorer", "/select,"+path)
	default:
		cmd = exec.Command("xdg-open", filepath.Dir(path))
	}
	return startDetached(cmd)
}

func startDetached(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// FileManagerLabel returns the platform-native short label ("Finder", "Explorer",
// or "Folder") for UI controls that call RevealInFileManager.
func FileManagerLabel() string {
	switch runtime.GOOS {
	case "darwin":
		return "Finder"
	case "windows":
		return "Explorer"
	default:
		return "Folder"
	}
}
