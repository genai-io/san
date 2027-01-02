package llm

import (
	"bufio"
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
	"os"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/catalog"
)

const defaultAlibabaBaseURL = "https://dashscope.aliyuncs.com/compatible-mode/v1"

func isDashScopeHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "aliyuncs.com" || strings.HasSuffix(host, ".aliyuncs.com")
}

func resolveAlibabaAudioTarget(auth AuthMethod, modelID, displayRef string) (AudioTarget, error) {
	if auth != "" && auth != AuthAPIKey {
		return AudioTarget{}, fmt.Errorf("Fast model %q uses unsupported auth %q for voice input", displayRef, auth)
	}
	if !isAudioCapableAlibabaModel(modelID) {
		return AudioTarget{}, fmt.Errorf("Fast model %q does not support audio input", displayRef)
	}
	if alibabaAudioKey() == "" {
		return AudioTarget{}, errors.New("DASHSCOPE_API_KEY is not set for Alibaba voice input")
	}
	return AudioTarget{
		Provider: providerKey(Alibaba, AuthAPIKey),
		ModelID:  modelID,
		API:      ai.APIOpenAIChat,
		BaseURL:  alibabaAudioBaseURL(),
		DataURI:  true,
	}, nil
}

func resolveCustomAudioTarget(auth AuthMethod, modelID, displayRef string) (AudioTarget, error) {
	if auth != "" && auth != AuthAPIKey {
		return AudioTarget{}, fmt.Errorf("Fast model %q uses unsupported auth %q for voice input", displayRef, auth)
	}
	if !isAudioCapableCustomModel(modelID) {
		return AudioTarget{}, fmt.Errorf("Fast model %q does not support audio input", displayRef)
	}
	vendor, err := customVendor()
	if err != nil {
		return AudioTarget{}, err
	}
	return AudioTarget{
		Provider: providerKey(CustomProvider, AuthAPIKey),
		ModelID:  modelID,
		API:      ai.APIOpenAIChat,
		BaseURL:  vendor.BaseURL,
		DataURI:  isDashScopeHost(vendor.BaseURL),
	}, nil
}

func isAudioCapableOpenAIModel(modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "realtime") || strings.Contains(lower, "tts") || strings.Contains(lower, "transcribe") || strings.Contains(lower, "whisper") {
		return false
	}
	if l, ok := loadedModelData()["openai"]; ok {
		if spec, found := l.find(modelID); found && spec.Modalities != nil && len(spec.Modalities.Input) > 0 {
			return slices.Contains(spec.Modalities.Input, "audio")
		}
	}
	return strings.Contains(lower, "omni") || strings.Contains(lower, "-audio")
}

func openAIAudioKey() string {
	if vendor, ok := catalog.Find("openai"); ok {
		if key, _ := vendor.KeyFromEnv(os.Getenv); key != "" {
			return key
		}
		if key, _ := vendor.KeyFromEnv(secret.Resolve); key != "" {
			return key
		}
	}
	return cmp.Or(strings.TrimSpace(os.Getenv("OPENAI_API_KEY")), secret.Resolve("OPENAI_API_KEY"))
}

func openAIAudioBaseURL() string {
	if vendor, ok := catalog.Find("openai"); ok {
		if u, err := vendor.BaseURLFromEnv(secret.Resolve); err == nil && strings.TrimSpace(u) != "" {
			return strings.TrimRight(strings.TrimSpace(u), "/")
		}
		if strings.TrimSpace(vendor.BaseURL) != "" {
			return strings.TrimRight(strings.TrimSpace(vendor.BaseURL), "/")
		}
	}
	return strings.TrimRight(strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")), "/")
}

func resolveOpenAIAudioTarget(auth AuthMethod, modelID, displayRef string) (AudioTarget, error) {
	if auth != "" && auth != AuthAPIKey {
		return AudioTarget{}, fmt.Errorf("Fast model %q uses unsupported auth %q for voice input", displayRef, auth)
	}
	if !isAudioCapableOpenAIModel(modelID) {
		return AudioTarget{}, fmt.Errorf("Fast model %q does not support audio input", displayRef)
	}
	if openAIAudioKey() == "" {
		return AudioTarget{}, errors.New("OPENAI_API_KEY is not set for OpenAI voice input")
	}
	return AudioTarget{
		Provider: providerKey(OpenAI, AuthAPIKey),
		ModelID:  modelID,
		API:      ai.APIOpenAIChat,
		BaseURL:  openAIAudioBaseURL(),
		// OpenAI takes bare base64 for input_audio, not a data URI.
		DataURI: false,
	}, nil
}

func isAudioCapableAlibabaModel(modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "realtime") || strings.Contains(lower, "image") || strings.Contains(lower, "embedding") || strings.Contains(lower, "tts") {
		return false
	}
	if l, ok := loadedModelData()["alibaba"]; ok {
		if spec, found := l.find(modelID); found && spec.Modalities != nil && len(spec.Modalities.Input) > 0 {
			return slices.Contains(spec.Modalities.Input, "audio")
		}
	}
	return strings.Contains(lower, "omni") || strings.Contains(lower, "-audio")
}

func isAudioCapableCustomModel(modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "realtime") || strings.Contains(lower, "image") || strings.Contains(lower, "embedding") || strings.Contains(lower, "tts") || strings.Contains(lower, "whisper") || strings.Contains(lower, "computer-use") {
		return false
	}
	return strings.Contains(lower, "omni") ||
		strings.Contains(lower, "audio") ||
		strings.Contains(lower, "gemini") ||
		strings.Contains(lower, "voxtral") ||
		strings.Contains(lower, "ultravox") ||
		strings.Contains(lower, "minicpm-o") ||
		strings.Contains(lower, "phi-4-multimodal") ||
		strings.Contains(lower, "glm-4-voice")
}

func alibabaAudioKey() string {
	if vendor, ok := catalog.Find("alibaba"); ok {
		if key, _ := vendor.KeyFromEnv(os.Getenv); key != "" {
			return key
		}
		if key, _ := vendor.KeyFromEnv(secret.Resolve); key != "" {
			return key
		}
	}
	return cmp.Or(strings.TrimSpace(os.Getenv("DASHSCOPE_API_KEY")), secret.Resolve("DASHSCOPE_API_KEY"))
}

func alibabaAudioBaseURL() string {
	if vendor, ok := catalog.Find("alibaba"); ok {
		if u, err := vendor.BaseURLFromEnv(secret.Resolve); err == nil && strings.TrimSpace(u) != "" {
			return strings.TrimRight(strings.TrimSpace(u), "/")
		}
		if strings.TrimSpace(vendor.BaseURL) != "" {
			return strings.TrimRight(strings.TrimSpace(vendor.BaseURL), "/")
		}
	}
	return defaultAlibabaBaseURL
}

func openAIAudioEndpoint(target AudioTarget) (string, map[string]string, error) {
	pid, _ := ParseProviderKey(target.Provider)
	baseURL := strings.TrimRight(strings.TrimSpace(target.BaseURL), "/")
	headers := map[string]string{}

	switch pid {
	case Alibaba:
		key := alibabaAudioKey()
		if key == "" {
			return "", nil, errors.New("DASHSCOPE_API_KEY is not set")
		}
		if baseURL == "" {
			baseURL = alibabaAudioBaseURL()
		}
		headers["Authorization"] = "Bearer " + key
	case OpenAI:
		key := openAIAudioKey()
		if key == "" {
			return "", nil, errors.New("OPENAI_API_KEY is not set")
		}
		if baseURL == "" {
			baseURL = openAIAudioBaseURL()
		}
		headers["Authorization"] = "Bearer " + key
	case CustomProvider:
		if baseURL == "" {
			vendor, err := customVendor()
			if err != nil {
				return "", nil, err
			}
			baseURL = vendor.BaseURL
		} else {
			validated, err := ValidateCustomBaseURL(baseURL)
			if err != nil {
				return "", nil, err
			}
			baseURL = validated
		}
		if key := cmp.Or(firstEnv(CustomAPIKeyEnvVar), strings.TrimSpace(secret.Resolve(CustomAPIKeyEnvVar))); key != "" {
			headers["Authorization"] = "Bearer " + key
		}
	default:
		return "", nil, fmt.Errorf("unsupported OpenAI-compatible audio provider %q", target.Provider)
	}
	if baseURL == "" {
		return "", nil, fmt.Errorf("missing base URL for audio provider %q", target.Provider)
	}
	return baseURL + "/chat/completions", headers, nil
}

func audioFormatFromMIME(mimeType string) string {
	lower := strings.ToLower(strings.TrimSpace(mimeType))
	switch {
	case strings.Contains(lower, "mp3"), strings.Contains(lower, "mpeg"):
		return "mp3"
	case strings.Contains(lower, "ogg"):
		return "ogg"
	case strings.Contains(lower, "flac"):
		return "flac"
	case strings.Contains(lower, "m4a"), strings.Contains(lower, "mp4"):
		return "m4a"
	default:
		return "wav"
	}
}

func shouldDisableAlibabaThinking(target AudioTarget) bool {
	pid, _ := ParseProviderKey(target.Provider)
	if pid != Alibaba {
		return false
	}
	if l, ok := loadedModelData()["alibaba"]; ok {
		if spec, found := l.find(target.ModelID); found {
			for _, opt := range spec.ReasoningOptions {
				if strings.EqualFold(strings.TrimSpace(opt.Type), "toggle") {
					return true
				}
			}
			return false
		}
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(target.ModelID)), "qwen3")
}

func shouldIncludeTextModality(target AudioTarget) bool {
	pid, _ := ParseProviderKey(target.Provider)
	if pid == Alibaba || target.DataURI {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(target.ModelID))
	return strings.Contains(lower, "omni") || strings.Contains(lower, "audio")
}

func buildOpenAIAudioRequestBody(target AudioTarget, systemPrompt, userPrompt string, audio []byte, mimeType string, maxOutputTokens int) map[string]any {
	if maxOutputTokens <= 0 {
		maxOutputTokens = 512
	}
	if strings.TrimSpace(userPrompt) == "" {
		userPrompt = "Transcribe this audio."
	}
	b64 := base64.StdEncoding.EncodeToString(audio)
	audioData := b64
	if target.DataURI {
		audioData = fmt.Sprintf("data:%s;base64,%s", mimeType, b64)
	}

	messages := make([]map[string]any, 0, 2)
	if strings.TrimSpace(systemPrompt) != "" {
		messages = append(messages, map[string]any{
			"role":    "system",
			"content": systemPrompt,
		})
	}
	messages = append(messages, map[string]any{
		"role": "user",
		"content": []map[string]any{
			{
				"type": "input_audio",
				"input_audio": map[string]any{
					"data":   audioData,
					"format": audioFormatFromMIME(mimeType),
				},
			},
			{
				"type": "text",
				"text": userPrompt,
			},
		},
	})

	body := map[string]any{
		"model":          target.ModelID,
		"temperature":    0,
		"max_tokens":     maxOutputTokens,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
		"messages":       messages,
	}
	if shouldIncludeTextModality(target) {
		body["modalities"] = []string{"text"}
	}
	if shouldDisableAlibabaThinking(target) {
		body["enable_thinking"] = false
	}
	return body
}

func completeOpenAIAudio(ctx context.Context, target AudioTarget, systemPrompt, userPrompt string, audio []byte, mimeType string, maxOutputTokens int) (string, ai.Usage, error) {
	endpointURL, headers, err := openAIAudioEndpoint(target)
	if err != nil {
		return "", ai.Usage{}, err
	}

	reqBody := buildOpenAIAudioRequestBody(target, systemPrompt, userPrompt, audio, mimeType, maxOutputTokens)
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return "", ai.Usage{}, fmt.Errorf("marshal audio request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(rawReq))
	if err != nil {
		return "", ai.Usage{}, fmt.Errorf("build audio request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := audioHTTPClient.Do(httpReq)
	if err != nil {
		return "", ai.Usage{}, fmt.Errorf("audio request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", ai.Usage{}, fmt.Errorf("read audio response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return "", ai.Usage{}, fmt.Errorf("audio request failed (%d): %s", resp.StatusCode, parseOpenAIAudioError(body))
	}

	return parseOpenAIAudioResponse(resp.Header.Get("Content-Type"), body)
}

// openAIContent decodes both plain string content and OpenAI-style structured
// content part arrays ([{"type":"text","text":"..."}]).
type openAIContent string

func (c *openAIContent) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*c = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*c = openAIContent(s)
		return nil
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return err
		}
		var sb strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				sb.WriteString(p.Text)
			}
		}
		*c = openAIContent(sb.String())
		return nil
	}
	return nil
}

func extractOpenAIErrorField(raw json.RawMessage, topCode, topMsg string) string {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if trimmed[0] == '"' {
			var s string
			if err := json.Unmarshal(trimmed, &s); err == nil && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		} else if trimmed[0] == '{' {
			var obj struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal(trimmed, &obj); err == nil && strings.TrimSpace(obj.Message) != "" {
				return strings.TrimSpace(obj.Message)
			}
		}
	}
	if strings.TrimSpace(topCode) != "" && strings.TrimSpace(topMsg) != "" {
		return strings.TrimSpace(topMsg)
	}
	return ""
}

func checkEmptyFinishReason(text, finishReason string) error {
	if strings.TrimSpace(text) != "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(finishReason)) {
	case "content_filter", "length":
		return fmt.Errorf("audio response stopped (%s)", finishReason)
	}
	return nil
}

func isSSEBody(contentType string, trimmed []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return true
	}
	return bytes.HasPrefix(trimmed, []byte("data:")) ||
		bytes.HasPrefix(trimmed, []byte("event:")) ||
		bytes.HasPrefix(trimmed, []byte("id:")) ||
		bytes.HasPrefix(trimmed, []byte(":"))
}

func parseOpenAIAudioResponse(contentType string, body []byte) (string, ai.Usage, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "", ai.Usage{}, nil
	}
	if isSSEBody(contentType, trimmed) {
		return parseOpenAIAudioSSE(trimmed)
	}
	return parseOpenAIAudioJSON(trimmed)
}

func parseOpenAIAudioSSE(body []byte) (string, ai.Usage, error) {
	var (
		sb           strings.Builder
		usage        ai.Usage
		finishReason string
	)
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 2<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk struct {
			Error   json.RawMessage `json:"error"`
			Code    string          `json:"code"`
			Message string          `json:"message"`
			Usage   *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content openAIContent `json:"content"`
				} `json:"delta"`
				Message struct {
					Content openAIContent `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if msg := extractOpenAIErrorField(chunk.Error, chunk.Code, chunk.Message); msg != "" {
			return "", usage, errors.New(msg)
		}
		if chunk.Usage != nil {
			if chunk.Usage.PromptTokens > 0 {
				usage.Input = chunk.Usage.PromptTokens
			}
			if chunk.Usage.CompletionTokens > 0 {
				usage.Output = chunk.Usage.CompletionTokens
			}
		}
		if len(chunk.Choices) > 0 {
			if c := string(chunk.Choices[0].Delta.Content); c != "" {
				sb.WriteString(c)
			} else if c := string(chunk.Choices[0].Message.Content); c != "" {
				sb.WriteString(c)
			}
			if fr := strings.TrimSpace(chunk.Choices[0].FinishReason); fr != "" {
				finishReason = fr
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return "", usage, fmt.Errorf("read audio stream: %w", err)
	}
	text := sb.String()
	if err := checkEmptyFinishReason(text, finishReason); err != nil {
		return "", usage, err
	}
	return text, usage, nil
}

func parseOpenAIAudioJSON(body []byte) (string, ai.Usage, error) {
	var parsed struct {
		Error   json.RawMessage `json:"error"`
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Usage   *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content openAIContent `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", ai.Usage{}, fmt.Errorf("parse audio response: %w", err)
	}
	var usage ai.Usage
	if parsed.Usage != nil {
		usage.Input = parsed.Usage.PromptTokens
		usage.Output = parsed.Usage.CompletionTokens
	}
	if msg := extractOpenAIErrorField(parsed.Error, parsed.Code, parsed.Message); msg != "" {
		return "", usage, errors.New(msg)
	}
	if len(parsed.Choices) == 0 {
		return "", usage, nil
	}
	text := string(parsed.Choices[0].Message.Content)
	if err := checkEmptyFinishReason(text, parsed.Choices[0].FinishReason); err != nil {
		return "", usage, err
	}
	return text, usage, nil
}

func parseOpenAIAudioError(body []byte) string {
	var parsed struct {
		Error   json.RawMessage `json:"error"`
		Code    string          `json:"code"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil {
		if m := extractOpenAIErrorField(parsed.Error, parsed.Code, parsed.Message); m != "" {
			return m
		}
		if m := strings.TrimSpace(parsed.Message); m != "" {
			return m
		}
	}
	return parseGeminiErrorMessage(body)
}
