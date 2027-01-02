package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func isolateAudioTestHome(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)
}

func TestResolveAlibabaAndCustomAudioTargets(t *testing.T) {
	t.Run("Alibaba accepts Qwen-Omni HTTP models and rejects text/realtime models", func(t *testing.T) {
		isolateAudioTestHome(t)
		t.Setenv("DASHSCOPE_API_KEY", "sk-dash-test")

		for _, ref := range []string{
			"alibaba:api_key/qwen3-omni-flash",
			"alibaba/qwen-omni-turbo",
			"alibaba:api_key/qwen2-5-omni-7b",
			"alibaba:api_key/qwen3.8-omni-flash",
		} {
			cfg := setting.NewData()
			cfg.Models = map[setting.ModelSlot]setting.ModelConfig{setting.SlotFast: {Model: ref}}
			target, err := ResolveFastAudioTarget(cfg)
			if err != nil {
				t.Fatalf("ResolveFastAudioTarget(%s) failed: %v", ref, err)
			}
			if target.API != ai.APIOpenAIChat || !target.DataURI || target.Provider != "alibaba:api_key" {
				t.Fatalf("target(%s) = %+v, want alibaba:api_key APIOpenAIChat DataURI=true", ref, target)
			}
		}

		for _, ref := range []string{
			"alibaba:api_key/qwen3-omni-flash-realtime",
			"alibaba:api_key/qwen-omni-turbo-realtime",
			"alibaba:api_key/qwen-plus",
			"alibaba:api_key/qwen3-vl-plus",
			"alibaba:api_key/qwen3-coder-flash",
		} {
			cfg := setting.NewData()
			cfg.Models = map[setting.ModelSlot]setting.ModelConfig{setting.SlotFast: {Model: ref}}
			if SupportsFastVoice(cfg) {
				t.Fatalf("expected %s not to support HTTP voice input", ref)
			}
		}

		t.Setenv("DASHSCOPE_API_KEY", "")
		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "alibaba:api_key/qwen3-omni-flash"},
		}
		if SupportsFastVoice(cfg) {
			t.Fatal("missing DASHSCOPE_API_KEY must not advertise Alibaba voice")
		}
	})

	t.Run("Custom accepts local audio-capable models without API key and validates hostnames", func(t *testing.T) {
		isolateAudioTestHome(t)
		t.Setenv(CustomBaseURLEnvVar, "http://localhost:8000/v1")
		t.Setenv(CustomAPIKeyEnvVar, "")

		resolved := ResolvedModel{
			ProviderID: CustomProvider,
			AuthMethod: AuthAPIKey,
			ModelID:    "Qwen/Qwen2.5-Omni-7B",
		}
		target, err := ResolveAudioTarget(resolved)
		if err != nil {
			t.Fatalf("ResolveAudioTarget(custom) failed: %v", err)
		}
		if target.API != ai.APIOpenAIChat || target.DataURI || target.BaseURL != "http://localhost:8000/v1" {
			t.Fatalf("custom local target = %+v", target)
		}

		for _, id := range []string{"qwen3-32b", "llama-3.3-70b", "whisper-large-v3", "qwen3-omni-flash-realtime", "gemini-2.5-computer-use"} {
			if SupportsAudio(ResolvedModel{ProviderID: CustomProvider, AuthMethod: AuthAPIKey, ModelID: id}) {
				t.Fatalf("custom text/unsupported model %s should not support audio", id)
			}
		}

		// Real DashScope hostname enables DataURI, while lookalike domain must not.
		t.Setenv(CustomBaseURLEnvVar, "https://dashscope.aliyuncs.com/compatible-mode/v1")
		dashCustom, err := ResolveAudioTarget(resolved)
		if err != nil || !dashCustom.DataURI {
			t.Fatalf("custom DashScope URL should enable DataURI: target=%+v err=%v", dashCustom, err)
		}
		t.Setenv(CustomBaseURLEnvVar, "https://evil-aliyuncs.com/v1")
		spoofCustom, err := ResolveAudioTarget(resolved)
		if err != nil || spoofCustom.DataURI {
			t.Fatalf("non-aliyuncs hostname must not enable DataURI: target=%+v err=%v", spoofCustom, err)
		}
	})
}

func TestCompleteOpenAIAudioAlibabaSSEAndCustom(t *testing.T) {
	wav := []byte("RIFFxxxxWAVEfmt payload")
	wantB64 := base64.StdEncoding.EncodeToString(wav)

	t.Run("Alibaba qwen3-omni-flash sends SSE data URI, disables thinking, and records usage", func(t *testing.T) {
		isolateAudioTestHome(t)
		t.Setenv("DASHSCOPE_API_KEY", "sk-dash-123")
		t.Setenv("DASHSCOPE_BASE_URL", "https://dashscope.example.test/compatible-mode/v1")

		origClient := audioHTTPClient
		t.Cleanup(func() { audioHTTPClient = origClient })

		var gotURL, gotAuth string
		var gotBody map[string]any
		audioHTTPClient = &http.Client{
			Transport: audioRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotURL = req.URL.String()
				gotAuth = req.Header.Get("Authorization")
				raw, _ := io.ReadAll(req.Body)
				_ = json.Unmarshal(raw, &gotBody)
				sse := strings.Join([]string{
					`: keepalive`,
					`data: {"choices":[{"delta":{"content":"TRANSCRIPT: check build\n"}}]}`,
					`data: {"choices":[{"delta":{"content":[{"type":"text","text":"DELEGATE 1"}]}}]}`,
					`data: {"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":14}}`,
					`data: [DONE]`,
					"",
				}, "\n")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}),
		}

		var recordedUsage ai.Usage
		admit := func(_ context.Context, _ string, _ ai.Model, _ *ai.Request) (CompletionFinish, error) {
			return func(_ context.Context, resp *ai.Response, err error) error {
				if err == nil && resp != nil {
					recordedUsage = resp.Usage
				}
				return nil
			}, nil
		}

		target, err := ResolveAudioTarget(ResolvedModel{
			ProviderID: Alibaba,
			AuthMethod: AuthAPIKey,
			ModelID:    "qwen3-omni-flash",
		})
		if err != nil {
			t.Fatalf("ResolveAudioTarget: %v", err)
		}
		res, err := CompleteAudioPromptWithTarget(context.Background(), target, "sys prompt", "user prompt", wav, " audio/wav ", 256, admit)
		if err != nil {
			t.Fatalf("CompleteAudioPromptWithTarget: %v", err)
		}
		if gotAuth != "Bearer sk-dash-123" || !strings.HasSuffix(gotURL, "/chat/completions") {
			t.Fatalf("unexpected request url=%q auth=%q", gotURL, gotAuth)
		}
		if gotBody["stream"] != true || gotBody["enable_thinking"] != false {
			t.Fatalf("expected stream=true and enable_thinking=false, got %+v", gotBody)
		}
		msgs, _ := gotBody["messages"].([]any)
		userMsg, _ := msgs[1].(map[string]any)
		parts, _ := userMsg["content"].([]any)
		audioPart, _ := parts[0].(map[string]any)
		ia, _ := audioPart["input_audio"].(map[string]any)
		if ia["data"] != "data:audio/wav;base64,"+wantB64 || ia["format"] != "wav" {
			t.Fatalf("unexpected input_audio payload: %+v", ia)
		}
		if res.Text != "TRANSCRIPT: check build\nDELEGATE 1" {
			t.Fatalf("res.Text = %q", res.Text)
		}
		if recordedUsage.Input != 120 || recordedUsage.Output != 14 {
			t.Fatalf("recordedUsage = %+v, want {120 14}", recordedUsage)
		}
	})

	t.Run("Custom resolves SAN_CUSTOM_API_KEY from secrets.json, omits modalities for non-omni proxy, and validates BaseURL", func(t *testing.T) {
		isolateAudioTestHome(t)
		t.Setenv(CustomBaseURLEnvVar, "http://localhost:8000/v1")
		t.Setenv(CustomAPIKeyEnvVar, "")
		if err := secret.Default().Set(CustomAPIKeyEnvVar, "sk-from-secrets"); err != nil {
			t.Fatalf("secret.Set: %v", err)
		}

		origClient := audioHTTPClient
		t.Cleanup(func() { audioHTTPClient = origClient })

		var gotAuth string
		var gotBody map[string]any
		audioHTTPClient = &http.Client{
			Transport: audioRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotAuth = req.Header.Get("Authorization")
				raw, _ := io.ReadAll(req.Body)
				_ = json.Unmarshal(raw, &gotBody)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":[{"type":"text","text":"hello secret custom"}]}}],"usage":{"prompt_tokens":42,"completion_tokens":5}}`)),
				}, nil
			}),
		}

		target, err := ResolveAudioTarget(ResolvedModel{
			ProviderID: CustomProvider,
			AuthMethod: AuthAPIKey,
			ModelID:    "gemini-2.5-flash",
		})
		if err != nil {
			t.Fatalf("ResolveAudioTarget: %v", err)
		}
		res, err := TranscribeAudioWithTarget(context.Background(), target, wav, "audio/wav")
		if err != nil {
			t.Fatalf("TranscribeAudioWithTarget: %v", err)
		}
		if gotAuth != "Bearer sk-from-secrets" {
			t.Fatalf("expected Authorization from secrets.json, got %q", gotAuth)
		}
		if _, hasMod := gotBody["modalities"]; hasMod {
			t.Fatalf("non-omni Custom proxy should omit modalities: %+v", gotBody)
		}
		if res.Text != "hello secret custom" {
			t.Fatalf("res.Text = %q", res.Text)
		}

		// Pre-populated invalid BaseURL on Custom AudioTarget is rejected.
		badTarget := target
		badTarget.BaseURL = "ftp://bad.example/v1"
		if _, err := TranscribeAudioWithTarget(context.Background(), badTarget, wav, "audio/wav"); err == nil {
			t.Fatal("expected invalid custom BaseURL scheme to be rejected")
		}
	})

	t.Run("Custom keyless local endpoint sends raw base64 and no Authorization", func(t *testing.T) {
		isolateAudioTestHome(t)
		t.Setenv(CustomBaseURLEnvVar, "http://localhost:8000/v1")
		t.Setenv(CustomAPIKeyEnvVar, "")

		origClient := audioHTTPClient
		t.Cleanup(func() { audioHTTPClient = origClient })

		var gotAuth string
		var gotBody map[string]any
		audioHTTPClient = &http.Client{
			Transport: audioRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotAuth = req.Header.Get("Authorization")
				raw, _ := io.ReadAll(req.Body)
				_ = json.Unmarshal(raw, &gotBody)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"hello local omni"}}]}`)),
				}, nil
			}),
		}

		target, err := ResolveAudioTarget(ResolvedModel{
			ProviderID: CustomProvider,
			AuthMethod: AuthAPIKey,
			ModelID:    "Qwen/Qwen2.5-Omni-7B",
		})
		if err != nil {
			t.Fatalf("ResolveAudioTarget: %v", err)
		}
		res, err := TranscribeAudioWithTarget(context.Background(), target, wav, "audio/wav")
		if err != nil {
			t.Fatalf("TranscribeAudioWithTarget: %v", err)
		}
		if gotAuth != "" {
			t.Fatalf("expected empty Authorization for keyless local endpoint, got %q", gotAuth)
		}
		if _, hasThinking := gotBody["enable_thinking"]; hasThinking {
			t.Fatalf("custom endpoint should not receive DashScope-only enable_thinking: %+v", gotBody)
		}
		msgs, _ := gotBody["messages"].([]any)
		userMsg, _ := msgs[1].(map[string]any)
		parts, _ := userMsg["content"].([]any)
		audioPart, _ := parts[0].(map[string]any)
		ia, _ := audioPart["input_audio"].(map[string]any)
		if ia["data"] != wantB64 {
			t.Fatalf("local custom endpoint should receive raw base64, got %v", ia["data"])
		}
		if res.Text != "hello local omni" {
			t.Fatalf("res.Text = %q", res.Text)
		}
	})

	t.Run("surfaces HTTP, SSE string/top-level errors, and empty content_filter/length finish reasons", func(t *testing.T) {
		isolateAudioTestHome(t)
		t.Setenv("DASHSCOPE_API_KEY", "sk-dash-123")

		origClient := audioHTTPClient
		t.Cleanup(func() { audioHTTPClient = origClient })

		target, err := ResolveAudioTarget(ResolvedModel{
			ProviderID: Alibaba,
			AuthMethod: AuthAPIKey,
			ModelID:    "qwen-omni-turbo",
		})
		if err != nil {
			t.Fatalf("ResolveAudioTarget: %v", err)
		}

		cases := []struct {
			name    string
			status  int
			ct      string
			body    string
			wantErr string
		}{
			{
				name:    "HTTP 400 DashScope top-level message",
				status:  http.StatusBadRequest,
				ct:      "application/json",
				body:    `{"code":"InvalidParameter","message":"audio too long"}`,
				wantErr: "audio too long",
			},
			{
				name:    "SSE object error",
				status:  http.StatusOK,
				ct:      "text/event-stream",
				body:    "data: {\"error\":{\"message\":\"rate limited\"}}\n\n",
				wantErr: "rate limited",
			},
			{
				name:    "SSE string error",
				status:  http.StatusOK,
				ct:      "text/event-stream",
				body:    "data: {\"error\":\"upstream failed\"}\n\n",
				wantErr: "upstream failed",
			},
			{
				name:    "SSE DashScope top-level error",
				status:  http.StatusOK,
				ct:      "text/event-stream",
				body:    "data: {\"code\":\"Throttling\",\"message\":\"quota exceeded\"}\n\n",
				wantErr: "quota exceeded",
			},
			{
				name:    "SSE empty content_filter finish reason",
				status:  http.StatusOK,
				ct:      "text/event-stream",
				body:    "data: {\"choices\":[{\"finish_reason\":\"content_filter\",\"delta\":{\"content\":\"\"}}]}\n\n",
				wantErr: "content_filter",
			},
			{
				name:    "JSON empty length finish reason",
				status:  http.StatusOK,
				ct:      "application/json",
				body:    `{"choices":[{"finish_reason":"length","message":{"content":""}}]}`,
				wantErr: "length",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				audioHTTPClient = &http.Client{
					Transport: audioRoundTripFunc(func(req *http.Request) (*http.Response, error) {
						var body map[string]any
						raw, _ := io.ReadAll(req.Body)
						_ = json.Unmarshal(raw, &body)
						if _, has := body["enable_thinking"]; has {
							t.Errorf("legacy qwen-omni-turbo should not send enable_thinking")
						}
						return &http.Response{
							StatusCode: tc.status,
							Header:     http.Header{"Content-Type": []string{tc.ct}},
							Body:       io.NopCloser(strings.NewReader(tc.body)),
						}, nil
					}),
				}
				if _, err := TranscribeAudioWithTarget(context.Background(), target, wav, "audio/wav"); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got err=%v, want containing %q", err, tc.wantErr)
				}
			})
		}
	})
}

func TestResolveOpenAIAudioTargets(t *testing.T) {
	t.Run("OpenAI accepts audio chat models and rejects text, realtime, transcription and speech models", func(t *testing.T) {
		isolateAudioTestHome(t)
		t.Setenv("OPENAI_API_KEY", "sk-openai-test")
		t.Setenv("OPENAI_BASE_URL", "https://openai.example.test/v1")

		for _, ref := range []string{
			"openai:api_key/gpt-4o-audio-preview",
			"openai:api_key/gpt-4o-mini-audio-preview",
			"openai/gpt-4o-audio-preview",
		} {
			cfg := setting.NewData()
			cfg.Models = map[setting.ModelSlot]setting.ModelConfig{setting.SlotFast: {Model: ref}}
			target, err := ResolveFastAudioTarget(cfg)
			if err != nil {
				t.Fatalf("ResolveFastAudioTarget(%s) failed: %v", ref, err)
			}
			if target.API != ai.APIOpenAIChat || target.Provider != "openai:api_key" {
				t.Fatalf("target(%s) = %+v, want openai:api_key APIOpenAIChat", ref, target)
			}
			// OpenAI takes bare base64 for input_audio, not a data URI.
			if target.DataURI {
				t.Fatalf("target(%s) uses a data URI, want bare base64", ref)
			}
			if target.BaseURL != "https://openai.example.test/v1" {
				t.Fatalf("target(%s).BaseURL = %q, want OPENAI_BASE_URL", ref, target.BaseURL)
			}
		}

		for _, ref := range []string{
			"openai:api_key/gpt-4o-mini",
			"openai:api_key/gpt-4o-realtime-preview",
			"openai:api_key/gpt-4o-mini-tts",
			"openai:api_key/gpt-4o-transcribe",
			"openai:api_key/whisper-1",
		} {
			cfg := setting.NewData()
			cfg.Models = map[setting.ModelSlot]setting.ModelConfig{setting.SlotFast: {Model: ref}}
			if SupportsFastVoice(cfg) {
				t.Fatalf("expected %s not to support HTTP voice input", ref)
			}
		}

		t.Setenv("OPENAI_API_KEY", "")
		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "openai:api_key/gpt-4o-audio-preview"},
		}
		if SupportsFastVoice(cfg) {
			t.Fatal("missing OPENAI_API_KEY must not advertise OpenAI voice")
		}
	})
}

func TestCompleteOpenAIAudioOpenAI(t *testing.T) {
	wav := []byte("RIFFxxxxWAVEfmt payload")
	wantB64 := base64.StdEncoding.EncodeToString(wav)

	isolateAudioTestHome(t)
	t.Setenv("OPENAI_API_KEY", "sk-openai-123")
	t.Setenv("OPENAI_BASE_URL", "https://openai.example.test/v1")

	origClient := audioHTTPClient
	t.Cleanup(func() { audioHTTPClient = origClient })

	var gotURL, gotAuth string
	var gotBody map[string]any
	audioHTTPClient = &http.Client{
		Transport: audioRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotURL = req.URL.String()
			gotAuth = req.Header.Get("Authorization")
			raw, _ := io.ReadAll(req.Body)
			_ = json.Unmarshal(raw, &gotBody)
			sse := strings.Join([]string{
				`data: {"choices":[{"delta":{"content":"check the build"}}]}`,
				`data: {"choices":[],"usage":{"prompt_tokens":90,"completion_tokens":6}}`,
				`data: [DONE]`,
				"",
			}, "\n")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}, nil
		}),
	}

	target, err := ResolveAudioTarget(ResolvedModel{
		ProviderID: OpenAI,
		AuthMethod: AuthAPIKey,
		ModelID:    "gpt-4o-audio-preview",
	})
	if err != nil {
		t.Fatalf("ResolveAudioTarget: %v", err)
	}
	res, err := CompleteAudioPromptWithTarget(context.Background(), target, "", "user prompt", wav, "audio/wav", 256, nil)
	if err != nil {
		t.Fatalf("CompleteAudioPromptWithTarget: %v", err)
	}
	if gotAuth != "Bearer sk-openai-123" || gotURL != "https://openai.example.test/v1/chat/completions" {
		t.Fatalf("unexpected request url=%q auth=%q", gotURL, gotAuth)
	}
	if gotBody["stream"] != true {
		t.Fatalf("expected stream=true, got %+v", gotBody)
	}
	if modalities, ok := gotBody["modalities"].([]any); !ok || len(modalities) != 1 || modalities[0] != "text" {
		t.Fatalf("expected modalities [text], got %+v", gotBody["modalities"])
	}
	msgs, _ := gotBody["messages"].([]any)
	userMsg, _ := msgs[0].(map[string]any)
	parts, _ := userMsg["content"].([]any)
	audioPart, _ := parts[0].(map[string]any)
	ia, _ := audioPart["input_audio"].(map[string]any)
	if ia["data"] != wantB64 || ia["format"] != "wav" {
		t.Fatalf("unexpected input_audio payload: %+v", ia)
	}
	if res.Text != "check the build" {
		t.Fatalf("res.Text = %q", res.Text)
	}
}
