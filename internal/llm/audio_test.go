package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type audioRoundTripFunc func(*http.Request) (*http.Response, error)

func (f audioRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestResolveBlinkAudioTarget(t *testing.T) {
	t.Run("accepts Gemini models.blink slot", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "test-key")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")
		t.Setenv("VERTEX_PROJECT", "")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotBlink: {Model: "google:api_key/gemini-2.5-flash-lite"},
		}
		target, err := ResolveBlinkAudioTarget(cfg)
		if err != nil {
			t.Fatalf("ResolveBlinkAudioTarget: %v", err)
		}
		if target.API != ai.APIGoogleGenAI || target.ModelID != "gemini-2.5-flash-lite" {
			t.Fatalf("target = %+v, want google-genai gemini-2.5-flash-lite", target)
		}
		if !SupportsBlinkVoice(cfg) {
			t.Fatal("SupportsBlinkVoice = false, want true")
		}
	})

	t.Run("text-only models.blink does NOT fall back to unrelated Gemini key", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "unrelated-key")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "unrelated-proj")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotBlink: {Model: "anthropic:api_key/claude-haiku-4-5"},
		}
		if SupportsBlinkVoice(cfg) {
			t.Fatal("SupportsBlinkVoice should be false for text-only Claude Haiku")
		}
		if _, err := ResolveBlinkAudioTarget(cfg); err == nil {
			t.Fatal("expected error for text-only models.blink")
		}
	})

	t.Run("accepts Vertex Gemini models.blink slot", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "my-gcp-proj")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotBlink: {Model: "google:vertex/gemini-2.5-flash"},
		}
		target, err := ResolveBlinkAudioTarget(cfg)
		if err != nil {
			t.Fatalf("ResolveBlinkAudioTarget vertex: %v", err)
		}
		if target.API != ai.APIGoogleVertex || target.ModelID != "gemini-2.5-flash" {
			t.Fatalf("target = %+v, want vertex gemini-2.5-flash", target)
		}
	})
}

func TestTranscribeAudioGeminiAPIAndVertex(t *testing.T) {
	wav := []byte("RIFFxxxxWAVEfmt payload")

	t.Run("gemini API key request and response", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "key-123")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_BASE_URL", "https://example.test")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotBlink: {Model: "google:api_key/gemini-2.5-flash"},
		}

		origClient := audioHTTPClient
		t.Cleanup(func() { audioHTTPClient = origClient })

		var gotURL, gotKey string
		var gotBody map[string]any
		audioHTTPClient = &http.Client{
			Transport: audioRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotURL = req.URL.String()
				gotKey = req.Header.Get("x-goog-api-key")
				raw, _ := io.ReadAll(req.Body)
				_ = json.Unmarshal(raw, &gotBody)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body: io.NopCloser(strings.NewReader(`{
						"candidates": [{"content": {"parts": [
							{"text": "thinking...", "thought": true},
							{"text": "修复 router_auto.go 里的空指针"}
						]}}]
					}`)),
					Header: make(http.Header),
				}, nil
			}),
		}

		res, err := TranscribeAudio(context.Background(), cfg, wav, "audio/wav")
		if err != nil {
			t.Fatalf("TranscribeAudio: %v", err)
		}
		if gotURL != "https://example.test/v1beta/models/gemini-2.5-flash:generateContent" {
			t.Fatalf("url = %q", gotURL)
		}
		if gotKey != "key-123" {
			t.Fatalf("api key header = %q", gotKey)
		}
		if res.Text != "修复 router_auto.go 里的空指针" {
			t.Fatalf("text = %q", res.Text)
		}
		rawBody, _ := json.Marshal(gotBody)
		if !strings.Contains(string(rawBody), base64.StdEncoding.EncodeToString(wav)) {
			t.Fatalf("request missing base64 audio payload: %s", rawBody)
		}
		if !strings.Contains(string(rawBody), `"thinkingBudget":0`) {
			t.Fatalf("expected thinkingBudget:0 for gemini-2.5-flash: %s", rawBody)
		}
	})

	t.Run("vertex regional endpoint and silence cleanup", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "proj-1")
		t.Setenv("GOOGLE_CLOUD_LOCATION", "us-central1")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotBlink: {Model: "google:vertex/gemini-2.5-flash"},
		}

		origClient := audioHTTPClient
		origTok := vertexTokenFunc
		t.Cleanup(func() {
			audioHTTPClient = origClient
			vertexTokenFunc = origTok
		})
		vertexTokenFunc = func(context.Context) (string, error) { return "tok-abc", nil }

		var gotURL, gotAuth string
		audioHTTPClient = &http.Client{
			Transport: audioRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotURL = req.URL.String()
				gotAuth = req.Header.Get("Authorization")
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"[silence]"}]}}]}`)),
					Header:     make(http.Header),
				}, nil
			}),
		}

		res, err := TranscribeAudio(context.Background(), cfg, wav, "audio/wav")
		if err != nil {
			t.Fatalf("TranscribeAudio vertex: %v", err)
		}
		wantURL := "https://us-central1-aiplatform.googleapis.com/v1/projects/proj-1/locations/us-central1/publishers/google/models/gemini-2.5-flash:generateContent"
		if gotURL != wantURL {
			t.Fatalf("vertex url = %q, want %q", gotURL, wantURL)
		}
		if gotAuth != "Bearer tok-abc" {
			t.Fatalf("auth = %q", gotAuth)
		}
		if res.Text != "" {
			t.Fatalf("expected silence marker cleaned to empty string, got %q", res.Text)
		}
	})
}
