package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestResolveImageClientCustomAliasAndProviders(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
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
	_, target, err = ResolveImageClient(context.Background(), nil, cfg, "google/gemini-3.1-flash-image")
	if err != nil {
		t.Fatalf("ResolveImageClient(google) error = %v", err)
	}
	if target.API != ai.APIGoogleGenAI || target.ModelID != "gemini-3.1-flash-image" {
		t.Fatalf("unexpected google target: %+v", target)
	}

	// OpenRouter inference: gemini -> chat-images, flux -> dedicated images
	_, target, err = ResolveImageClient(context.Background(), nil, cfg, "openrouter/google/gemini-3.1-flash-image")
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

func TestDynamicImageModelDiscoveryFromLiveEndpointsAndStore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// Mock OpenAI /v1/models
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{
				map[string]any{"id": "gpt-5.4"},
				map[string]any{"id": "gpt-image-1.5"},
				map[string]any{"id": "gpt-image-1"},
				map[string]any{"id": "dall-e-3"},
				map[string]any{"id": "text-embedding-3-large"},
			},
		})
	}))
	defer openaiSrv.Close()

	// Mock Google /v1beta/models
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []any{
				map[string]any{
					"name":                       "models/gemini-3.1-flash-image",
					"displayName":                "Nano Banana 2",
					"supportedGenerationMethods": []string{"generateContent"},
				},
				map[string]any{
					"name":                       "models/gemini-2.5-flash-image",
					"displayName":                "Gemini 2.5 Flash Image",
					"supportedGenerationMethods": []string{"generateContent"},
				},
				map[string]any{
					"name":                       "models/gemini-4-neon",
					"displayName":                "Gemini 4 Neon",
					"supportedGenerationMethods": []string{"generateContent"},
				},
			},
		})
	}))
	defer googleSrv.Close()

	// Mock OpenRouter /api/v1/models
	orSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{
				map[string]any{
					"id":   "black-forest-labs/flux.2-pro",
					"name": "FLUX.2 Pro",
					"architecture": map[string]any{
						"input_modalities":  []string{"text", "image"},
						"output_modalities": []string{"image"},
					},
				},
				map[string]any{
					"id":   "google/gemini-3.1-flash-image",
					"name": "Nano Banana 2",
					"architecture": map[string]any{
						"input_modalities":  []string{"text", "image"},
						"output_modalities": []string{"text", "image"},
					},
				},
				map[string]any{
					"id":   "anthropic/claude-sonnet-5",
					"name": "Claude Sonnet 5",
					"architecture": map[string]any{
						"input_modalities":  []string{"text", "image"},
						"output_modalities": []string{"text"},
					},
				},
			},
		})
	}))
	defer orSrv.Close()

	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv("OPENAI_BASE_URL", openaiSrv.URL)
	t.Setenv("GOOGLE_API_KEY", "gk-test")
	t.Setenv("GOOGLE_BASE_URL", googleSrv.URL)
	t.Setenv("OPENROUTER_API_KEY", "or-test")
	t.Setenv("OPENROUTER_BASE_URL", orSrv.URL)

	n, err := RefreshImageModels(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("RefreshImageModels error = %v", err)
	}
	if n < 7 {
		t.Fatalf("discovered %d models, want >= 7", n)
	}

	avail := AvailableImageModels(nil, nil)
	refs := make(map[string]ImageModelEntry, len(avail))
	for _, e := range avail {
		refs[e.Ref] = e
	}

	for _, wantRef := range []string{
		"google:api_key/gemini-3.1-flash-image",
		"google:api_key/gemini-2.5-flash-image",
		"openai:api_key/gpt-image-1.5",
		"openai:api_key/gpt-image-1",
		"openai:api_key/dall-e-3",
		"openrouter/black-forest-labs/flux.2-pro",
		"openrouter/google/gemini-3.1-flash-image",
	} {
		if _, ok := refs[wantRef]; !ok {
			t.Errorf("missing dynamically discovered ref %q in %+v", wantRef, avail)
		}
	}
	for _, forbidRef := range []string{
		"openai:api_key/gpt-5.4",
		"openai:api_key/text-embedding-3-large",
		"google:api_key/gemini-4-neon",
		"openrouter/anthropic/claude-sonnet-5",
	} {
		if _, ok := refs[forbidRef]; ok {
			t.Errorf("non-image model %q leaked into AvailableImageModels", forbidRef)
		}
	}
	if refs["openrouter/black-forest-labs/flux.2-pro"].API != ai.APIOpenRouterImages {
		t.Errorf("flux API = %q, want openrouter-images", refs["openrouter/black-forest-labs/flux.2-pro"].API)
	}
	if refs["openrouter/google/gemini-3.1-flash-image"].API != ai.APIOpenRouterChatImages {
		t.Errorf("openrouter gemini API = %q, want openrouter-chat-images", refs["openrouter/google/gemini-3.1-flash-image"].API)
	}
}

func TestImageSlotAutoAndVertexADCAndCustomVertex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("VERTEX_PROJECT", "")
	t.Setenv("ANTHROPIC_VERTEX_PROJECT_ID", "")
	t.Setenv("GCLOUD_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")
	t.Setenv("CLOUDSDK_CONFIG", filepath.Join(home, "no-gcloud"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(home, "missing-adc.json"))

	autoCfg := &setting.Data{
		Models: map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotImage: {Model: "auto"},
		},
	}
	if HasImageGenerator(nil, autoCfg) {
		t.Fatal("HasImageGenerator should be false when models.image is 'auto' and no image provider is configured")
	}

	// Write ADC file with quota_project_id and verify google:vertex + custom google-vertex resolve cleanly.
	adcPath := filepath.Join(home, "adc.json")
	adcJSON := `{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok","quota_project_id":"adc-proj-123"}`
	if err := os.WriteFile(adcPath, []byte(adcJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
	t.Setenv("CLOUD_ML_REGION", "us-central1")

	client, target, err := ResolveImageClient(context.Background(), nil, autoCfg, "google:vertex/gemini-2.5-flash-image")
	if err != nil {
		t.Fatalf("ResolveImageClient(google:vertex via ADC) error = %v", err)
	}
	if client == nil || target.API != ai.APIGoogleVertex || target.ModelID != "gemini-2.5-flash-image" {
		t.Fatalf("unexpected vertex target: %+v", target)
	}

	customVertexCfg := &setting.Data{
		ImageModels: map[string]setting.ImageModelConfig{
			"vertex-img": {
				API:     "google-vertex",
				Model:   "gemini-2.5-flash-image",
				Project: "explicit-proj",
				Region:  "global",
			},
			"vertex-adc": {
				API:   "google-vertex",
				Model: "gemini-2.5-flash-image",
			},
		},
	}
	if _, target, err := ResolveImageClient(context.Background(), nil, customVertexCfg, "vertex-img"); err != nil || target.API != ai.APIGoogleVertex {
		t.Fatalf("custom google-vertex explicit failed: target=%+v err=%v", target, err)
	}
	if _, target, err := ResolveImageClient(context.Background(), nil, customVertexCfg, "vertex-adc"); err != nil || target.API != ai.APIGoogleVertex {
		t.Fatalf("custom google-vertex ADC fallback failed: target=%+v err=%v", target, err)
	}

	// Auto resolution with custom image model succeeds even when models.image is "auto" or overrideRef is "auto".
	autoWithCustom := &setting.Data{
		Models:      autoCfg.Models,
		ImageModels: customVertexCfg.ImageModels,
	}
	if !HasImageGenerator(nil, autoWithCustom) {
		t.Fatal("HasImageGenerator should be true with custom imageModels")
	}
	if _, target, err := ResolveImageClient(context.Background(), nil, autoWithCustom, "auto"); err != nil || target.Provider != "custom" {
		t.Fatalf("ResolveImageClient(override=auto) target=%+v err=%v", target, err)
	}
}
