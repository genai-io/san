package llm

import (
	"context"
	"testing"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestResolveImageClientCustomAliasAndProviders(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-openai-test")
	t.Setenv("GOOGLE_API_KEY", "gk-google-test")
	t.Setenv("OPENROUTER_API_KEY", "or-test")
	t.Setenv("LOCAL_IMG_KEY", "local-secret")

	cfg := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotImage: {Model: "openai:api_key/gpt-image-1"},
		},
		ImageModels: map[string]setting.ImageModelConfig{
			"local-flux": {
				API:       "openai-images",
				BaseURL:   "http://127.0.0.1:8188/v1",
				Model:     "flux.2-pro",
				APIKeyEnv: "LOCAL_IMG_KEY",
				Headers:   map[string]string{"X-Test": "1"},
			},
		},
	}

	// Slot default -> openai:api_key/gpt-image-1
	client, target, err := ResolveImageClient(context.Background(), nil, cfg, "")
	if err != nil {
		t.Fatalf("ResolveImageClient(default) error = %v", err)
	}
	if client == nil || target.ModelID != "gpt-image-1" || target.API != ai.APIOpenAIImages {
		t.Fatalf("unexpected default target: %+v", target)
	}

	// Custom alias override
	client, target, err = ResolveImageClient(context.Background(), nil, cfg, "local-flux")
	if err != nil {
		t.Fatalf("ResolveImageClient(custom) error = %v", err)
	}
	if client == nil || target.Ref != "local-flux" || target.ModelID != "flux.2-pro" || target.API != ai.APIOpenAIImages {
		t.Fatalf("unexpected custom target: %+v", target)
	}

	// Google Gemini override
	_, target, err = ResolveImageClient(context.Background(), nil, cfg, "google/gemini-2.5-flash-image")
	if err != nil {
		t.Fatalf("ResolveImageClient(google) error = %v", err)
	}
	if target.API != ai.APIGoogleGenAI || target.ModelID != "gemini-2.5-flash-image" {
		t.Fatalf("unexpected google target: %+v", target)
	}

	// OpenRouter inference: gemini -> chat-images, flux -> dedicated images
	_, target, err = ResolveImageClient(context.Background(), nil, cfg, "openrouter/google/gemini-2.5-flash-image")
	if err != nil || target.API != ai.APIOpenRouterChatImages {
		t.Fatalf("openrouter gemini target = %+v err = %v", target, err)
	}
	_, target, err = ResolveImageClient(context.Background(), nil, cfg, "openrouter/black-forest-labs/flux.2-pro")
	if err != nil || target.API != ai.APIOpenRouterImages {
		t.Fatalf("openrouter flux target = %+v err = %v", target, err)
	}

	avail := AvailableImageModels(nil, cfg)
	if len(avail) == 0 || !avail[0].Custom || avail[0].Ref != "local-flux" {
		t.Fatalf("expected custom model first in AvailableImageModels, got %+v", avail)
	}
}
