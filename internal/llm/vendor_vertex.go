package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/genai-io/san/internal/infra/secret"
)

const (
	googleCloudProjectEnv  = "GOOGLE_CLOUD_PROJECT"
	googleADCPathEnv       = "GOOGLE_APPLICATION_CREDENTIALS"
	vertexHintADCReady     = "Google ADC detected. Enter your GCP project ID. Region defaults to global."
	vertexHintNeedsADC     = "Uses Google ADC — run `gcloud auth application-default login` (or set GOOGLE_APPLICATION_CREDENTIALS). Region defaults to global."
	vertexLoginUnavailable = "gcloud is not installed; run `gcloud auth application-default login` or set GOOGLE_APPLICATION_CREDENTIALS"
)

var (
	lookPathGcloud = func() (string, error) { return exec.LookPath("gcloud") }
	runGcloudLogin = defaultRunGcloudLogin
	hasLocalUI     = defaultHasLocalUI
)

// HasVertexADC reports whether local Google Application Default Credentials
// exist (without probing the GCE metadata network endpoint).
func HasVertexADC() bool {
	if strings.TrimSpace(os.Getenv("GCE_METADATA_HOST")) != "" {
		return true
	}
	raw, err := readVertexADCFile()
	if err != nil {
		return false
	}
	var obj map[string]any
	return json.Unmarshal(raw, &obj) == nil && len(obj) > 0
}

// ResolveVertexProject returns the GCP project ID for a Vertex auth method:
// vendor env/secret, GOOGLE_CLOUD_PROJECT, GCLOUD_PROJECT, CLOUDSDK_CORE_PROJECT,
// ADC JSON (quota_project_id / project_id), then gcloud's active config.
func ResolveVertexProject(primaryEnv string) string {
	if primaryEnv != "" {
		if v := strings.TrimSpace(secret.Resolve(primaryEnv)); v != "" {
			return v
		}
	}
	if primaryEnv != googleCloudProjectEnv {
		if v := strings.TrimSpace(secret.Resolve(googleCloudProjectEnv)); v != "" {
			return v
		}
	}
	for _, env := range []string{"GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
	}
	if v := projectFromADC(); v != "" {
		return v
	}
	return projectFromGcloudConfig()
}

// VertexHint returns a context-aware hint for the Vertex credential form.
func VertexHint() string {
	if HasVertexADC() {
		return vertexHintADCReady
	}
	return vertexHintNeedsADC
}

func vertexEnvResolver(primaryProjectEnv string) func(string) string {
	return func(name string) string {
		if name == primaryProjectEnv {
			return ResolveVertexProject(primaryProjectEnv)
		}
		return secret.Resolve(name)
	}
}

func vertexADCPath() string {
	if p := strings.TrimSpace(os.Getenv(googleADCPathEnv)); p != "" {
		return p
	}
	const filename = "application_default_credentials.json"
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "gcloud", filename)
		}
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "gcloud", filename)
}

func readVertexADCFile() ([]byte, error) {
	path := vertexADCPath()
	if path == "" {
		return nil, os.ErrNotExist
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(path)
}

func projectFromADC() string {
	raw, err := readVertexADCFile()
	if err != nil {
		return ""
	}
	var doc struct {
		QuotaProjectID string `json:"quota_project_id"`
		ProjectID      string `json:"project_id"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	if v := strings.TrimSpace(doc.QuotaProjectID); v != "" {
		return v
	}
	return strings.TrimSpace(doc.ProjectID)
}

func gcloudConfigDir() string {
	if dir := strings.TrimSpace(os.Getenv("CLOUDSDK_CONFIG")); dir != "" {
		return dir
	}
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "gcloud")
		}
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "gcloud")
}

func projectFromGcloudConfig() string {
	dir := gcloudConfigDir()
	if dir == "" {
		return ""
	}
	active := strings.TrimSpace(os.Getenv("CLOUDSDK_ACTIVE_CONFIG_NAME"))
	if active == "" {
		if raw, err := os.ReadFile(filepath.Join(dir, "active_config")); err == nil {
			active = strings.TrimSpace(string(raw))
		}
	}
	if active == "" {
		active = "default"
	}
	// Reject path separators in active config name.
	if strings.ContainsAny(active, `/\`) || active == "." || active == ".." {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, "configurations", "config_"+active))
	if err != nil {
		return ""
	}
	return parseGcloudCoreProject(raw)
}

func parseGcloudCoreProject(raw []byte) string {
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		if section != "core" {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.ToLower(strings.TrimSpace(key)) == "project" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func defaultHasLocalUI() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func canInteractiveGcloudLogin() bool {
	if strings.TrimSpace(os.Getenv(googleADCPathEnv)) != "" {
		return false
	}
	if !hasLocalUI() {
		return false
	}
	_, err := lookPathGcloud()
	return err == nil
}

func defaultRunGcloudLogin(ctx context.Context, gcloudPath string) error {
	cmd := exec.CommandContext(ctx, gcloudPath, "auth", "application-default", "login", "--quiet")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if msg := lastNonEmptyLine(string(out)); msg != "" {
			return fmt.Errorf("gcloud: %s", msg)
		}
		return err
	}
	return nil
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

type vertexAuthenticator struct{}

func (vertexAuthenticator) Login(ctx context.Context, onPrompt func(LoginPrompt)) error {
	gcloudPath, err := lookPathGcloud()
	if err != nil {
		return errors.New(vertexLoginUnavailable)
	}
	if onPrompt != nil {
		onPrompt(LoginPrompt{})
	}
	return runGcloudLogin(ctx, gcloudPath)
}

// Logout is a no-op: San must not revoke system-wide gcloud ADC credentials
// shared with other tools when disconnecting a Vertex provider.
func (vertexAuthenticator) Logout() error { return nil }

func (vertexAuthenticator) HasCredentials() bool { return HasVertexADC() }

func (vertexAuthenticator) InteractiveLoginAvailable() bool {
	return !HasVertexADC() && canInteractiveGcloudLogin()
}

var _ Authenticator = vertexAuthenticator{}
var _ interactiveAvailability = vertexAuthenticator{}
