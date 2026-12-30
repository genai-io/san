package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/catalog"
	"github.com/genai-io/sdk-go/pkg/ai/endpoint"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/secret"
)

const (
	googleCloudProjectEnv     = "GOOGLE_CLOUD_PROJECT"
	anthropicVertexProjectEnv = "ANTHROPIC_VERTEX_PROJECT_ID"
	googleCloudLocationEnv    = "GOOGLE_CLOUD_LOCATION"
	cloudMLRegionEnv          = "CLOUD_ML_REGION"
	googleADCPathEnv          = "GOOGLE_APPLICATION_CREDENTIALS"
	vertexHintADCReady        = "Google ADC detected. Enter your GCP project ID. Region defaults to global."
	vertexHintNeedsADC        = "Uses Google ADC — run `gcloud auth application-default login` (or set GOOGLE_APPLICATION_CREDENTIALS). Region defaults to global."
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
	if v := vertexProjectFromEnv(primaryEnv); v != "" {
		return v
	}
	if v := envOrSecret(primaryEnv, googleCloudProjectEnv, anthropicVertexProjectEnv); v != "" {
		return v
	}
	if v := projectFromADC(); v != "" {
		return v
	}
	return projectFromGcloudConfig()
}

func vertexProjectFromEnv(primaryEnv string) string {
	if v := firstEnv(primaryEnv, googleCloudProjectEnv, anthropicVertexProjectEnv, "GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT"); v != "" {
		return v
	}
	if strings.TrimSpace(os.Getenv(googleADCPathEnv)) != "" {
		return projectFromADC()
	}
	return ""
}

func firstEnv(names ...string) string {
	for _, name := range names {
		if name == "" {
			continue
		}
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

func envOrSecret(names ...string) string {
	if v := firstEnv(names...); v != "" {
		return v
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if v := strings.TrimSpace(secret.Resolve(name)); v != "" {
			return v
		}
	}
	return ""
}

func VertexHint() string {
	if HasVertexADC() {
		return vertexHintADCReady
	}
	return vertexHintNeedsADC
}

func vertexEnvResolver(primaryProjectEnv string) func(string) string {
	return func(name string) string {
		switch name {
		case primaryProjectEnv, googleCloudProjectEnv, anthropicVertexProjectEnv:
			return ResolveVertexProject(primaryProjectEnv)
		case googleCloudLocationEnv:
			return envOrSecret(googleCloudLocationEnv, cloudMLRegionEnv)
		case cloudMLRegionEnv:
			return envOrSecret(cloudMLRegionEnv, googleCloudLocationEnv)
		default:
			return secret.Resolve(name)
		}
	}
}

type vertexProvider struct {
	google    *vendorProvider
	anthropic *vendorProvider
}

func newVertexProvider(_ context.Context) (Provider, error) {
	googleVendor, ok := catalog.Find("google-vertex")
	if !ok {
		return nil, fmt.Errorf("llm: no catalog vendor %q", "google-vertex")
	}
	anthropicVendor, hasAnthropic := catalog.Find("anthropic-vertex")

	lookup := vertexEnvResolver(googleCloudProjectEnv)
	googleVertexCfg, err := googleVendor.VertexFromEnv(lookup)
	if err != nil {
		return nil, fmt.Errorf("llm: %w", err)
	}
	googleBaseURL, err := googleVendor.BaseURLFromEnv(secret.Resolve)
	if err != nil {
		return nil, fmt.Errorf("llm: %w", err)
	}
	name := providerKey(Google, AuthVertex)
	gp := newVendorProvider(name, googleVendor, endpoint.Config{
		BaseURL: googleBaseURL,
		Vertex:  googleVertexCfg,
	})

	var ap *vendorProvider
	if hasAnthropic {
		anthropicVertexCfg, err := anthropicVendor.VertexFromEnv(lookup)
		if err != nil {
			return nil, fmt.Errorf("llm: %w", err)
		}
		anthropicBaseURL, err := anthropicVendor.BaseURLFromEnv(secret.Resolve)
		if err != nil {
			return nil, fmt.Errorf("llm: %w", err)
		}
		ap = newVendorProvider(name, anthropicVendor, endpoint.Config{
			BaseURL: anthropicBaseURL,
			Vertex:  anthropicVertexCfg,
		})
	}
	return &vertexProvider{google: gp, anthropic: ap}, nil
}

func (p *vertexProvider) Name() string { return providerKey(Google, AuthVertex) }

func (p *vertexProvider) forModel(modelID string) *vendorProvider {
	if p.anthropic != nil {
		if _, ok := p.anthropic.models.lineup.find(modelID); ok {
			return p.anthropic
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(modelID)), "claude") {
			return p.anthropic
		}
	}
	return p.google
}

func (p *vertexProvider) Client(modelID string, headers map[string]string) (*ai.Client, error) {
	return p.forModel(modelID).Client(modelID, headers)
}

func (p *vertexProvider) client(ctx context.Context, modelID string, headers map[string]string) (*ai.Client, error) {
	return p.forModel(modelID).client(ctx, modelID, headers)
}

func (p *vertexProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	googleModels, googleErr := p.google.ListModels(ctx)
	if isAuthError(googleErr) {
		return nil, googleErr
	}
	var anthropicModels []ModelInfo
	var anthropicErr error
	if p.anthropic != nil {
		anthropicModels, anthropicErr = p.anthropic.ListModels(ctx)
		if isAuthError(anthropicErr) {
			return nil, anthropicErr
		}
	}
	if googleErr != nil && (p.anthropic == nil || anthropicErr != nil) {
		return nil, googleErr
	}
	seen := make(map[string]struct{}, len(googleModels)+len(anthropicModels))
	out := make([]ModelInfo, 0, len(googleModels)+len(anthropicModels))
	for _, list := range [][]ModelInfo{googleModels, anthropicModels} {
		for _, m := range list {
			if _, ok := seen[m.ID]; ok {
				continue
			}
			seen[m.ID] = struct{}{}
			out = append(out, m)
		}
	}
	return out, nil
}

func (p *vertexProvider) ThinkingEfforts(model string) []string {
	return p.forModel(model).ThinkingEfforts(model)
}

func (p *vertexProvider) DefaultThinkingEffort(model string) string {
	return p.forModel(model).DefaultThinkingEffort(model)
}

func (p *vertexProvider) SupportsImages(model string) bool {
	return p.forModel(model).SupportsImages(model)
}

func (p *vertexProvider) FetchModelLimits(ctx context.Context, modelID string) (contextWindow, maxOutput int, err error) {
	return p.forModel(modelID).FetchModelLimits(ctx, modelID)
}

func (p *vertexProvider) TurnHeaders(msgs []core.Message) map[string]string {
	return p.google.TurnHeaders(msgs)
}

var (
	_ Provider               = (*vertexProvider)(nil)
	_ contextClientProvider  = (*vertexProvider)(nil)
	_ ThinkingEffortProvider = (*vertexProvider)(nil)
	_ ImageSupportProvider   = (*vertexProvider)(nil)
	_ ModelLimitsFetcher     = (*vertexProvider)(nil)
	_ TurnHeaderProvider     = (*vertexProvider)(nil)
)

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
