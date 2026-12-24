package llm

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const (
	imageDiscoverTimeout = 6 * time.Second
)

type imageModelCacheFile struct {
	Providers map[string]imageProviderCache `json:"providers,omitempty"`
}

type imageProviderCache struct {
	CachedAt time.Time         `json:"cachedAt"`
	Models   []ImageModelEntry `json:"models,omitempty"`
}

var imageCacheMu sync.RWMutex

func imageModelCachePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(confdir.Dir(home), "cache", "image-models.json")
}

func loadImageModelCache() imageModelCacheFile {
	imageCacheMu.RLock()
	defer imageCacheMu.RUnlock()
	p := imageModelCachePath()
	if p == "" {
		return imageModelCacheFile{}
	}
	var f imageModelCacheFile
	_ = atomicfile.ReadJSON(p, &f)
	return f
}

func saveImageModelCache(f imageModelCacheFile) error {
	imageCacheMu.Lock()
	defer imageCacheMu.Unlock()
	p := imageModelCachePath()
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return atomicfile.WriteJSON(p, f, 0o600)
}

// RemoveCachedImageModels clears cached image models for a disconnected provider.
func RemoveCachedImageModels(provider ProviderID, auth AuthMethod) {
	key := providerKey(provider, auth)
	existing := loadImageModelCache()
	if len(existing.Providers) == 0 {
		return
	}
	if _, ok := existing.Providers[key]; !ok {
		return
	}
	delete(existing.Providers, key)
	_ = saveImageModelCache(existing)
}

// RefreshImageModelsForProvider dynamically queries one provider's live image
// models (called on provider Connect or Refresh in /models) and saves them to
// ~/.san/cache/image-models.json.
func RefreshImageModelsForProvider(ctx context.Context, provider ProviderID, auth AuthMethod) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, imageDiscoverTimeout)
	defer cancel()

	client := &http.Client{Timeout: imageDiscoverTimeout}
	key := providerKey(provider, auth)

	var (
		models []ImageModelEntry
		err    error
	)
	switch key {
	case "openai:api_key":
		apiKey := secret.Resolve("OPENAI_API_KEY")
		if apiKey == "" {
			return 0, nil
		}
		base := cmp.Or(secret.Resolve("OPENAI_BASE_URL"), "https://api.openai.com/v1")
		models, err = discoverOpenAIImageModels(ctx, client, base, apiKey)
	case "google:api_key":
		apiKey := cmp.Or(secret.Resolve("GOOGLE_API_KEY"), secret.Resolve("GEMINI_API_KEY"))
		if apiKey == "" {
			return 0, nil
		}
		base := cmp.Or(secret.Resolve("GOOGLE_BASE_URL"), secret.Resolve("GEMINI_BASE_URL"), "https://generativelanguage.googleapis.com")
		models, err = discoverGoogleImageModels(ctx, client, base, apiKey)
	default:
		return 0, nil
	}
	if err != nil || len(models) == 0 {
		return 0, err
	}

	existing := loadImageModelCache()
	if existing.Providers == nil {
		existing.Providers = make(map[string]imageProviderCache)
	}
	existing.Providers[key] = imageProviderCache{
		CachedAt: time.Now(),
		Models:   models,
	}
	_ = saveImageModelCache(existing)
	return len(models), nil
}

// RefreshImageModels dynamically queries connected providers (OpenAI /v1/models,
// Google /v1beta/models, OpenRouter /api/v1/models) and updates
// ~/.san/cache/image-models.json. Individual provider errors are ignored so a
// single unreachable endpoint never blocks the rest.
func RefreshImageModels(ctx context.Context, _ *Store, _ *setting.Data) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, imageDiscoverTimeout)
	defer cancel()

	client := &http.Client{Timeout: imageDiscoverTimeout}
	existing := loadImageModelCache()
	if existing.Providers == nil {
		existing.Providers = make(map[string]imageProviderCache)
	}

	var (
		mu      sync.Mutex
		updated int
		wg      sync.WaitGroup
	)
	run := func(key string, fn func() ([]ImageModelEntry, error)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			models, err := fn()
			if err != nil || len(models) == 0 {
				return
			}
			mu.Lock()
			existing.Providers[key] = imageProviderCache{
				CachedAt: time.Now(),
				Models:   models,
			}
			updated += len(models)
			mu.Unlock()
		}()
	}

	if key := secret.Resolve("OPENAI_API_KEY"); key != "" {
		base := cmp.Or(secret.Resolve("OPENAI_BASE_URL"), "https://api.openai.com/v1")
		run("openai:api_key", func() ([]ImageModelEntry, error) {
			return discoverOpenAIImageModels(ctx, client, base, key)
		})
	}
	if key := cmp.Or(secret.Resolve("GOOGLE_API_KEY"), secret.Resolve("GEMINI_API_KEY")); key != "" {
		base := cmp.Or(secret.Resolve("GOOGLE_BASE_URL"), secret.Resolve("GEMINI_BASE_URL"), "https://generativelanguage.googleapis.com")
		run("google:api_key", func() ([]ImageModelEntry, error) {
			return discoverGoogleImageModels(ctx, client, base, key)
		})
	}
	if key := secret.Resolve("OPENROUTER_API_KEY"); key != "" {
		base := cmp.Or(secret.Resolve("OPENROUTER_BASE_URL"), "https://openrouter.ai/api/v1")
		run("openrouter", func() ([]ImageModelEntry, error) {
			return discoverOpenRouterImageModels(ctx, client, base, key)
		})
	}

	wg.Wait()
	if updated > 0 {
		_ = saveImageModelCache(existing)
	}
	return updated, nil
}

func discoverOpenAIImageModels(ctx context.Context, client *http.Client, baseURL, apiKey string) ([]ImageModelEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		return nil, nil
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		return nil, err
	}
	var out []ImageModelEntry
	for _, m := range payload.Data {
		id := strings.TrimSpace(m.ID)
		if !isImageGenModelID(id) {
			continue
		}
		out = append(out, ImageModelEntry{
			Ref:                "openai:api_key/" + id,
			Provider:           "openai:api_key",
			ModelID:            id,
			Name:               formatImageModelDisplayName(id, ""),
			API:                ai.APIOpenAIImages,
			SupportsReferences: !strings.HasPrefix(strings.ToLower(id), "dall-e-3"),
		})
	}
	sortImageModels(out)
	return out, nil
}

func discoverGoogleImageModels(ctx context.Context, client *http.Client, baseURL, apiKey string) ([]ImageModelEntry, error) {
	base := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(base, "/v1beta/models") {
		base += "/v1beta/models"
	}
	var out []ImageModelEntry
	for pageToken := ""; ; {
		q := "pageSize=1000"
		if pageToken != "" {
			q += "&pageToken=" + url.QueryEscape(pageToken)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+q, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("x-goog-api-key", apiKey)
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		var page struct {
			Models []struct {
				Name                       string   `json:"name"`
				DisplayName                string   `json:"displayName"`
				SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		err = json.NewDecoder(res.Body).Decode(&page)
		_ = res.Body.Close()
		if err != nil || res.StatusCode >= 400 {
			break
		}
		for _, m := range page.Models {
			id := strings.TrimPrefix(strings.TrimSpace(m.Name), "models/")
			if !slices.Contains(m.SupportedGenerationMethods, "generateContent") {
				continue
			}
			if !isImageGenModelID(id) {
				continue
			}
			out = append(out, ImageModelEntry{
				Ref:                "google:api_key/" + id,
				Provider:           "google:api_key",
				ModelID:            id,
				Name:               formatImageModelDisplayName(id, m.DisplayName),
				API:                ai.APIGoogleGenAI,
				SupportsReferences: true,
			})
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	sortImageModels(out)
	return out, nil
}

func discoverOpenRouterImageModels(ctx context.Context, client *http.Client, baseURL, apiKey string) ([]ImageModelEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		return nil, nil
	}
	var payload struct {
		Data []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			Architecture struct {
				InputModalities  []string `json:"input_modalities"`
				OutputModalities []string `json:"output_modalities"`
			} `json:"architecture"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		return nil, err
	}
	var out []ImageModelEntry
	for _, m := range payload.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || strings.Contains(id, ":batch") {
			continue
		}
		if !slices.Contains(m.Architecture.OutputModalities, "image") {
			continue
		}
		if isNonImageGenID(id) {
			continue
		}
		api := inferOpenRouterImageAPI(id)
		if slices.Contains(m.Architecture.OutputModalities, "text") {
			api = ai.APIOpenRouterChatImages
		}
		out = append(out, ImageModelEntry{
			Ref:                "openrouter/" + id,
			Provider:           "openrouter",
			ModelID:            id,
			Name:               formatImageModelDisplayName(id, m.Name),
			API:                api,
			SupportsReferences: slices.Contains(m.Architecture.InputModalities, "image"),
		})
	}
	sortImageModels(out)
	return out, nil
}

// isImageGenModelID identifies image-generation models from provider model listings.
func isImageGenModelID(id string) bool {
	lower := strings.ToLower(strings.TrimSpace(id))
	if lower == "" || isNonImageGenID(lower) {
		return false
	}
	// Strip vendor namespace prefix if present ("google/gemini-3.1-flash-image").
	bare := lower
	if _, after, ok := strings.Cut(bare, "/"); ok {
		bare = after
	}
	switch {
	case strings.HasPrefix(bare, "gpt-image"):
		return true
	case strings.HasPrefix(bare, "dall-e"):
		return true
	case strings.HasPrefix(bare, "gemini-") && (strings.Contains(bare, "image") || strings.Contains(bare, "nano-banana")):
		return true
	case strings.Contains(bare, "flux"):
		return true
	case strings.HasPrefix(bare, "qwen-image"), strings.HasPrefix(bare, "z-image"), strings.HasPrefix(bare, "wan") && strings.Contains(bare, "image"):
		return true
	case strings.HasPrefix(bare, "seedream"), strings.HasPrefix(bare, "ideogram"), strings.HasPrefix(bare, "recraft"), strings.HasPrefix(bare, "riverflow"):
		return true
	}
	return false
}

func isNonImageGenID(lower string) bool {
	for _, bad := range []string{
		"deep-research", "embedding", "embed", "whisper", "tts", "audio",
		"realtime", "transcribe", "moderation", "babbage", "davinci", "search",
	} {
		if strings.Contains(lower, bad) {
			return true
		}
	}
	return false
}

func formatImageModelDisplayName(id, display string) string {
	d := strings.TrimSpace(display)
	if d != "" && !strings.EqualFold(d, id) {
		return d
	}
	return id
}

func sortImageModels(models []ImageModelEntry) {
	slices.SortFunc(models, func(a, b ImageModelEntry) int {
		if c := cmp.Compare(imageModelSortRank(a.ModelID), imageModelSortRank(b.ModelID)); c != 0 {
			return c
		}
		// Higher version numbers sort first (e.g. gemini-3.1 > gemini-3 > gemini-2.5).
		return strings.Compare(b.ModelID, a.ModelID)
	})
}

func imageModelSortRank(id string) int {
	lower := strings.ToLower(id)
	// Prefer non-preview/non-batch/non-deprecated entries above preview variants.
	rank := 0
	if strings.Contains(lower, "preview") || strings.Contains(lower, "exp") {
		rank += 10
	}
	if strings.Contains(lower, "dall-e-2") {
		rank += 20
	}
	return rank
}
