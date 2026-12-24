package llm

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// ImageModelEntry describes one dynamically discovered or custom-configured
// image-generation model.
type ImageModelEntry struct {
	// Ref is the canonical slot reference stored in settings.json ("models.image").
	Ref                string `json:"ref"`
	Provider           string `json:"provider"`
	ModelID            string `json:"modelId"`
	Name               string `json:"name"`
	API                ai.API `json:"api"`
	SupportsReferences bool   `json:"supportsReferences,omitempty"`
	Custom             bool   `json:"custom,omitempty"`
}

// ImageTarget identifies the resolved model used for an image generation call.
type ImageTarget struct {
	Ref      string
	Provider string
	ModelID  string
	API      ai.API
}

// AvailableImageModels dynamically discovers image generation models from:
//  1. Custom endpoints declared in settings.json ("imageModels")
//  2. Live provider image listings cached in ~/.san/cache/image-models.json
//     (refreshed from OpenAI /v1/models, Google /v1beta/models, OpenRouter /api/v1/models)
//  3. Connected providers' cached model lists in providers.json
//  4. Daily-refreshed models.dev / san.json / ~/.san/models.json metadata
//     (models declaring "image" in modalities.output)
func AvailableImageModels(store *Store, cfg *setting.Data) []ImageModelEntry {
	seen := make(map[string]bool)
	var out []ImageModelEntry
	add := func(e ImageModelEntry) {
		key := strings.ToLower(strings.TrimSpace(e.Ref))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, e)
	}

	// 1. User-declared custom imageModels (settings.json) come first.
	if cfg != nil && len(cfg.ImageModels) > 0 {
		names := make([]string, 0, len(cfg.ImageModels))
		for name := range cfg.ImageModels {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			ic := cfg.ImageModels[name]
			api := parseImageAPI(ic.API)
			modelID := cmp.Or(strings.TrimSpace(ic.Model), name)
			add(ImageModelEntry{
				Ref:                name,
				Provider:           "custom",
				ModelID:            modelID,
				Name:               fmt.Sprintf("%s (%s)", name, modelID),
				API:                api,
				SupportsReferences: true,
				Custom:             true,
			})
		}
	}

	hasGoogleKey := hasGoogleImageKey(store)
	hasGoogleVertex := hasGoogleVertexConfig(store)
	hasOpenAIKey := hasOpenAIImageKey(store)
	hasOpenRouterKey := hasOpenRouterImageKey()
	hasCustom := store != nil && store.CustomProvider() != nil && strings.TrimSpace(store.CustomProvider().BaseURL) != ""

	byProvider := make(map[string][]ImageModelEntry)
	collect := func(e ImageModelEntry) {
		key := strings.ToLower(strings.TrimSpace(e.Ref))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		byProvider[e.Provider] = append(byProvider[e.Provider], e)
	}

	// 2. Cached live image discovery (~/.san/cache/image-models.json).
	imgCache := loadImageModelCache()
	for provKey, pc := range imgCache.Providers {
		if !imageProviderEnabled(provKey, hasGoogleKey, hasGoogleVertex, hasOpenAIKey, hasOpenRouterKey, hasCustom) {
			continue
		}
		for _, e := range pc.Models {
			collect(e)
		}
	}

	// 3. Live models already fetched into providers.json (e.g. Google /v1beta/models
	// and Custom /v1/models include image generation models directly).
	if store != nil {
		for provKey, models := range store.CachedModelsByProvider() {
			if !imageProviderEnabled(provKey, hasGoogleKey, hasGoogleVertex, hasOpenAIKey, hasOpenRouterKey, hasCustom) {
				continue
			}
			api, ok := imageAPIForProviderKey(provKey)
			if !ok {
				continue
			}
			for _, m := range models {
				if !isImageGenModelID(m.ID) {
					continue
				}
				collect(ImageModelEntry{
					Ref:                provKey + "/" + m.ID,
					Provider:           provKey,
					ModelID:            m.ID,
					Name:               formatImageModelDisplayName(m.ID, m.Name),
					API:                api,
					SupportsReferences: !strings.HasPrefix(strings.ToLower(m.ID), "dall-e-3"),
				})
			}
		}
	}

	// 4. Daily-refreshed models.dev / san.json / ~/.san/models.json lineups
	// (models whose output modalities include "image").
	allLineups := loadedModelData()
	collectLineup := func(vendorID, provKey string, api ai.API) {
		l, ok := allLineups[vendorID]
		if !ok {
			return
		}
		for id, spec := range l.Models {
			if spec.Modalities == nil || !slices.Contains(spec.Modalities.Output, "image") {
				continue
			}
			if isNonImageGenID(strings.ToLower(id)) {
				continue
			}
			if spec.Status == "retired" {
				continue
			}
			collect(ImageModelEntry{
				Ref:                provKey + "/" + id,
				Provider:           provKey,
				ModelID:            id,
				Name:               formatImageModelDisplayName(id, spec.Name),
				API:                api,
				SupportsReferences: spec.Modalities == nil || slices.Contains(spec.Modalities.Input, "image"),
			})
		}
	}
	if hasGoogleKey {
		collectLineup("google", "google:api_key", ai.APIGoogleGenAI)
	}
	if hasGoogleVertex {
		collectLineup("google-vertex", "google:vertex", ai.APIGoogleVertex)
		// Vertex serves Gemini image models under the same Gemini model IDs.
		for _, g := range byProvider["google:api_key"] {
			collect(ImageModelEntry{
				Ref:                "google:vertex/" + g.ModelID,
				Provider:           "google:vertex",
				ModelID:            g.ModelID,
				Name:               g.Name,
				API:                ai.APIGoogleVertex,
				SupportsReferences: g.SupportsReferences,
			})
		}
	}
	if hasOpenAIKey {
		collectLineup("openai", "openai:api_key", ai.APIOpenAIImages)
	}

	// Present providers in a predictable order, with models sorted newest-first inside each.
	for _, provKey := range []string{"google:api_key", "google:vertex", "openai:api_key", "openrouter", "custom:api_key"} {
		models := byProvider[provKey]
		if len(models) == 0 {
			continue
		}
		sortImageModels(models)
		out = append(out, models...)
	}
	return out
}

func imageProviderEnabled(provKey string, hasGoogleKey, hasGoogleVertex, hasOpenAIKey, hasOpenRouterKey, hasCustom bool) bool {
	switch provKey {
	case "google:api_key":
		return hasGoogleKey
	case "google:vertex":
		return hasGoogleVertex
	case "openai:api_key":
		return hasOpenAIKey
	case "openrouter":
		return hasOpenRouterKey
	case "custom:api_key":
		return hasCustom
	default:
		return false
	}
}

func imageAPIForProviderKey(provKey string) (ai.API, bool) {
	switch provKey {
	case "google:api_key":
		return ai.APIGoogleGenAI, true
	case "google:vertex":
		return ai.APIGoogleVertex, true
	case "openai:api_key", "custom:api_key":
		return ai.APIOpenAIImages, true
	default:
		return "", false
	}
}

func isAutoOrEmptyImageRef(ref string) bool {
	trimmed := strings.TrimSpace(ref)
	return trimmed == "" || strings.EqualFold(trimmed, "inherit") || setting.IsAutoModel(trimmed)
}

func resolveVertexImageProject() string {
	return cmp.Or(ResolveVertexProject(googleCloudProjectEnv), strings.TrimSpace(secret.Resolve("VERTEX_PROJECT")))
}

func resolveVertexImageRegion() string {
	return cmp.Or(
		strings.TrimSpace(secret.Resolve(googleCloudLocationEnv)),
		strings.TrimSpace(secret.Resolve("VERTEX_LOCATION")),
		strings.TrimSpace(secret.Resolve(cloudMLRegionEnv)),
		ai.VertexDefaultRegion,
	)
}

// DefaultImageModel returns the image model that ResolveImageClient selects
// when models.image is unset or "auto".
func DefaultImageModel(store *Store, cfg *setting.Data) (ImageModelEntry, bool) {
	avail := AvailableImageModels(store, cfg)
	if len(avail) == 0 {
		return ImageModelEntry{}, false
	}
	return pickDefaultImageEntry(store, avail), true
}

// HasImageGenerator reports whether an image generation model is configured or
// a connected image-capable provider can discover one.
func HasImageGenerator(store *Store, cfg *setting.Data) bool {
	if cfg != nil {
		if !isAutoOrEmptyImageRef(cfg.Models[setting.SlotImage].Model) {
			return true
		}
		if len(cfg.ImageModels) > 0 {
			return true
		}
	}
	if len(AvailableImageModels(store, cfg)) > 0 {
		return true
	}
	return hasGoogleImageKey(store) || hasGoogleVertexConfig(store) || hasOpenAIImageKey(store) || hasOpenRouterImageKey()
}

// ResolveImageClient constructs a ready *ai.ImageClient for overrideRef,
// settings.models.image, or the best dynamically discovered image model.
func ResolveImageClient(ctx context.Context, store *Store, cfg *setting.Data, overrideRef string) (*ai.ImageClient, ImageTarget, error) {
	ref := strings.TrimSpace(overrideRef)
	if isAutoOrEmptyImageRef(ref) {
		ref = ""
	}
	if ref == "" && cfg != nil && !setting.IsAutoModel(overrideRef) {
		slot := cfg.Models[setting.SlotImage]
		if !slot.IsZero() && !isAutoOrEmptyImageRef(slot.Model) {
			ref = strings.TrimSpace(slot.Model)
		}
	}
	if ref == "" {
		avail := AvailableImageModels(store, cfg)
		if len(avail) == 0 && (hasGoogleImageKey(store) || hasOpenAIImageKey(store) || hasOpenRouterImageKey()) {
			_, _ = RefreshImageModels(ctx, store, cfg)
			avail = AvailableImageModels(store, cfg)
		}
		if len(avail) == 0 {
			return nil, ImageTarget{}, fmt.Errorf("no image generation model discovered: connect OpenAI or Google Gemini/Vertex in /models, set OPENROUTER_API_KEY, or define imageModels in settings.json")
		}
		ref = pickDefaultImageEntry(store, avail).Ref
	}

	// 1. Custom alias declared in settings.json ("imageModels").
	if cfg != nil {
		if custom, ok := cfg.ImageModels[ref]; ok {
			return buildCustomImageClient(ref, custom)
		}
	}

	// 2. Provider-qualified reference: provider[:auth]/modelID.
	providerPart, modelID, ok := strings.Cut(ref, "/")
	if !ok || strings.TrimSpace(modelID) == "" {
		return nil, ImageTarget{}, fmt.Errorf("invalid image model reference %q: expected provider/model (e.g. openai:api_key/gpt-image-1 or google:api_key/gemini-3.1-flash-image) or a custom imageModels alias", ref)
	}
	providerPart = strings.ToLower(strings.TrimSpace(providerPart))
	modelID = strings.TrimSpace(modelID)

	switch providerPart {
	case "openai", "openai:api_key":
		key := secret.Resolve("OPENAI_API_KEY")
		if key == "" {
			return nil, ImageTarget{}, fmt.Errorf("OPENAI_API_KEY is not set for image model %s", ref)
		}
		aiCfg := ai.Config{
			Model: ai.Model{
				ID:      modelID,
				API:     ai.APIOpenAIImages,
				BaseURL: secret.Resolve("OPENAI_BASE_URL"),
			},
			APIKey: key,
		}
		client, err := ai.NewImageClient(aiCfg)
		if err != nil {
			return nil, ImageTarget{}, err
		}
		return client, ImageTarget{Ref: "openai:api_key/" + modelID, Provider: "openai:api_key", ModelID: modelID, API: ai.APIOpenAIImages}, nil

	case "google", "google:api_key":
		key := cmp.Or(secret.Resolve("GOOGLE_API_KEY"), secret.Resolve("GEMINI_API_KEY"))
		if key == "" {
			return nil, ImageTarget{}, fmt.Errorf("GOOGLE_API_KEY is not set for image model %s", ref)
		}
		aiCfg := ai.Config{
			Model: ai.Model{
				ID:      modelID,
				API:     ai.APIGoogleGenAI,
				BaseURL: cmp.Or(secret.Resolve("GOOGLE_BASE_URL"), secret.Resolve("GEMINI_BASE_URL")),
			},
			APIKey: key,
		}
		client, err := ai.NewImageClient(aiCfg)
		if err != nil {
			return nil, ImageTarget{}, err
		}
		return client, ImageTarget{Ref: "google:api_key/" + modelID, Provider: "google:api_key", ModelID: modelID, API: ai.APIGoogleGenAI}, nil

	case "google:vertex", "vertex":
		project := resolveVertexImageProject()
		if project == "" {
			return nil, ImageTarget{}, fmt.Errorf("GOOGLE_CLOUD_PROJECT is not set for Vertex image model %s", ref)
		}
		region := resolveVertexImageRegion()
		aiCfg := ai.Config{
			Model: ai.Model{
				ID:  modelID,
				API: ai.APIGoogleVertex,
			},
			Vertex: &ai.VertexConfig{Project: project, Region: region},
		}
		client, err := ai.NewImageClient(aiCfg)
		if err != nil {
			return nil, ImageTarget{}, err
		}
		return client, ImageTarget{Ref: "google:vertex/" + modelID, Provider: "google:vertex", ModelID: modelID, API: ai.APIGoogleVertex}, nil

	case "openrouter", "openrouter:api_key":
		key := secret.Resolve("OPENROUTER_API_KEY")
		if key == "" {
			return nil, ImageTarget{}, fmt.Errorf("OPENROUTER_API_KEY is not set for OpenRouter image model %s", ref)
		}
		api := inferOpenRouterImageAPI(modelID)
		aiCfg := ai.Config{
			Model: ai.Model{
				ID:      modelID,
				API:     api,
				BaseURL: secret.Resolve("OPENROUTER_BASE_URL"),
			},
			APIKey: key,
		}
		client, err := ai.NewImageClient(aiCfg)
		if err != nil {
			return nil, ImageTarget{}, err
		}
		return client, ImageTarget{Ref: "openrouter/" + modelID, Provider: "openrouter", ModelID: modelID, API: api}, nil

	case "custom", "custom:api_key":
		var baseURL string
		if store != nil {
			if cp := store.CustomProvider(); cp != nil {
				baseURL = strings.TrimSpace(cp.BaseURL)
			}
		}
		if baseURL == "" {
			return nil, ImageTarget{}, fmt.Errorf("custom provider base URL is not configured for image model %s", ref)
		}
		aiCfg := ai.Config{
			Model: ai.Model{
				ID:      modelID,
				API:     ai.APIOpenAIImages,
				BaseURL: baseURL,
			},
			APIKey: secret.Resolve(CustomAPIKeyEnvVar),
		}
		client, err := ai.NewImageClient(aiCfg)
		if err != nil {
			return nil, ImageTarget{}, err
		}
		return client, ImageTarget{Ref: "custom:api_key/" + modelID, Provider: "custom:api_key", ModelID: modelID, API: ai.APIOpenAIImages}, nil

	default:
		return nil, ImageTarget{}, fmt.Errorf("unsupported image provider %q in %q (supported: openai, google, google:vertex, openrouter, custom, or imageModels aliases)", providerPart, ref)
	}
}

func buildCustomImageClient(alias string, cfg setting.ImageModelConfig) (*ai.ImageClient, ImageTarget, error) {
	api := parseImageAPI(cfg.API)
	modelID := cmp.Or(strings.TrimSpace(cfg.Model), alias)
	var apiKey string
	if env := strings.TrimSpace(cfg.APIKeyEnv); env != "" {
		apiKey = secret.Resolve(env)
	}
	aiCfg := ai.Config{
		Model: ai.Model{
			ID:      modelID,
			API:     api,
			BaseURL: strings.TrimSpace(cfg.BaseURL),
			Headers: maps.Clone(cfg.Headers),
		},
		APIKey: apiKey,
	}
	if api == ai.APIGoogleVertex {
		project := cmp.Or(strings.TrimSpace(cfg.Project), resolveVertexImageProject())
		if project == "" {
			return nil, ImageTarget{}, fmt.Errorf("GOOGLE_CLOUD_PROJECT (or imageModels.%s.project) is not set for Vertex image model %s", alias, alias)
		}
		region := cmp.Or(strings.TrimSpace(cfg.Region), resolveVertexImageRegion())
		aiCfg.Vertex = &ai.VertexConfig{Project: project, Region: region}
	}
	client, err := ai.NewImageClient(aiCfg)
	if err != nil {
		return nil, ImageTarget{}, err
	}
	return client, ImageTarget{Ref: alias, Provider: "custom", ModelID: modelID, API: api}, nil
}

func parseImageAPI(raw string) ai.API {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(ai.APIOpenAIImages):
		return ai.APIOpenAIImages
	case string(ai.APIGoogleGenAI), "google-genai-image":
		return ai.APIGoogleGenAI
	case string(ai.APIGoogleVertex), "google-vertex-image":
		return ai.APIGoogleVertex
	case string(ai.APIOpenRouterImages):
		return ai.APIOpenRouterImages
	case string(ai.APIOpenRouterChatImages):
		return ai.APIOpenRouterChatImages
	default:
		return ai.API(strings.TrimSpace(raw))
	}
}

func inferOpenRouterImageAPI(modelID string) ai.API {
	lower := strings.ToLower(modelID)
	if strings.HasPrefix(lower, "google/gemini") || strings.Contains(lower, "gemini") {
		return ai.APIOpenRouterChatImages
	}
	return ai.APIOpenRouterImages
}

func pickDefaultImageEntry(store *Store, avail []ImageModelEntry) ImageModelEntry {
	// Prefer a user-defined custom image model first.
	for _, e := range avail {
		if e.Custom {
			return e
		}
	}
	// Otherwise prefer an image model on the current session's active provider.
	if store != nil {
		if cur := store.CurrentModel(); cur != nil {
			key := providerKey(cur.Provider, cur.AuthMethod)
			for _, e := range avail {
				if e.Provider == key {
					return e
				}
			}
		}
	}
	return avail[0]
}

func hasGoogleImageKey(store *Store) bool {
	if cmp.Or(secret.Resolve("GOOGLE_API_KEY"), secret.Resolve("GEMINI_API_KEY")) != "" {
		return true
	}
	return store != nil && store.IsConnected(Google, AuthAPIKey)
}

func hasGoogleVertexConfig(store *Store) bool {
	if cmp.Or(secret.Resolve("GOOGLE_CLOUD_PROJECT"), secret.Resolve("VERTEX_PROJECT")) != "" {
		return true
	}
	return store != nil && store.IsConnected(Google, AuthVertex)
}

func hasOpenAIImageKey(store *Store) bool {
	if secret.Resolve("OPENAI_API_KEY") != "" {
		return true
	}
	return store != nil && store.IsConnected(OpenAI, AuthAPIKey)
}

func hasOpenRouterImageKey() bool {
	return strings.TrimSpace(secret.Resolve("OPENROUTER_API_KEY")) != ""
}
