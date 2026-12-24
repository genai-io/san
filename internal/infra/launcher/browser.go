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
func OpenURL(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", "", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}
