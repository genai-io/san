package llm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"golang.org/x/oauth2/google"
)

const (
	defaultGeminiBaseURL   = "https://generativelanguage.googleapis.com"
	vertexCloudScope       = "https://www.googleapis.com/auth/cloud-platform"
	audioTranscribeTimeout = 20 * time.Second
)

const geminiAudioTranscribePrompt = `Transcribe the user's speech accurately.
Preserve programming identifiers, CLI commands, file paths, and mixed Chinese/English technical terms verbatim.
Output ONLY the transcript text with no markdown, timestamps, or commentary.
If the audio contains only silence or background noise with no intelligible speech, output an empty string.`

// AudioTarget identifies the resolved audio-capable fast model endpoint.
type AudioTarget struct {
	Provider string
	ModelID  string
	API      ai.API
}

// AudioTranscription holds one completed audio-to-text transcription.
type AudioTranscription struct {
	Text    string
	Target  AudioTarget
	Elapsed time.Duration
}

var (
	audioHTTPClient = &http.Client{Timeout: audioTranscribeTimeout}
	vertexTokenFunc = defaultVertexAccessToken
)

func defaultVertexAccessToken(ctx context.Context) (string, error) {
	ts, err := google.DefaultTokenSource(ctx, vertexCloudScope)
	if err != nil {
		return "", fmt.Errorf("vertex ADC token source: %w", err)
	}
	tok, err := ts.Token()
	if err != nil {
		return "", fmt.Errorf("vertex ADC token: %w", err)
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return "", errors.New("vertex ADC returned empty access token")
	}
	return tok.AccessToken, nil
}

// SupportsBlinkVoice reports whether the currently configured Fast model
// (System 1, models.blink) supports native audio input with active credentials.
func SupportsBlinkVoice(cfg *setting.Data) bool {
	_, err := ResolveBlinkAudioTarget(cfg)
	return err == nil
}

// ResolveBlinkAudioTarget resolves audio transcription strictly from the
// configured models.blink (Fast model / System 1) slot. Non-audio fast models
// (e.g. text-only Claude/DeepSeek) stay text-only and never silently fall back
// to another provider.
func ResolveBlinkAudioTarget(cfg *setting.Data) (AudioTarget, error) {
	if cfg == nil {
		return AudioTarget{}, errors.New("Fast model (System 1) is not configured")
	}
	slot := cfg.ResolveModelConfig(setting.SlotBlink)
	if slot.IsZero() || slot.IsInherit() || setting.IsAutoModel(slot.Model) {
		return AudioTarget{}, errors.New("Fast model (System 1) is not configured in /models → Auto")
	}

	provPart, modelID, ok := strings.Cut(strings.TrimSpace(slot.Model), "/")
	if !ok || strings.TrimSpace(modelID) == "" {
		return AudioTarget{}, fmt.Errorf("Fast model %q does not support voice input; choose an audio-capable Gemini model in /models → Auto", slot.Model)
	}
	provPart = strings.ToLower(strings.TrimSpace(provPart))
	modelID = strings.TrimSpace(modelID)

	switch provPart {
	case "google", "google:api_key":
		if !isAudioCapableGeminiModel("google", modelID) {
			return AudioTarget{}, fmt.Errorf("Fast model %q does not support audio input", slot.Model)
		}
		if cmp.Or(secret.Resolve("GOOGLE_API_KEY"), secret.Resolve("GEMINI_API_KEY")) == "" {
			return AudioTarget{}, errors.New("GOOGLE_API_KEY (or GEMINI_API_KEY) is not set for Gemini voice input")
		}
		return AudioTarget{
			Provider: providerKey(Google, AuthAPIKey),
			ModelID:  modelID,
			API:      ai.APIGoogleGenAI,
		}, nil

	case "google:vertex", "vertex":
		if !isAudioCapableGeminiModel("google-vertex", modelID) {
			return AudioTarget{}, fmt.Errorf("Fast model %q does not support audio input", slot.Model)
		}
		if resolveVertexImageProject() == "" {
			return AudioTarget{}, errors.New("GOOGLE_CLOUD_PROJECT is not set for Vertex Gemini voice input")
		}
		return AudioTarget{
			Provider: providerKey(Google, AuthVertex),
			ModelID:  modelID,
			API:      ai.APIGoogleVertex,
		}, nil

	default:
		return AudioTarget{}, fmt.Errorf("Fast model %q is text-only; choose an audio-capable Gemini model in /models → Auto for voice", slot.Model)
	}
}

func isAudioCapableGeminiModel(vendorID, modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if !strings.HasPrefix(lower, "gemini") {
		return false
	}
	if strings.Contains(lower, "image") || strings.Contains(lower, "embedding") || strings.Contains(lower, "tts") {
		return false
	}
	if l, ok := loadedModelData()[vendorID]; ok {
		if spec, found := l.find(modelID); found && spec.Modalities != nil && len(spec.Modalities.Input) > 0 {
			return slices.Contains(spec.Modalities.Input, "audio")
		}
	}
	return true
}

// TranscribeAudio sends raw audio bytes (e.g. audio/wav) to the audio-capable
// models.blink Gemini endpoint and returns the verbatim transcript.
func TranscribeAudio(ctx context.Context, cfg *setting.Data, audio []byte, mimeType string) (AudioTranscription, error) {
	if len(audio) == 0 {
		return AudioTranscription{}, errors.New("empty audio payload")
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "audio/wav"
	}
	target, err := ResolveBlinkAudioTarget(cfg)
	if err != nil {
		return AudioTranscription{}, err
	}

	start := time.Now()
	endpointURL, headers, err := buildGeminiAudioEndpoint(ctx, target)
	if err != nil {
		return AudioTranscription{}, err
	}

	reqBody := buildGeminiAudioRequestBody(target.ModelID, audio, mimeType)
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return AudioTranscription{}, fmt.Errorf("marshal audio request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(rawReq))
	if err != nil {
		return AudioTranscription{}, fmt.Errorf("build audio request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := audioHTTPClient.Do(httpReq)
	if err != nil {
		return AudioTranscription{}, fmt.Errorf("gemini audio request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return AudioTranscription{}, fmt.Errorf("read gemini audio response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return AudioTranscription{}, fmt.Errorf("gemini audio transcription failed (%d): %s", resp.StatusCode, parseGeminiErrorMessage(body))
	}

	text, err := parseGeminiAudioTranscript(body)
	if err != nil {
		return AudioTranscription{}, err
	}
	return AudioTranscription{
		Text:    cleanTranscript(text),
		Target:  target,
		Elapsed: time.Since(start),
	}, nil
}

func buildGeminiAudioEndpoint(ctx context.Context, target AudioTarget) (string, map[string]string, error) {
	escapedModel := url.PathEscape(target.ModelID)
	switch target.API {
	case ai.APIGoogleGenAI:
		key := cmp.Or(secret.Resolve("GOOGLE_API_KEY"), secret.Resolve("GEMINI_API_KEY"))
		if key == "" {
			return "", nil, errors.New("GOOGLE_API_KEY is not set")
		}
		base := strings.TrimRight(cmp.Or(secret.Resolve("GOOGLE_BASE_URL"), secret.Resolve("GEMINI_BASE_URL"), defaultGeminiBaseURL), "/")
		endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", base, escapedModel)
		return endpoint, map[string]string{"x-goog-api-key": key}, nil

	case ai.APIGoogleVertex:
		project := resolveVertexImageProject()
		if project == "" {
			return "", nil, errors.New("GOOGLE_CLOUD_PROJECT is not set")
		}
		region := resolveVertexImageRegion()
		host := "https://aiplatform.googleapis.com"
		if region != "" && region != "global" {
			host = fmt.Sprintf("https://%s-aiplatform.googleapis.com", region)
		} else {
			region = "global"
		}
		tok, err := vertexTokenFunc(ctx)
		if err != nil {
			return "", nil, err
		}
		endpoint := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			host, url.PathEscape(project), url.PathEscape(region), escapedModel)
		return endpoint, map[string]string{"Authorization": "Bearer " + tok}, nil

	default:
		return "", nil, fmt.Errorf("unsupported audio API %q", target.API)
	}
}

func buildGeminiAudioRequestBody(modelID string, audio []byte, mimeType string) map[string]any {
	genCfg := map[string]any{
		"temperature":     0,
		"maxOutputTokens": 512,
	}
	if strings.Contains(strings.ToLower(modelID), "2.5") {
		genCfg["thinkingConfig"] = map[string]any{"thinkingBudget": 0}
	}
	return map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": geminiAudioTranscribePrompt}},
		},
		"contents": []map[string]any{
			{
				"role": "user",
				"parts": []map[string]any{
					{
						"inlineData": map[string]any{
							"mimeType": mimeType,
							"data":     base64.StdEncoding.EncodeToString(audio),
						},
					},
					{"text": "Transcribe this audio."},
				},
			},
		},
		"generationConfig": genCfg,
	}
}

func parseGeminiAudioTranscript(body []byte) (string, error) {
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("parse gemini audio response: %w", err)
	}
	if len(parsed.Candidates) == 0 {
		return "", nil
	}
	var sb strings.Builder
	for _, p := range parsed.Candidates[0].Content.Parts {
		if p.Thought || p.Text == "" {
			continue
		}
		sb.WriteString(p.Text)
	}
	return sb.String(), nil
}

func parseGeminiErrorMessage(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return strings.TrimSpace(parsed.Error.Message)
	}
	msg := strings.TrimSpace(string(body))
	if len(msg) > 200 {
		msg = msg[:200] + "…"
	}
	return msg
}

func cleanTranscript(raw string) string {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "", "[silence]", "(silence)", "[no speech]", "(no speech)", "[inaudible]", "(inaudible)", "silence":
		return ""
	}
	return s
}
