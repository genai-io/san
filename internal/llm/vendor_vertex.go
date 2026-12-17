package llm

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/genai-io/san/internal/infra/secret"
)

const (
	googleCloudProjectEnv = "GOOGLE_CLOUD_PROJECT"
	googleADCPathEnv      = "GOOGLE_APPLICATION_CREDENTIALS"
	vertexHintADCReady    = "Google ADC detected. Enter your GCP project ID. Region defaults to global."
	vertexHintNeedsADC    = "Uses Google ADC — run `gcloud auth application-default login` (or set GOOGLE_APPLICATION_CREDENTIALS). Region defaults to global."
)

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

func defaultGcloudDir() string {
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

func vertexADCPath() string {
	if p := strings.TrimSpace(os.Getenv(googleADCPathEnv)); p != "" {
		return p
	}
	dir := defaultGcloudDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "application_default_credentials.json")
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
	return defaultGcloudDir()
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
