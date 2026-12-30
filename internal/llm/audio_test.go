package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type audioRoundTripFunc func(*http.Request) (*http.Response, error)

func (f audioRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestResolveFastAudioTarget(t *testing.T) {
	t.Run("accepts Gemini models.fast slot", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "test-key")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")
		t.Setenv("VERTEX_PROJECT", "")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "google:api_key/gemini-2.5-flash-lite"},
		}
		target, err := ResolveFastAudioTarget(cfg)
		if err != nil {
			t.Fatalf("ResolveFastAudioTarget: %v", err)
		}
		if target.API != ai.APIGoogleGenAI || target.ModelID != "gemini-2.5-flash-lite" {
			t.Fatalf("target = %+v, want google-genai gemini-2.5-flash-lite", target)
		}
		if !SupportsFastVoice(cfg) {
			t.Fatal("SupportsFastVoice = false, want true")
		}
	})

	t.Run("text-only models.fast does NOT fall back to unrelated Gemini key", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "unrelated-key")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "unrelated-proj")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "anthropic:api_key/claude-haiku-4-5"},
		}
		if SupportsFastVoice(cfg) {
			t.Fatal("SupportsFastVoice should be false for text-only Claude Haiku")
		}
		if _, err := ResolveFastAudioTarget(cfg); err == nil {
			t.Fatal("expected error for text-only models.fast")
		}
	})

	t.Run("rejects non-audio Gemini models", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "test-key")
		for _, id := range []string{"gemini-2.5-computer-use-preview-10-2025", "gemini-2.5-flash-image", "gemini-embedding-001"} {
			cfg := setting.NewData()
			cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
				setting.SlotFast: {Model: "google:api_key/" + id},
			}
			if SupportsFastVoice(cfg) {
				t.Fatalf("expected %s not to support voice", id)
			}
		}
	})

	t.Run("Vertex requires ADC credentials", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "my-gcp-proj")

		origADC := hasVertexADCFunc
		t.Cleanup(func() { hasVertexADCFunc = origADC })

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "google:vertex/gemini-2.5-flash"},
		}

		hasVertexADCFunc = func() bool { return false }
		if SupportsFastVoice(cfg) {
			t.Fatal("expected Vertex without ADC to report SupportsFastVoice=false")
		}

		hasVertexADCFunc = func() bool { return true }
		target, err := ResolveFastAudioTarget(cfg)
		if err != nil {
			t.Fatalf("ResolveFastAudioTarget vertex: %v", err)
		}
		if target.API != ai.APIGoogleVertex || target.ModelID != "gemini-2.5-flash" {
			t.Fatalf("target = %+v, want vertex gemini-2.5-flash", target)
		}
	})

	t.Run("shorthand google/model falls back to Vertex when API key unset and ResolveAudioTarget honors ResolvedModel", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "my-gcp-proj")

		origADC := hasVertexADCFunc
		t.Cleanup(func() { hasVertexADCFunc = origADC })
		hasVertexADCFunc = func() bool { return true }

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "google/gemini-2.5-flash"},
		}
		target, err := ResolveFastAudioTarget(cfg)
		if err != nil {
			t.Fatalf("ResolveFastAudioTarget shorthand vertex: %v", err)
		}
		if target.API != ai.APIGoogleVertex || target.ModelID != "gemini-2.5-flash" {
			t.Fatalf("shorthand target = %+v, want vertex gemini-2.5-flash", target)
		}

		resolved := ResolvedModel{
			ProviderID: Google,
			AuthMethod: AuthVertex,
			ModelID:    "gemini-2.5-flash",
		}
		if !SupportsAudio(resolved) {
			t.Fatal("SupportsAudio(google:vertex/gemini-2.5-flash) = false, want true")
		}
		rTarget, err := ResolveAudioTarget(resolved)
		if err != nil || rTarget.API != ai.APIGoogleVertex {
			t.Fatalf("ResolveAudioTarget = (%+v, %v), want vertex", rTarget, err)
		}
	})
}

func TestTranscribeAudioGeminiAPIAndVertex(t *testing.T) {
	wav := []byte("RIFFxxxxWAVEfmt payload")

	t.Run("gemini API key request, /v1beta dedup, and response", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "key-123")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_BASE_URL", "https://example.test/v1beta/")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "google:api_key/gemini-2.5-flash"},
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

	t.Run("gemini-2.5-pro omits thinkingBudget:0 and raises maxOutputTokens", func(t *testing.T) {
		body := buildGeminiAudioRequestBody("google", "gemini-2.5-pro", geminiAudioTranscribePrompt, "Transcribe this audio.", wav, "audio/wav", 512)
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), `"thinkingBudget":0`) {
			t.Fatalf("gemini-2.5-pro must not send thinkingBudget:0 (causes HTTP 400): %s", raw)
		}
		genCfg, _ := body["generationConfig"].(map[string]any)
		if maxTok, _ := genCfg["maxOutputTokens"].(int); maxTok < 2048 {
			t.Fatalf("gemini-2.5-pro maxOutputTokens = %d, want >= 2048", maxTok)
		}
	})

	t.Run("vertex GLOBAL uppercase region and silence cleanup", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "proj-1")
		t.Setenv("GOOGLE_CLOUD_LOCATION", "GLOBAL")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "google:vertex/gemini-2.5-flash"},
		}

		origClient := audioHTTPClient
		origTok := vertexTokenFunc
		origADC := hasVertexADCFunc
		t.Cleanup(func() {
			audioHTTPClient = origClient
			vertexTokenFunc = origTok
			hasVertexADCFunc = origADC
		})
		hasVertexADCFunc = func() bool { return true }
		vertexTokenFunc = func(context.Context) (string, error) { return "tok-abc", nil }

		var gotURL, gotAuth string
		audioHTTPClient = &http.Client{
			Transport: audioRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotURL = req.URL.String()
				gotAuth = req.Header.Get("Authorization")
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"\"\""}]}}]}`)),
					Header:     make(http.Header),
				}, nil
			}),
		}

		res, err := TranscribeAudio(context.Background(), cfg, wav, "audio/wav")
		if err != nil {
			t.Fatalf("TranscribeAudio vertex: %v", err)
		}
		wantURL := "https://aiplatform.googleapis.com/v1/projects/proj-1/locations/global/publishers/google/models/gemini-2.5-flash:generateContent"
		if gotURL != wantURL {
			t.Fatalf("vertex url = %q, want %q", gotURL, wantURL)
		}
		if gotAuth != "Bearer tok-abc" {
			t.Fatalf("auth = %q", gotAuth)
		}
		if res.Text != "" {
			t.Fatalf("expected empty quotes cleaned to empty string, got %q", res.Text)
		}
	})

	t.Run("promptFeedback block, usageMetadata, and UTF-8 safe error truncation", func(t *testing.T) {
		if _, _, err := parseGeminiAudioResponse([]byte(`{"promptFeedback":{"blockReason":"SAFETY"}}`)); err == nil || !strings.Contains(err.Error(), "SAFETY") {
			t.Fatalf("expected SAFETY block error, got %v", err)
		}
		if _, _, err := parseGeminiAudioResponse([]byte(`{"candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[]}}]}`)); err == nil || !strings.Contains(err.Error(), "MAX_TOKENS") {
			t.Fatalf("expected MAX_TOKENS error on empty parts, got %v", err)
		}
		txt, usage, err := parseGeminiAudioResponse([]byte(`{"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":18},"candidates":[{"content":{"parts":[{"text":"TRANSCRIPT: hi\nREPLY\nHello!"}]}}]}`))
		if err != nil || txt != "TRANSCRIPT: hi\nREPLY\nHello!" || usage.Input != 120 || usage.Output != 18 {
			t.Fatalf("parseGeminiAudioResponse = (%q, %+v, %v)", txt, usage, err)
		}
		longUTF8 := []byte(strings.Repeat("错", 250))
		msg := parseGeminiErrorMessage(longUTF8)
		if !utf8.ValidString(msg) || !strings.HasSuffix(msg, "…") {
			t.Fatalf("invalid UTF-8 truncation: valid=%v msg=%q", utf8.ValidString(msg), msg)
		}
	})
}
