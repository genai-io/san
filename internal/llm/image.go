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

// ImageModelEntry describes one selectable image-generation model.
type ImageModelEntry struct {
	// Ref is the canonical slot reference stored in settings.json ("models.image").
	Ref                string
	Provider           string
	ModelID            string
	Name               string
	API                ai.API
	SupportsReferences bool
	Custom             bool
}

// ImageTarget identifies the resolved model used for an image generation call.
type ImageTarget struct {
	Ref      string
	Provider string
	ModelID  string
	API      ai.API
}

// Curated built-in image models for providers San supports.
var builtinImageCatalog = []ImageModelEntry{
	{
		Ref:                "google:api_key/gemini-2.5-flash-image",
		Provider:           "google:api_key",
		ModelID:            "gemini-2.5-flash-image",
		Name:               "Gemini 2.5 Flash Image",
		API:                ai.APIGoogleGenAI,
		SupportsReferences: true,
	},
	{
		Ref:                "google:api_key/gemini-3-pro-image-preview",
		Provider:           "google:api_key",
		ModelID:            "gemini-3-pro-image-preview",
		Name:               "Gemini 3 Pro Image (Preview)",
		API:                ai.APIGoogleGenAI,
		SupportsReferences: true,
	},
	{
		Ref:                "google:vertex/gemini-2.5-flash-image",
		Provider:           "google:vertex",
		ModelID:            "gemini-2.5-flash-image",
		Name:               "Gemini 2.5 Flash Image (Vertex)",
		API:                ai.APIGoogleVertex,
		SupportsReferences: true,
	},
	{
		Ref:                "openai:api_key/gpt-image-1",
		Provider:           "openai:api_key",
		ModelID:            "gpt-image-1",
		Name:               "GPT Image 1",
		API:                ai.APIOpenAIImages,
		SupportsReferences: true,
	},
	{
		Ref:                "openai:api_key/gpt-image-1-mini",
		Provider:           "openai:api_key",
		ModelID:            "gpt-image-1-mini",
		Name:               "GPT Image 1 Mini",
		API:                ai.APIOpenAIImages,
		SupportsReferences: true,
	},
	{
		Ref:                "openai:api_key/dall-e-3",
		Provider:           "openai:api_key",
		ModelID:            "dall-e-3",
		Name:               "DALL-E 3",
		API:                ai.APIOpenAIImages,
		SupportsReferences: false,
	},
	{
		Ref:                "openrouter/google/gemini-2.5-flash-image",
		Provider:           "openrouter",
		ModelID:            "google/gemini-2.5-flash-image",
		Name:               "Gemini 2.5 Flash Image (OpenRouter)",
		API:                ai.APIOpenRouterChatImages,
		SupportsReferences: true,
	},
	{
		Ref:                "openrouter/black-forest-labs/flux.2-pro",
		Provider:           "openrouter",
		ModelID:            "black-forest-labs/flux.2-pro",
		Name:               "FLUX.2 Pro (OpenRouter)",
		API:                ai.APIOpenRouterImages,
		SupportsReferences: true,
	},
}

// AvailableImageModels returns image generation models whose backing provider
// has usable credentials or custom configuration.
func AvailableImageModels(store *Store, cfg *setting.Data) []ImageModelEntry {
	var out []ImageModelEntry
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
			out = append(out, ImageModelEntry{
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
	hasOpenRouterKey := strings.TrimSpace(secret.Resolve("OPENROUTER_API_KEY")) != ""

	for _, entry := range builtinImageCatalog {
		switch entry.Provider {
		case "google:api_key":
			if hasGoogleKey {
				out = append(out, entry)
			}
		case "google:vertex":
			if hasGoogleVertex {
				out = append(out, entry)
			}
		case "openai:api_key":
			if hasOpenAIKey {
				out = append(out, entry)
			}
		case "openrouter":
			if hasOpenRouterKey {
				out = append(out, entry)
			}
		}
	}
	return out
}

// HasImageGenerator reports whether at least one image generation model is
// configured or auto-discoverable from connected providers.
func HasImageGenerator(store *Store, cfg *setting.Data) bool {
	if cfg != nil {
		if m := strings.TrimSpace(cfg.Models[setting.SlotImage].Model); m != "" && !strings.EqualFold(m, "inherit") {
			return true
		}
		if len(cfg.ImageModels) > 0 {
			return true
		}
	}
	return len(AvailableImageModels(store, cfg)) > 0
}

// ResolveImageClient constructs a ready *ai.ImageClient for overrideRef,
// settings.models.image, or the best available connected image provider.
func ResolveImageClient(_ context.Context, store *Store, cfg *setting.Data, overrideRef string) (*ai.ImageClient, ImageTarget, error) {
	ref := strings.TrimSpace(overrideRef)
	if ref == "" && cfg != nil {
		slot := cfg.Models[setting.SlotImage]
		if !slot.IsZero() && !slot.IsInherit() {
			ref = strings.TrimSpace(slot.Model)
		}
	}
	if ref == "" {
		avail := AvailableImageModels(store, cfg)
		if len(avail) == 0 {
			return nil, ImageTarget{}, fmt.Errorf("no image generation model configured: connect OpenAI or Google Gemini/Vertex in /models, set OPENROUTER_API_KEY, or define imageModels in settings.json")
		}
		ref = pickDefaultImageRef(store, avail)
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
		return nil, ImageTarget{}, fmt.Errorf("invalid image model reference %q: expected provider/model (e.g. openai:api_key/gpt-image-1 or google:api_key/gemini-2.5-flash-image) or a custom imageModels alias", ref)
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
		project := cmp.Or(secret.Resolve("GOOGLE_CLOUD_PROJECT"), secret.Resolve("VERTEX_PROJECT"))
		if project == "" {
			return nil, ImageTarget{}, fmt.Errorf("GOOGLE_CLOUD_PROJECT is not set for Vertex image model %s", ref)
		}
		region := cmp.Or(secret.Resolve("GOOGLE_CLOUD_LOCATION"), secret.Resolve("VERTEX_LOCATION"), ai.VertexDefaultRegion)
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
		return client, ImageTarget{Ref: "custom/" + modelID, Provider: "custom", ModelID: modelID, API: ai.APIOpenAIImages}, nil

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

func pickDefaultImageRef(store *Store, avail []ImageModelEntry) string {
	// Prefer a user-defined custom image model first.
	for _, e := range avail {
		if e.Custom {
			return e.Ref
		}
	}
	// Otherwise prefer an image model on the current session's active provider.
	if store != nil {
		if cur := store.CurrentModel(); cur != nil {
			key := providerKey(cur.Provider, cur.AuthMethod)
			for _, e := range avail {
				if e.Provider == key {
					return e.Ref
				}
			}
		}
	}
	return avail[0].Ref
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
